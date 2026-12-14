package server

import (
	"context"
	"errors"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// customProviderAgentFixture makes a project, room and OpenCode agent on a custom provider, ready for a Dispatch call.
func customProviderAgentFixture(t *testing.T) (*fixture, context.Context, string, string, string) {
	t.Helper()
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	harness := f.harness(t, "opencode", "native")
	provider := store.HarnessProvider{ID: "corp-llm"}
	if err := f.db.ReplaceHarnessProvidersIfRev(ctx, "owner", f.machineID, harness.ID, []store.HarnessProvider{provider}, "", false); err != nil {
		t.Fatal(err)
	}
	if err := f.db.ReplaceHarnessModels(ctx, "owner", f.machineID, harness.ID, []store.HarnessModel{{Slug: "corp-llm/fast", Label: "Fast", Default: true}}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,spawn_defaults_json) VALUES ('role_prov','worker','Worker','worker','worker',COALESCE((SELECT spawn_defaults_json FROM role WHERE role_key='worker'),'[]'))`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_prov',?,?,?)`, f.project.ID, f.machineID, t.TempDir())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := f.db.CreateAgent(ctx, store.Agent{Slug: "provided", ProjectID: f.project.ID, RoleID: "role_prov", Tool: "opencode", Variant: "native", LauncherID: harness.ID,
		Model: "corp-llm/fast", Provider: "corp-llm", MachineID: f.machineID, CheckoutID: "chk_prov", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(ctx, f.room.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_prov',?,0,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := f.db.MachineByID(ctx, f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	return f, ctx, agent.ID, stored.KeyHash, harness.ID
}

// A supervisor that says supports_providers but not supports_provider_ids would treat the id-only provider document as complete and start
// OpenCode without the endpoint. The delivery is refused and the dispatcher holds the agent until a supervisor that knows provider ids
// connects.
func TestProviderDeliveryToASupervisorWithoutProviderIDsIsRefused(t *testing.T) {
	t.Parallel()
	f, ctx, agentID, keyHash, harnessID := customProviderAgentFixture(t)
	machine := &machineConn{id: f.machineID, keyHash: keyHash, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{agentID: 0},
		supportsLaunchPath: true, supportsSessionFork: true, supportsLaunchers: true, supportsProviders: true}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	if err := f.srv.Dispatch(ctx, protocol.Delivery{AgentID: agentID, Generation: 0, TurnID: "turn_never", Mode: adapter.ModeNormal,
		Agent:     adapter.AgentSpec{Tool: "opencode", Variant: "native", LauncherID: harnessID, Model: "corp-llm/fast"},
		Providers: []adapter.CustomProvider{{ID: "corp-llm"}}}); !errors.Is(err, ErrSupervisorUpdateNeeded) {
		t.Fatalf("a delivery with providers to a supervisor that does not know provider ids: %v", err)
	}
	response := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "@provided please work"}, true)
	if response.StatusCode != 201 {
		t.Fatalf("post status=%d", response.StatusCode)
	}
	response.Body.Close()
	dispatcher := NewDispatcher(f.srv)
	for i := 0; i < 3; i++ {
		if count, err := dispatcher.Pass(ctx); err != nil || count != 0 {
			t.Fatalf("pass %d dispatched %d: %v", i, count, err)
		}
	}
	if len(machine.sendQueue) != 0 {
		t.Fatalf("a supervisor without provider ids was sent %d frame(s)", len(machine.sendQueue))
	}
}
