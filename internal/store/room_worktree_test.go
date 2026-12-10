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
