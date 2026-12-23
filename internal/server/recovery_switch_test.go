package server

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func recoverySwitchFixture(t *testing.T) (*fixture, store.AgentCard) {
	t.Helper()
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "recovery-switch-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	f.harness(t, "claude", "native")
	return f, card
}

func recoverySwitchPost(t *testing.T, f *fixture, card store.AgentCard, key string) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "rev": card.DesiredRev})
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+card.ID+"/switch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", key)
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

func TestAgentSwitchAllowsQuotaOnlyHold(t *testing.T) {
	f, card := recoverySwitchFixture(t)
	f.srv.Store.SetToolHold(card.Tool, "approaching the usage limit")
	if status, raw := recoverySwitchPost(t, f, card, "quota-hold-switch"); status != 202 {
		t.Fatalf("quota-only hold refused switch: %d %+v", status, raw)
	}
}

func TestAgentSwitchRefusesGenuineRecoveryUntilResolved(t *testing.T) {
	f, card := recoverySwitchFixture(t)
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,created_at) VALUES ('inb_switch_recovery',?,?,?,'agent',?,'recovery','2026-01-01T00:00:00.000000000Z')`,
			f.project.ID, f.room.ID, card.ID, card.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, card.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, raw := recoverySwitchPost(t, f, card, "recovery-blocked-switch"); status != 409 || raw["error"] != "invalid_transition" {
		t.Fatalf("open recovery switch: %d %+v", status, raw)
	}
	err = f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved' WHERE id='inb_switch_recovery'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET recovery_block=0 WHERE id=?`, card.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, raw := recoverySwitchPost(t, f, card, "recovery-resolved-switch"); status != 202 {
		t.Fatalf("switch after recovery resolved: %d %+v", status, raw)
	}
}

// A draining handoff exposes the one-shot force action over HTTP and replays
// the stored card for the same idempotency key without a duplicate turn.
func TestAgentSwitchForceHandoffActionAndReplay(t *testing.T) {
	f, card := recoverySwitchFixture(t)
	if status, raw := recoverySwitchPost(t, f, card, "force-handoff-request"); status != 202 {
		t.Fatalf("request %d %+v", status, raw)
	}
	pending, err := f.db.AgentCardByID(t.Context(), card.ID)
	if err != nil || pending.Switch == nil || !pending.Switch.CanForceHandoff {
		t.Fatalf("pending %+v %v", pending.Switch, err)
	}
	action := func(key string, rev int64) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"rev": rev})
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+card.ID+"/switch/force-handoff", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(f.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, raw
	}
	status, forced := action("force-handoff-action", pending.DesiredRev)
	if status != 200 || forced["switch"] == nil {
		t.Fatalf("force %d %+v", status, forced)
	}
	state, _ := forced["switch"].(map[string]any)
	if state["force_handoff"] != true || state["can_force_handoff"] != false {
		t.Fatalf("forced switch %+v", state)
	}
	status, replay := action("force-handoff-action", pending.DesiredRev)
	if status != 200 || replay["desired_rev"] != forced["desired_rev"] {
		t.Fatalf("replay %d %+v", status, replay)
	}
	state, _ = replay["switch"].(map[string]any)
	if state["force_handoff"] != true || state["can_force_handoff"] != false {
		t.Fatalf("replayed switch %+v", state)
	}
	status, again := action("force-handoff-again", pending.DesiredRev)
	if status != 200 {
		t.Fatalf("repeat %d %+v", status, again)
	}
	state, _ = again["switch"].(map[string]any)
	if state["force_handoff"] != true || state["can_force_handoff"] != false {
		t.Fatalf("repeated switch %+v", state)
	}
}
