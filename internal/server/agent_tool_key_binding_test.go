package server

import (
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// An agent key issued since the key-binding migration carries the machine and
// generation it was issued for. The toolbox refuses a key whose binding no
// longer matches the agent row with the same generic unauthorized answer every
// other bad credential gets, and keeps accepting a key with no recorded
// binding (issued before the migration) so running agents survive the upgrade
// without a rotation.

func TestAgentToolboxRefusesStaleGenerationKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	resp := f.toolRequest(t, "/api/agent/rooms", key)
	if resp.StatusCode != 200 {
		t.Fatalf("current-generation key: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// Raise the generation the way a respawn, a context clear or a switch
	// would, leaving the stored key and its recorded binding in place: the
	// binding no longer matches, so the key must stop authenticating.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolRequest(t, "/api/agent/rooms", key)
	if resp.StatusCode != 401 {
		t.Fatalf("stale-generation key: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAgentToolboxRefusesWrongMachineKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET key_machine_id='mch_other_machine' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolRequest(t, "/api/agent/rooms", key)
	if resp.StatusCode != 401 {
		t.Fatalf("key bound to another machine: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAgentToolboxKeepsLegacyKeyWorking(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	// A key issued before the binding existed has no recorded machine or
	// generation: it keeps authenticating until its next issuance or
	// generation change replaces it.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET key_machine_id=NULL,key_generation=NULL WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolRequest(t, "/api/agent/rooms", key)
	if resp.StatusCode != 200 {
		t.Fatalf("legacy key: %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestStopThenReactivateRevokesTheOldKey(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	// The control path authorizes the actor through its project membership;
	// make the fixture's owner an owner of this project too.
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR IGNORE INTO membership(project_id,user_id,role) VALUES (?,?,?)`, agent.ProjectID, owner.ID, "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A reactivation runs a checkout boundary check; point the fixture's
	// checkout at a real folder of the project so it passes.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, filepath.Join(f.project.Folder, "reactivate"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Stop through the store's own control path, then reactivate: the
	// reactivation raises the generation and clears the stored key, so the
	// key the supervisor still held from before the stop must not
	// authenticate afterwards, on the same machine and supervisor instance.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, owner.ID, "stopped", 0)
		return err
	}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.SetAgentDesired(agent.ID, owner.ID, "active", 1)
		return err
	}); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	resp := f.toolRequest(t, "/api/agent/rooms", key)
	if resp.StatusCode != 401 {
		t.Fatalf("old key after stop and reactivation: %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}
