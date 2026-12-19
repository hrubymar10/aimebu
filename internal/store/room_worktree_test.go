package store

import "testing"

func TestRoomWorktreeInUseWhileAnyAgentUsesTheCheckout(t *testing.T) {
	t.Parallel()
	s, _, room, agent, other := wakeFixture(t)
	ctx := t.Context()
	path := "/tmp/wake/.aimebu/worktrees/" + room.ID
	if _, err := s.RequestRoomWorktree(ctx, room.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRoomWorktree(ctx, room.ID, agent.MachineID, path, "main", "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id=?`, path, agent.CheckoutID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=NULL WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if inUse, err := s.RoomWorktreeInUse(ctx, agent.MachineID, path); err != nil || !inUse {
		t.Fatalf("active checkout in use=%v err=%v", inUse, err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if inUse, err := s.RoomWorktreeInUse(ctx, agent.MachineID, path); err != nil || inUse {
		t.Fatalf("stopped checkout in use=%v err=%v", inUse, err)
	}
}

// The close sweep's cursor is a (room, machine) pair: a room with ready instances on several machines must have every one of them offered
// within one rotation, not only the machine the room-id cursor happens to land on. With the rooms A (machines m1, m2) and B, all ready,
// and a limit of one, the rotation offers A/m1, A/m2 and B/m1 within a few passes; a room-id cursor ping-pongs between A/m1 and B/m1 and
// starves A/m2 for ever.
func TestClosedRoomWorktreesRotateOverEveryMachineOfARoom(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := t.Context()
	project, err := s.CreateProject(ctx, Project{Name: "sweep", Folder: "/tmp/sweep"})
	if err != nil {
		t.Fatal(err)
	}
	roomA, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "two machines", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	roomB, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "one machine", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_sweep_1','one','hash',1,0)`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_sweep_2','two','hash',1,0)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, seed := range []struct{ room, machine string }{
		{roomA.ID, "mch_sweep_1"}, {roomA.ID, "mch_sweep_2"}, {roomB.ID, "mch_sweep_1"},
	} {
		if _, err := s.RequestRoomWorktree(ctx, seed.room, "main"); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordRoomWorktree(ctx, seed.room, seed.machine, "/tmp/sweep/.aimebu/worktrees/"+seed.room, "main", "base", "ready", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	// Both rooms are closed only after their worktrees are ready: a worktree is requested while the room is open.
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id IN (?,?)`, roomA.ID, roomB.ID); err != nil {
		t.Fatal(err)
	}
	afterRoom, afterMachine := "", ""
	offered := map[string]int{}
	for pass := 0; pass < 6; pass++ {
		items, err := s.ClosedRoomWorktrees(ctx, afterRoom, afterMachine, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 {
			t.Fatalf("pass %d offered %d items, want 1", pass, len(items))
		}
		offered[items[0].RoomID+"\x00"+items[0].MachineID]++
		afterRoom, afterMachine = items[0].RoomID, items[0].MachineID
	}
	for _, want := range []struct{ room, machine string }{
		{roomA.ID, "mch_sweep_1"}, {roomA.ID, "mch_sweep_2"}, {roomB.ID, "mch_sweep_1"},
	} {
		if offered[want.room+"\x00"+want.machine] == 0 {
			t.Fatalf("machine %s of room %s was never offered in six passes; offered=%v", want.machine, want.room, offered)
		}
	}
}

// A queued or running command whose working directory sits inside a closed room's worktree holds it, relative or absolute, and
// the hold ends when the command does: the sweep's pre-filter must say so, the last-look guard stays the authority.
func TestClosedRoomWorktreesMarkAQueuedOrRunningCommandInUse(t *testing.T) {
	t.Parallel()
	s, project, room, agent, other := wakeFixture(t)
	ctx := t.Context()
	path := "/tmp/wake/.aimebu/worktrees/" + room.ID
	if _, err := s.RequestRoomWorktree(ctx, room.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRoomWorktree(ctx, room.ID, agent.MachineID, path, "main", "base", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id IN (?,?)`, agent.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	// The fake runner shares the fixture's checkout chk_wake (/tmp/wake on mch_wake): a second checkout row with the
	// same (project, machine, path) triple would trip the unique index, and the relative cwds resolve against /tmp/wake.
	if _, err := s.db.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,desired,observed)
		VALUES ('agt_cmd','cmdrunner',?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake','mch_wake','chk_wake','key','owner','t','stopped','stopped')`, project.ID); err != nil {
		t.Fatal(err)
	}
	seedJob := func(cwd string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
			VALUES ('job_cmd','agt_cmd',1,'mch_wake',?,?,'sleep 1',?,60,'queued',?)`, project.ID, room.ID, cwd, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool, why string) {
		t.Helper()
		items, err := s.ClosedRoomWorktrees(ctx, "", "", 10)
		if err != nil || len(items) != 1 {
			t.Fatalf("%s: items=%d err=%v", why, len(items), err)
		}
		if items[0].InUse != want {
			t.Fatalf("%s: in use=%v, want %v", why, items[0].InUse, want)
		}
	}
	seedJob(".aimebu/worktrees/" + room.ID)
	check(true, "a queued command with a nested relative cwd")
	if _, err := s.db.Exec(`UPDATE command_job SET state='running' WHERE id='job_cmd'`); err != nil {
		t.Fatal(err)
	}
	check(true, "a running command with a nested relative cwd")
	if _, err := s.db.Exec(`UPDATE command_job SET state='done' WHERE id='job_cmd'`); err != nil {
		t.Fatal(err)
	}
	check(false, "the command ended")
	if _, err := s.db.Exec(`DELETE FROM command_job WHERE id='job_cmd'`); err != nil {
		t.Fatal(err)
	}
	seedJob(path)
	check(true, "a queued command with an absolute cwd inside")
	if _, err := s.db.Exec(`DELETE FROM command_job WHERE id='job_cmd'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('job_cmd','agt_cmd',1,'mch_wake',?,?,'sleep 1',?,60,'queued',?)`, project.ID, room.ID, "/tmp/wake/other", timestamp()); err != nil {
		t.Fatal(err)
	}
	check(false, "a command outside the worktree does not hold it")
}

// A retry after a failed opt-in that never recorded a base fills the requested base in, and a later differing base then
// conflicts like any other; a row that already carries an explicit base is untouched by an empty-base retry.
func TestRequestRoomWorktreeFillsAnEmptyBaseOnRetry(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := t.Context()
	if _, err := s.RequestRoomWorktree(ctx, room.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRoomWorktree(ctx, room.ID, agent.MachineID, "/tmp/wake/tree", "", "", "failed", "no commits yet", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestRoomWorktree(ctx, room.ID, "release"); err != nil {
		t.Fatalf("retry with a base: %v", err)
	}
	var base string
	if err := s.db.QueryRow(`SELECT base_ref FROM room_worktree WHERE room_id=?`, room.ID).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != "release" {
		t.Fatalf("the retry left base_ref=%q", base)
	}
	if _, err := s.RequestRoomWorktree(ctx, room.ID, "other"); err == nil {
		t.Fatal("a later differing base must conflict")
	}
	if err := s.db.QueryRow(`SELECT base_ref FROM room_worktree WHERE room_id=?`, room.ID).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != "release" {
		t.Fatalf("the conflict changed base_ref: %q", base)
	}
	// A ready row with an explicit base is untouched by an empty-base retry.
	explicit, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "explicit base", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestRoomWorktree(ctx, explicit.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRoomWorktree(ctx, explicit.ID, agent.MachineID, "/tmp/wake/explicit", "main", "abc", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestRoomWorktree(ctx, explicit.ID, ""); err != nil {
		t.Fatalf("empty-base retry on an explicit row: %v", err)
	}
	if err := s.db.QueryRow(`SELECT base_ref FROM room_worktree WHERE room_id=?`, explicit.ID).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != "main" {
		t.Fatalf("the empty-base retry changed an explicit base: %q", base)
	}
}
