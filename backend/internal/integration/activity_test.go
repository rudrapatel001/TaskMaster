package integration

import (
	"reflect"
	"testing"

	"github.com/rudrapatel001/taskmaster/backend/internal/models"
	"github.com/rudrapatel001/taskmaster/backend/internal/repository"
	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

// eventFor describes something done by actor to a task.
func eventFor(e env, actor string, task testdb.Task, action string) models.TaskEvent {
	return models.TaskEvent{WorkspaceID: e.ws.ID, ActorID: actor, ProjectID: e.project.ID, Number: task.Number, Action: action}
}

func TestActivityEntriesAreSnapshots(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewActivityRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)

	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, task, "task.created")))

	// Moved: the entry names the column the task is in at that moment.
	_, err := e.pool.Exec(ctx(), `UPDATE tasks SET status_id = $1 WHERE id = $2`, e.project.Columns["Done"], task.ID)
	mustNoErr(t, err)
	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, task, "task.moved")))

	updated := eventFor(e, e.owner, task, "task.updated")
	updated.Fields = []string{"due_date", "priority"}
	mustNoErr(t, repo.RecordTask(ctx(), updated))

	commented := eventFor(e, e.member, task, "task.commented")
	commented.Extra = map[string]any{"excerpt": "Looks good"}
	mustNoErr(t, repo.RecordTask(ctx(), commented))

	// Renaming the task afterwards must not rewrite history.
	_, err = e.pool.Exec(ctx(), `UPDATE tasks SET title = 'Renamed' WHERE id = $1`, task.ID)
	mustNoErr(t, err)

	page, err := repo.ListForTask(ctx(), e.ws.ID, e.project.ID, task.Number, 10, "")
	mustNoErr(t, err)
	var actions []string
	for _, ev := range page.Events {
		actions = append(actions, ev.Action)
	}
	if want := []string{"task.commented", "task.updated", "task.moved", "task.created"}; !reflect.DeepEqual(actions, want) {
		t.Fatalf("actions = %v, want %v (newest first)", actions, want)
	}
	if page.NextCursor != nil {
		t.Error("there is no older page, so there should be no cursor")
	}

	commentedEv, updatedEv, movedEv, createdEv := page.Events[0], page.Events[1], page.Events[2], page.Events[3]
	if createdEv.Metadata["title"] != "Fix login" || createdEv.Metadata["identifier"] != "WEB-1" {
		t.Errorf("created snapshot = %v, want the title as it was ('Fix login') and WEB-1", createdEv.Metadata)
	}
	if movedEv.Metadata["to"] != "Done" {
		t.Errorf("moved snapshot = %v, want to = Done", movedEv.Metadata)
	}
	if fields, _ := updatedEv.Metadata["fields"].([]any); !reflect.DeepEqual(fields, []any{"due_date", "priority"}) {
		t.Errorf("updated snapshot fields = %v, want [due_date priority]", updatedEv.Metadata["fields"])
	}
	if commentedEv.Metadata["excerpt"] != "Looks good" {
		t.Errorf("commented snapshot = %v, want the excerpt", commentedEv.Metadata)
	}
	if createdEv.ActorName != "Olivia" || commentedEv.ActorName != "Mihir" ||
		createdEv.EntityType != "task" || createdEv.EntityID != task.ID {
		t.Errorf("who/what is wrong: %+v and %+v", createdEv, commentedEv)
	}
}

func TestActivityOfADeletedTask(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewActivityRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Soon gone", e.owner)
	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, task, "task.created")))

	// "Deleted" is recorded after the task is hidden, so a hidden task must still be found.
	testdb.HideTask(t, e.pool, task.ID)
	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, task, "task.deleted")))

	// The workspace feed still tells the story...
	page, err := repo.ListForWorkspace(ctx(), e.ws.ID, 10, "")
	mustNoErr(t, err)
	if len(page.Events) != 2 || page.Events[0].Action != "task.deleted" || page.Events[0].Metadata["title"] != "Soon gone" {
		t.Errorf("workspace feed = %+v, want the deleted entry first, with the old title", page.Events)
	}
	// ...but the task itself is gone.
	_, err = repo.ListForTask(ctx(), e.ws.ID, e.project.ID, task.Number, 10, "")
	wantErr(t, err, repository.ErrNoSuchTask)
}

func TestActivityPagingWithCursors(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewActivityRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Busy task", e.owner)
	for range 7 {
		mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, task, "task.updated")))
	}

	all, err := repo.ListForWorkspace(ctx(), e.ws.ID, 100, "")
	mustNoErr(t, err)
	if len(all.Events) != 7 || all.NextCursor != nil {
		t.Fatalf("all = %d entries (cursor %v), want 7 and no cursor", len(all.Events), all.NextCursor)
	}

	// Page through in threes: 3, 3, 1, with no repeats and nothing missing.
	var seen []string
	var sizes []int
	cursor := ""
	for range 10 {
		page, err := repo.ListForWorkspace(ctx(), e.ws.ID, 3, cursor)
		mustNoErr(t, err)
		sizes = append(sizes, len(page.Events))
		for _, ev := range page.Events {
			seen = append(seen, ev.ID)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if !reflect.DeepEqual(sizes, []int{3, 3, 1}) {
		t.Errorf("page sizes = %v, want [3 3 1]", sizes)
	}
	var want []string
	for _, ev := range all.Events {
		want = append(want, ev.ID)
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("paging gave %v, want the same entries in the same order as one big page: %v", seen, want)
	}
}

func TestActivityIsScoped(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewActivityRepository(e.pool)
	one := testdb.CreateTask(t, e.pool, e.project, "To Do", "One", e.owner)
	two := testdb.CreateTask(t, e.pool, e.project, "To Do", "Two", e.owner)
	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, one, "task.created")))
	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.owner, two, "task.created")))

	// One task's feed holds only its own entries.
	page, err := repo.ListForTask(ctx(), e.ws.ID, e.project.ID, one.Number, 10, "")
	mustNoErr(t, err)
	if len(page.Events) != 1 || page.Events[0].EntityID != one.ID {
		t.Errorf("task feed = %+v, want only the entry about task one", page.Events)
	}

	// Another workspace sees nothing, and cannot reach this one's tasks.
	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	other, err := repo.ListForWorkspace(ctx(), elsewhere.ID, 10, "")
	mustNoErr(t, err)
	if len(other.Events) != 0 {
		t.Errorf("another workspace's feed = %+v, want empty", other.Events)
	}
	_, err = repo.ListForTask(ctx(), elsewhere.ID, e.project.ID, one.Number, 10, "")
	wantErr(t, err, repository.ErrNoSuchTask)

	// A cursor nobody handed out is refused.
	_, err = repo.ListForWorkspace(ctx(), e.ws.ID, 10, "not-a-cursor")
	wantErr(t, err, repository.ErrBadCursor)
}

func TestActivityOutlivesItsActor(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewActivityRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)
	mustNoErr(t, repo.RecordTask(ctx(), eventFor(e, e.member, task, "task.commented")))

	_, err := e.pool.Exec(ctx(), `DELETE FROM users WHERE id = $1`, e.member)
	mustNoErr(t, err)

	page, err := repo.ListForWorkspace(ctx(), e.ws.ID, 10, "")
	mustNoErr(t, err)
	if len(page.Events) != 1 || page.Events[0].ActorName != "Deleted user" || page.Events[0].ActorID != nil {
		t.Errorf("feed = %+v, want the entry to remain, by a 'Deleted user'", page.Events)
	}
}
