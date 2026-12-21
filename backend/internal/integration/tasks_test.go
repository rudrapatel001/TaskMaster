package integration

import (
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rudrapatel001/taskmaster/backend/internal/models"
	"github.com/rudrapatel001/taskmaster/backend/internal/repository"
	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

// createTask creates a task through the repository, filling in the usual details.
func createTask(t *testing.T, repo *repository.TaskRepository, e env, in repository.NewTask) *models.Task {
	t.Helper()
	in.WorkspaceID, in.ProjectID, in.ReporterID = e.ws.ID, e.project.ID, e.owner
	if in.Priority == "" {
		in.Priority = "medium"
	}
	task, err := repo.Create(ctx(), in)
	mustNoErr(t, err)
	return task
}

// titlesInColumn lists the visible tasks of a column, top to bottom.
func titlesInColumn(t *testing.T, pool *pgxpool.Pool, statusID string) []string {
	t.Helper()
	rows, err := pool.Query(ctx(), `SELECT title FROM tasks WHERE status_id = $1 AND deleted_at IS NULL ORDER BY position, id`, statusID)
	mustNoErr(t, err)
	defer rows.Close()
	var titles []string
	for rows.Next() {
		var title string
		mustNoErr(t, rows.Scan(&title))
		titles = append(titles, title)
	}
	return titles
}

func TestTaskNumbersNeverCollideUnderConcurrency(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)

	// Twelve people create a task in the same project at the same moment.
	const workers = 12
	numbers := make(chan int, workers)
	failures := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task, err := repo.Create(ctx(), repository.NewTask{
				WorkspaceID: e.ws.ID, ProjectID: e.project.ID, ReporterID: e.owner,
				Title: fmt.Sprintf("Task %d", i), Priority: "medium",
			})
			if err != nil {
				failures <- err
				return
			}
			numbers <- task.Number
		}()
	}
	wg.Wait()
	close(numbers)
	close(failures)

	for err := range failures {
		t.Errorf("a concurrent create failed: %v", err)
	}
	var got []int
	for n := range numbers {
		got = append(got, n)
	}
	sort.Ints(got)
	want := make([]int, workers)
	for i := range want {
		want[i] = i + 1
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("numbers = %v, want exactly 1 to %d with no repeats and no gaps", got, workers)
	}

	var distinct int
	mustNoErr(t, e.pool.QueryRow(ctx(), `SELECT count(DISTINCT position) FROM tasks WHERE project_id = $1`, e.project.ID).Scan(&distinct))
	if distinct != workers {
		t.Errorf("%d different positions for %d tasks: two tasks landed in the same place", distinct, workers)
	}
}

func TestTaskCreate(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)

	first := createTask(t, repo, e, repository.NewTask{Title: "First"})
	second := createTask(t, repo, e, repository.NewTask{Title: "Second"})
	if first.Identifier != "WEB-1" || first.Number != 1 || first.StatusID != e.project.Columns["To Do"] ||
		first.Position != 1000 || first.Priority != "medium" {
		t.Errorf("first = %+v, want WEB-1 at the top of To Do, medium priority", first)
	}
	if second.Identifier != "WEB-2" || second.Position != 2000 {
		t.Errorf("second = %+v, want WEB-2 below the first (2000)", second)
	}

	// A chosen column starts its own order.
	review := createTask(t, repo, e, repository.NewTask{Title: "Needs review", StatusID: e.project.Columns["Review"]})
	if review.StatusID != e.project.Columns["Review"] || review.Position != 1000 {
		t.Errorf("review task = %+v, want first place in Review", review)
	}

	// Refusals. None of them may use up a task number.
	base := repository.NewTask{WorkspaceID: e.ws.ID, ProjectID: e.project.ID, ReporterID: e.owner, Title: "x", Priority: "medium"}
	outsider := base
	outsider.AssigneeID = &e.outsider
	_, err := repo.Create(ctx(), outsider)
	wantErr(t, err, repository.ErrAssigneeNotMember)

	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)
	foreign := base
	foreign.StatusID = other.Columns["Done"]
	_, err = repo.Create(ctx(), foreign)
	wantErr(t, err, repository.ErrInvalidStatus)

	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	lost := base
	lost.WorkspaceID = elsewhere.ID
	_, err = repo.Create(ctx(), lost)
	wantErr(t, err, repository.ErrNoSuchProject)

	next := createTask(t, repo, e, repository.NewTask{Title: "After the refusals"})
	if next.Number != 4 {
		t.Errorf("the next task is number %d, want 4: refused creations must not burn numbers", next.Number)
	}
}

func TestTaskPatchTellsMissingFromNull(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)
	due := "2026-12-31"
	task := createTask(t, repo, e, repository.NewTask{Title: "Patch me", AssigneeID: &e.member, DueDate: &due})

	// Only the title is sent: the assignee and the due date must stay.
	title := "Renamed"
	got, err := repo.Update(ctx(), e.ws.ID, e.project.ID, task.Number, repository.TaskPatch{Title: &title})
	mustNoErr(t, err)
	if got.Title != "Renamed" || got.AssigneeID == nil || *got.AssigneeID != e.member || got.DueDate == nil || *got.DueDate != due {
		t.Errorf("after a title-only patch: %+v, want the assignee and due date untouched", got)
	}
	if !got.UpdatedAt.After(task.UpdatedAt) {
		t.Error("updated_at did not move")
	}

	// null clears the two optional fields, and only those.
	got, err = repo.Update(ctx(), e.ws.ID, e.project.ID, task.Number,
		repository.TaskPatch{SetAssignee: true, AssigneeID: nil, SetDueDate: true, DueDate: nil})
	mustNoErr(t, err)
	if got.AssigneeID != nil || got.DueDate != nil || got.Title != "Renamed" {
		t.Errorf("after clearing: %+v, want no assignee, no due date, and the title kept", got)
	}

	// The assignee must be in the workspace; unknown tasks are not found.
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, task.Number, repository.TaskPatch{SetAssignee: true, AssigneeID: &e.outsider})
	wantErr(t, err, repository.ErrAssigneeNotMember)
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, 999, repository.TaskPatch{Title: &title})
	wantErr(t, err, repository.ErrNotFound)
}

func TestTaskMoveOrdering(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)
	a := createTask(t, repo, e, repository.NewTask{Title: "A"})
	b := createTask(t, repo, e, repository.NewTask{Title: "B"})
	c := createTask(t, repo, e, repository.NewTask{Title: "C"})
	todo, done := e.project.Columns["To Do"], e.project.Columns["Done"]

	// C goes above A: halfway between the top (0) and A (1000).
	moved, err := repo.Move(ctx(), e.ws.ID, e.project.ID, c.Number, todo, &a.Number)
	mustNoErr(t, err)
	if moved.Position != 500 {
		t.Errorf("position = %v, want 500", moved.Position)
	}
	if got := titlesInColumn(t, e.pool, todo); !reflect.DeepEqual(got, []string{"C", "A", "B"}) {
		t.Errorf("To Do = %v, want [C A B]", got)
	}

	// A to the bottom of an empty column.
	moved, err = repo.Move(ctx(), e.ws.ID, e.project.ID, a.Number, done, nil)
	mustNoErr(t, err)
	if moved.StatusID != done || moved.Position != 1000 {
		t.Errorf("moved = %+v, want Done at 1000", moved)
	}

	// B above A, in the other column.
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, b.Number, done, &a.Number)
	mustNoErr(t, err)
	if got := titlesInColumn(t, e.pool, done); !reflect.DeepEqual(got, []string{"B", "A"}) {
		t.Errorf("Done = %v, want [B A]", got)
	}
	if got := titlesInColumn(t, e.pool, todo); !reflect.DeepEqual(got, []string{"C"}) {
		t.Errorf("To Do = %v, want [C]", got)
	}

	// Refusals.
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, c.Number, todo, &c.Number) // above itself
	wantErr(t, err, repository.ErrInvalidBefore)
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, c.Number, todo, &a.Number) // A is in Done, not here
	wantErr(t, err, repository.ErrInvalidBefore)
	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, c.Number, other.Columns["Done"], nil)
	wantErr(t, err, repository.ErrInvalidStatus)
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, 999, done, nil)
	wantErr(t, err, repository.ErrNotFound)
}

func TestTaskMoveRenumbersWhenPositionsGetSqueezed(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)
	const count = 32
	for i := 1; i <= count; i++ {
		createTask(t, repo, e, repository.NewTask{Title: fmt.Sprintf("t%d", i)})
	}
	todo := e.project.Columns["To Do"]

	// Each task goes directly above the one moved before it, so the gap above keeps halving.
	two := 2
	_, err := repo.Move(ctx(), e.ws.ID, e.project.ID, 3, todo, &two)
	mustNoErr(t, err)
	for k := 4; k <= count; k++ {
		before := k - 1
		if _, err := repo.Move(ctx(), e.ws.ID, e.project.ID, k, todo, &before); err != nil {
			t.Fatalf("moving task %d above task %d: %v", k, before, err)
		}
	}

	list, total, err := repo.List(ctx(), e.ws.ID, e.project.ID, repository.TaskFilter{Sort: "position", Limit: 100})
	mustNoErr(t, err)
	var order []int
	last := 0.0
	for _, task := range list {
		order = append(order, task.Number)
		if task.Position <= last {
			t.Errorf("task %d has position %v, not above %v: two tasks share a place", task.Number, task.Position, last)
		}
		last = task.Position
	}
	want := []int{1}
	for k := count; k >= 2; k-- {
		want = append(want, k)
	}
	if total != count || !reflect.DeepEqual(order, want) {
		t.Errorf("order = %v (total %d), want %v", order, total, want)
	}
}

func TestTaskSoftDelete(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)
	createTask(t, repo, e, repository.NewTask{Title: "Keep"})
	remove := createTask(t, repo, e, repository.NewTask{Title: "Remove"})

	mustNoErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, remove.Number))

	_, err := repo.Get(ctx(), e.ws.ID, e.project.ID, remove.Number)
	wantErr(t, err, repository.ErrNotFound)
	_, total, err := repo.List(ctx(), e.ws.ID, e.project.ID, repository.TaskFilter{Limit: 10})
	mustNoErr(t, err)
	if total != 1 {
		t.Errorf("total = %d after a delete, want 1", total)
	}

	// The row is still there, only hidden.
	var hidden bool
	mustNoErr(t, e.pool.QueryRow(ctx(), `SELECT deleted_at IS NOT NULL FROM tasks WHERE id = $1`, remove.ID).Scan(&hidden))
	if !hidden {
		t.Error("the deleted task's row is gone or not marked as deleted")
	}

	// Its number is never given out again.
	next := createTask(t, repo, e, repository.NewTask{Title: "After"})
	if next.Number != 3 {
		t.Errorf("next number = %d, want 3 (2 was used by the deleted task)", next.Number)
	}

	// A deleted task cannot be deleted, edited or moved.
	wantErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, remove.Number), repository.ErrNotFound)
	title := "x"
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, remove.Number, repository.TaskPatch{Title: &title})
	wantErr(t, err, repository.ErrNotFound)
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, remove.Number, e.project.Columns["Done"], nil)
	wantErr(t, err, repository.ErrNotFound)

	// And it cannot be reached through another workspace either.
	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	wantErr(t, repo.Delete(ctx(), elsewhere.ID, e.project.ID, 1), repository.ErrNotFound)
}

func TestTaskListFilters(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewTaskRepository(e.pool)
	createTask(t, repo, e, repository.NewTask{Title: "Fix login", Priority: "high", AssigneeID: &e.member})
	createTask(t, repo, e, repository.NewTask{Title: "Fix signup", Priority: "low"})
	createTask(t, repo, e, repository.NewTask{Title: "100% sure", StatusID: e.project.Columns["Review"]})
	createTask(t, repo, e, repository.NewTask{Title: "Other", Priority: "urgent"})

	titles := func(f repository.TaskFilter) []string {
		t.Helper()
		if f.Limit == 0 {
			f.Limit = 50
		}
		list, _, err := repo.List(ctx(), e.ws.ID, e.project.ID, f)
		mustNoErr(t, err)
		var out []string
		for _, task := range list {
			out = append(out, task.Title)
		}
		return out
	}

	if got := titles(repository.TaskFilter{StatusID: e.project.Columns["Review"]}); !reflect.DeepEqual(got, []string{"100% sure"}) {
		t.Errorf("by column: %v", got)
	}
	if got := titles(repository.TaskFilter{Priority: "high"}); !reflect.DeepEqual(got, []string{"Fix login"}) {
		t.Errorf("by priority: %v", got)
	}
	if got := titles(repository.TaskFilter{AssigneeID: e.member}); !reflect.DeepEqual(got, []string{"Fix login"}) {
		t.Errorf("by assignee: %v", got)
	}
	if got := titles(repository.TaskFilter{AssigneeID: "none"}); len(got) != 3 {
		t.Errorf("unassigned: %v, want 3", got)
	}
	if got := titles(repository.TaskFilter{Query: "FIX"}); len(got) != 2 {
		t.Errorf("search ignoring capitals: %v, want 2", got)
	}
	if got := titles(repository.TaskFilter{Query: "%"}); !reflect.DeepEqual(got, []string{"100% sure"}) {
		t.Errorf("a lone %% must match only titles containing %%: %v", got)
	}

	// Paging: the total ignores the limit.
	list, total, err := repo.List(ctx(), e.ws.ID, e.project.ID, repository.TaskFilter{Limit: 2, Offset: 3})
	mustNoErr(t, err)
	if len(list) != 1 || total != 4 {
		t.Errorf("limit 2 offset 3: %d tasks, total %d; want 1 and 4", len(list), total)
	}
	if got := titles(repository.TaskFilter{Sort: "newest", Limit: 1}); !reflect.DeepEqual(got, []string{"Other"}) {
		t.Errorf("newest first: %v, want [Other]", got)
	}

	// A project can only be listed through its own workspace.
	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	_, _, err = repo.List(ctx(), elsewhere.ID, e.project.ID, repository.TaskFilter{Limit: 10})
	wantErr(t, err, repository.ErrNoSuchProject)
}
