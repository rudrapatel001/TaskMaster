package integration

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/rudrapatel001/taskmaster/backend/internal/repository"
	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

func TestStatusCreate(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)

	blocked, err := repo.Create(ctx(), e.ws.ID, e.project.ID, "Blocked", "in_progress")
	mustNoErr(t, err)
	if blocked.Position != 5000 {
		t.Errorf("position = %v, want 5000 (after Done at 4000)", blocked.Position)
	}

	// Names are unique per project, ignoring capitals.
	_, err = repo.Create(ctx(), e.ws.ID, e.project.ID, "BLOCKED", "todo")
	wantErr(t, err, repository.ErrStatusNameTaken)

	// The same name in another project is fine.
	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)
	_, err = repo.Create(ctx(), e.ws.ID, other.ID, "Blocked", "todo")
	mustNoErr(t, err)

	// A project holds at most 12 columns: it has 5 now.
	for i := 0; i < 7; i++ {
		_, err := repo.Create(ctx(), e.ws.ID, e.project.ID, fmt.Sprintf("Extra %d", i), "todo")
		mustNoErr(t, err)
	}
	_, err = repo.Create(ctx(), e.ws.ID, e.project.ID, "One too many", "todo")
	wantErr(t, err, repository.ErrTooManyStatuses)

	// A project can only be reached through its own workspace.
	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	_, err = repo.Create(ctx(), elsewhere.ID, e.project.ID, "Sneaky", "todo")
	wantErr(t, err, repository.ErrNoSuchProject)
}

func TestStatusUpdate(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	review := e.project.Columns["Review"]

	// Renaming keeps the category...
	newName := "In review"
	s, err := repo.Update(ctx(), e.ws.ID, e.project.ID, review, &newName, nil)
	mustNoErr(t, err)
	if s.Name != "In review" || s.Category != "in_progress" {
		t.Errorf("after rename: %+v, want name 'In review' and category in_progress", s)
	}

	// ...and changing the category keeps the name.
	done := "done"
	s, err = repo.Update(ctx(), e.ws.ID, e.project.ID, review, nil, &done)
	mustNoErr(t, err)
	if s.Name != "In review" || s.Category != "done" {
		t.Errorf("after category change: %+v, want name 'In review' and category done", s)
	}

	// Another column's name is taken, whatever the capitals.
	taken := "to do"
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, review, &taken, nil)
	wantErr(t, err, repository.ErrStatusNameTaken)

	// A column that does not exist, or belongs to another project.
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, nobody, &newName, nil)
	wantErr(t, err, repository.ErrNotFound)
	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)
	_, err = repo.Update(ctx(), e.ws.ID, e.project.ID, other.Columns["Done"], &newName, nil)
	wantErr(t, err, repository.ErrNotFound)
}

func TestStatusMove(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	doneID, todoID := e.project.Columns["Done"], e.project.Columns["To Do"]

	// Done goes before To Do: first place, and every column is renumbered 1000, 2000, ...
	list, err := repo.Move(ctx(), e.ws.ID, e.project.ID, doneID, &todoID)
	mustNoErr(t, err)
	var names []string
	var positions []float64
	for _, s := range list {
		names = append(names, s.Name)
		positions = append(positions, s.Position)
	}
	if want := []string{"Done", "To Do", "In Progress", "Review"}; !reflect.DeepEqual(names, want) {
		t.Errorf("order = %v, want %v", names, want)
	}
	if want := []float64{1000, 2000, 3000, 4000}; !reflect.DeepEqual(positions, want) {
		t.Errorf("positions = %v, want %v", positions, want)
	}
	if want := []string{"Done", "To Do", "In Progress", "Review"}; !reflect.DeepEqual(columnNames(t, e.pool, e.project.ID), want) {
		t.Errorf("the database order is %v, want %v", columnNames(t, e.pool, e.project.ID), want)
	}

	// Last place.
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, doneID, nil)
	mustNoErr(t, err)
	if want := []string{"To Do", "In Progress", "Review", "Done"}; !reflect.DeepEqual(columnNames(t, e.pool, e.project.ID), want) {
		t.Errorf("order = %v, want %v", columnNames(t, e.pool, e.project.ID), want)
	}

	// Bad requests change nothing.
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, doneID, &doneID)
	wantErr(t, err, repository.ErrInvalidStatusNeighbour)
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, nobody, nil)
	wantErr(t, err, repository.ErrNotFound)
	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)
	foreign := other.Columns["To Do"]
	_, err = repo.Move(ctx(), e.ws.ID, e.project.ID, doneID, &foreign)
	wantErr(t, err, repository.ErrInvalidStatusNeighbour)
}

func TestStatusDeleteRefusesAColumnWithTasks(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "Review", "Waiting for review", e.owner)

	err := repo.Delete(ctx(), e.ws.ID, e.project.ID, e.project.Columns["Review"], nil)
	wantErr(t, err, repository.ErrColumnNotEmpty)

	// Nothing was changed.
	if got := columnOf(t, e.pool, task.ID); got != "Review" {
		t.Errorf("the task is in %q, want it still in Review", got)
	}
	if len(columnNames(t, e.pool, e.project.ID)) != 4 {
		t.Errorf("columns = %v, want all four", columnNames(t, e.pool, e.project.ID))
	}
}

func TestStatusDeleteMovesTasksToTheBottomOfTheTarget(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	existing := testdb.CreateTask(t, e.pool, e.project, "Done", "Already done", e.owner)
	first := testdb.CreateTask(t, e.pool, e.project, "Review", "First in review", e.owner)
	second := testdb.CreateTask(t, e.pool, e.project, "Review", "Second in review", e.owner)
	hidden := testdb.CreateTask(t, e.pool, e.project, "Review", "Deleted earlier", e.owner)
	testdb.HideTask(t, e.pool, hidden.ID)

	done := e.project.Columns["Done"]
	mustNoErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, e.project.Columns["Review"], &done))

	if want := []string{"To Do", "In Progress", "Done"}; !reflect.DeepEqual(columnNames(t, e.pool, e.project.ID), want) {
		t.Errorf("columns = %v, want %v", columnNames(t, e.pool, e.project.ID), want)
	}

	// Everything is in Done now, below what was already there, in its old order.
	rows, err := e.pool.Query(ctx(),
		`SELECT id, position FROM tasks WHERE status_id = $1 ORDER BY position`, done)
	mustNoErr(t, err)
	defer rows.Close()
	var order []string
	last := 0.0
	for rows.Next() {
		var id string
		var position float64
		mustNoErr(t, rows.Scan(&id, &position))
		if position <= last {
			t.Errorf("positions are not strictly increasing: %v after %v", position, last)
		}
		last = position
		order = append(order, id)
	}
	if want := []string{existing.ID, first.ID, second.ID, hidden.ID}; !reflect.DeepEqual(order, want) {
		t.Errorf("order in Done = %v, want %v", order, want)
	}

	// The hidden task stays hidden.
	var stillHidden bool
	mustNoErr(t, e.pool.QueryRow(ctx(), `SELECT deleted_at IS NOT NULL FROM tasks WHERE id = $1`, hidden.ID).Scan(&stillHidden))
	if !stillHidden {
		t.Error("the hidden task came back to life")
	}
}

func TestStatusDeleteWithOnlyHiddenTasksNeedsNoTarget(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	hidden := testdb.CreateTask(t, e.pool, e.project, "Review", "Deleted earlier", e.owner)
	testdb.HideTask(t, e.pool, hidden.ID)

	// The database refuses to delete a column anything still points to, hidden
	// tasks included, so the repository must move them somewhere.
	mustNoErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, e.project.Columns["Review"], nil))

	if got := columnOf(t, e.pool, hidden.ID); got != "To Do" {
		t.Errorf("the hidden task went to %q, want the first other column, To Do", got)
	}
}

func TestStatusDeleteRejectsBadTargets(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	review := e.project.Columns["Review"]
	task := testdb.CreateTask(t, e.pool, e.project, "Review", "Stays put", e.owner)
	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)
	foreign := other.Columns["Done"]

	for name, target := range map[string]string{"itself": review, "another project's column": foreign, "nothing": nobody} {
		err := repo.Delete(ctx(), e.ws.ID, e.project.ID, review, &target)
		if !errorsIs(err, repository.ErrInvalidTarget) {
			t.Errorf("moving to %s: error = %v, want ErrInvalidTarget", name, err)
		}
	}

	// Nothing was changed by the failed attempts.
	if got := columnOf(t, e.pool, task.ID); got != "Review" {
		t.Errorf("the task is in %q, want it still in Review", got)
	}
}

func TestStatusDeleteKeepsTheLastColumn(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	single := testdb.CreateProject(t, e.pool, e.ws.ID, "ONE", e.owner, "Only")

	err := repo.Delete(ctx(), e.ws.ID, single.ID, single.Columns["Only"], nil)
	wantErr(t, err, repository.ErrLastStatus)
}

func TestStatusDeleteUnknownOrForeignColumns(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewStatusRepository(e.pool)
	other := testdb.CreateProject(t, e.pool, e.ws.ID, "API", e.owner)

	wantErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, nobody, nil), repository.ErrNotFound)
	// A real column, but of another project, reached through this project's id.
	wantErr(t, repo.Delete(ctx(), e.ws.ID, e.project.ID, other.Columns["Done"], nil), repository.ErrNotFound)

	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	wantErr(t, repo.Delete(ctx(), elsewhere.ID, e.project.ID, e.project.Columns["Done"], nil), repository.ErrNoSuchProject)
}
