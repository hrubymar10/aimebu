package server

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// closedRoomRemoteReply is what the fake supervisor answers for one closed room's worktree removal: either a guard
// refusal code (worktree_owned, worktree_in_use) or a successful removal result.
type closedRoomRemoteReply struct {
	code    string
	message string
	result  *worktree.Result
}

// closedRoomRemoteFixture is a connected remote machine whose supervisor answers path probes and closed-room worktree
// removals from a per-room reply table, so a test can make the removal return either guard-skip reason and switch it.
type closedRoomRemoteFixture struct {
	machine store.Machine
	mu      sync.Mutex
	replies map[string]closedRoomRemoteReply
}

func newClosedRoomRemoteFixture(t *testing.T, f *fixture, name string) *closedRoomRemoteFixture {
	t.Helper()
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: name, KeyHash: name + "-key", Approved: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,'/remote/project')`, f.project.ID, remote.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: remote.ID, supportsPathProbe: true, supportsWorktree: true, supportsWorktreeCleanupGuard: true, sendQueue: make(chan protocol.Frame, 128), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[conn.id] = conn
	f.srv.machineMu.Unlock()
	remoteFixture := &closedRoomRemoteFixture{machine: remote, replies: map[string]closedRoomRemoteReply{}}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case request := <-conn.sendQueue:
				conn.harnessMu.Lock()
				waiter := conn.pathPending[request.ReqID]
				conn.harnessMu.Unlock()
				if waiter == nil {
					continue
				}
				switch request.Type {
				case protocol.PathProbe:
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
				case protocol.WorktreeOp:
					if request.WorktreeAction != "remove" {
						payload, _ := json.Marshal(worktree.Result{State: "preserved", Reason: "unexpected worktree action"})
						waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
						continue
					}
					remoteFixture.mu.Lock()
					reply, ok := remoteFixture.replies[request.RoomID]
					remoteFixture.mu.Unlock()
					if !ok {
						payload, _ := json.Marshal(worktree.Result{State: "preserved", Reason: "no worktree reply configured"})
						waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
						continue
					}
					if reply.code != "" {
						waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Code: reply.code, Message: reply.message}
						continue
					}
					payload, _ := json.Marshal(*reply.result)
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
				}
			case <-stop:
				return
			}
		}
	}()
	return remoteFixture
}

func (r *closedRoomRemoteFixture) worktreeGuardReply(roomID, code, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies[roomID] = closedRoomRemoteReply{code: code, message: message}
}

func (r *closedRoomRemoteFixture) worktreeRemovedReply(roomID, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies[roomID] = closedRoomRemoteReply{result: &worktree.Result{State: "removed", Path: path}}
}

// seedClosedRoomWorktreeOnMachine creates a task room whose worktree instance stands on machineID, closes the room, and
// returns the room id and its worktree path on that machine.
func seedClosedRoomWorktreeOnMachine(t *testing.T, f *fixture, machineID, title string) (string, string) {
	t.Helper()
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: title, CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RequestRoomWorktree(t.Context(), room.ID, ""); err != nil {
		t.Fatal(err)
	}
	path := "/remote/project/.aimebu/worktrees/" + room.ID
	if err := f.db.RecordRoomWorktree(t.Context(), room.ID, machineID, path, "main", "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	return room.ID, path
}

// rewindClosedRoomSweepCursor resets the closed-room sweep's rotation cursor so the next pass offers the same single
// closed room again, standing in for the full rotation wrap.
func rewindClosedRoomSweepCursor(t *testing.T, f *fixture) {
	t.Helper()
	state := f.srv.worktreeSweep()
	state.mu.Lock()
	state.afterRoomID, state.afterMachineID = "", ""
	state.mu.Unlock()
}

// The closed-room sweep's guard-skip log follows the once-per-(worktree, reason) rule an agent sweep's keep follows: a
// guard skip (worktree_owned, worktree_in_use) is an expected keep the rotation offers again, and the same line every
// pass would drown the host log. A skip whose reason changes is logged again, the skipped row stays exactly as it was,
// and an ordinary removable closed room is still removed in the same pass.
func TestClosedRoomSweepLogsAGuardSkipOncePerWorktreeAndReason(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := newClosedRoomRemoteFixture(t, f, "remote-guard-skip-sweep")
	guardedRoom, guardedPath := seedClosedRoomWorktreeOnMachine(t, f, remote.machine.ID, "Guarded closed room")
	ordinaryRoom, ordinaryPath := seedClosedRoomWorktreeOnMachine(t, f, remote.machine.ID, "Ordinary closed room")
	remote.worktreeGuardReply(guardedRoom, "worktree_owned", "a room or agent record owns this worktree")
	remote.worktreeRemovedReply(ordinaryRoom, ordinaryPath)

	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	// The first pass logs the guard skip once and still removes the ordinary closed room.
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree sweep "+guardedRoom+":"); got != 1 {
		t.Fatalf("the first closed-room guard skip must be logged once, saw %d:\n%s", got, logged.String())
	}
	if !strings.Contains(logged.String(), "a room or agent record owns this worktree") {
		t.Fatalf("the first skip must name the ownership reason:\n%s", logged.String())
	}
	if recorded, found, err := f.db.RoomWorktree(t.Context(), guardedRoom, remote.machine.ID); err != nil || !found || recorded.State != "ready" || recorded.Reason != "" || recorded.Path != guardedPath {
		t.Fatalf("a guard skip must leave the row ready and unchanged: recorded=%+v found=%v err=%v", recorded, found, err)
	}
	if recorded, found, err := f.db.RoomWorktree(t.Context(), ordinaryRoom, remote.machine.ID); err != nil || !found || recorded.State != "removed" {
		t.Fatalf("the ordinary closed-room removal regressed: recorded=%+v found=%v err=%v", recorded, found, err)
	}

	// The next pass offers the same row again and the same reason stays silent.
	rewindClosedRoomSweepCursor(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree sweep "+guardedRoom+":"); got != 1 {
		t.Fatalf("the same closed-room guard skip must not be logged again, saw %d:\n%s", got, logged.String())
	}

	// A changed guard-skip reason is logged again.
	remote.worktreeGuardReply(guardedRoom, "worktree_in_use", "an active agent or command still works in this worktree")
	rewindClosedRoomSweepCursor(t, f)
	f.srv.removeMergedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree sweep "+guardedRoom+":"); got != 2 {
		t.Fatalf("a changed closed-room guard-skip reason must be logged again, saw %d:\n%s", got, logged.String())
	}
	if strings.Count(logged.String(), "a room or agent record owns this worktree") != 1 ||
		strings.Count(logged.String(), "an active agent or command still works in this worktree") != 1 {
		t.Fatalf("the two reasons must each appear once:\n%s", logged.String())
	}
	if recorded, found, err := f.db.RoomWorktree(t.Context(), guardedRoom, remote.machine.ID); err != nil || !found || recorded.State != "ready" || recorded.Reason != "" || recorded.Path != guardedPath {
		t.Fatalf("a changed guard skip must still leave the row ready and unchanged: recorded=%+v found=%v err=%v", recorded, found, err)
	}

	// The sweep and the re-check share the memory: once the row is preserved, the re-check asking the same reason stays
	// silent rather than logging the same (worktree, reason) under its own prefix.
	if _, err := f.exec(`UPDATE room_worktree_instance SET state='preserved', reason='kept' WHERE room_id=? AND machine_id=?`, guardedRoom, remote.machine.ID); err != nil {
		t.Fatal(err)
	}
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree re-check "+guardedRoom+":"); got != 0 {
		t.Fatalf("the re-check repeated a guard skip the sweep already logged, saw %d:\n%s", got, logged.String())
	}
}

// The closed-room re-check logs a guard skip once per (worktree, reason) instead of swallowing it silently: the first
// re-check logs it, a second re-check with the same reason stays silent, and a changed reason is logged again. The
// preserved row, its messages and telemetry stay untouched.
func TestClosedRoomRecheckLogsAGuardSkipOncePerWorktreeAndReason(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	f := newFixture(t)
	f.seed()
	remote := newClosedRoomRemoteFixture(t, f, "remote-guard-skip-recheck")
	roomID, path := seedClosedRoomWorktreeOnMachine(t, f, remote.machine.ID, "Preserved closed room")
	if _, err := f.exec(`UPDATE room_worktree_instance SET state='preserved', reason='kept' WHERE room_id=? AND machine_id=?`, roomID, remote.machine.ID); err != nil {
		t.Fatal(err)
	}
	remote.worktreeGuardReply(roomID, "worktree_owned", "a room or agent record owns this worktree")
	before, found, err := f.db.RoomWorktree(t.Context(), roomID, remote.machine.ID)
	if err != nil || !found {
		t.Fatalf("preserved row: recorded=%+v found=%v err=%v", before, found, err)
	}
	messagesBefore, err := f.db.ListMessagesAfter(t.Context(), roomID, 0)
	if err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	// The first re-check logs the guard skip once and leaves the preserved row untouched.
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree re-check "+roomID+":"); got != 1 {
		t.Fatalf("the first closed-room re-check guard skip must be logged once, saw %d:\n%s", got, logged.String())
	}
	if !strings.Contains(logged.String(), "a room or agent record owns this worktree") {
		t.Fatalf("the first re-check skip must name the ownership reason:\n%s", logged.String())
	}
	if after, found, err := f.db.RoomWorktree(t.Context(), roomID, remote.machine.ID); err != nil || !found || after != before || after.State != "preserved" || after.Reason != "kept" || after.Path != path {
		t.Fatalf("the re-check guard skip changed the preserved row: before=%+v after=%+v found=%v err=%v", before, after, found, err)
	}
	if messages, err := f.db.ListMessagesAfter(t.Context(), roomID, 0); err != nil || len(messages) != len(messagesBefore) {
		t.Fatalf("the re-check guard skip posted a room notice: before=%d after=%d err=%v", len(messagesBefore), len(messages), err)
	}

	// A second re-check offers the same preserved row with the same reason and stays silent.
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree re-check "+roomID+":"); got != 1 {
		t.Fatalf("the same re-check guard skip must not be logged again, saw %d:\n%s", got, logged.String())
	}

	// A changed reason is logged again.
	remote.worktreeGuardReply(roomID, "worktree_in_use", "an active agent or command still works in this worktree")
	f.srv.recheckPreservedClosedRoomWorktrees(t.Context())
	if got := strings.Count(logged.String(), "closed-room worktree re-check "+roomID+":"); got != 2 {
		t.Fatalf("a changed re-check guard-skip reason must be logged again, saw %d:\n%s", got, logged.String())
	}
	if strings.Count(logged.String(), "a room or agent record owns this worktree") != 1 ||
		strings.Count(logged.String(), "an active agent or command still works in this worktree") != 1 {
		t.Fatalf("the two reasons must each appear once:\n%s", logged.String())
	}
	if after, found, err := f.db.RoomWorktree(t.Context(), roomID, remote.machine.ID); err != nil || !found || after != before || after.State != "preserved" || after.Reason != "kept" || after.Path != path {
		t.Fatalf("the changed re-check guard skip changed the preserved row: before=%+v after=%+v found=%v err=%v", before, after, found, err)
	}
	if messages, err := f.db.ListMessagesAfter(t.Context(), roomID, 0); err != nil || len(messages) != len(messagesBefore) {
		t.Fatalf("the changed re-check guard skip posted a room notice: before=%d after=%d err=%v", len(messagesBefore), len(messages), err)
	}
	telemetry.Current().Flush(time.Second)
	if events := dispatcherErrors(sentEvents(transport)); len(events) != 0 {
		t.Fatalf("the re-check guard skip went to telemetry: %+v", events)
	}
}
