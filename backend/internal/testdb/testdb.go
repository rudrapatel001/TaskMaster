// Package testdb gives integration tests a real PostgreSQL database to work
// with: it builds the real schema from the migration files, empties every table
// before each test, and offers helpers to create the rows a test needs.
//
// The tests are skipped unless TEST_DATABASE_URL is set, so a plain
// "go test ./..." still works without a database.
package testdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// advisoryLockKey makes test processes take turns. Without it, two packages
// testing at the same moment would rebuild and wipe the same database under
// each other.
const advisoryLockKey = 727272

var (
	setupOnce sync.Once
	setupErr  error
	lockConn  *pgx.Conn // kept open for the life of the test process, which keeps the lock
	counter   atomic.Int64
)

// New returns a pool connected to the test database. The schema is the real
// one (built from the migrations) and every table is empty.
//
// It refuses to run unless the database's name ends in "_test": these tests
// ERASE everything in their database, and must never be pointed at real data.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set, so the database tests are skipped")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL is not a valid database address: %v", err)
	}
	if name := cfg.ConnConfig.Database; !strings.HasSuffix(name, "_test") {
		t.Fatalf("refusing to run: the database is called %q, but these tests ERASE their database, so its name must end in _test", name)
	}

	ctx := context.Background()
	setupOnce.Do(func() { setupErr = buildSchema(ctx, url) })
	if setupErr != nil {
		t.Fatalf("setting up the test database: %v", setupErr)
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connecting to the test database: %v", err)
	}
	t.Cleanup(pool.Close)

	emptyAllTables(t, pool)
	return pool
}

// buildSchema takes the cross-process lock, then rebuilds the schema from the
// migrations, so the tests always run against the same tables the app uses.
func buildSchema(ctx context.Context, url string) error {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", advisoryLockKey); err != nil {
		return err
	}
	lockConn = conn

	dir, err := migrationsDir()
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return err
	}
	sort.Strings(files)

	// With no arguments, pgx sends the text as is, so several statements per file are fine.
	if _, err := conn.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
		return err
	}
	for _, file := range files {
		sql, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("running %s: %w", filepath.Base(file), err)
		}
	}
	return nil
}

// migrationsDir finds the migrations folder by looking upwards from the test's folder.
func migrationsDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for range 8 {
		candidate := filepath.Join(dir, "migrations")
		if matches, _ := filepath.Glob(filepath.Join(candidate, "*.up.sql")); len(matches) > 0 {
			return candidate, nil
		}
		dir = filepath.Dir(dir)
	}
	return "", errors.New("could not find the migrations folder")
}

func emptyAllTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	rows, err := pool.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
	if err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("reading table name: %v", err)
		}
		tables = append(tables, pgx.Identifier{name}.Sanitize())
	}
	rows.Close()

	if len(tables) > 0 {
		if _, err := pool.Exec(ctx, "TRUNCATE "+strings.Join(tables, ", ")+" CASCADE"); err != nil {
			t.Fatalf("emptying the tables: %v", err)
		}
	}
}

func unique() int64 { return counter.Add(1) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("test setup failed: %v", err)
	}
}

// --- Rows a test can create. They go straight into the tables, not through
// the application code, so a bug in that code cannot hide in the setup. ---

// CreateUser adds a user and returns its id.
func CreateUser(t *testing.T, pool *pgxpool.Pool, name string) string {
	t.Helper()
	var id string
	must(t, pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash, name) VALUES ($1, 'not-a-real-hash', $2) RETURNING id`,
		fmt.Sprintf("%s-%d@example.com", strings.ToLower(name), unique()), name).Scan(&id))
	return id
}

// Workspace is a workspace a test created.
type Workspace struct{ ID, Slug string }

// CreateWorkspace adds a workspace with the given user as its owner.
func CreateWorkspace(t *testing.T, pool *pgxpool.Pool, name, ownerID string) Workspace {
	t.Helper()
	w := Workspace{Slug: fmt.Sprintf("%s-%d", strings.ToLower(name), unique())}
	must(t, pool.QueryRow(context.Background(),
		`INSERT INTO workspaces (name, slug, created_by) VALUES ($1, $2, $3) RETURNING id`,
		name, w.Slug, ownerID).Scan(&w.ID))
	AddMember(t, pool, w.ID, ownerID, "owner")
	return w
}

// AddMember makes a user a member of a workspace with the given role.
func AddMember(t *testing.T, pool *pgxpool.Pool, workspaceID, userID, role string) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`,
		workspaceID, userID, role)
	must(t, err)
}

// Project is a project a test created, with its columns by name.
type Project struct {
	ID, Key string
	Columns map[string]string // column name -> column id
}

// CreateProject adds a project. With no column names it gets the usual four
// (To Do, In Progress, Review, Done); otherwise one column per name given.
func CreateProject(t *testing.T, pool *pgxpool.Pool, workspaceID, key, createdBy string, columns ...string) Project {
	t.Helper()
	ctx := context.Background()
	p := Project{Key: key, Columns: map[string]string{}}
	must(t, pool.QueryRow(ctx,
		`INSERT INTO projects (workspace_id, key, name, created_by) VALUES ($1, $2, $3, $4) RETURNING id`,
		workspaceID, key, "Project "+key, createdBy).Scan(&p.ID))

	type column struct{ name, category string }
	list := []column{{"To Do", "todo"}, {"In Progress", "in_progress"}, {"Review", "in_progress"}, {"Done", "done"}}
	if len(columns) > 0 {
		list = nil
		for _, name := range columns {
			list = append(list, column{name, "todo"})
		}
	}
	for i, c := range list {
		var id string
		must(t, pool.QueryRow(ctx,
			`INSERT INTO project_statuses (project_id, name, category, position) VALUES ($1, $2, $3, $4) RETURNING id`,
			p.ID, c.name, c.category, float64((i+1)*1000)).Scan(&id))
		p.Columns[c.name] = id
	}
	return p
}

// Task is a task a test created.
type Task struct {
	ID     string
	Number int
}

// CreateTask adds a task at the bottom of the named column, numbered like the app does.
func CreateTask(t *testing.T, pool *pgxpool.Pool, p Project, column, title, reporterID string) Task {
	t.Helper()
	ctx := context.Background()
	statusID, ok := p.Columns[column]
	if !ok {
		t.Fatalf("test setup failed: project %s has no column %q", p.Key, column)
	}

	var task Task
	must(t, pool.QueryRow(ctx,
		`UPDATE projects SET next_task_number = next_task_number + 1 WHERE id = $1 RETURNING next_task_number - 1`,
		p.ID).Scan(&task.Number))
	var position float64
	must(t, pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(position), 0) + 1000 FROM tasks WHERE project_id = $1 AND status_id = $2`,
		p.ID, statusID).Scan(&position))

	var reporter any
	if reporterID != "" {
		reporter = reporterID
	}
	must(t, pool.QueryRow(ctx,
		`INSERT INTO tasks (project_id, number, title, status_id, reporter_id, position)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		p.ID, task.Number, title, statusID, reporter, position).Scan(&task.ID))
	return task
}

// HideTask soft-deletes a task, the way the app's delete does.
func HideTask(t *testing.T, pool *pgxpool.Pool, taskID string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `UPDATE tasks SET deleted_at = now() WHERE id = $1`, taskID)
	must(t, err)
}
