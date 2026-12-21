package store

import (
	"os"
	"path/filepath"
	"testing"
)

// symlinkFixture makes a real folder, a link to it, and both spellings of a
// folder inside it, for the host machine of the wake fixture.
type symlinkFixture struct {
	real, alias, realCheckout, aliasCheckout string
}

func newSymlinkFixture(t *testing.T) symlinkFixture {
	t.Helper()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(real, "task"), 0700); err != nil {
		t.Fatal(err)
	}
	return symlinkFixture{real: real, alias: alias,
		realCheckout: filepath.Join(real, "task"), aliasCheckout: filepath.Join(alias, "task")}
}

// T5: on the host machine a checkout spelled through a link is admitted by the
// folder it resolves to, and the pending it asks for is keyed on the resolved
// spelling, so an approval holds for every spelling of the folder.
func TestBoundaryAdmitsASymlinkedCheckoutSpellingOnTheHost(t *testing.T) {
	t.Parallel()
	s, project, room, one, _ := wakeFixture(t)
	f := newSymlinkFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`UPDATE project SET folder=? WHERE id=?`, f.real, project.ID); err != nil {
		t.Fatal(err)
	}
	var allowed bool
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		allowed, err = tx.boundaryAllowed(project.ID, "", "mch_wake", f.aliasCheckout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !allowed {
		t.Fatal("a symlinked spelling of a folder inside the host root was refused")
	}
	// A link inside the project folder that leads outside does not admit the folder it reaches.
	elsewhere := filepath.Join(filepath.Dir(f.real), "elsewhere")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	sneak := filepath.Join(f.real, "sneak")
	if err := os.Symlink(elsewhere, sneak); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		allowed, err = tx.boundaryAllowed(project.ID, "", "mch_wake", sneak)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if allowed {
		t.Fatal("a folder outside the host root was admitted through a link")
	}
	// The pending is keyed on the resolved spelling.
	var pending string
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		pending, err = tx.createBoundaryPending(project.ID, room.ID, one.ID, "mch_wake", f.aliasCheckout, "spawn", "user", "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if pending == "" {
		t.Fatal("no pending was created")
	}
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT canonical_path FROM boundary_pending WHERE inbox_id=?`, pending).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != f.realCheckout {
		t.Fatalf("the pending was keyed on %q, want the resolved %q", stored, f.realCheckout)
	}
}

// T5 (remote): a remote machine's spelling cannot be resolved on the server and
// is kept as it was asked for.
func TestBoundaryKeepsARemoteSpellingUnresolved(t *testing.T) {
	t.Parallel()
	s, project, room, one, _ := wakeFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_remote','remote','hash',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_remote','/remote/project')`, project.ID); err != nil {
		t.Fatal(err)
	}
	var pending string
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		pending, err = tx.createBoundaryPending(project.ID, room.ID, one.ID, "mch_remote", "/remote/project/linked", "spawn", "user", "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT canonical_path FROM boundary_pending WHERE inbox_id=?`, pending).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "/remote/project/linked" {
		t.Fatalf("a remote spelling was rewritten: %q", stored)
	}
}

// T7: the launch spelling of a Claude agent is kept when it resolves to the
// checkout's folder on the host — including when it is written identically to
// the stored checkout path (the alias case) — and dropped when it resolves
// elsewhere; the old-supervisor hold keeps comparing the raw spellings.
func TestAgentLaunchPathResolvesOnTheHost(t *testing.T) {
	t.Parallel()
	s, _, _, one, _ := wakeFixture(t)
	f := newSymlinkFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_wake'`, f.aliasCheckout); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	setLaunch := func(value string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE agent SET launch_path=? WHERE id=?`, value, one.ID); err != nil {
			t.Fatal(err)
		}
	}
	// The alias case: the launch spelling is written identically to the stored checkout path.
	setLaunch(f.aliasCheckout)
	pending, err := s.AgentLaunchPathPending(ctx, one.ID)
	if err != nil || pending {
		t.Fatalf("alias case pending=%v err=%v", pending, err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		launch, err := tx.agentLaunchPath(one.ID, "claude", "mch_wake", f.aliasCheckout)
		if err != nil {
			return err
		}
		if launch != f.aliasCheckout {
			t.Errorf("the alias spelling was collapsed: %q", launch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The alternate spelling: a different spelling of the same folder.
	setLaunch(f.realCheckout)
	pending, err = s.AgentLaunchPathPending(ctx, one.ID)
	if err != nil || !pending {
		t.Fatalf("alternate spelling pending=%v err=%v", pending, err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		launch, err := tx.agentLaunchPath(one.ID, "claude", "mch_wake", f.aliasCheckout)
		if err != nil {
			return err
		}
		if launch != f.realCheckout {
			t.Errorf("the alternate spelling was not kept: %q", launch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A spelling of another folder resolves nowhere useful and is dropped.
	other := filepath.Join(f.real, "other")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	setLaunch(other)
	if err := s.Tx(ctx, func(tx *Tx) error {
		launch, err := tx.agentLaunchPath(one.ID, "claude", "mch_wake", f.aliasCheckout)
		if err != nil {
			return err
		}
		if launch != "" {
			t.Errorf("a spelling of another folder was sent: %q", launch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A remote machine's spelling is sent as written, without a server-side resolve.
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_remote','remote','hash',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET machine_id='mch_remote' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	setLaunch("/remote/project/linked")
	if err := s.Tx(ctx, func(tx *Tx) error {
		launch, err := tx.agentLaunchPath(one.ID, "claude", "mch_remote", f.aliasCheckout)
		if err != nil {
			return err
		}
		if launch != "/remote/project/linked" {
			t.Errorf("a remote spelling was not sent as written: %q", launch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A remote machine's owned paths stay in the spellings their records hold: the
// server cannot resolve a remote path, and one that happens to exist on the
// server through a link must not be rewritten to the link's target. (Red on the
// parent: the old listing resolved every path on the server, so a remote record
// spelled through a server-side link came back under the link's target.)
func TestOwnedWorktreePathsKeepsARemoteSpellingUnresolved(t *testing.T) {
	t.Parallel()
	s, project, room, _, _ := wakeFixture(t)
	f := newSymlinkFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_remote','remote','hash',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,'main','aimebu/task','.aimebu/worktrees/task','ready',?,?)`, room.ID, timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		VALUES (?,'mch_remote',?,'ready',?)`, room.ID, f.aliasCheckout, timestamp()); err != nil {
		t.Fatal(err)
	}
	ownedPaths, err := s.OwnedWorktreePaths(ctx, "mch_remote", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ownedPaths[f.aliasCheckout] {
		t.Fatalf("a remote spelling was rewritten: owned paths=%v", ownedPaths)
	}
	if ownedPaths[f.realCheckout] {
		t.Fatalf("a remote spelling was rewritten to the link's target: owned paths=%v", ownedPaths)
	}
}

// A host machine's record spelled through a link owns the folder the link resolves to, the form orphan
// discovery walks: the alias spelling itself must not stay in the owned set. (Mutation evidence: without the
// host resolve the record stays under the alias and an orphan at the resolved folder is listed.)
func TestOwnedWorktreePathsResolvesAHostRecordThroughItsAlias(t *testing.T) {
	t.Parallel()
	s, project, room, _, _ := wakeFixture(t)
	f := newSymlinkFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,'main','aimebu/task','.aimebu/worktrees/task','ready',?,?)`, room.ID, timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		VALUES (?,'mch_wake',?,'ready',?)`, room.ID, f.aliasCheckout, timestamp()); err != nil {
		t.Fatal(err)
	}
	ownedPaths, err := s.OwnedWorktreePaths(ctx, "mch_wake", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ownedPaths[f.realCheckout] {
		t.Fatalf("a host record stored under an alias was not resolved: owned paths=%v", ownedPaths)
	}
	if ownedPaths[f.aliasCheckout] {
		t.Fatalf("the alias spelling stayed in the owned paths: owned paths=%v", ownedPaths)
	}
}

// T10: a worktree owned under one spelling and targeted through the other is
// still owned, and a live agent at either spelling holds it.
func TestWorktreeGuardComparesResolvedSpellings(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	f := newSymlinkFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at='2026-01-01T00:00:00Z' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',home_room_id=NULL WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,'main','aimebu/task','.aimebu/worktrees/task','ready',?,?)`, room.ID, timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		VALUES (?,?,?,'ready',?)`, room.ID, "mch_wake", f.realCheckout, timestamp()); err != nil {
		t.Fatal(err)
	}
	if inUse, owned, err := s.WorktreeGuard(ctx, "mch_wake", f.aliasCheckout, ""); err != nil || inUse || !owned {
		t.Fatalf("owned through the other spelling: inUse=%v owned=%v err=%v", inUse, owned, err)
	}
	ownedPaths, err := s.OwnedWorktreePaths(ctx, "mch_wake", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ownedPaths[f.realCheckout] {
		t.Fatalf("owned paths=%v miss the resolved spelling", ownedPaths)
	}
	// An active agent whose checkout is spelled through the link holds the target.
	if _, err := s.db.Exec(`UPDATE room_worktree_instance SET state='removed' WHERE room_id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_wake'`, f.aliasCheckout); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	if inUse, _, err := s.WorktreeGuard(ctx, "mch_wake", f.realCheckout, ""); err != nil || !inUse {
		t.Fatalf("active agent through the other spelling: inUse=%v err=%v", inUse, err)
	}
}

// T12: a closed room's worktree whose checkout row is spelled through the other
// link is still reported in use when a live agent works there.
func TestClosedRoomWorktreesComputeInUseAcrossSpellings(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	f := newSymlinkFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at='2026-01-01T00:00:00Z' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,'main','aimebu/task','.aimebu/worktrees/task','ready',?,?)`, room.ID, timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		VALUES (?,?,?,'ready',?)`, room.ID, "mch_wake", f.realCheckout, timestamp()); err != nil {
		t.Fatal(err)
	}
	// The agent works in the same folder spelled through the link.
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_wake'`, f.aliasCheckout); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	items, err := s.ClosedRoomWorktrees(ctx, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var found *RoomWorktreeInstance
	for i := range items {
		if items[i].RoomID == room.ID {
			found = &items[i]
		}
	}
	if found == nil {
		t.Fatalf("the closed room's worktree was not listed: %+v", items)
	}
	if !found.InUse {
		t.Fatalf("a worktree with a live agent at the other spelling read as idle: %+v", found)
	}
}
