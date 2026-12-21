package integration

import (
	"reflect"
	"testing"

	"github.com/rudrapatel001/taskmaster/backend/internal/repository"
	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

func TestSearchTasks(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewSearchRepository(e.pool)

	// These get the numbers WEB-1 to WEB-6, in this order. WEB-5 is deleted.
	testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login bug", e.owner)
	testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix signup", e.owner)
	testdb.CreateTask(t, e.pool, e.project, "To Do", "100% done_ test", e.owner)
	testdb.CreateTask(t, e.pool, e.project, "To Do", "Unrelated", e.owner)
	hidden := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix hidden", e.owner)
	testdb.HideTask(t, e.pool, hidden.ID)
	testdb.CreateTask(t, e.pool, e.project, "To Do", "Mention web-4 here", e.owner)

	// Another workspace with a matching title must never show up.
	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	foreign := testdb.CreateProject(t, e.pool, elsewhere.ID, "OTH", e.outsider)
	testdb.CreateTask(t, e.pool, foreign, "To Do", "Fix elsewhere", e.outsider)

	find := func(q string, limit int) []string {
		t.Helper()
		results, err := repo.Tasks(ctx(), e.ws.ID, q, limit)
		mustNoErr(t, err)
		var ids []string
		for _, r := range results {
			ids = append(ids, r.Identifier)
		}
		return ids
	}
	sameSet := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("found %v, want %v", got, want)
		}
		seen := map[string]bool{}
		for _, id := range got {
			seen[id] = true
		}
		for _, id := range want {
			if !seen[id] {
				t.Fatalf("found %v, want %v", got, want)
			}
		}
	}

	// Titles, ignoring capitals; hidden tasks and other workspaces are not found.
	sameSet(find("fix", 10), "WEB-1", "WEB-2")
	sameSet(find("FIX", 10), "WEB-1", "WEB-2")

	// A % or _ in the search matches itself, not "anything".
	sameSet(find("100%", 10), "WEB-3")
	sameSet(find("done_", 10), "WEB-3")
	sameSet(find("%", 10), "WEB-3")
	sameSet(find("_", 10), "WEB-3")

	// An identifier finds that task first, then anything that merely mentions it.
	if got := find("web-4", 10); !reflect.DeepEqual(got, []string{"WEB-4", "WEB-6"}) {
		t.Errorf("searching web-4 found %v, want [WEB-4 WEB-6]", got)
	}
	// An identifier needs no match in the title at all.
	if got := find("WEB-2", 10); len(got) == 0 || got[0] != "WEB-2" {
		t.Errorf("searching WEB-2 found %v, want WEB-2 first", got)
	}
	// ...and a hidden task's identifier finds nothing.
	if got := find("web-5", 10); len(got) != 0 {
		t.Errorf("searching a deleted task's identifier found %v", got)
	}

	// The limit is respected.
	if got := find("fix", 1); len(got) != 1 {
		t.Errorf("limit 1 returned %v", got)
	}

	// The result carries what the palette needs.
	results, err := repo.Tasks(ctx(), e.ws.ID, "signup", 5)
	mustNoErr(t, err)
	if len(results) != 1 || results[0].Number != 2 || results[0].ProjectKey != "WEB" || results[0].ProjectName != "Project WEB" {
		t.Errorf("result = %+v, want WEB-2 in project WEB", results)
	}
}
