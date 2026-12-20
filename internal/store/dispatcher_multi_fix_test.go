package store

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"
)

func legacyTitleOnlyRoutingRoom(t *testing.T, s *Store, f dispatcherTrackFixture, owner string) string {
	t.Helper()
	ctx := context.Background()
	legacy, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "legacy desk", Purpose: RoomPurposeTask, CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	if owner == "" {
		if _, err := s.db.Exec(`UPDATE room SET title='routing-legacy', team_flow_room_key='', restricted=1, purpose='general', assigner_agent_id=NULL WHERE id=?`, legacy.ID); err != nil {
			t.Fatal(err)
		}
	} else {
		if _, err := s.db.Exec(`UPDATE room SET title='routing-legacy', team_flow_room_key='', restricted=1, purpose='general', assigner_agent_id=? WHERE id=?`, owner, legacy.ID); err != nil {
			t.Fatal(err)
		}
	}
	return legacy.ID
}

func reopenAfterLegacyRoutingKeyMigration(t *testing.T, s *Store, path string) *Store {
	t.Helper()
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version>=214`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	return reopened
}

func routingKeyOfRoom(t *testing.T, s *Store, roomID string) string {
	t.Helper()
	var key string
	if err := s.db.QueryRow(`SELECT COALESCE(team_flow_room_key,'') FROM room WHERE id=?`, roomID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestDispatcherMultiLegacyTitleOnlyRoutingRoom(t *testing.T) {
	t.Parallel()

	t.Run("duplicate create refused", func(t *testing.T) {
		t.Parallel()
		s, path := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		legacy := legacyTitleOnlyRoutingRoom(t, s, f, f.dispB)
		s = reopenAfterLegacyRoutingKeyMigration(t, s, path)
		if got := routingKeyOfRoom(t, s, legacy); got != "routing-legacy" {
			t.Fatalf("legacy routing key after migration = %q, want routing-legacy", got)
		}
		ctx := context.Background()
		if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-legacy", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser}); !errors.Is(err, ErrRoutingRoomExists) {
			t.Fatalf("duplicate title-only routing room err = %v, want ErrRoutingRoomExists", err)
		}
		if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "named desk", TeamFlowRoomKey: "routing-legacy", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser}); !errors.Is(err, ErrRoutingRoomExists) {
			t.Fatalf("duplicate keyed routing room err = %v, want ErrRoutingRoomExists", err)
		}
	})

	t.Run("flow migration does not add leader", func(t *testing.T) {
		t.Parallel()
		s, path := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		ctx := context.Background()
		legacy := legacyTitleOnlyRoutingRoom(t, s, f, f.dispB)
		s = reopenAfterLegacyRoutingKeyMigration(t, s, path)
		if got := routingKeyOfRoom(t, s, legacy); got != "routing-legacy" {
			t.Fatalf("legacy routing key after migration = %q, want routing-legacy", got)
		}
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?, 'agent', ?, ?)`, legacy, f.workerB, timestamp()); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error { return tx.flowMigrationJoinTaskRooms(f.projectID, f.workerB, f.lead) }); err != nil {
			t.Fatal(err)
		}
		var inLegacy int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, legacy, f.lead).Scan(&inLegacy); err != nil || inLegacy != 0 {
			t.Fatalf("flow migration leader in legacy title-only routing room = %d, %v; want 0", inLegacy, err)
		}
	})

	t.Run("unowned legacy routing room is claimed", func(t *testing.T) {
		t.Parallel()
		s, path := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		ctx := context.Background()
		legacy := legacyTitleOnlyRoutingRoom(t, s, f, "")
		s = reopenAfterLegacyRoutingKeyMigration(t, s, path)
		if got := routingKeyOfRoom(t, s, legacy); got != "routing-legacy" {
			t.Fatalf("legacy routing key after migration = %q, want routing-legacy", got)
		}
		if err := s.AddMember(ctx, legacy, "agent", f.dispA); err != nil {
			t.Fatalf("dispatcher adding to unowned legacy routing room: %v", err)
		}
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, legacy).Scan(&owner); err != nil || owner != f.dispA {
			t.Fatalf("claimed legacy routing owner = %q, %v; want %s", owner, err, f.dispA)
		}
	})

	t.Run("sole dispatcher ensured for unowned legacy routing room", func(t *testing.T) {
		t.Parallel()
		s, path := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		ctx := context.Background()
		legacy := legacyTitleOnlyRoutingRoom(t, s, f, "")
		if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispA); err != nil {
			t.Fatal(err)
		}
		s = reopenAfterLegacyRoutingKeyMigration(t, s, path)
		if got := routingKeyOfRoom(t, s, legacy); got != "routing-legacy" {
			t.Fatalf("legacy routing key after migration = %q, want routing-legacy", got)
		}
		if err := s.Tx(ctx, func(tx *Tx) error { return tx.ensureRoutingRoomOwnerFor(f.projectID, legacy) }); err != nil {
			t.Fatal(err)
		}
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, legacy).Scan(&owner); err != nil || owner != f.dispB {
			t.Fatalf("ensured legacy routing owner = %q, %v; want %s", owner, err, f.dispB)
		}
	})

	t.Run("pair close requested room keeps history and refuses resume", func(t *testing.T) {
		t.Parallel()
		s, path := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		ctx := context.Background()
		legacy := legacyTitleOnlyRoutingRoom(t, s, f, f.dispB)
		if _, err := s.InsertMessage(ctx, Message{RoomID: legacy, AuthorKind: "system", AuthorID: "system", Body: "legacy routing history"}); err != nil {
			t.Fatal(err)
		}
		s = reopenAfterLegacyRoutingKeyMigration(t, s, path)
		if got := routingKeyOfRoom(t, s, legacy); got != "routing-legacy" {
			t.Fatalf("legacy routing key after migration = %q, want routing-legacy", got)
		}
		closed, err := s.CloseDispatcherPairForRoom(ctx, legacy, f.lead, roomRev(t, s, legacy))
		if err != nil {
			t.Fatal(err)
		}
		if closed.RoutingRoomID != legacy || closed.Room.ID != legacy || closed.Room.Lifecycle != "closed" {
			t.Fatalf("pair close legacy result = %+v; want requested room %s closed", closed, legacy)
		}
		got, err := s.RoomByID(ctx, legacy)
		if err != nil || got.Lifecycle != "closed" {
			t.Fatalf("legacy routing room after pair close = %+v err=%v; want closed row kept", got, err)
		}
		var history int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body='legacy routing history'`, legacy).Scan(&history); err != nil || history != 1 {
			t.Fatalf("kept legacy routing history = %d, %v; want 1", history, err)
		}
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, legacy).Scan(&owner); err != nil || owner != "" {
			t.Fatalf("closed legacy routing owner = %q, %v; want cleared", owner, err)
		}
		var rev int64
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispB).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		err = s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.setAgentDesired(f.dispB, "user", f.ownerUser, "active", rev, false, false)
			return err
		})
		if !errors.Is(err, ErrTrackClosed) {
			t.Fatalf("resuming dispatcher after legacy pair close = %v, want ErrTrackClosed", err)
		}
	})

	t.Run("closed legacy track refuses resume", func(t *testing.T) {
		t.Parallel()
		s, path := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		ctx := context.Background()
		legacy := legacyTitleOnlyRoutingRoom(t, s, f, "")
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?, 'agent', ?, ?)`, legacy, f.dispB, timestamp()); err != nil {
			t.Fatal(err)
		}
		s = reopenAfterLegacyRoutingKeyMigration(t, s, path)
		if got := routingKeyOfRoom(t, s, legacy); got != "routing-legacy" {
			t.Fatalf("legacy routing key after migration = %q, want routing-legacy", got)
		}
		if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed',closed_at=?,assigner_agent_id=NULL WHERE id=?`, timestamp(), legacy); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=NULL WHERE id=?`, f.routeB); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispB); err != nil {
			t.Fatal(err)
		}
		var rev int64
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispB).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.setAgentDesired(f.dispB, "user", f.ownerUser, "active", rev, false, false)
			return err
		})
		if !errors.Is(err, ErrTrackClosed) {
			t.Fatalf("resuming dispatcher with closed legacy track = %v, want ErrTrackClosed", err)
		}
	})
}

func TestDispatcherMultiExpectsRepliesRefusesPersonSpawnedAndFailedOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ownerSQL string
		args     func(f dispatcherTrackFixture) []any
	}{
		{name: "person spawn", ownerSQL: `UPDATE agent SET assigner_agent_id=NULL WHERE id=?`, args: func(f dispatcherTrackFixture) []any { return []any{f.workerA} }},
		{name: "failed over worker", ownerSQL: `UPDATE agent SET assigner_agent_id=? WHERE id=?`, args: func(f dispatcherTrackFixture) []any { return []any{f.lead, f.workerB} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _ := testStore(t, Options{})
			f := newDispatcherTrackFixture(t, s)
			ctx := context.Background()
			general, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "general", TeamFlowRoomKey: "general", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(tc.ownerSQL, tc.args(f)...); err != nil {
				t.Fatal(err)
			}
			worker := f.workerA
			if tc.name == "failed over worker" {
				worker = f.workerB
			}
			if err := s.AddMember(ctx, general.ID, "agent", f.dispA); err != nil {
				t.Fatal(err)
			}
			if err := s.AddMember(ctx, general.ID, "agent", worker); err != nil {
				t.Fatal(err)
			}
			body := "@workera take this"
			if worker == f.workerB {
				body = "@workerb take this"
			}
			receipt, _ := commitMultiAnswer(t, s, f.dispA, general.ID, multiRaw(general.ID, body, []string{worker}), nil)
			if receipt.Result == "committed" || !strings.Contains(receipt.Error, "not in this dispatcher's track") {
				t.Fatalf("shared-room expects_replies for %s = %+v; want held naming track ownership", tc.name, receipt)
			}
		})
	}
}

func TestMigration214LegacyRoutingRoomKeys(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m214.sqlite"), 213)
	defer db.Close()
	statements := []string{
		`INSERT INTO project(id,name,folder,created_at,team_flow_key) VALUES
			('p_route','route','/tmp/route','2026-01-01T00:00:00Z','leader-dispatcher'),
			('p_combined','combined','/tmp/combined','2026-01-01T00:00:00Z','leader-advisor-dispatcher'),
			('p_base','base','/tmp/base','2026-01-01T00:00:00Z','leader-workers'),
			('p_sys','sys','/tmp/sys','2026-01-01T00:00:00Z','leader-dispatcher')`,
		`UPDATE project SET system=1 WHERE id='p_sys'`,
		`INSERT INTO room(id,project_id,kind,title,depth,team_flow_room_key,purpose,restricted,created_by,created_at,lifecycle) VALUES
			('r_legacy_a','p_route','task','routing-alpha',1,'','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_legacy_b','p_route','task','routing-beta',1,'','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_existing_b','p_route','task','routing-beta',1,'routing-beta','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_legacy_closed','p_route','task','routing-gamma',1,'','general',1,'owner','2026-01-01T00:00:00Z','closed'),
			('r_plain','p_route','task','routing',1,'','task',0,'owner','2026-01-01T00:00:00Z','open'),
			('r_upper','p_route','task','Routing-Zeta',1,'','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_bad','p_route','task','routing-',1,'','task',0,'owner','2026-01-01T00:00:00Z','open'),
			('r_combined','p_combined','task','routing-combined',1,'','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_base','p_base','task','routing-delta',1,'','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_sys','p_sys','task','routing-eps',1,'','general',1,'owner','2026-01-01T00:00:00Z','open')`,
	}
	for i, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var logOutput bytes.Buffer
	oldOutput := log.Writer()
	log.SetOutput(&logOutput)
	err := migrateUpTo(context.Background(), db, 214)
	log.SetOutput(oldOutput)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ id, key string }{
		{"r_legacy_a", "routing-alpha"},
		{"r_legacy_b", ""},
		{"r_existing_b", "routing-beta"},
		{"r_legacy_closed", ""},
		{"r_plain", ""},
		{"r_upper", "routing-zeta"},
		{"r_bad", ""},
		{"r_combined", "routing-combined"},
		{"r_base", ""},
		{"r_sys", ""},
	} {
		var got string
		if err := db.QueryRow(`SELECT COALESCE(team_flow_room_key,'') FROM room WHERE id=?`, want.id).Scan(&got); err != nil || got != want.key {
			t.Fatalf("migration 214 room %s key = %q, %v; want %q", want.id, got, err, want.key)
		}
	}
	for _, want := range []string{
		`migration 214: room r_legacy_b titled "routing-beta" left without routing key routing-beta: the project already uses that key`,
		`migration 214: legacy routing room keys: 3 filled; 1 left over a key conflict`,
	} {
		if !strings.Contains(logOutput.String(), want) {
			t.Fatalf("migration 214 report missing %q in:\n%s", want, logOutput.String())
		}
	}
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version=214`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 214); err != nil {
		t.Fatalf("migration 214 replay: %v", err)
	}
	var afterReplay string
	if err := db.QueryRow(`SELECT COALESCE(team_flow_room_key,'') FROM room WHERE id='r_legacy_a'`).Scan(&afterReplay); err != nil || afterReplay != "routing-alpha" {
		t.Fatalf("replayed legacy key = %q, %v; want routing-alpha", afterReplay, err)
	}
	if err := db.QueryRow(`SELECT COALESCE(team_flow_room_key,'') FROM room WHERE id='r_legacy_b'`).Scan(&afterReplay); err != nil || afterReplay != "" {
		t.Fatalf("replayed conflict key = %q, %v; want empty", afterReplay, err)
	}
}

func TestMigration212FillsLegacyRoutingKeyBeforeOwnership(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m212-legacy.sqlite"), 211)
	defer db.Close()
	statements := []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('m1','host','hash',1,1)`,
		`INSERT INTO project(id,name,folder,created_at,team_flow_key) VALUES ('p1','one','/tmp/p1','2026-01-01T00:00:00Z','leader-dispatcher')`,
		`INSERT INTO settings_project(project_id) VALUES ('p1')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/p1')`,
		`INSERT INTO room(id,project_id,kind,title,depth,team_flow_room_key,purpose,restricted,created_by,created_at) VALUES
			('r_home','p1','home','one',0,'','task',0,'owner','2026-01-01T00:00:00Z'),
			('r_legacy','p1','task','routing-alpha',1,'','general',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_lead','lead','p1',id,'fake','test','test','fake','m1','c1','h1','owner','2026-01-01T00:00:00Z','r_home','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_disp','disp','p1',id,'fake','test','test','fake','m1','c1','h2','agt_lead','2026-01-01T00:00:00Z','r_legacy','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES
			('r_legacy','agent','agt_disp','2026-01-01T00:00:00Z')`,
	}
	for i, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	if err := migrateUpTo(context.Background(), db, 212); err != nil {
		t.Fatal(err)
	}
	var key string
	var owner *string
	if err := db.QueryRow(`SELECT COALESCE(team_flow_room_key,''),assigner_agent_id FROM room WHERE id='r_legacy'`).Scan(&key, &owner); err != nil {
		t.Fatal(err)
	}
	if key != "routing-alpha" {
		t.Fatalf("migration 212 legacy routing key = %q, want routing-alpha", key)
	}
	if owner == nil || *owner != "agt_disp" {
		t.Fatalf("migration 212 legacy routing owner = %v, want agt_disp", owner)
	}
}
