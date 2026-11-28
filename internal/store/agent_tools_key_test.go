package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// The toolbox key lookup is the gate every agent-tools call passes: it must refuse an agent whose
// project is archived, because an archive that failed to stop an agent would otherwise leave its key
// working after the project went read-only.
func TestAgentToolIdentityByKeyHashRefusesArchivedProject(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, _, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_key_test','host','hash',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_key_test',?,'mch_key_test',?)`, project.ID, filepath.Join(project.Folder, "co")); err != nil {
		t.Fatal(err)
	}
	agent, err := s.CreateAgent(ctx, Agent{Slug: "worker", ProjectID: project.ID, RoleID: "role_worker_default",
		Tool: "fake", Variant: "test", Model: "m", Provider: "p", MachineID: "mch_key_test",
		CheckoutID: "chk_key_test", KeyHash: "keytest_hash", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := s.AgentToolIdentityByKeyHash(ctx, "keytest_hash")
	if err != nil || identity.ID != agent.ID {
		t.Fatalf("identity in a live project: %+v, %v", identity, err)
	}
	if _, err := s.db.Exec(`UPDATE project SET archived_at=? WHERE id=?`, timestamp(), project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentToolIdentityByKeyHash(ctx, "keytest_hash"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("agent key still resolves in an archived project: %v", err)
	}
}
