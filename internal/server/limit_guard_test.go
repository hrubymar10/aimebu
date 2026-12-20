package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/quota"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func guardRequest(t *testing.T, f *fixture, method, path string, body any) (int, string) {
	t.Helper()
	resp := f.request(method, path, body, method != "GET")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

func TestLimitGuardStatusIsOwnerOnlyAndHasNoSaveRoute(t *testing.T) {
	f, _, _ := quotaEnv(t)
	if code, _ := guardRequest(t, f, "GET", "/api/limit-guard", nil); code != 503 {
		t.Fatalf("before start: %d", code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runner := f.srv.StartQuotaSwitcher(ctx)
	if runner == nil {
		cancel()
		t.Fatal("StartQuotaSwitcher built nothing")
	}
	defer stopQuotaSwitcher(t, cancel, runner, f.srv.limitGuard())
	code, raw := guardRequest(t, f, "GET", "/api/limit-guard", nil)
	if code != 200 || !strings.Contains(raw, `"tools"`) || strings.Contains(raw, `"config"`) || strings.Contains(raw, `"saved"`) || strings.Contains(raw, `"soft"`) || strings.Contains(raw, `"hard"`) {
		t.Fatalf("status: %d %s", code, raw)
	}
	if code, _ := guardRequest(t, f, "PUT", "/api/limit-guard/claude", map[string]any{"soft": 90}); code != 405 {
		t.Fatalf("old save route = %d", code)
	}
	anon, err := http.Get(f.http.URL + "/api/limit-guard")
	if err != nil {
		t.Fatal(err)
	}
	anon.Body.Close()
	if anon.StatusCode != 401 {
		t.Fatalf("anonymous = %d", anon.StatusCode)
	}
}

func TestLimitGuardSettingsAreAbsentFromBackup(t *testing.T) {
	f, _, _ := quotaEnv(t)
	if _, has := exportBackup(t, f)["limit_guard"]; has {
		t.Fatal("legacy guard section exported")
	}
}

// An idle agent on the host whose tool the limit guard holds says so on its card (hold: which window, how full, why nothing starts); an agent
// that is working, one on a remote machine (its own login), one that needs a decision, a stopped one and one of another tool do not.
func TestAgentCardsSayWhenTheLimitGuardHoldsTheirNewTurns(t *testing.T) {
	f, _, _ := quotaEnv(t)
	ctx := context.Background()
	src := &quotaFakeSource{}
	guard := quota.NewGuard(f.srv.Store, src, f.srv.Store, quotaEvents{f.srv})
	guard.SetLimits(func(_ context.Context, tool string) (quota.Config, error) {
		if tool == quota.ToolCodex {
			return quota.Config{Profiles: []quota.Limit{{Name: "A", SessionMax: 0, WeeklyMax: 0}}}, nil
		}
		return quota.Config{NewProfileLimit: 95, Profiles: []quota.Limit{{Name: "A", SessionMax: 95, WeeklyMax: 95}}}, nil
	})
	f.srv.guard.Store(guard)
	var remote string
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		machine, err := tx.CreateMachine(store.Machine{Name: "remote", KeyHash: "remote-key", Approved: true})
		remote = machine.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	card := func(id, tool, machine, observed string) store.AgentCard {
		return store.AgentCard{ID: id, Tool: tool, MachineID: machine, Desired: "active", Observed: observed}
	}
	cards := []store.AgentCard{
		card("idle", quota.ToolClaude, f.machineID, "idle"), card("working", quota.ToolClaude, f.machineID, "in_turn"), card("remote", quota.ToolClaude, remote, "idle"),
		card("codex", quota.ToolCodex, f.machineID, "idle"), card("lost", quota.ToolClaude, f.machineID, "lost"),
	}
	stopped := card("stopped", quota.ToolClaude, f.machineID, "stopped")
	stopped.Desired = "stopped"
	blocked := card("blocked", quota.ToolClaude, f.machineID, "idle")
	blocked.RecoveryBlock = true
	cards = append(cards, stopped, blocked)
	if holds := f.srv.agentHolds(ctx, cards); len(holds) != 0 {
		t.Fatalf("holds without a hold on the tool: %+v", holds)
	}
	src.set(quota.Observation{Active: "A", Profiles: []quota.Obs{qobs("A", 96, 10)}, Ready: true})
	guard.Evaluate(ctx)
	holds := f.srv.agentHolds(ctx, cards)
	if len(holds) != 1 || holds["idle"] == nil {
		t.Fatalf("only the idle claude agent on the host is held: %+v", holds)
	}
	hold := holds["idle"]
	if hold.Code != "limit_guard" || hold.Text != "claude session 96%" || !strings.Contains(hold.Detail, "session limit of 95% (96% used)") ||
		!strings.Contains(hold.Detail, "running turn finishes") {
		t.Fatalf("the hold: %+v", hold)
	}
	// Without the guard's own reading the card still says there is a hold, by the reason the store holds it for.
	f.srv.guard.Store(nil)
	if holds := f.srv.agentHolds(ctx, cards); holds["idle"] == nil || holds["idle"].Text != "claude limit" || !strings.Contains(holds["idle"].Detail, "at the usage limit") {
		t.Fatalf("a hold without a guard reading: %+v", holds["idle"])
	}
}
