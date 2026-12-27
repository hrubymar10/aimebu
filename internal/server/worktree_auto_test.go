package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func initRepo(t *testing.T, root string) {
	t.Helper()
	gitTest(t, root, "init", "-q")
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "tracked.txt")
	gitTest(t, root, "commit", "-qm", "base")
}

// A task room's agents get their own worktree by default (worktree_mode auto); a folder that is not a Git root, and a project with the
// mode off, keep the project folder, and nothing is recorded for them.
func TestTaskRoomsGetAWorktreeByDefaultOnlyWhereItApplies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	root := f.project.Folder
	// Not a Git repository: the project folder, no worktree row.
	path, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
	if err != nil || item != nil || path != root {
		t.Fatalf("non-Git folder: path=%q item=%v err=%v", path, item, err)
	}
	if _, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID); err != nil || found {
		t.Fatalf("a fallback must not persist a worktree: found=%v err=%v", found, err)
	}
	// Nobody asked for a worktree, so the system events the person reads do not say one was requested or cancelled.
	events := f.request(http.MethodGet, "/api/system-events?limit=200", nil, false)
	var feed struct {
		Events []struct {
			Kind   string `json:"kind"`
			RoomID string `json:"room_id"`
		} `json:"events"`
	}
	if err := json.NewDecoder(events.Body).Decode(&feed); err != nil || events.StatusCode != 200 {
		t.Fatalf("system events: %d %v", events.StatusCode, err)
	}
	events.Body.Close()
	for _, event := range feed.Events {
		if event.RoomID == f.room.ID && (event.Kind == "room_worktree_cancelled" || event.Kind == "room_worktree_requested") {
			t.Fatalf("a spawn that fell back to the project folder logged %s", event.Kind)
		}
	}
	initRepo(t, root)
	// The mode off keeps the folder even in a repository.
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "off"}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("settings: %d", resp.StatusCode)
	}
	if path, item, err = f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, ""); err != nil || item != nil || path != root {
		t.Fatalf("mode off: path=%q item=%v err=%v", path, item, err)
	}
	resp = f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "sometimes"}, true)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("bad mode: %d", resp.StatusCode)
	}
	resp = f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "auto"}, true)
	resp.Body.Close()
	// The room that already worked in the project folder is not split by turning the setting on.
	if path, item, err = f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, ""); err != nil || item != nil || path != root {
		t.Fatalf("an existing room was split: path=%q item=%v err=%v", path, item, err)
	}
	fresh := f.newTaskRoom("fresh")
	path, item, err = f.srv.roomCheckoutPath(t.Context(), fresh, machine, false, "")
	want := filepath.Join(root, ".aimebu", "worktrees", fresh.ID)
	if err != nil || item == nil || item.State != "ready" || path != want {
		t.Fatalf("auto: path=%q item=%+v err=%v", path, item, err)
	}
	// The explicit settings call still works on its own, and a PUT with nothing in it is refused.
	resp = f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{}, true)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("empty settings: %d", resp.StatusCode)
	}
}

// Automatic worktrees are a convenience: a repository with no commits (or the folder cannot hold a worktree at all) leaves
// the agent in the project folder and nothing pending on the room. Every other ensure failure is refused instead, so the room
// is never pinned to the project's main checkout while a fix (or the machine's admission) could still make the worktree. The
// first spawn decides and the decision stays: a commit made afterwards does not give the next agent a worktree, which would
// split the room between two checkouts.
func TestAutoWorktreeFallsBackOnlyWhenTheFolderCannotHoldAWorktreeAndTheDecisionIsSticky(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	root := f.project.Folder
	gitTest(t, root, "init", "-q") // no commit: there is nothing to branch from
	path, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
	if err != nil || item != nil || path != root {
		t.Fatalf("unborn HEAD: path=%q item=%v err=%v", path, item, err)
	}
	if _, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID); err != nil || found {
		t.Fatalf("a failed automatic worktree left a request behind: found=%v err=%v", found, err)
	}
	if mode, _ := f.db.RoomCheckoutMode(t.Context(), f.room.ID); mode != "project_folder" {
		t.Fatalf("the first spawn did not decide: %q", mode)
	}
	// The repository gets its first commit; the room is not split.
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "tracked.txt")
	gitTest(t, root, "commit", "-qm", "base")
	path, item, err = f.srv.roomCheckoutPath(t.Context(), f.room, machine, false, "")
	if err != nil || item != nil || path != root {
		t.Fatalf("second spawn after a commit must stay in the project folder: path=%q item=%v err=%v", path, item, err)
	}
	// An explicit request is the person's choice and does make the worktree.
	path, item, err = f.srv.roomCheckoutPath(t.Context(), f.room, machine, true, "")
	if err != nil || item == nil || path != filepath.Join(root, ".aimebu", "worktrees", f.room.ID) {
		t.Fatalf("explicit request: path=%q item=%v err=%v", path, item, err)
	}
	if mode, _ := f.db.RoomCheckoutMode(t.Context(), f.room.ID); mode != "worktree" {
		t.Fatalf("an explicit worktree did not update the decision: %q", mode)
	}
}

// A supervisor that predates worktree support (or worktree scratch) can never hold the room's worktree on that machine, so an
// undecided room's automatic worktree falls back to the project folder there and keeps that decision, as it always did —
// refusing every spawn of the room would not clear it either. An explicit request still reports the machine's update need.
func TestAutoWorktreeFallsBackOnASupervisorThatCannotManageWorktrees(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "old-supervisor", KeyHash: "old-key", Approved: true})
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote.ID, "/remote/project"); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at) SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote.ID, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: remote.ID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		supportsPathProbe: true, capabilities: []protocol.CapabilityReport{{Tool: "pi", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[remote.ID] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(conn.done) })
	go func() {
		for {
			select {
			case request := <-conn.sendQueue:
				if request.Type != protocol.PathProbe {
					continue
				}
				conn.harnessMu.Lock()
				waiter := conn.pathPending[request.ReqID]
				conn.harnessMu.Unlock()
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
			case <-conn.done:
				return
			}
		}
	}()
	room := f.newTaskRoom("old supervisor")
	path, item, err := f.srv.roomCheckoutPath(t.Context(), room, remote, false, "")
	if err != nil || item != nil || path != "/remote/project" {
		t.Fatalf("a supervisor without worktree support must fall back to the project folder: path=%q item=%v err=%v", path, item, err)
	}
	if mode, _ := f.db.RoomCheckoutMode(t.Context(), room.ID); mode != "project_folder" {
		t.Fatalf("the fallback did not settle the room: %q", mode)
	}
	if _, _, err = f.srv.roomCheckoutPath(t.Context(), room, remote, true, ""); err == nil || !strings.Contains(err.Error(), "updated supervisor") {
		t.Fatalf("an explicit worktree request must still report the machine: %v", err)
	}
}

func TestExplicitWorktreeRequestOnAnUnbornRepositoryStillFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine, _ := f.db.MachineByID(t.Context(), f.machineID)
	gitTest(t, f.project.Folder, "init", "-q")
	if _, _, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, true, ""); err == nil {
		t.Fatal("an explicit worktree request on a repository with no commits must fail")
	}
}

// An explicit opt-in that failed because the repository had no commits leaves the room's worktree row without a base;
// a retry that names a base records it, and the worktree is made from it.
func TestExplicitWorktreeRetryUsesRequestedBaseAfterUnbornFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine, _ := f.db.MachineByID(t.Context(), f.machineID)
	root := f.project.Folder
	gitTest(t, root, "init", "-q") // no commit: there is nothing to branch from
	if _, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, true, ""); err == nil || item != nil {
		t.Fatalf("unborn explicit request: item=%v err=%v", item, err)
	}
	failed, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || failed.State != "failed" || failed.BaseRef != "" {
		t.Fatalf("failed row: %+v found=%v err=%v", failed, found, err)
	}
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "tracked.txt")
	gitTest(t, root, "commit", "-qm", "base")
	gitTest(t, root, "branch", "release")
	path, item, err := f.srv.roomCheckoutPath(t.Context(), f.room, machine, true, "release")
	if err != nil || item == nil {
		t.Fatalf("retry with a base: path=%q item=%v err=%v", path, item, err)
	}
	want := filepath.Join(root, ".aimebu", "worktrees", f.room.ID)
	if path != want || item.State != "ready" || item.BaseRef != "release" {
		t.Fatalf("retry item: path=%q item=%+v", path, item)
	}
	if item.BaseCommit != gitRevParse(t, root, "rev-parse", "release") {
		t.Fatalf("the worktree was not made from release: %+v", item)
	}
	row, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || row.BaseRef != "release" || row.State != "ready" {
		t.Fatalf("recorded row: %+v found=%v err=%v", row, found, err)
	}
}
