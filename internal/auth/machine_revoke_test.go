package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// Revoking a machine must cut its agents' keys at once: a machine that is gone cannot keep speaking for the agents it ran. The key lookup
// joins an approved, unrevoked machine, and the revocation transaction blanks every agent key on the machine and marks its agents stopped.
func TestRevokedMachineInvalidatesAgentKeys(t *testing.T) {
	service, machineID, _ := testService(t)
	ctx := context.Background()
	project, err := service.Store.CreateProject(ctx, store.Project{Name: "revoked-machine"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Store.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_revoked_machine','worker','Worker','','worker')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path)
			VALUES ('chk_revoked_machine',?,?,?)`, project.ID, machineID, "/tmp/revoked-machine")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := service.Store.CreateAgent(ctx, store.Agent{Slug: "worker", ProjectID: project.ID,
		RoleID: "role_revoked_machine", Tool: "codex", Variant: "native", Model: "test", Provider: "test",
		MachineID: machineID, CheckoutID: "chk_revoked_machine", KeyHash: "pending", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	agentKey, err := service.IssueAgentKey(ctx, agent.ID)
	if err != nil || !strings.HasPrefix(agentKey, "aak_") {
		t.Fatalf("agent key: %q, %v", agentKey, err)
	}
	if err := service.Store.Tx(ctx, func(tx *store.Tx) error {
		room, err := tx.CreateRoom(store.Room{ProjectID: project.ID, Kind: "task", Title: "task", CreatedBy: "owner"})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,'agent',?,?)`, room.ID, agent.ID, "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.VerifyAgentKey(ctx, agent.ID, agentKey); err != nil {
		t.Fatal(err)
	}
	identity, err := service.Store.AgentToolIdentityByKeyHash(ctx, hashToken(agentKey))
	if err != nil || identity.ID != agent.ID {
		t.Fatalf("identity before revoke: %+v, %v", identity, err)
	}
	if err := service.Store.RevokeMachine(ctx, machineID); err != nil {
		t.Fatal(err)
	}
	if err := service.VerifyAgentKey(ctx, agent.ID, agentKey); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("agent key still accepted after its machine was revoked: %v", err)
	}
	if _, err := service.Store.AgentToolIdentityByKeyHash(ctx, hashToken(agentKey)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("agent identity still resolves after its machine was revoked: %v", err)
	}
	card, err := service.Store.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if card.Desired != "stopped" {
		t.Fatalf("agent desired after machine revoke: %q", card.Desired)
	}
	keyHash, revoked, err := service.Store.AgentKeyByID(ctx, agent.ID)
	if err != nil || revoked {
		t.Fatalf("agent key row after machine revoke: %q revoked=%v err=%v", keyHash, revoked, err)
	}
	if keyHash != "" {
		t.Fatalf("agent key hash survived its machine's revocation: %q", keyHash)
	}
}
