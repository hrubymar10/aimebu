package store

import "testing"

func TestWorktreeGuardChecksOwnershipAndActiveWork(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	ctx := t.Context()
	target := "/srv/project/.aimebu/worktrees/orphan"
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path='/srv/project' WHERE id='chk_wake'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',home_room_id=NULL WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at='2026-01-01T00:00:00Z' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	// A parent checkout (the project root) does not own an orphan worktree nested under it.
	if inUse, owned, err := s.WorktreeGuard(ctx, "mch_wake", target, ""); err != nil || inUse || owned {
		t.Fatalf("nested orphan parent: inUse=%v owned=%v err=%v", inUse, owned, err)
	}
	// A stopped agent's checkout at the target still owns it.
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_wake'`, target); err != nil {
		t.Fatal(err)
	}
	if inUse, owned, err := s.WorktreeGuard(ctx, "mch_wake", target, ""); err != nil || inUse || !owned {
		t.Fatalf("stopped checkout: inUse=%v owned=%v err=%v", inUse, owned, err)
	}
	ownedPaths, err := s.OwnedWorktreePaths(ctx, "mch_wake", project.ID)
	if err != nil || !ownedPaths[target] {
		t.Fatalf("owned paths=%v err=%v", ownedPaths, err)
	}
	// The same record is not a conflict for its own room's preserved reclaim, but is for another room.
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, room.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	if inUse, owned, err := s.WorktreeGuard(ctx, "mch_wake", target, room.ID); err != nil || inUse || owned {
		t.Fatalf("allowed room: inUse=%v owned=%v err=%v", inUse, owned, err)
	}
	if _, owned, err := s.WorktreeGuard(ctx, "mch_wake", target, "room_other"); err != nil || !owned {
		t.Fatalf("other room: owned=%v err=%v", owned, err)
	}
	// An active agent checkout at the target is in use.
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=NULL WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	if inUse, owned, err := s.WorktreeGuard(ctx, "mch_wake", target, ""); err != nil || !inUse || !owned {
		t.Fatalf("active checkout: inUse=%v owned=%v err=%v", inUse, owned, err)
	}
	// A stopped agent with a running command whose relative cwd lands inside the target is in use.
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path='/srv/project' WHERE id='chk_wake'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('cmd_guard',?,0,'mch_wake',?,?,'make','.aimebu/worktrees/orphan/target',600,'running',?)`, one.ID, project.ID, room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if inUse, owned, err := s.WorktreeGuard(ctx, "mch_wake", target, ""); err != nil || !inUse || owned {
		t.Fatalf("running command cwd: inUse=%v owned=%v err=%v", inUse, owned, err)
	}
	if _, err := s.db.Exec(`UPDATE command_job SET cwd=? WHERE id='cmd_guard'`, target+"/target"); err != nil {
		t.Fatal(err)
	}
	if inUse, _, err := s.WorktreeGuard(ctx, "mch_wake", target, ""); err != nil || !inUse {
		t.Fatalf("absolute command cwd: inUse=%v err=%v", inUse, err)
	}
	if _, err := s.db.Exec(`UPDATE command_job SET state='done' WHERE id='cmd_guard'`); err != nil {
		t.Fatal(err)
	}
	if inUse, _, err := s.WorktreeGuard(ctx, "mch_wake", target, ""); err != nil || inUse {
		t.Fatalf("finished command still in use=%v err=%v", inUse, err)
	}
}
