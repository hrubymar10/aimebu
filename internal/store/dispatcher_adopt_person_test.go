package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// A person-spawned agent has no durable owner and its asks stay with the
// people. The sole-dispatcher adoption that runs when a dispatcher joins a
// room must not adopt it: only agents an agent created follow the track.
func TestSoleDispatcherAdoptionLeavesPersonSpawnedAgentUnowned(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, _, _ := fixture(t, s)
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(project.Folder, "checkout-"+project.ID)
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_d','host','hash',1,1)`); err != nil {
		t.Fatal(err)
	}
	checkoutID := "chk_" + project.ID
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,'mch_d',?)`, checkoutID, project.ID, checkout); err != nil {
		t.Fatal(err)
	}
	createAgent := func(slug, roleKey, createdBy string) string {
		t.Helper()
		card, err := s.CreateAgent(ctx, Agent{
			Slug: slug, ProjectID: project.ID, RoleID: mustRoleID(t, s, roleKey), Tool: "pi", Variant: "native",
			Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: checkoutID,
			KeyHash: "hash_" + slug, CreatedBy: createdBy,
		})
		if err != nil {
			t.Fatalf("agent %s: %v", slug, err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, card.ID); err != nil {
			t.Fatal(err)
		}
		return card.ID
	}
	lead := createAgent("lead", "leader", "usr_test")
	// The person-spawned worker exists before the dispatcher ever joins a room.
	personWorker := createAgent("personmade", "worker", "usr_test")
	disp := createAgent("dispa", "dispatcher", lead)

	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "track a", Purpose: RoomPurposeTask, CreatedBy: disp})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", disp); err != nil {
		t.Fatalf("dispatcher joining its task room: %v", err)
	}

	var owner sql.NullString
	if err := s.db.QueryRow(`SELECT assigner_agent_id FROM agent WHERE id=?`, personWorker).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner.Valid {
		t.Fatalf("person-spawned agent durable owner after adoption = %q, want NULL", owner.String)
	}
	// The agent-spawned worker still follows the sole dispatcher.
	spawnedWorker := createAgent("spawned", "worker", disp)
	if err := s.db.QueryRow(`SELECT assigner_agent_id FROM agent WHERE id=?`, spawnedWorker).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if !owner.Valid || owner.String != disp {
		t.Fatalf("dispatcher-spawned worker owner = %v, want %s", owner, disp)
	}
	// And the person-spawned agent's ask still routes to the people.
	var route managerRoute
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		route, err = tx.workerAskManager(project.ID, room.ID, personWorker)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if route.ID != "" || route.Room != "" {
		t.Fatalf("person-spawned agent ask route = %+v, want people", route)
	}
}
