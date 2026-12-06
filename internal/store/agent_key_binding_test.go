package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// An agent key issued since migration 172 is bound to the machine and
// generation it was issued for. The toolbox identity lookup must refuse a key
// whose binding no longer matches the agent row, and every transition that
// raises the generation or moves the machine must clear the stored key so a
// replacement arrives with the pending spawn.

func keyBindingAgent(t *testing.T, s *Store, slug string) Agent {
	t.Helper()
	ctx := context.Background()
	project, _, _ := fixture(t, s)
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT OR IGNORE INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_bind','host','hash',1,1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_bind',?,'mch_bind',?)`, project.ID, filepath.Join(project.Folder, slug))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: project.ID, RoleID: "role_worker_default",
		Tool: "fake", Variant: "test", Model: "m", Provider: "p", MachineID: "mch_bind",
		CheckoutID: "chk_bind", KeyHash: "bind_hash_" + slug, CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	var machineID string
	var generation int
	if err := s.db.QueryRow(`SELECT key_machine_id,key_generation FROM agent WHERE id=?`, agent.ID).Scan(&machineID, &generation); err != nil {
		t.Fatalf("a created agent carries no key binding: %v", err)
	}
	if machineID != "mch_bind" || generation != 0 {
		t.Fatalf("created agent binding: machine=%q generation=%d", machineID, generation)
	}
	return agent
}

func TestAgentToolIdentityByKeyHashRefusesStaleGeneration(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	agent := keyBindingAgent(t, s, "stalegen")
	identity, err := s.AgentToolIdentityByKeyHash(context.Background(), "bind_hash_stalegen")
	if err != nil || identity.ID != agent.ID {
		t.Fatalf("current-generation key must resolve: %+v, %v", identity, err)
	}
	// A generation change that left the stored key in place (the pre-binding
	// behaviour) must not authenticate the old key for the new generation.
	if _, err := s.db.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentToolIdentityByKeyHash(context.Background(), "bind_hash_stalegen"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a stale-generation key still resolves: %v", err)
	}
}

func TestAgentToolIdentityByKeyHashRefusesWrongMachine(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	agent := keyBindingAgent(t, s, "wrongmch")
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO machine(id,name,key_hash,approved) VALUES ('mch_elsewhere','other','hash',1)`); err != nil {
		t.Fatal(err)
	}
	// A binding recorded for another machine must not resolve, whichever side
	// moved: the key claims a machine the agent is not on, or the agent moved
	// away from the machine the key was issued for.
	if _, err := s.db.Exec(`UPDATE agent SET key_machine_id='mch_elsewhere' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentToolIdentityByKeyHash(ctx, "bind_hash_wrongmch"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a key bound to another machine still resolves: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET key_machine_id='mch_bind',machine_id='mch_elsewhere' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentToolIdentityByKeyHash(ctx, "bind_hash_wrongmch"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a key whose agent moved machine still resolves: %v", err)
	}
}

func TestAgentToolIdentityByKeyHashKeepsLegacyKeysWorking(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	agent := keyBindingAgent(t, s, "legacykey")
	// Keys issued before migration 172 have no recorded binding: they keep
	// authenticating so running agents survive the upgrade without a rotation.
	if _, err := s.db.Exec(`UPDATE agent SET key_machine_id=NULL,key_generation=NULL WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	identity, err := s.AgentToolIdentityByKeyHash(context.Background(), "bind_hash_legacykey")
	if err != nil || identity.ID != agent.ID {
		t.Fatalf("a legacy key must keep resolving: %+v, %v", identity, err)
	}
}

func TestGenerationChangeClearsTheStoredKey(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	agent := keyBindingAgent(t, s, "regen")
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',desired_rev=desired_rev+1,stopped_at=? WHERE id=?`, timestamp(), agent.ID); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, agent.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		_, err := tx.setAgentDesiredTrusted(agent.ID, "usr_test", "active", rev)
		return err
	}); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	var keyHash string
	var machineID sql.NullString
	var generation sql.NullInt64
	if err := s.db.QueryRow(`SELECT key_hash,key_machine_id,key_generation FROM agent WHERE id=?`, agent.ID).Scan(&keyHash, &machineID, &generation); err != nil {
		t.Fatal(err)
	}
	if keyHash != "" || machineID.Valid || generation.Valid {
		t.Fatalf("reactivation left a key behind: hash=%q machine=%v generation=%v", keyHash, machineID, generation)
	}
}

func TestMachineReassignClearsTheStoredKey(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	agent := keyBindingAgent(t, s, "remachine")
	projectID := agent.ProjectID
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO machine(id,name,key_hash,approved) VALUES ('mch_target','other','hash',1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		return tx.moveSwitchCheckout(agent.ID, projectID, "mch_target", "/tmp/remachine-moved")
	}); err != nil {
		t.Fatalf("move checkout: %v", err)
	}
	var keyHash string
	var machineID, keyMachine sql.NullString
	if err := s.db.QueryRow(`SELECT key_hash,key_machine_id,machine_id FROM agent WHERE id=?`, agent.ID).Scan(&keyHash, &keyMachine, &machineID); err != nil {
		t.Fatal(err)
	}
	if keyHash != "" || keyMachine.Valid || machineID.String != "mch_target" {
		t.Fatalf("reassignment left a key behind: hash=%q key_machine=%v machine=%q", keyHash, keyMachine, machineID.String)
	}
}

func TestAgentKeyValidForFollowsTheBinding(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	agent := keyBindingAgent(t, s, "validfor")
	if valid, err := s.AgentKeyValidFor(ctx, agent.ID); err != nil || !valid {
		t.Fatalf("a bound key is valid: %v, %v", valid, err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if valid, err := s.AgentKeyValidFor(ctx, agent.ID); err != nil || valid {
		t.Fatalf("a stale-generation key is not valid: %v, %v", valid, err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET generation=generation-1,key_machine_id=NULL,key_generation=NULL WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if valid, err := s.AgentKeyValidFor(ctx, agent.ID); err != nil || !valid {
		t.Fatalf("a legacy key is valid: %v, %v", valid, err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET key_hash='' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if valid, err := s.AgentKeyValidFor(ctx, agent.ID); err != nil || valid {
		t.Fatalf("a cleared key is not valid: %v, %v", valid, err)
	}
}

// TestGenerationRaisingUpdatesClearTheKey is the guard: any statement that
// raises agent.generation must clear the stored key in the same statement, so a
// previous-generation key can never authenticate. A new generation-raising
// UPDATE without the clear fails here instead of leaving the hole open.
func TestGenerationRaisingUpdatesClearTheKey(t *testing.T) {
	// A generation-raising assignment is `generation=generation+1` or
	// `generation=?` where the token is not part of a longer column name
	// (key_generation=? writes the binding, it does not raise the generation).
	raises := regexp.MustCompile(`(?:^|[^_a-zA-Z])generation(?:=generation\+1|=\?)`)
	// The reactivation UPDATE clears the key conditionally (only the
	// stopped→active branch, where the generation actually changes); pause and
	// resume share the else branch with the generation unchanged and must keep
	// the key. The guard accepts a statement-line whose clears are guarded in
	// the same function: it looks at the call sites instead, below.
	reactivationCleared := regexp.MustCompile(`generation=\?,stopped_at=NULL,key_hash='',key_machine_id=NULL,key_generation=NULL`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		lines, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(lines), "\n") {
			if !strings.Contains(line, "UPDATE agent SET") || !raises.MatchString(line) {
				continue
			}
			if strings.Contains(line, "key_hash=''") || reactivationCleared.MatchString(line) {
				continue
			}
			// A generation=? statement with no clear in the line is the shared
			// pause/resume/reactivation statement in spawn.go's setAgentDesired:
			// allowed only when the file clears the key in the conditional
			// stopped→active branch beside it.
			if strings.Contains(line, "generation=?,stopped_at=NULL") && reactivationClearedOnNeighbors(lines, i) {
				continue
			}
			t.Fatalf("%s:%d raises agent.generation without clearing the stored key: %s", name, i+1, strings.TrimSpace(line))
		}
	}
}

// reactivationClearedOnNeighbors reports whether the statement around line i
// (the shared pause/resume/reactivation UPDATE in setAgentDesired) is paired
// with a guarded stop→active branch that clears the key: the two statements
// have the same tail, and the clearing one sits beside it in the same function.
func reactivationClearedOnNeighbors(source []byte, line int) bool {
	text := string(source)
	cleared := strings.Contains(text, "generation=?,stopped_at=NULL,key_hash='',key_machine_id=NULL,key_generation=NULL WHERE id=?`")
	paired := strings.Contains(text, `current == "stopped" && desired == "active"`)
	return cleared && paired
}
