package integration

import (
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/rudrapatel001/taskmaster/backend/internal/repository"
	"github.com/rudrapatel001/taskmaster/backend/internal/services"
	"github.com/rudrapatel001/taskmaster/backend/internal/testdb"
)

func TestNotificationCreateForTask(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)

	// Mihir is in the workspace; Xavier is not.
	err := repo.CreateForTask(ctx(), eventFor(e, e.owner, task, "task.assigned"), "task.assigned",
		[]string{e.member, e.outsider}, map[string]any{"excerpt": "hello"})
	mustNoErr(t, err)

	page, err := repo.List(ctx(), e.member, 10, "")
	mustNoErr(t, err)
	if len(page.Notifications) != 1 {
		t.Fatalf("Mihir has %d notifications, want 1", len(page.Notifications))
	}
	n := page.Notifications[0]
	if n.Type != "task.assigned" || n.ActorName != "Olivia" || n.ReadAt != nil {
		t.Errorf("notification = %+v, want an unread task.assigned from Olivia", n)
	}
	if n.Metadata["identifier"] != "WEB-1" || n.Metadata["title"] != "Fix login" ||
		n.Metadata["workspace_slug"] != e.ws.Slug || n.Metadata["excerpt"] != "hello" {
		t.Errorf("snapshot = %v, want identifier, title, workspace slug and the extra excerpt", n.Metadata)
	}

	// Someone outside the workspace is skipped, not an error.
	outsiders, err := repo.List(ctx(), e.outsider, 10, "")
	mustNoErr(t, err)
	if len(outsiders.Notifications) != 0 {
		t.Errorf("Xavier (not in the workspace) got %d notifications", len(outsiders.Notifications))
	}
}

func TestNotificationsSkipPeopleWhoLeft(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)

	_, err := e.pool.Exec(ctx(), `DELETE FROM workspace_members WHERE user_id = $1`, e.member)
	mustNoErr(t, err)
	mustNoErr(t, repo.CreateForTask(ctx(), eventFor(e, e.owner, task, "task.assigned"), "task.assigned", []string{e.member}, nil))

	count, err := repo.UnreadCount(ctx(), e.member)
	mustNoErr(t, err)
	if count != 0 {
		t.Errorf("someone who left the workspace was notified (%d)", count)
	}
}

func TestNotificationPaging(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	for i := range 5 {
		task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Task "+string(rune('A'+i)), e.owner)
		mustNoErr(t, repo.CreateForTask(ctx(), eventFor(e, e.owner, task, "task.assigned"), "task.assigned", []string{e.member}, nil))
	}

	all, err := repo.List(ctx(), e.member, 100, "")
	mustNoErr(t, err)
	if len(all.Notifications) != 5 {
		t.Fatalf("got %d notifications, want 5", len(all.Notifications))
	}
	// Newest first: the last task created comes first.
	if all.Notifications[0].Metadata["title"] != "Task E" {
		t.Errorf("first = %v, want the newest (Task E)", all.Notifications[0].Metadata["title"])
	}

	var seen, want []string
	var sizes []int
	cursor := ""
	for range 10 {
		page, err := repo.List(ctx(), e.member, 2, cursor)
		mustNoErr(t, err)
		sizes = append(sizes, len(page.Notifications))
		for _, n := range page.Notifications {
			seen = append(seen, n.ID)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	for _, n := range all.Notifications {
		want = append(want, n.ID)
	}
	if !reflect.DeepEqual(sizes, []int{2, 2, 1}) || !reflect.DeepEqual(seen, want) {
		t.Errorf("paging: sizes %v, entries %v; want sizes [2 2 1] and the same entries as one page: %v", sizes, seen, want)
	}

	_, err = repo.List(ctx(), e.member, 2, "garbage")
	wantErr(t, err, repository.ErrBadCursor)
}

func TestNotificationReading(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	for _, title := range []string{"One", "Two", "Three"} {
		task := testdb.CreateTask(t, e.pool, e.project, "To Do", title, e.owner)
		mustNoErr(t, repo.CreateForTask(ctx(), eventFor(e, e.owner, task, "task.assigned"), "task.assigned", []string{e.member}, nil))
	}
	unread := func() int {
		t.Helper()
		n, err := repo.UnreadCount(ctx(), e.member)
		mustNoErr(t, err)
		return n
	}
	if unread() != 3 {
		t.Fatalf("unread = %d, want 3", unread())
	}

	page, _ := repo.List(ctx(), e.member, 10, "")
	target := page.Notifications[0].ID

	mustNoErr(t, repo.MarkRead(ctx(), e.member, target))
	if unread() != 2 {
		t.Errorf("unread = %d after reading one, want 2", unread())
	}
	readAt := func() string {
		var s string
		mustNoErr(t, e.pool.QueryRow(ctx(), `SELECT read_at::text FROM notifications WHERE id = $1`, target).Scan(&s))
		return s
	}
	first := readAt()
	mustNoErr(t, repo.MarkRead(ctx(), e.member, target)) // reading again is harmless
	if readAt() != first {
		t.Error("reading a notification twice changed when it was read")
	}

	// Someone else's notification, or one that does not exist, looks the same.
	wantErr(t, repo.MarkRead(ctx(), e.owner, target), repository.ErrNotFound)
	wantErr(t, repo.MarkRead(ctx(), e.member, nobody), repository.ErrNotFound)
	if unread() != 2 {
		t.Errorf("a refused MarkRead changed the count to %d", unread())
	}

	mustNoErr(t, repo.MarkAllRead(ctx(), e.member))
	if unread() != 0 {
		t.Errorf("unread = %d after mark all, want 0", unread())
	}
	if readAt() != first {
		t.Error("mark all rewrote the time of one that was already read")
	}
}

func TestNotificationTaskPeople(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)

	assignee, reporter, err := repo.TaskPeople(ctx(), e.ws.ID, e.project.ID, task.Number)
	mustNoErr(t, err)
	if assignee != nil || reporter == nil || *reporter != e.owner {
		t.Errorf("people = %v / %v, want nobody assigned and Olivia as reporter", assignee, reporter)
	}

	_, err = e.pool.Exec(ctx(), `UPDATE tasks SET assignee_id = $1 WHERE id = $2`, e.member, task.ID)
	mustNoErr(t, err)
	assignee, _, err = repo.TaskPeople(ctx(), e.ws.ID, e.project.ID, task.Number)
	mustNoErr(t, err)
	if assignee == nil || *assignee != e.member {
		t.Errorf("assignee = %v, want Mihir", assignee)
	}

	elsewhere := testdb.CreateWorkspace(t, e.pool, "Other", e.outsider)
	_, _, err = repo.TaskPeople(ctx(), elsewhere.ID, e.project.ID, task.Number)
	wantErr(t, err, repository.ErrNoSuchTask)
	testdb.HideTask(t, e.pool, task.ID)
	_, _, err = repo.TaskPeople(ctx(), e.ws.ID, e.project.ID, task.Number)
	wantErr(t, err, repository.ErrNoSuchTask)
}

func TestNotificationsDieWithTheirTask(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner)
	mustNoErr(t, repo.CreateForTask(ctx(), eventFor(e, e.owner, task, "task.assigned"), "task.assigned", []string{e.member}, nil))

	_, err := e.pool.Exec(ctx(), `DELETE FROM tasks WHERE id = $1`, task.ID)
	mustNoErr(t, err)

	count, err := repo.UnreadCount(ctx(), e.member)
	mustNoErr(t, err)
	if count != 0 {
		t.Errorf("%d notifications are left about a task that no longer exists", count)
	}
}

// The rules of who is told what, run against the real database instead of a fake.
func TestNotificationRulesAgainstARealDatabase(t *testing.T) {
	e := newEnv(t)
	repo := repository.NewNotificationRepository(e.pool)
	svc := services.NewNotificationService(repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := testdb.CreateTask(t, e.pool, e.project, "To Do", "Fix login", e.owner) // Olivia reported it
	_, err := e.pool.Exec(ctx(), `UPDATE tasks SET assignee_id = $1 WHERE id = $2`, e.member, task.ID)
	mustNoErr(t, err)

	unread := func(user string) int {
		t.Helper()
		n, err := repo.UnreadCount(ctx(), user)
		mustNoErr(t, err)
		return n
	}

	// Olivia creates the task already assigned to Mihir: he is told.
	created := eventFor(e, e.owner, task, "task.created")
	created.AssigneeID = &e.member
	svc.RecordTask(ctx(), created)
	if unread(e.member) != 1 || unread(e.owner) != 0 {
		t.Fatalf("after assignment: Mihir %d, Olivia %d; want 1 and 0", unread(e.member), unread(e.owner))
	}

	// An edit about something else must NOT tell him again, even though the response names him.
	other := eventFor(e, e.owner, task, "task.updated")
	other.AssigneeID, other.AssigneeSent = &e.member, false
	svc.RecordTask(ctx(), other)
	if unread(e.member) != 1 {
		t.Errorf("an unrelated edit notified Mihir again (%d)", unread(e.member))
	}

	// An edit that sets the assignee does.
	reassigned := other
	reassigned.AssigneeSent = true
	svc.RecordTask(ctx(), reassigned)
	if unread(e.member) != 2 {
		t.Errorf("setting the assignee gave Mihir %d, want 2", unread(e.member))
	}

	// Olivia comments: the assignee (Mihir) is told; she is the reporter but also the author, so she is not.
	byOlivia := eventFor(e, e.owner, task, "task.commented")
	byOlivia.Extra = map[string]any{"excerpt": "Please check"}
	svc.RecordTask(ctx(), byOlivia)
	if unread(e.member) != 3 || unread(e.owner) != 0 {
		t.Errorf("after Olivia's comment: Mihir %d, Olivia %d; want 3 and 0", unread(e.member), unread(e.owner))
	}

	// Mihir replies: the reporter (Olivia) is told, and Mihir is not told about his own comment.
	svc.RecordTask(ctx(), eventFor(e, e.member, task, "task.commented"))
	if unread(e.owner) != 1 || unread(e.member) != 3 {
		t.Errorf("after Mihir's reply: Olivia %d, Mihir %d; want 1 and 3", unread(e.owner), unread(e.member))
	}

	// The comment's excerpt travels with the notification.
	page, _ := repo.List(ctx(), e.member, 10, "")
	var found bool
	for _, n := range page.Notifications {
		if n.Type == "task.commented" && n.Metadata["excerpt"] == "Please check" {
			found = true
		}
	}
	if !found {
		t.Error("the comment notification lost its excerpt")
	}
}
