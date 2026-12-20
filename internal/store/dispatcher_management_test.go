package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

type dispatcherTrackFixture struct {
	s                      *Store
	ctx                    context.Context
	projectID              string
	homeID                 string
	ownerUser              string
	lead                   string
	dispA, dispB           string
	workerA, workerB       string
	workerAJoin            string
	workerBJoin            string
	workerAStop            string
	workerBStop            string
	leadWorker             string
	roomA, roomB, leadRoom string
	routeA, routeB         string
	checkoutID             string
}

func mustRoleID(t *testing.T, s *Store, key string) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT id FROM role WHERE role_key=? AND project_id IS NULL AND deleted_at IS NULL LIMIT 1`, key).Scan(&id); err != nil {
		t.Fatalf("role %s: %v", key, err)
	}
	return id
}

func newDispatcherTrackFixture(t *testing.T, s *Store) dispatcherTrackFixture {
	t.Helper()
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	// The checkout sits under the project folder so a resume passes the
	// boundary check instead of opening a boundary approval.
	checkout := filepath.Join(project.Folder, "checkout-"+project.ID)
	// One fixture runs per store in a few tests, so the machine row is shared
	// (one host row per database) and the checkout is unique per project.
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_d','host','hash',1,1)`); err != nil {
		t.Fatal(err)
	}
	checkoutID := "chk_" + project.ID
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,'mch_d',?)`, checkoutID, project.ID, checkout); err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, key := range []string{"leader", "dispatcher", "worker"} {
		keys[key] = mustRoleID(t, s, key)
	}
	createAgent := func(slug, roleKey, createdBy, homeID string) string {
		t.Helper()
		card, err := s.CreateAgent(ctx, Agent{
			Slug: slug, ProjectID: project.ID, RoleID: keys[roleKey], Tool: "pi", Variant: "native",
			Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: checkoutID,
			KeyHash: "hash_" + slug, CreatedBy: createdBy,
		})
		if err != nil {
			t.Fatalf("agent %s: %v", slug, err)
		}
		if homeID != "" {
			if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=? WHERE id=?`, homeID, card.ID); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, card.ID); err != nil {
				t.Fatal(err)
			}
		}
		return card.ID
	}
	f := dispatcherTrackFixture{s: s, ctx: ctx, projectID: project.ID, homeID: home.ID, ownerUser: "usr_test", checkoutID: checkoutID}
	f.lead = createAgent("lead", "leader", "usr_test", home.ID)
	f.dispA = createAgent("dispa", "dispatcher", f.lead, home.ID)
	f.dispB = createAgent("dispb", "dispatcher", f.lead, home.ID)
	taskRoom := func(title, createdBy string) string {
		t.Helper()
		room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: title, Purpose: RoomPurposeTask, CreatedBy: createdBy})
		if err != nil {
			t.Fatalf("task room %s: %v", title, err)
		}
		return room.ID
	}
	f.roomA = taskRoom("track a", f.dispA)
	f.roomB = taskRoom("track b", f.dispB)
	f.leadRoom = taskRoom("lead track", f.lead)
	f.routeA = taskRoom("routing-a", f.dispA)
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing-a',restricted=1,purpose='general',assigner_agent_id=? WHERE id=?`, f.dispA, f.routeA); err != nil {
		t.Fatal(err)
	}
	f.routeB = taskRoom("routing-b", f.dispB)
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing-b',restricted=1,purpose='general',assigner_agent_id=? WHERE id=?`, f.dispB, f.routeB); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{f.routeA, f.dispA}, {f.routeB, f.dispB}} {
		if err := s.AddMember(ctx, pair[0], "agent", pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?, 'agent', ?, ?),(?, 'agent', ?, ?)`,
		f.routeA, f.lead, timestamp(), f.routeB, f.lead, timestamp()); err != nil {
		t.Fatal(err)
	}
	seat := func(agentID, roomID string) string {
		t.Helper()
		if err := s.AddMember(ctx, roomID, "agent", agentID); err != nil {
			t.Fatal(err)
		}
		return agentID
	}
	f.workerA = seat(createAgent("workera", "worker", f.dispA, f.roomA), f.roomA)
	f.workerB = seat(createAgent("workerb", "worker", f.dispB, f.roomB), f.roomB)
	f.leadWorker = seat(createAgent("leadworker", "worker", f.lead, f.leadRoom), f.leadRoom)
	f.workerAJoin = createAgent("workera_join", "worker", f.dispA, f.roomA)
	f.workerBJoin = createAgent("workerb_join", "worker", f.dispB, f.roomB)
	f.workerAStop = seat(createAgent("workera_stop", "worker", f.dispA, f.roomA), f.roomA)
	f.workerBStop = seat(createAgent("workerb_stop", "worker", f.dispB, f.roomB), f.roomB)
	// The resume fixtures start stopped in their open home room.
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id IN (?,?,?)`, f.workerAStop, f.workerBStop, f.leadWorker); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestDispatcherTrackSurfaceRefusals(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()

	t.Run("output read", func(t *testing.T) {
		if _, err := s.AuthorizeAgentOutputRead(ctx, f.dispB, f.workerA); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B reading A output = %v, want forbidden", err)
		}
		if _, err := s.AuthorizeAgentOutputRead(ctx, f.dispA, f.workerA); err != nil {
			t.Fatalf("dispatcher A reading its worker output = %v", err)
		}
		if _, err := s.AuthorizeAgentOutputRead(ctx, f.lead, f.workerB); err != nil {
			t.Fatalf("lead reading B output = %v", err)
		}
	})
	t.Run("join existing agent", func(t *testing.T) {
		if _, _, err := s.AddExistingAgentToTaskRoom(ctx, f.dispA, f.roomB, f.workerAJoin); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher A joining into B room = %v, want forbidden", err)
		}
		if _, _, err := s.AddExistingAgentToTaskRoom(ctx, f.dispB, f.roomB, f.workerAJoin); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B joining A worker to B room = %v, want forbidden", err)
		}
		if _, _, err := s.AddExistingAgentToTaskRoom(ctx, f.dispB, f.roomA, f.workerBJoin); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B joining into A room = %v, want forbidden", err)
		}
		if _, joined, err := s.AddExistingAgentToTaskRoom(ctx, f.dispA, f.roomA, f.workerAJoin); err != nil || !joined {
			t.Fatalf("dispatcher A joining own worker to own room joined=%v err=%v", joined, err)
		}
	})
	t.Run("stop", func(t *testing.T) {
		if err := s.Tx(ctx, func(tx *Tx) error { return tx.AuthorizeAgentStopAsTool(f.workerA, f.dispB) }); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B stopping A worker = %v, want forbidden", err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error { return tx.AuthorizeAgentStopAsTool(f.workerA, f.dispA) }); err != nil {
			t.Fatalf("dispatcher A stopping own worker = %v", err)
		}
	})
	t.Run("resume", func(t *testing.T) {
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, _, err := tx.ResumeAgentAsTool(f.workerAStop, f.dispB, "continue")
			return err
		}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B resuming A worker = %v, want forbidden", err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, _, err := tx.ResumeAgentAsTool(f.workerAStop, f.dispA, "continue")
			return err
		}); err != nil {
			t.Fatalf("dispatcher A resuming own worker = %v", err)
		}
	})
	t.Run("compact", func(t *testing.T) {
		var rev int64
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.workerA).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at,native_session_started_at) VALUES ('ses_compact',?,0,'fresh_with_history',?,?)`, f.workerA, timestamp(), timestamp()); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.RequestAgentCompact(f.workerA, f.dispB, rev, true)
			return err
		}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B compacting A worker = %v, want forbidden", err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.RequestAgentCompact(f.workerA, f.dispA, rev, true)
			return err
		}); err != nil {
			t.Fatalf("dispatcher A compacting own worker = %v", err)
		}
	})
	t.Run("agent dm", func(t *testing.T) {
		dm := func(caller, target string) error {
			return s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.DMAgentAsTool(caller, target, "hello", true)
				return err
			})
		}
		if err := dm(f.workerA, f.dispB); !errors.Is(err, ErrForbidden) {
			t.Fatalf("worker A messaging dispatcher B = %v, want forbidden", err)
		}
		if err := dm(f.dispB, f.workerA); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B messaging A worker = %v, want forbidden", err)
		}
		if err := dm(f.workerB, f.dispA); !errors.Is(err, ErrForbidden) {
			t.Fatalf("worker B messaging dispatcher A = %v, want forbidden", err)
		}
		if err := dm(f.workerA, f.dispA); err != nil {
			t.Fatalf("worker A messaging own dispatcher = %v", err)
		}
		if err := dm(f.workerA, f.lead); err != nil {
			t.Fatalf("worker A messaging lead = %v", err)
		}
	})
	t.Run("create and close rooms", func(t *testing.T) {
		room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "created by A", CreatedBy: f.dispA})
		if err != nil {
			t.Fatal(err)
		}
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, room.ID).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		if owner != f.dispA {
			t.Fatalf("created room owner=%q, want dispatcher A", owner)
		}
		if _, _, err := s.BeginRoomClose(ctx, f.routeA, f.dispB, 0, false); !errors.Is(err, ErrForbidden) {
			t.Fatalf("dispatcher B closing A routing room = %v, want forbidden", err)
		}
		if _, _, err := s.BeginRoomClose(ctx, f.routeA, f.dispA, 0, false); err != nil {
			t.Fatalf("dispatcher A closing own routing room = %v", err)
		}
	})
	t.Run("auto join keeps routing rooms to their owner", func(t *testing.T) {
		roomC, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-c", Purpose: RoomPurposeTask, CreatedBy: f.dispA})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing-c',restricted=1,purpose='general' WHERE id=?`, roomC.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, roomC.ID, "agent", f.dispA); err != nil {
			t.Fatal(err)
		}
		if joined, err := s.AgentInRoom(ctx, f.dispA, roomC.ID); err != nil || !joined {
			t.Fatalf("dispatcher A in own routing room=%v,%v", joined, err)
		}
		if err := s.AddMember(ctx, f.roomB, "agent", f.dispB); err != nil {
			t.Fatal(err)
		}
		if joined, err := s.AgentInRoom(ctx, f.dispB, roomC.ID); err != nil || joined {
			t.Fatalf("dispatcher B auto-joined A routing room=%v,%v", joined, err)
		}
	})
	t.Run("routing membership isolation", func(t *testing.T) {
		for _, tc := range []struct {
			agent string
			room  string
			want  bool
		}{
			{f.dispA, f.routeA, true},
			{f.dispB, f.routeA, false},
			{f.dispB, f.routeB, true},
			{f.dispA, f.routeB, false},
			{f.lead, f.routeA, true},
			{f.lead, f.routeB, true},
		} {
			joined, err := s.AgentInRoom(ctx, tc.agent, tc.room)
			if err != nil || joined != tc.want {
				t.Fatalf("AgentInRoom(%s,%s)=%v,%v want %v", tc.agent, tc.room, joined, err, tc.want)
			}
		}
	})
}
