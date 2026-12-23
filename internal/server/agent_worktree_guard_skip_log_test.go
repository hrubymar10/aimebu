package server

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// rewindAgentSweepCursor stands in for the ready sweep's rotation wrap: in production the cursor resets once a pass comes
// back with fewer candidates than the limit after it had moved, and the next pass offers the same rows again. A test with a
// single candidate sits past the cursor after the first pass, so it resets the pair by hand to get the next pass.
func rewindAgentSweepCursor(t *testing.T, f *fixture) {
	t.Helper()
	state := f.srv.worktreeSweep()
	state.mu.Lock()
	state.afterAgentID, state.afterAgentMachineID = "", ""
	state.mu.Unlock()
}

// The sweep's guard-skip log follows the same once-per-(worktree, reason) rule as a removal refusal's: a guard skip
// (worktree_in_use, worktree_owned) is an expected keep that recurs on every pass the rotation offers the row again, and
// the same line once a pass would drown the host log. A skip whose reason changes is logged again, so a changed cause
// stays visible.
func TestAgentSweepLogsAGuardSkipOncePerWorktreeAndReason(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Guard skip log", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Other owner", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	own, ownPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_guard_skip", "skipper", "stopped", "stopped")

	// The guard skip is forced with a live record: another room's worktree record at the agent's worktree path makes the
	// removal's guard answer worktree_owned, the removal refuses with the guard's skip code, and the sweep's guard-skip
	// branch runs. The foreign room stays open, so no room sweep ever touches the record. RequestRoomWorktree makes the
	// parent row the instance's foreign key points at; RecordRoomWorktree then only updates it.
	if _, err := f.db.RequestRoomWorktree(t.Context(), other.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), other.ID, f.machineID, ownPath, "", "", "ready", "", 0); err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	// The first pass skips once and logs the guard's reason once; the row stays exactly as it was.
	f.srv.sweepStoppedAgentWorktrees(t.Context())
	if got := strings.Count(logged.String(), "agent worktree sweep"); got != 1 {
		t.Fatalf("the first guard skip must be logged once, saw %d:\n%s", got, logged.String())
	}
	if !strings.Contains(logged.String(), "a room or agent record owns this worktree") {
		t.Fatalf("the first skip must name the ownership reason:\n%s", logged.String())
	}
	if _, err := os.Stat(filepath.Join(ownPath, "tracked.txt")); err != nil {
		t.Fatalf("the skipped worktree was changed: %v", err)
	}
	if ownNow, found, err := f.db.AgentWorktreeOf(t.Context(), own.AgentID); err != nil || !found || ownNow.State != "ready" {
		t.Fatalf("a guard skip must leave the row ready: own=%+v found=%v err=%v", ownNow, found, err)
	}

	// The next pass offers the same row again and the same reason stays silent.
	rewindAgentSweepCursor(t, f)
	f.srv.sweepStoppedAgentWorktrees(t.Context())
	if got := strings.Count(logged.String(), "agent worktree sweep"); got != 1 {
		t.Fatalf("the same guard skip must not be logged again, saw %d:\n%s", got, logged.String())
	}

	// A changed reason is logged again. The page-level pre-filter holds a worktree an active agent already used before the
	// pass ever offers it, so the pass here stands in for the window between the page read and the removal's guard: an
	// agent that starts in the folder in between still reaches the guard, and its answer is the in-use skip. The sweep of
	// one row is driven directly, the way that window reaches the branch. The owner's id is read before the transaction:
	// a query inside a Tx waits for a second connection and would deadlock the test's store.
	owner := f.ownerUserID(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`,
			"chk_guard_busy", f.project.ID, f.machineID, filepath.Join(ownPath, "nested")); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired,observed)
			VALUES (?,?,?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,?,'key',?,'now',?,?,?)`,
			"agt_guard_busy", "busyguard", f.project.ID, f.machineID, "chk_guard_busy", owner, room.ID, "active", "idle")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ownNow, found, err := f.db.AgentWorktreeOf(t.Context(), own.AgentID)
	if err != nil || !found {
		t.Fatalf("own=%+v found=%v err=%v", ownNow, found, err)
	}
	f.srv.sweepOneAgentWorktree(t.Context(), f.srv.worktreeSweep(), ownNow)
	if got := strings.Count(logged.String(), "agent worktree sweep"); got != 2 {
		t.Fatalf("a changed guard-skip reason must be logged again, saw %d:\n%s", got, logged.String())
	}
	if strings.Count(logged.String(), "a room or agent record owns this worktree") != 1 ||
		strings.Count(logged.String(), "an active agent or command still works in this worktree") != 1 {
		t.Fatalf("the two reasons must each appear once:\n%s", logged.String())
	}
	if _, err := os.Stat(filepath.Join(ownPath, "tracked.txt")); err != nil {
		t.Fatalf("the skipped worktree was changed: %v", err)
	}
}
