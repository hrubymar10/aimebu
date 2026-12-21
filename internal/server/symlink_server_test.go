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

// T11: a remote machine's orphan discovery compares the spellings as the remote
// reported and stored them, without a server-side resolve: the remote supervisor
// resolves on its own machine, so its reported orphan spellings line up with the
// records it stored, and the server compares them as they are. (Green on the
// parent too: it pins the comparison the host resolution used to get for free.)
func TestOrphanDiscoveryOnARemoteMachineComparesTheReportedSpellings(t *testing.T) {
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
			VALUES (?,?,?,'ready',?)`, f.room.ID, machineID, filepath.Join(alias, ".aimebu", "worktrees", "task"), store.TimestampString(time.Now()))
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
				{Name: "owned", Path: filepath.Join(alias, ".aimebu", "worktrees", "task"), State: "orphan"},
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
		t.Fatalf("the owned worktree spelled the way the remote reported it was not matched: %+v", orphans)
	}
}

// End-to-end guard: a worktree owned through an aliased root is never listed as an orphan. The host's owned
// records are normalized by OwnedWorktreePaths (a record stored under the alias comes back as the folder the
// link resolves to), and orphan discovery walks that same resolved form, so the owned folder is dropped and
// only the stray one is listed.
func TestOrphanDiscoveryOnTheHostDropsAWorktreeOwnedThroughAnAlias(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := t.TempDir()
	project := filepath.Join(root, "real")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, project, "init", "-q")
	worktrees := filepath.Join(project, ".aimebu", "worktrees")
	if err := os.MkdirAll(filepath.Join(worktrees, "task"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(worktrees, "stray"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'main','aimebu/task','.aimebu/worktrees/task','ready',?,?)`, f.room.ID, store.TimestampString(time.Now()), store.TimestampString(time.Now())); err != nil {
			return err
		}
		// The room's instance on the host machine, stored under the alias the checkout was spelled through.
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			VALUES (?,?,?,'ready',?)`, f.room.ID, f.machineID, filepath.Join(alias, ".aimebu", "worktrees", "task"), store.TimestampString(time.Now()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := store.Machine{ID: f.machineID, IsHost: true}
	orphans, err := f.srv.machineOrphans(context.Background(), machine, alias, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 1 || orphans[0].Name != "stray" {
		t.Fatalf("the worktree owned through the alias was listed as an orphan: %+v", orphans)
	}
}

// A remote machine's orphan path that happens to exist on the server through a
// link is not rewritten to the link's target: the path names a folder on the
// remote machine, and resolving it against the server's disk would hide a real
// orphan behind a server-side folder another owner holds. (Red on the parent:
// the old discovery resolved every reported path on the server, so the orphan
// matched the owned record at the link's target and was dropped.)
func TestOrphanOnARemoteMachineIsNotRewrittenToAServerSideTarget(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := t.TempDir()
	// A server-side folder and a link to it, spelling the same path a remote
	// machine reports.
	serverTarget := filepath.Join(root, "real", "project")
	if err := os.MkdirAll(serverTarget, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(root, "real"), alias); err != nil {
		t.Fatal(err)
	}
	remoteOrphan := filepath.Join(alias, "project")
	var machineID string
	if err := f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		remote, err := tx.CreateMachine(store.Machine{Name: "orphan-remote", KeyHash: "orphan-remote-key", Approved: true})
		if err != nil {
			return err
		}
		machineID = remote.ID
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote.ID, "/remote/project")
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
	// A record on the remote machine spelling the folder the server-side link
	// resolves to, the collision the rewrite would manufacture.
	if err := f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			VALUES (?,?,?,'ready',?)`, f.room.ID, machineID, serverTarget, store.TimestampString(time.Now()))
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
				{Name: "linked", Path: remoteOrphan, State: "orphan"},
			}})
			waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
		}
	}()
	machine := store.Machine{ID: machineID}
	orphans, err := f.srv.machineOrphans(context.Background(), machine, "/remote/project", f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 1 || orphans[0].Name != "linked" {
		t.Fatalf("a remote orphan was hidden behind a server-side folder: %+v", orphans)
	}
}
