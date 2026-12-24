package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

func TestRemoteWorktreeOperationUsesSupervisor(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	machine := &machineConn{id: "mch_worktree", supportsWorktree: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	go func() {
		request := <-machine.sendQueue
		if request.Type != protocol.WorktreeOp || request.CheckoutPath != "/remote/project" || request.RoomID != "room_test" || request.WorktreeAction != "ensure" {
			close(machine.done)
			return
		}
		payload, _ := json.Marshal(worktree.Result{Path: "/remote/project/.aimebu/worktrees/room_test", Branch: "aimebu/room_test", State: "ready"})
		machine.harnessMu.Lock()
		waiter := machine.pathPending[request.ReqID]
		machine.harnessMu.Unlock()
		waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
	}()
	result, err := f.srv.machineWorktree(context.Background(), store.Machine{ID: machine.id}, "/remote/project", "room_test", "main", "ensure", false)
	if err != nil || result.State != "ready" {
		t.Fatalf("remote operation=%+v %v", result, err)
	}
}

func TestRemoteWorktreeRejectsOldSupervisorWithoutSending(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	machine := &machineConn{id: "mch_old_worktree", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	if _, err := f.srv.machineWorktree(t.Context(), store.Machine{ID: machine.id}, "/remote/project", "room_test", "main", "ensure", false); err == nil {
		t.Fatal("old supervisor accepted worktree operation")
	}
	if len(machine.sendQueue) != 0 {
		t.Fatal("old supervisor received an unsupported frame")
	}
}

func TestWorktreeErrorsSeparateUnavailableMachineFromInternalFailure(t *testing.T) {
	for _, test := range []struct {
		err  error
		code int
		name string
	}{
		{ErrMachineUnavailable, 503, "machine_unavailable"},
		{ErrSlowMachine, 503, "machine_unavailable"},
		{errWorktreeUnsupported, 409, "supervisor_update_needed"},
		{errors.New("host git command failed"), 409, "worktree_failed"},
		{sql.ErrConnDone, 500, "internal_error"},
	} {
		recorder := httptest.NewRecorder()
		worktreeError(recorder, test.err)
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != test.code || body["error"] != test.name {
			t.Fatalf("%v = %d %+v", test.err, recorder.Code, body)
		}
	}
}

// The scratch and cleanup-guard refusals name their cause once: the error
// text already tells the person to update aimebu on that machine, and the
// response must not repeat the advice.
func TestWorktreeErrorDoesNotDuplicateTheUpdateAdvice(t *testing.T) {
	for _, err := range []error{errWorktreeScratchUnsupported, errWorktreeCleanupGuard} {
		recorder := httptest.NewRecorder()
		worktreeError(recorder, err)
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != 409 || body["error"] != "supervisor_update_needed" {
			t.Fatalf("%v = %d %+v", err, recorder.Code, body)
		}
		if body["message"] != err.Error() {
			t.Fatalf("%v message = %v, want the error's own text once", err, body["message"])
		}
	}
}

func TestRemoteWorktreePreservesTypedGitError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	machine := &machineConn{id: "mch_worktree_error", supportsWorktree: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	go func() {
		request := <-machine.sendQueue
		machine.harnessMu.Lock()
		waiter := machine.pathPending[request.ReqID]
		machine.harnessMu.Unlock()
		waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Code: "not_git_root", Message: "project folder must be the Git worktree root"}
	}()
	_, err := f.srv.machineWorktree(t.Context(), store.Machine{ID: machine.id}, "/remote/project", "room_test", "", "validate", false)
	var gitErr *worktree.Error
	if !errors.As(err, &gitErr) || gitErr.Code != "not_git_root" {
		t.Fatalf("remote error=%v", err)
	}
}

func TestRoomWorktreeKeepsMachineStatusSeparate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	if _, err := f.db.RequestRoomWorktree(t.Context(), f.room.ID, "main"); err != nil {
		t.Fatal(err)
	}
	hostPath := "/host/.aimebu/worktrees/" + f.room.ID
	if err := f.db.RecordRoomWorktree(t.Context(), f.room.ID, f.machineID, hostPath, "main", "base", "ready", "", 2); err != nil {
		t.Fatal(err)
	}
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-worktree", KeyHash: "remote-key", Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remotePath := "/remote/.aimebu/worktrees/" + f.room.ID
	if err := f.db.RecordRoomWorktree(t.Context(), f.room.ID, remote.ID, remotePath, "main", "remote-base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	host, _, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || host.Path != hostPath || host.DirtyBaseCount != 2 || host.BaseCommit != "base" {
		t.Fatalf("host worktree=%+v err=%v", host, err)
	}
	other, _, err := f.db.RoomWorktree(t.Context(), f.room.ID, remote.ID)
	if err != nil || other.Path != remotePath || other.DirtyBaseCount != 0 || other.BaseCommit != "remote-base" {
		t.Fatalf("remote worktree=%+v err=%v", other, err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), f.room.ID, remote.ID, "", "main", "", "failed", "temporarily unavailable", 0); err != nil {
		t.Fatal(err)
	}
	other, _, err = f.db.RoomWorktree(t.Context(), f.room.ID, remote.ID)
	if err != nil || other.Path != remotePath || other.BaseCommit != "remote-base" || other.State != "failed" {
		t.Fatalf("failed retry discarded path: %+v err=%v", other, err)
	}
}

func TestWorktreeOptInValidatesBeforePersistingAndCanCancel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	path := "/api/rooms/" + f.room.ID + "/worktree"
	resp := f.request(http.MethodPost, path, map[string]any{"enabled": true}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("non-Git opt-in status=%d", resp.StatusCode)
	}
	if _, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID); err != nil || found {
		t.Fatalf("invalid opt-in persisted: found=%v err=%v", found, err)
	}
	gitTest(t, f.project.Folder, "init", "-q")
	gitTest(t, f.project.Folder, "config", "user.name", "Test")
	gitTest(t, f.project.Folder, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(f.project.Folder, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, f.project.Folder, "add", "tracked.txt")
	gitTest(t, f.project.Folder, "commit", "-qm", "base")
	if _, err := f.db.RequestRoomWorktree(t.Context(), f.room.ID, "main"); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodDelete, path, map[string]any{}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel status=%d", resp.StatusCode)
	}
	if _, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID); err != nil || found {
		t.Fatalf("canceled opt-in persisted: found=%v err=%v", found, err)
	}
}

func gitTest(t *testing.T, root string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

// gitRevParse is gitTest for a command whose output the test needs.
func gitRevParse(t *testing.T, root string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func TestRoomWorktreeAPICloseAndReopen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	gitTest(t, root, "init", "-q")
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "tracked.txt")
	gitTest(t, root, "commit", "-qm", "base")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("uncommitted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := "/api/rooms/" + f.room.ID + "/worktree"
	resp := f.request(http.MethodPost, path, map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || item.State != "ready" || item.DirtyBaseCount != 1 || item.Path != filepath.Join(root, ".aimebu", "worktrees", f.room.ID) {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	if !store.WithinFolder(root, item.Path) {
		t.Fatalf("worktree path escaped project boundary: %s", item.Path)
	}
	resp = f.request(http.MethodGet, path, nil, false)
	var listed store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if listed.Path != item.Path {
		t.Fatalf("listed=%+v", listed)
	}
	resp = f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("close=%d", resp.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_worktree_guard',?,?,?)`, f.project.ID, f.machineID, item.Path); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
			VALUES ('agt_worktree_guard','guard',?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,'chk_worktree_guard','key','owner','now')`, f.project.ID, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodDelete, path, map[string]any{"force": true, "confirm": "REMOVE " + f.room.ID}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("active checkout removal status=%d", resp.StatusCode)
	}
	// The cleanup removes no worktree of its own, not even a closed room's merged one (the close sweep is the dispatcher's, not the
	// cleanup's), and an active checkout cannot be removed by hand either.
	f.cleanup(false)
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("a worktree was removed automatically: %v", err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id='agt_worktree_guard'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.cleanup(false)
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("a worktree was removed automatically once its agent stopped: %v", err)
	}
	if log, err := f.db.CleanupLog(t.Context(), 5); err != nil || len(log) != 0 {
		t.Fatalf("the cleanup log must be empty: %+v %v", log, err)
	}
	// Removing it is the owner's action, from the closed room's settings.
	resp = f.request(http.MethodDelete, path, map[string]any{}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manual removal status=%d", resp.StatusCode)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("clean worktree remains after the manual removal: %v", err)
	}
	resp = f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/reopen", map[string]any{"lifecycle_rev": 2}, true)
	var reopened store.Room
	if err := json.NewDecoder(resp.Body).Decode(&reopened); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || reopened.Worktree == nil || reopened.Worktree.State != "ready" {
		t.Fatalf("reopen=%d %+v", resp.StatusCode, reopened)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("restored worktree: %v", err)
	}
}

func TestRemoveOpenRoomWorktreeArchivesRoomFirst(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	gitTest(t, root, "init", "-q")
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "tracked.txt")
	gitTest(t, root, "commit", "-qm", "base")
	path := "/api/rooms/" + f.room.ID + "/worktree"
	resp := f.request(http.MethodPost, path, map[string]any{"enabled": true}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create worktree: %d", resp.StatusCode)
	}
	resp = f.request(http.MethodDelete, path, map[string]any{}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete open-room worktree: %d", resp.StatusCode)
	}
	room, err := f.db.RoomByID(t.Context(), f.room.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("room after worktree removal: %+v %v", room, err)
	}
	item, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || item.State != "removed" {
		t.Fatalf("worktree after removal: %+v found=%v err=%v", item, found, err)
	}
}

// A viewer is told where a room's worktree is under the project, not the absolute path on the machine's disk; the people who work there see it.
func TestViewerDoesNotSeeTheWorktreesAbsolutePath(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	task, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Worktree room", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	// The room asks for a worktree (a row for the room), and the machine's answer is recorded (a row for the room on that machine, which names the path).
	if _, err := f.db.RequestRoomWorktree(t.Context(), task.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), task.ID, f.machineID, "/srv/secret/disk/layout/.aimebu/worktrees/"+task.ID, "main", "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	viewerCookie, viewerCSRF := f.projectMember(t, "worktreeviewer", f.project.ID, "viewer")
	read := func(cookie *http.Cookie, csrf string) map[string]any {
		t.Helper()
		resp := f.requestAs(t, cookie, csrf, "GET", "/api/rooms/"+task.ID+"/worktree", nil)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	if owner := read(f.cookie, f.csrf); owner["path"] == nil || owner["path"] == "" {
		t.Fatalf("the owner should see the path: %v", owner)
	}
	viewer := read(viewerCookie, viewerCSRF)
	if p, _ := viewer["path"].(string); p != "" {
		t.Fatalf("a viewer saw the absolute path: %v", viewer)
	}
	if viewer["relative_path"] == nil || viewer["relative_path"] == "" {
		t.Fatalf("a viewer still sees where it is under the project: %v", viewer)
	}
}

// A viewer's agent card hides boundary grant paths on a copy, retaining the
// original paths for the owner.
func TestCardWithoutPathsBlanksTheAbsolutePaths(t *testing.T) {
	card := store.AgentCard{ID: "agt_x", BoundaryGrants: []store.BoundaryGrant{{MachineID: "mch_1", Path: "/srv/secret/other", ApprovedAt: "then"}}}
	shown := cardWithoutPaths(card)
	if shown.BoundaryGrants[0].Path != "" || shown.BoundaryGrants[0].MachineID != "mch_1" {
		t.Fatalf("shown=%+v", shown)
	}
	if card.BoundaryGrants[0].Path == "" {
		t.Fatal("the card the server holds lost its paths")
	}
}

// A room's worktree is made once from one base. A later spawn that names another base_ref gets that said, not a bare "conflict".
func TestSpawnBaseRefAgainstTheRoomsWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	gitTest(t, root, "init", "-q")
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "tracked.txt")
	gitTest(t, root, "commit", "-qm", "base")
	gitTest(t, root, "branch", "other")
	gitTest(t, root, "tag", "v1")
	room := f.room
	host, err := f.db.HostMachine(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		ref  string
		fail string
	}{
		{"", ""},                   // no base_ref: the room's own base
		{"other", "already based"}, // another spelling of a base the room has
		{"v1", "already based"},
		{"nope", "already based"},
	} {
		_, err := f.srv.ensureRoomWorktree(t.Context(), room, host, test.ref)
		if test.fail == "" {
			if err != nil {
				t.Fatalf("ref %q: %v", test.ref, err)
			}
			continue
		}
		if !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), test.fail) || !strings.Contains(err.Error(), `"`+test.ref+`"`) {
			t.Fatalf("ref %q: %v", test.ref, err)
		}
		recorder := httptest.NewRecorder()
		worktreeError(recorder, err)
		if recorder.Code != 409 || !strings.Contains(recorder.Body.String(), test.fail) {
			t.Fatalf("ref %q: %d %s", test.ref, recorder.Code, recorder.Body)
		}
	}
}

// seedGitProject turns the fixture's project folder into a Git repository with one commit, as the room worktree tests need.
func seedGitProject(t *testing.T, root string) {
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

// closeForSweep closes the fixture's room and advances the closure, so the room is closed the way a real close ends.
// enableWorktree creates a room's worktree through the API, the way a person does, and returns its recorded row.
func (f *fixture) enableWorktree(t *testing.T, roomID string) store.RoomWorktree {
	t.Helper()
	resp := f.request(http.MethodPost, "/api/rooms/"+roomID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	return item
}

// closeForSweep closes the fixture's room and advances the closure, so the room is closed the way a real close ends.
func closeForSweep(t *testing.T, f *fixture) {
	t.Helper()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("close=%d", resp.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
}

// When a task room's closure finishes, the sweep removes its worktree the way the manual removal does, when the room branch is merged into
// its base (patch-equivalent commits count) and nothing uses the checkout. The branch itself stays, so reopening still restores the worktree.
func TestCloseSweepRemovesMergedCleanWorktree(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	path := "/api/rooms/" + f.room.ID + "/worktree"
	resp := f.request(http.MethodPost, path, map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	// Work lands on the room branch, and the same patch lands on the base as a cherry-pick (a pin): different SHA, same patch-id.
	if err := os.WriteFile(filepath.Join(item.Path, "done.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "done.txt")
	gitTest(t, item.Path, "commit", "-qm", "room work")
	pin := gitRevParse(t, item.Path, "rev-parse", "HEAD")
	gitTest(t, root, "cherry-pick", pin)
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("merged clean worktree survived the sweep: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", item.Branch)
}

// A branch whose tree is still its recorded base commit's tree is landed even after the base branch has moved on: the sweep passes the
// recorded base commit so the tree-equality check can compare against it, not only against the moved base tip.
func TestCloseSweepCountsABranchWithTheRecordedBaseTreeAfterTheBaseMoves(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" || item.BaseCommit == "" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "tracked.txt")
	gitTest(t, item.Path, "commit", "-qm", "room change")
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "tracked.txt")
	gitTest(t, item.Path, "commit", "-qm", "revert to base")
	if err := os.WriteFile(filepath.Join(root, "later.txt"), []byte("base moved\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "later.txt")
	gitTest(t, root, "commit", "-qm", "base moves on")
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("branch matching its recorded base tree survived the sweep: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
}

// What the removal keeps, the sweep keeps, and what it can prove clean it removes even when the branch is unmerged — the branch keeps every
// commit and reopening the room re-adds the worktree from it. A dirty worktree is preserved with its reason and the room notice, a checkout
// an agent still holds is left for a later pass, and an open room's worktree is never a candidate.
func TestCloseSweepRemovesACleanUnmergedWorktreeAndKeepsTheRest(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	// An unmerged commit, not a patch-equivalent one: the worktree is clean, so the sweep removes it and keeps the branch.
	if err := os.WriteFile(filepath.Join(item.Path, "wip.txt"), []byte("unmerged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "wip.txt")
	gitTest(t, item.Path, "commit", "-qm", "unmerged work")
	pin := gitRevParse(t, item.Path, "rev-parse", "HEAD")
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("a clean unmerged worktree survived the sweep: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" || recorded.Reason != "branch unmerged; worktree reclaimed, branch kept" {
		t.Fatalf("unmerged=%+v found=%v err=%v", recorded, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/"+recorded.Branch)
	messages, err := f.db.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.AuthorKind == "system" && strings.HasPrefix(message.Body, "Room worktree was preserved") {
			t.Fatalf("a removed worktree posted a preserved notice: %s", message.Body)
		}
	}
	// Reopening the room re-adds the worktree from the kept branch, with its HEAD on the room's last commit.
	recreated, err := worktree.Ensure(t.Context(), root, f.room.ID, "")
	if err != nil || recreated.State != "ready" {
		t.Fatalf("ensure=%+v err=%v", recreated, err)
	}
	if head := gitRevParse(t, recreated.Path, "rev-parse", "HEAD"); head != pin {
		t.Fatalf("re-created HEAD=%s, want the branch's last commit %s", head, pin)
	}
	// A dirty worktree of another closed room is preserved too, with its count.
	other, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Dirty room", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	dirtyItem := f.enableWorktree(t, other.ID)
	if err := os.WriteFile(filepath.Join(dirtyItem.Path, "draft.txt"), []byte("unfinished\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resp2 := f.request(http.MethodPost, "/api/rooms/"+other.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusAccepted {
		t.Fatalf("close=%d", resp2.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(dirtyItem.Path); err != nil {
		t.Fatalf("dirty worktree was removed: %v", err)
	}
	dirtyRecorded, found, err := f.db.RoomWorktree(t.Context(), other.ID, f.machineID)
	if err != nil || !found || dirtyRecorded.State != "preserved" || !strings.Contains(dirtyRecorded.Reason, "uncommitted or untracked") {
		t.Fatalf("dirty=%+v found=%v err=%v", dirtyRecorded, found, err)
	}
	// A closed room whose worktree an active agent checkout still holds is left for a later pass.
	inUse, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Busy room", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	busyItem := f.enableWorktree(t, inUse.ID)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_sweep_in_use',?,?,?)`, f.project.ID, f.machineID, busyItem.Path); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
			VALUES ('agt_sweep_in_use','sweepguard',?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,'chk_sweep_in_use','key','owner','now')`, f.project.ID, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp3 := f.request(http.MethodPost, "/api/rooms/"+inUse.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusAccepted {
		t.Fatalf("close=%d", resp3.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	busyRecorded, found, err := f.db.RoomWorktree(t.Context(), inUse.ID, f.machineID)
	if err != nil || !found || busyRecorded.State != "ready" {
		t.Fatalf("in use=%+v found=%v err=%v", busyRecorded, found, err)
	}
	// An open room with a ready worktree is not a candidate at all.
	open, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Open room", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	openItem := f.enableWorktree(t, open.ID)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if openRecorded, found, err := f.db.RoomWorktree(t.Context(), open.ID, f.machineID); err != nil || !found || openRecorded.State != "ready" {
		t.Fatalf("open room swept: %+v found=%v err=%v", openRecorded, found, err)
	}
	if _, err := os.Stat(openItem.Path); err != nil {
		t.Fatalf("open room's worktree was removed: %v", err)
	}
}

// A machine whose supervisor predates worktree operations keeps its worktrees ready: the sweep asks nothing and sends no frame, and a later
// pass asks again once the machine is updated.
func TestCloseSweepLeavesAnOldSupervisorsWorktreeReady(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-sweep", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,'/remote/project')`, f.project.ID, remote.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: remote.ID, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	if _, err := f.db.RequestRoomWorktree(t.Context(), f.room.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), f.room.ID, remote.ID, "/remote/project/.aimebu/worktrees/"+f.room.ID, "main", "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, remote.ID)
	if err != nil || !found || recorded.State != "ready" {
		t.Fatalf("old supervisor=%+v found=%v err=%v", recorded, found, err)
	}
	if len(machine.sendQueue) != 0 {
		t.Fatal("old supervisor received a worktree frame")
	}
}

// makeClosedRoomWithWorktree records a ready worktree for a new closed room on the fixture's host machine and returns the room id.
func makeClosedRoomWithWorktree(t *testing.T, f *fixture, title, path, baseRef string) string {
	t.Helper()
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: title, CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RequestRoomWorktree(t.Context(), room.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), room.ID, f.machineID, path, baseRef, "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+room.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("close %s: %d", room.ID, resp.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	return room.ID
}

// stateOf returns the recorded state of a room's worktree on the fixture's host machine.
func stateOf(t *testing.T, f *fixture, roomID string) (string, bool) {
	t.Helper()
	item, found, err := f.db.RoomWorktree(t.Context(), roomID, f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	return item.State, found
}

// The sweep rotates: closed rooms whose worktree stays ready on purpose (here an old supervisor, which answers no frame) do not
// starve the later ones — within two passes the fifth room is removed, which an always-from-the-start LIMIT is not.
func TestCloseSweepRotatesPastStuckRooms(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	// An old remote supervisor: its removal answers errWorktreeUnsupported, so its rooms stay ready for ever.
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-rotate", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,'/remote/project')`, f.project.ID, remote.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: remote.ID, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	for i := 0; i < 4; i++ {
		id := makeClosedRoomWithWorktree(t, f, fmt.Sprintf("Stuck %d", i), "/remote/project/.aimebu/worktrees/room_stuck"+fmt.Sprint(i), "main")
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE room_worktree_instance SET machine_id=? WHERE room_id=?`, remote.ID, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A removable merged worktree on the host: request the worktree before the room closes (a request needs an open room).
	mergedRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Fifth", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RequestRoomWorktree(t.Context(), mergedRoom.ID, ""); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+mergedRoom.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("close fifth: %d", resp.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	mergedRoomID := mergedRoom.ID
	// A real merged worktree under the project folder for this room.
	host, err := f.db.HostMachine(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	result, err := worktree.Ensure(t.Context(), root, mergedRoomID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(result.Path, "done.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, result.Path, "add", "done.txt")
	gitTest(t, result.Path, "commit", "-qm", "room work")
	gitTest(t, root, "cherry-pick", gitRevParse(t, result.Path, "rev-parse", "HEAD"))
	if err := f.db.RecordRoomWorktree(t.Context(), mergedRoomID, host.ID, result.Path, result.BaseRef, result.BaseCommit, "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	if state, _ := stateOf(t, f, mergedRoomID); state != "ready" {
		t.Fatalf("setup: fifth room state=%s", state)
	}
	// Two passes: the first meets the four stuck rooms, the second starts behind them and reaches the fifth.
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if state, _ := stateOf(t, f, mergedRoomID); state != "ready" {
		t.Fatalf("fifth room removed on the first pass: %s", state)
	}
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if state, _ := stateOf(t, f, mergedRoomID); state != "removed" {
		t.Fatalf("fifth room state after the second pass: %s", state)
	}
	if _, err := os.Stat(result.Path); !os.IsNotExist(err) {
		t.Fatalf("fifth room's worktree survived: %v", err)
	}
}

// A failing room is reported to telemetry once per server run, not once a minute: the sweep state keys the report by room id and error
// text, while the log line keeps repeating.
func TestCloseSweepReportsAFailingRoomOnce(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	roomID := makeClosedRoomWithWorktree(t, f, "Failing", filepath.Join(root, ".aimebu", "worktrees", "nowhere"), "main")
	state := f.srv.worktreeSweep()
	for i := 0; i < 3; i++ {
		state.sweepRoomError(t.Context(), roomID, fmt.Errorf("boom"))
	}
	if len(state.reportedErrors) != 1 {
		t.Fatalf("reported errors=%v", state.reportedErrors)
	}
	if !state.reportedErrors[roomID+"\x00boom"] {
		t.Fatalf("first error not marked reported: %v", state.reportedErrors)
	}
	// A different error text is a different cause and is reported again, once.
	state.sweepRoomError(t.Context(), roomID, fmt.Errorf("changed cause"))
	if len(state.reportedErrors) != 2 || !state.reportedErrors[roomID+"\x00changed cause"] {
		t.Fatalf("changed cause not reported or more than two reports: %v", state.reportedErrors)
	}
}

// sentEvents copies a capture transport's events under its lock, the way the telemetry tests read theirs.
func sentEvents(transport *captureTransport) []*sentry.Event {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return append([]*sentry.Event(nil), transport.events...)
}

// dispatcherErrors keeps the error events of one area from a capture transport's events: the transport also carries
// the HTTP transactions the fixture's requests sampled, and only error events say what was reported.
func dispatcherErrors(events []*sentry.Event) []*sentry.Event {
	var out []*sentry.Event
	for _, event := range events {
		if len(event.Exception) > 0 && event.Tags["area"] == "dispatcher" {
			out = append(out, event)
		}
	}
	return out
}

// A worktree the removal cannot prove safe to remove is an expected keep, not a failure: the sweep records it as the
// room's worktree state with its reason, so the cleanup views show what is left for a person, and sends nothing to
// Sentry — a message per room for one expected cause would be one issue per room. Here the worker left its own branch
// with untracked work in the room's worktree, and the reclaim of the build output runs for the keep too. Not parallel:
// the reporter is process-wide.
func TestCloseSweepKeepsAWorktreeOnAnotherBranchOutOfTelemetry(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	// The project ignores its build directory, so the kept worktree has something the reclaim may take.
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore the build")
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	// A worker made its own branch in the room's worktree and left untracked work there: the removal keeps the folder.
	gitTest(t, item.Path, "checkout", "-qb", "rogue")
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "draft.txt"), []byte("unfinished\n"), 0600); err != nil {
		t.Fatal(err)
	}
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	telemetry.Current().Flush(time.Second)
	if errors := dispatcherErrors(sentEvents(transport)); len(errors) != 0 {
		t.Fatalf("an expected keep went to telemetry: %+v", errors)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("a worktree on another branch was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "draft.txt")); err != nil {
		t.Fatalf("the kept work was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "target", "out")); !os.IsNotExist(err) {
		t.Fatalf("the reclaim did not run for the preserved worktree: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "preserved" || recorded.Reason != "1 uncommitted or untracked files" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
	// The row keeps its real path, so Health's worktree list (the store's ready-or-preserved rows with a path) still shows
	// the worktree the person has to clean up.
	listed, err := f.db.ReadyWorktrees(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var foundPath string
	for _, row := range listed {
		if row.RoomID == f.room.ID && row.MachineID == f.machineID {
			foundPath = row.Path
		}
	}
	if foundPath != item.Path {
		t.Fatalf("the preserved worktree is not listed with its path: got %q, want %q", foundPath, item.Path)
	}
}

// A closed room's worktree a worker left clean on its own local branch is removed by the first sweep pass: both branches
// keep every commit, the row is recorded removed with the reason naming the branch, and nothing goes to telemetry. Not
// parallel: the reporter is process-wide.
func TestCloseSweepRemovesACleanWorktreeOnAnotherBranch(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	item := f.enableWorktree(t, f.room.ID)
	// A worker made its own branch in the room's worktree and left nothing behind: the removal takes the folder and keeps
	// both branches.
	gitTest(t, item.Path, "checkout", "-qb", "rogue")
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	telemetry.Current().Flush(time.Second)
	if errors := dispatcherErrors(sentEvents(transport)); len(errors) != 0 {
		t.Fatalf("an expected removal went to telemetry: %+v", errors)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("the clean worktree on another branch survived the sweep: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" || recorded.Reason != "on branch rogue; worktree reclaimed, branches kept" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch)
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/rogue")
}

// A clean worktree whose branch is unmerged is no longer kept at all: the first sweep pass after the close removes it and keeps
// the branch, with no preserved row, no notice and nothing to telemetry. The re-check covers the keeps that remain — here uncommitted
// work — and a keep that has cleared (the work committed) is removed by the next re-check, still silent. Not parallel: the reporter is
// process-wide.
func TestRecheckRemovesTheKeepsThatRemainAndACleanUnmergedWorktreeIsGoneAtOnce(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	// Unmerged work on the room branch, then the room closes: the first sweep pass removes the clean worktree and keeps the branch.
	if err := os.WriteFile(filepath.Join(item.Path, "wip.txt"), []byte("unmerged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "wip.txt")
	gitTest(t, item.Path, "commit", "-qm", "unmerged work")
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	telemetry.Current().Flush(time.Second)
	if events := dispatcherErrors(sentEvents(transport)); len(events) != 0 {
		t.Fatalf("the sweep reported the clean-unmerged removal to telemetry: %+v", events)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("a clean unmerged worktree survived the sweep: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" || recorded.Reason != "branch unmerged; worktree reclaimed, branch kept" {
		t.Fatalf("at close: recorded=%+v found=%v err=%v", recorded, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/"+recorded.Branch)
	messages, err := f.db.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.AuthorKind == "system" && strings.HasPrefix(message.Body, "Room worktree was preserved") {
			t.Fatalf("a removed worktree posted a preserved notice: %s", message.Body)
		}
	}
	// A keep that remains: another closed room's worktree holds uncommitted work, and the re-check keeps it and stays silent.
	other, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Dirty room", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	dirtyItem := f.enableWorktree(t, other.ID)
	if err := os.WriteFile(filepath.Join(dirtyItem.Path, "draft.txt"), []byte("unfinished\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resp2 := f.request(http.MethodPost, "/api/rooms/"+other.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusAccepted {
		t.Fatalf("close=%d", resp2.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(dirtyItem.Path); err != nil {
		t.Fatalf("a dirty worktree was removed: %v", err)
	}
	// The work is committed later (a person finished it): the next re-check removes the now clean worktree, still silent.
	gitTest(t, dirtyItem.Path, "add", "draft.txt")
	gitTest(t, dirtyItem.Path, "commit", "-qm", "finished")
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	telemetry.Current().Flush(time.Second)
	if events := dispatcherErrors(sentEvents(transport)); len(events) != 0 {
		t.Fatalf("the re-check reported the removal to telemetry: %+v", events)
	}
	if _, err := os.Stat(dirtyItem.Path); !os.IsNotExist(err) {
		t.Fatalf("the committed worktree survived the re-check: %v", err)
	}
	recorded, found, err = f.db.RoomWorktree(t.Context(), other.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" {
		t.Fatalf("after commit: recorded=%+v found=%v err=%v", recorded, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/"+recorded.Branch)
}

// A refusal is not permanent: the re-check offers the preserved worktree to the removal again, so a keep that has cleared
// (here the stray branch switched back to the room branch) is removed on the next re-check, with nothing to telemetry. Not
// parallel: the reporter is process-wide.
func TestRecheckRemovesARefusalThatHasCleared(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	// The worker's own branch with untracked work at the path: the sweep keeps it as preserved with the real path (a clean
	// worktree on another branch is removed by the sweep at once).
	gitTest(t, item.Path, "checkout", "-qb", "rogue")
	if err := os.WriteFile(filepath.Join(item.Path, "draft.txt"), []byte("unfinished\n"), 0600); err != nil {
		t.Fatal(err)
	}
	closeForSweep(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("a worktree on another branch was removed: %v", err)
	}
	recordedKeep, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recordedKeep.State != "preserved" {
		t.Fatalf("recorded=%+v found=%v err=%v", recordedKeep, found, err)
	}
	// The person's fix: the work is cleaned up, the path uses the room branch again (and the room work is merged into the
	// base, as a pin would be).
	if err := os.Remove(filepath.Join(item.Path, "draft.txt")); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "checkout", "-q", item.Branch)
	if err := os.WriteFile(filepath.Join(item.Path, "done.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "done.txt")
	gitTest(t, item.Path, "commit", "-qm", "room work")
	pin := gitRevParse(t, item.Path, "rev-parse", "HEAD")
	gitTest(t, root, "cherry-pick", pin)
	// The re-check (a direct call stands in for the hourly cadence) removes it through the ordinary removal.
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	telemetry.Current().Flush(time.Second)
	if errors := dispatcherErrors(sentEvents(transport)); len(errors) != 0 {
		t.Fatalf("the re-check reported to telemetry: %+v", errors)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("the cleared refusal survived the re-check: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" {
		t.Fatalf("recorded=%+v found=%v err=%v", recorded, found, err)
	}
}

// The re-check runs on its slow cadence once at server start and then about hourly: the dispatcher's field starts at zero,
// so the first pass finds it due, and a pass right after another does not start a second one.
func TestPassStartsTheWorktreeRecheckOnceAtStartAndThenOnTheCadence(t *testing.T) {
	f := newFixture(t)
	d := NewDispatcher(f.srv)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	original := sweepPreservedWorktrees
	sweepPreservedWorktrees = func(*Server, context.Context) {
		started <- struct{}{}
		<-release
	}
	t.Cleanup(func() { sweepPreservedWorktrees = original })
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(release)
		}
	}
	t.Cleanup(releaseOnce)
	if _, err := d.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(waitGuard):
		timedOut(t, "the re-check running at server start (the zero time is due at once)", waitGuard)
	}
	// A pass within the cadence starts no second one.
	if _, err := d.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
		t.Fatal("a second re-check started within the cadence")
	case <-time.After(300 * time.Millisecond):
	}
	// Shortening the cadence makes the next pass start it again: the first run is released first, so the one-at-a-time
	// guard is free.
	originalInterval := worktreeRecheckInterval
	worktreeRecheckInterval = time.Nanosecond
	t.Cleanup(func() { worktreeRecheckInterval = originalInterval })
	recheckDone := make(chan struct{})
	sweepPreservedWorktrees = func(*Server, context.Context) {
		started <- struct{}{}
		close(recheckDone)
	}
	releaseOnce()
	// The first goroutine's own exit also frees the guard; give it a moment to store false.
	deadline := time.Now().Add(waitGuard)
	for d.worktreeSweepRunning.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := d.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recheckDone:
	case <-time.After(waitGuard):
		timedOut(t, "the re-check starting again on the shortened cadence", waitGuard)
	}
}

// The hourly re-check shares the one-at-a-time guard with the every-minute close sweep, so a pass that falls due while the sweep
// holds it starts none. It must not count as run then: the cadence is armed only for a run that started, and the next pass after the
// hold lifts tries again instead of an hour later.
func TestPassDoesNotArmTheWorktreeRecheckTheSweepSkipped(t *testing.T) {
	f := newFixture(t)
	d := NewDispatcher(f.srv)
	// The daily cleanup is due on a fresh dispatcher: its goroutine outlives the test, and a store it reaches after the
	// fixture closed would report into a later test's window. The re-check and the close sweep are what this test moves.
	d.lastCleanup = time.Now().Add(time.Hour)
	original, originalSweep := sweepPreservedWorktrees, sweepClosedWorktrees
	started := make(chan struct{}, 1)
	sweepPreservedWorktrees = func(*Server, context.Context) { started <- struct{}{} }
	sweepClosedWorktrees = func(*Server, context.Context) {}
	t.Cleanup(func() { sweepPreservedWorktrees, sweepClosedWorktrees = original, originalSweep })
	// The close sweep is running: it holds the guard the re-check needs.
	d.worktreeSweepRunning.Store(true)
	if _, err := d.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.lastWorktreeRecheck.IsZero() {
		before := d.lastWorktreeRecheck
		d.worktreeSweepRunning.Store(false)
		if _, err := d.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
			t.Fatalf("the re-check ran only after the hold lifted, %s after the pass that skipped it counted it as run", time.Since(before))
		case <-time.After(300 * time.Millisecond):
			t.Fatal("a re-check the sweep's hold skipped armed the cadence, so it is skipped for a whole interval")
		}
	}
	d.worktreeSweepRunning.Store(false)
	if _, err := d.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(waitGuard):
		timedOut(t, "the re-check starting once the close sweep's hold was released", waitGuard)
	}
}

// Any other sweep error goes to Sentry with a message that does not name the room (a message per room would make every
// room its own issue): the room id travels in a tag, so the same failure in many rooms groups into one. Not parallel: the
// reporter is process-wide.
func TestCloseSweepReportsTwoRoomsWithTheSameErrorUnderOneMessage(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	roomA := makeClosedRoomWithWorktree(t, f, "Sweep A", filepath.Join(root, ".aimebu", "worktrees", "nowhere-a"), "main")
	roomB := makeClosedRoomWithWorktree(t, f, "Sweep B", filepath.Join(root, ".aimebu", "worktrees", "nowhere-b"), "main")
	state := f.srv.worktreeSweep()
	failure := fmt.Errorf("git rev-parse: exit status 128: fatal: not a git repository")
	state.sweepRoomError(t.Context(), roomA, failure)
	telemetry.Current().Flush(time.Second)
	first := dispatcherErrors(sentEvents(transport))
	if len(first) != 1 {
		t.Fatalf("want 1 event, got %d", len(first))
	}
	before := len(first)
	telemetry.ResetCaptured()
	state.sweepRoomError(t.Context(), roomB, failure)
	telemetry.Current().Flush(time.Second)
	all := dispatcherErrors(sentEvents(transport))
	if len(all) <= before {
		t.Fatalf("the second room's report is missing: %d event(s)", len(all))
	}
	second := all[before:]
	if len(second) != 1 {
		t.Fatalf("want 1 new event, got %d", len(second))
	}
	a, b := first[0], second[0]
	if a.Exception[0].Value != b.Exception[0].Value || a.Fingerprint[0] != b.Fingerprint[0] {
		t.Fatalf("two rooms with the same error gave two messages:\n%q / %q\n%q / %q", a.Exception[0].Value, a.Fingerprint[0], b.Exception[0].Value, b.Fingerprint[0])
	}
	if strings.Contains(a.Exception[0].Value, roomA) || strings.Contains(a.Fingerprint[0], roomA) {
		t.Fatalf("the room id is in the message or key: %q / %q", a.Exception[0].Value, a.Fingerprint[0])
	}
	if a.Tags["room_id"] != roomA || b.Tags["room_id"] != roomB {
		t.Fatalf("tags = %v / %v", a.Tags, b.Tags)
	}
}

// The rotation restarts from the beginning once it has gone past the last candidate: three closed rooms A<B<C, A and B stuck on an old
// supervisor and the sweep limit 2, so the cursor ends past C; then A becomes removable (its machine is fine, its worktree merged and
// clean), and within two more passes A is removed. On a cursor that never resets A is never offered again.
func TestCloseSweepRestartsAfterAFullRotation(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-wrap", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,'/remote/project')`, f.project.ID, remote.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: remote.ID, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	// Two stuck rooms on the old supervisor (no frame is sent, nothing is asked again).
	stuckA := makeClosedRoomWithWorktree(t, f, "Wrap A", "/remote/project/.aimebu/worktrees/wrap_a", "main")
	stuckB := makeClosedRoomWithWorktree(t, f, "Wrap B", "/remote/project/.aimebu/worktrees/wrap_b", "main")
	for _, id := range []string{stuckA, stuckB} {
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE room_worktree_instance SET machine_id=? WHERE room_id=?`, remote.ID, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Room C: a real merged host worktree, created last so its id sorts after A and B.
	host, err := f.db.HostMachine(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	roomC, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Wrap C", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RequestRoomWorktree(t.Context(), roomC.ID, ""); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+roomC.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("close C: %d", resp.StatusCode)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance=%v %+v", err, failures)
	}
	result, err := worktree.Ensure(t.Context(), root, roomC.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(result.Path, "done.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, result.Path, "add", "done.txt")
	gitTest(t, result.Path, "commit", "-qm", "room work")
	gitTest(t, root, "cherry-pick", gitRevParse(t, result.Path, "rev-parse", "HEAD"))
	if err := f.db.RecordRoomWorktree(t.Context(), roomC.ID, host.ID, result.Path, result.BaseRef, result.BaseCommit, "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	// Pass 1 (limit 2): A and B stuck; pass 2: B and C — C removed, the cursor sits past C.
	f.srv.removeMergedClosedRoomWorktreesN(t.Context(), 2)
	if state, _ := stateOf(t, f, roomC.ID); state != "ready" {
		t.Fatalf("C removed on pass 1: %s", state)
	}
	f.srv.removeMergedClosedRoomWorktreesN(t.Context(), 2)
	if state, _ := stateOf(t, f, roomC.ID); state != "removed" {
		t.Fatalf("C state after pass 2: %s", state)
	}
	if _, err := os.Stat(result.Path); !os.IsNotExist(err) {
		t.Fatalf("C's worktree survived: %v", err)
	}
	// A becomes removable: a merged clean host worktree under its recorded id.
	resultA, err := worktree.Ensure(t.Context(), root, stuckA, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resultA.Path, "other.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, resultA.Path, "add", "other.txt")
	gitTest(t, resultA.Path, "commit", "-qm", "room work")
	gitTest(t, root, "cherry-pick", gitRevParse(t, resultA.Path, "rev-parse", "HEAD"))
	if err := f.db.RecordRoomWorktree(t.Context(), stuckA, host.ID, resultA.Path, resultA.BaseRef, resultA.BaseCommit, "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	// Two more passes: the first is short after wrapping (only A is left) and resets the cursor; the second offers A again and removes it.
	f.srv.removeMergedClosedRoomWorktreesN(t.Context(), 2)
	f.srv.removeMergedClosedRoomWorktreesN(t.Context(), 2)
	if state, _ := stateOf(t, f, stuckA); state != "removed" {
		t.Fatalf("A state after two more passes: %s", state)
	}
	if _, err := os.Stat(resultA.Path); !os.IsNotExist(err) {
		t.Fatalf("A's worktree survived: %v", err)
	}
}

// A queued or running command whose working directory sits inside a closed room's clean, merged worktree holds the folder: the
// sweep leaves it and the record exactly as they were, with no preserved notice, and once the command ends a later pass removes
// the worktree and records it removed.
func TestCloseSweepSkipsAWorktreeWithARunningCommand(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "done.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, item.Path, "add", "done.txt")
	gitTest(t, item.Path, "commit", "-qm", "room work")
	pin := gitRevParse(t, item.Path, "rev-parse", "HEAD")
	gitTest(t, root, "cherry-pick", pin)
	closeForSweep(t, f)
	// A command runs from a project-root checkout with its working directory inside the worktree.
	if _, err := f.exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_sweep_cmd',?,?,?)`, f.project.ID, f.machineID, root); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,desired,observed)
		VALUES ('agt_sweep_cmd','sweepcmd',?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,'chk_sweep_cmd','key','owner','now','stopped','stopped')`, f.project.ID, f.machineID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('job_sweep_cmd','agt_sweep_cmd',1,?,?,?,?,?,60,'running','now')`, f.machineID, f.project.ID, f.room.ID, "sleep 1", item.Path); err != nil {
		t.Fatal(err)
	}
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("a running command's worktree was swept: %v", err)
	}
	recorded, found, err := f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "ready" {
		t.Fatalf("running command: recorded=%+v found=%v err=%v", recorded, found, err)
	}
	messages, err := f.db.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.AuthorKind == "system" && strings.HasPrefix(message.Body, "Room worktree was preserved") {
			t.Fatal("a guard skip must not post a preserved notice")
		}
	}
	if _, err := f.exec(`UPDATE command_job SET state='done',ended_at='now' WHERE id='job_sweep_cmd'`); err != nil {
		t.Fatal(err)
	}
	// The pair the running-command pass skipped sits behind the sweep's cursor: the next pass comes back empty and resets
	// it, and the pass after that offers the pair again (TestCloseSweepRestartsAfterAFullRotation's own pattern), so the
	// removal lands one pass later than the skip. Drive the sweep until the worktree is gone, so the test holds however
	// the rotation sat when the command ended.
	for i := 0; i < 3; i++ {
		f.srv.removeMergedClosedRoomWorktrees(t.Context())
		if _, err := os.Stat(item.Path); os.IsNotExist(err) {
			break
		}
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("the ended command's worktree survived the sweep: %v", err)
	}
	recorded, found, err = f.db.RoomWorktree(t.Context(), f.room.ID, f.machineID)
	if err != nil || !found || recorded.State != "removed" {
		t.Fatalf("after the command: recorded=%+v found=%v err=%v", recorded, found, err)
	}
}

// A person lists a room worktree's scratch (untracked and ignored non-build files), confirms one category with the digest
// they were shown, and discards only that category while the worktree stays. Tracked changes and a stale digest refuse it.
func TestRoomWorktreeScratchListsAndDiscardsOneCategory(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.log\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore")
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	var item store.RoomWorktree
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || item.State != "ready" {
		t.Fatalf("create status=%d item=%+v", resp.StatusCode, item)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "scratch.txt"), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "ignored.log"), []byte("ignored"), 0600); err != nil {
		t.Fatal(err)
	}
	scratchPath := "/api/rooms/" + f.room.ID + "/worktree/scratch"
	resp = f.request(http.MethodGet, scratchPath, nil, false)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("scratch status=%d", resp.StatusCode)
	}
	var shown struct {
		TrackedChanges int    `json:"tracked_changes"`
		UntrackedTotal int    `json:"untracked_total"`
		IgnoredTotal   int    `json:"ignored_total"`
		PathsDigest    string `json:"paths_digest"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&shown); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if shown.UntrackedTotal != 1 || shown.IgnoredTotal != 1 || shown.PathsDigest == "" {
		t.Fatalf("shown=%+v", shown)
	}
	viewerCookie, viewerCSRF := f.projectMember(t, "scratchviewer", f.project.ID, "viewer")
	resp = f.requestAs(t, viewerCookie, viewerCSRF, http.MethodGet, scratchPath, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer scratch status=%d", resp.StatusCode)
	}
	_, agentKey := f.createToolAgentNamed(t, "role_worker_default", "scratchagent")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := scratchPath
		if method == http.MethodPost {
			path = scratchPath + "/discard"
		}
		req, err := http.NewRequest(method, f.http.URL+path, strings.NewReader(`{"category":"untracked","paths_digest":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+agentKey)
		agentResp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		agentResp.Body.Close()
		if agentResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s scratch with an agent key answered %d, want 401", method, agentResp.StatusCode)
		}
	}
	discardPath := scratchPath + "/discard"
	resp = f.request(http.MethodPost, discardPath, map[string]any{"category": "untracked", "paths_digest": "wrong"}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale scratch discard status=%d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); err != nil {
		t.Fatalf("stale discard removed scratch: %v", err)
	}
	resp = f.request(http.MethodPost, discardPath, map[string]any{"category": "untracked", "paths_digest": shown.PathsDigest}, true)
	var discarded struct {
		State          string `json:"state"`
		ScratchRemoved int    `json:"scratch_removed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&discarded); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || discarded.State != "scratch_discarded" || discarded.ScratchRemoved != 1 {
		t.Fatalf("discard status=%d result=%+v", resp.StatusCode, discarded)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); !os.IsNotExist(err) {
		t.Fatalf("scratch.txt survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "ignored.log")); err != nil {
		t.Fatalf("ignored file was removed: %v", err)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("worktree was removed: %v", err)
	}
	// Tracked changes refuse any further discard, with the list still visible.
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodGet, scratchPath, nil, false)
	if err := json.NewDecoder(resp.Body).Decode(&shown); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if shown.TrackedChanges != 1 {
		t.Fatalf("tracked changes=%d shown=%+v", shown.TrackedChanges, shown)
	}
	resp = f.request(http.MethodPost, discardPath, map[string]any{"category": "ignored", "paths_digest": shown.PathsDigest}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("tracked discard status=%d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "ignored.log")); err != nil {
		t.Fatalf("tracked refusal removed ignored file: %v", err)
	}
}

const recheckBatchTestLimit = 50

// The hourly re-check offers at most the batch limit (50) preserved worktrees per run and keeps a cursor, so 55 kept rows
// are rechecked in two runs (50 then 5) and the next run wraps to the start instead of starving the first rows.
func TestRecheckPreservedWorktreesIsBoundedAndRotates(t *testing.T) {
	f := newFixture(t)
	f.seed()
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-recheck", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,'/remote/project')`, f.project.ID, remote.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: remote.ID, supportsPathProbe: true, supportsWorktree: true, supportsWorktreeCleanupGuard: true, sendQueue: make(chan protocol.Frame, 128), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[machine.id] = machine
	f.srv.machineMu.Unlock()
	var requests int32
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case request := <-machine.sendQueue:
				machine.harnessMu.Lock()
				waiter := machine.pathPending[request.ReqID]
				machine.harnessMu.Unlock()
				switch request.Type {
				case protocol.PathProbe:
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
				case protocol.WorktreeOp:
					if request.WorktreeAction != "remove" {
						continue
					}
					atomic.AddInt32(&requests, 1)
					payload, _ := json.Marshal(worktree.Result{State: "preserved", Reason: "still kept"})
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
				}
			case <-stop:
				return
			}
		}
	}()
	for i := 0; i < recheckBatchTestLimit+5; i++ {
		room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: fmt.Sprintf("Kept %02d", i), CreatedBy: f.ownerUserID(t)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.RequestRoomWorktree(t.Context(), room.ID, ""); err != nil {
			t.Fatal(err)
		}
		if err := f.db.RecordRoomWorktree(t.Context(), room.ID, remote.ID, "/remote/project/.aimebu/worktrees/"+room.ID, "main", "base", "ready", "", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := f.exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.exec(`UPDATE room_worktree_instance SET state='preserved', reason='kept' WHERE room_id=? AND machine_id=?`, room.ID, remote.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := atomic.LoadInt32(&requests); got != recheckBatchTestLimit {
		t.Fatalf("first re-check sent %d removal requests, want %d", got, recheckBatchTestLimit)
	}
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := atomic.LoadInt32(&requests); got != recheckBatchTestLimit+5 {
		t.Fatalf("second re-check total %d, want %d", got, recheckBatchTestLimit+5)
	}
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := atomic.LoadInt32(&requests); got != 2*recheckBatchTestLimit+5 {
		t.Fatalf("wrapped re-check total %d, want %d", got, 2*recheckBatchTestLimit+5)
	}
}
