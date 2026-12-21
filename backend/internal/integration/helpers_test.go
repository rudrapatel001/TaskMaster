package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

// env is the usual starting point: a workspace owned by Olivia, with Mihir as
// a member, Xavier as someone from outside, and a project WEB with four columns.
type env struct {
	pool                    *pgxpool.Pool
	owner, member, outsider string // user ids
	ws                      testdb.Workspace
	project                 testdb.Project
}

func newEnv(t *testing.T) env {
	t.Helper()
	pool := testdb.New(t)
	e := env{
		pool:     pool,
		owner:    testdb.CreateUser(t, pool, "Olivia"),
		member:   testdb.CreateUser(t, pool, "Mihir"),
		outsider: testdb.CreateUser(t, pool, "Xavier"),
	}
	e.ws = testdb.CreateWorkspace(t, pool, "Team", e.owner)
	testdb.AddMember(t, pool, e.ws.ID, e.member, "member")
	e.project = testdb.CreateProject(t, pool, e.ws.ID, "WEB", e.owner)
	return e
}

func ctx() context.Context { return context.Background() }

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

// errorsIs is errors.Is, for places that keep going after a failed check.
func errorsIs(err, target error) bool { return errors.Is(err, target) }

// A well-formed id that belongs to nothing.
const nobody = "00000000-0000-0000-0000-000000000000"

// columnOf returns the name of the column a task is in.
func columnOf(t *testing.T, pool *pgxpool.Pool, taskID string) string {
	t.Helper()
	var name string
	mustNoErr(t, pool.QueryRow(ctx(),
		`SELECT s.name FROM tasks t JOIN project_statuses s ON s.id = t.status_id WHERE t.id = $1`, taskID).Scan(&name))
	return name
}

// columnNames returns a project's column names in board order.
func columnNames(t *testing.T, pool *pgxpool.Pool, projectID string) []string {
	t.Helper()
	rows, err := pool.Query(ctx(), `SELECT name FROM project_statuses WHERE project_id = $1 ORDER BY position, id`, projectID)
	mustNoErr(t, err)
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		mustNoErr(t, rows.Scan(&name))
		names = append(names, name)
	}
	return names
}
