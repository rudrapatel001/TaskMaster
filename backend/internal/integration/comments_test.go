package integration

import (
	"testing"
	"time"

	"github.com/rudrapatel001/taskmaster/backend/internal/repository"
	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

func TestCommentsLifecycle(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewCommentRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)

	first, err := repo.Create(ctx(), e.ws.ID, e.project.ID, task.Number, e.member, "Looks good")
	mustNoErr(t, err)
	if first.AuthorName != "Mihir" || first.AuthorID == nil || *first.AuthorID != e.member {
		t.Errorf("author = %v / %q, want Mihir", first.AuthorID, first.AuthorName)
	}
	if !first.UpdatedAt.Equal(first.CreatedAt) {
		t.Errorf("a new comment must not look edited: created %v, updated %v", first.CreatedAt, first.UpdatedAt)
	}
	second, err := repo.Create(ctx(), e.ws.ID, e.project.ID, task.Number, e.owner, "Thanks")
	mustNoErr(t, err)

	// Oldest first.
	list, err := repo.List(ctx(), e.ws.ID, e.project.ID, task.Number)
	mustNoErr(t, err)
	if len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("list = %+v, want the first comment, then the second", list)
	}

	// Editing changes the text and marks the comment as edited, without moving it.
	time.Sleep(20 * time.Millisecond)
	edited, err := repo.Update(ctx(), e.ws.ID, e.project.ID, task.Number, first.ID, "Looks good to me")
	mustNoErr(t, err)
	if edited.Body != "Looks good to me" || !edited.UpdatedAt.After(edited.CreatedAt) {
		t.Errorf("edited = %+v, want the new text and an updated time after the created time", edited)
	}
	list, _ = repo.List(ctx(), e.ws.ID, e.project.ID, task.Number)
	if list[0].ID != first.ID {
		t.Error("editing a comment changed its place in the list")
	}

	// Deleting removes it for good.
	mustNoErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, task.Number, first.ID))
	list, _ = repo.List(ctx(), e.ws.ID, e.project.ID, task.Number)
	if len(list) != 1 || list[0].ID != second.ID {
		t.Errorf("after deleting, list = %+v, want only the second comment", list)
	}
	wantErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, task.Number, first.ID), repository.ErrNotFound)
}

func TestCommentsAreScopedToTheirTask(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewCommentRepository(e.pool)
	a := testdb.CreateTask(t, e.pool, e.project, "To Do", "Task A", e.owner)
	b := testdb.CreateTask(t, e.pool, e.project, "To Do", "Task B", e.owner)
	onA, err := repo.Create(ctx(), e.ws.ID, e.project.ID, a.Number, e.owner, "About A")
	mustNoErr(t, err)

	// A comment of task A cannot be reached through task B.
	_, err = repo.Get(ctx(), e.ws.ID, e.project.ID, b.Number, onA.ID)
	wantErr(t, err, repository.ErrNotFound)
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, b.Number, onA.ID, "hijacked")
	wantErr(t, err, repository.ErrNotFound)
	wantErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, b.Number, onA.ID), repository.ErrNotFound)

	// Nor through another workspace.
	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	_, err = repo.List(ctx(), elsewhere.ID, e.project.ID, a.Number)
	wantErr(t, err, repository.ErrNoSuchTask)
	_, err = repo.Create(ctx(), elsewhere.ID, e.project.ID, a.Number, e.outsider, "sneaky")
	wantErr(t, err, repository.ErrNoSuchTask)

	// Unknown tasks and deleted tasks have no comments to show.
	_, err = repo.List(ctx(), e.ws.ID, e.project.ID, 999)
	wantErr(t, err, repository.ErrNoSuchTask)
	testdb.HideTask(t, e.pool, a.ID)
	_, err = repo.List(ctx(), e.ws.ID, e.project.ID, a.Number)
	wantErr(t, err, repository.ErrNoSuchTask)
}

func TestCommentsOutliveTheirAuthor(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewCommentRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)
	_, err := repo.Create(ctx(), e.ws.ID, e.project.ID, task.Number, e.member, "Written by Mihir")
	mustNoErr(t, err)

	_, err = e.pool.Exec(ctx(), `DELETE FROM users WHERE id = $1`, e.member)
	mustNoErr(t, err)

	list, err := repo.List(ctx(), e.ws.ID, e.project.ID, task.Number)
	mustNoErr(t, err)
	if len(list) != 1 || list[0].AuthorName != "Deleted user" || list[0].AuthorID != nil {
		t.Errorf("list = %+v, want the comment to remain, from a 'Deleted user' with no id", list)
	}
}

func TestCommentsDieWithTheirTask(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewCommentRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)
	_, err := repo.Create(ctx(), e.ws.ID, e.project.ID, task.Number, e.owner, "Soon gone")
	mustNoErr(t, err)

	_, err = e.pool.Exec(ctx(), `DELETE FROM tasks WHERE id = $1`, task.ID)
	mustNoErr(t, err)

	var count int
	mustNoErr(t, e.pool.QueryRow(ctx(), `SELECT count(*) FROM comments`).Scan(&count))
	if count != 0 {
		t.Errorf("%d comments are left after their task was deleted", count)
	}
}
