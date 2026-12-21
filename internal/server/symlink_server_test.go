package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// A checkout spelled through a link is admitted on the host: the folder it resolves to is what the visible
// roots must hold and what the probe is asked about, so a spelling that stopped resolving to the checkout is
// still caught. (Red on the parent: the old admission demanded the asked-for spelling itself.)
func TestLauncherCheckoutAdmitsASymlinkedSpellingOnTheHost(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	roots, err := json.Marshal([]string{real})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled,visible_roots_json)
		VALUES ('lnch_sym',?,'fake','linked','fake',1,?)`, f.machineID, string(roots)); err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: f.machineID, supportsPathProbe: true, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[conn.id] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		select {
		case <-conn.done:
		default:
			close(conn.done)
		}
	})
	go func() {
		for request := range conn.sendQueue {
			if request.Type != protocol.PathProbe {
				continue
			}
			conn.harnessMu.Lock()
			waiter := conn.pathPending[request.ReqID]
			conn.harnessMu.Unlock()
			resolved, err := filepath.EvalSymlinks(request.CheckoutPath)
			if err != nil {
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, Code: "no_path", Message: err.Error()}
				continue
			}
			waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: filepath.Clean(resolved)}
		}
	}()
	machine := store.Machine{ID: f.machineID, IsHost: true}
	ctx := context.Background()
	if err := f.srv.validateLauncherCheckout(ctx, machine, "lnch_sym", alias); err != nil {
		t.Fatalf("a checkout spelled through a link was refused: %v", err)
	}
	// A spelling that no longer resolves to the checkout is still caught: the link now points elsewhere.
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.Mkdir(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, "moved")
	if err := os.Symlink(elsewhere, moved); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.validateLauncherCheckout(ctx, machine, "lnch_sym", moved); err == nil {
		t.Fatal("a spelling that resolves to another folder was admitted")
	}
	gone := filepath.Join(root, "gone")
	if err := f.srv.validateLauncherCheckout(ctx, machine, "lnch_sym", gone); err == nil {
		t.Fatal("a spelling that resolves nowhere was admitted")
	}
}

// T11: an orphan discovered through a link spelling is matched against the owned records in the form they are
// kept in, so a worktree owned under the resolved spelling is not reported; a truly unowned folder still is.
func TestOrphanDiscoveryMatchesAnOwnedRecordAcrossSpellings(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := t.TempDir()
	real := filepath.Join(root, "owned")
	if err := os.MkdirAll(filepath.Join(real, ".aimebu", "worktrees", "task"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(root, "stray")
	if err := os.MkdirAll(filepath.Join(stray, ".aimebu", "worktrees", "task"), 0700); err != nil {
		t.Fatal(err)
	}
	var machineID string
	if err := f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		remote, err := tx.CreateMachine(store.Machine{Name: "orphan-link", KeyHash: "orphan-link-key", Approved: true})
		if err != nil {
			return err
		}
		machineID = remote.ID
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote.ID, alias)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'main','aimebu/task','.aimebu/worktrees/task','ready',?,?)`, f.room.ID, store.TimestampString(time.Now()), store.TimestampString(time.Now()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			VALUES (?,?,?,'ready',?)`, f.room.ID, machineID, filepath.Join(real, ".aimebu", "worktrees", "task"), store.TimestampString(time.Now()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: machineID, supportsWorktree: true, supportsWorktreeOrphans: true, sendQueue: make(chan protocol.Frame, 4), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[conn.id] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		select {
		case <-conn.done:
		default:
			close(conn.done)
		}
	})
	go func() {
		for request := range conn.sendQueue {
			if request.Type != protocol.WorktreeOp || request.WorktreeAction != "orphans" {
				continue
			}
			conn.harnessMu.Lock()
			waiter := conn.pathPending[request.ReqID]
			conn.harnessMu.Unlock()
			payload, _ := json.Marshal(worktree.Result{Orphans: []worktree.Orphan{
				{Name: "linked", Path: filepath.Join(alias, ".aimebu", "worktrees", "task"), State: "orphan"},
				{Name: "stray", Path: filepath.Join(stray, ".aimebu", "worktrees", "task"), State: "orphan"},
			}})
			waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
		}
	}()
	machine := store.Machine{ID: machineID}
	orphans, err := f.srv.machineOrphans(context.Background(), machine, alias, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 1 || orphans[0].Name != "stray" {
		t.Fatalf("the owned worktree spelled through a link was reported: %+v", orphans)
	}
}
