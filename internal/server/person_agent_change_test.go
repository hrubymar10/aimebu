package server

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func personChangeNotes(t *testing.T, f *fixture, agentID, reason string) (int, string) {
	t.Helper()
	var count int
	var body string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason=?`, agentID, reason).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 0 {
		if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason=? ORDER BY n.created_at DESC LIMIT 1`, agentID, reason).Scan(&body); err != nil {
			t.Fatal(err)
		}
	}
	return count, body
}

func personChangeControl(t *testing.T, f *fixture, agentID, desired string) store.AgentCard {
	t.Helper()
	card, err := f.db.AgentCardByID(t.Context(), agentID)
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/agents/"+agentID+"/control", map[string]any{"desired": desired, "rev": card.DesiredRev}, true)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		t.Fatalf("control %s: %d %v", desired, resp.StatusCode, body)
	}
	var result store.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func personChangeFixture(t *testing.T) (*fixture, store.AgentCard, store.AgentCard, store.AgentCard) {
	t.Helper()
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	ls, lead, lr := f.spawnRequest(t, "change-lead", "leader")
	ds, dispatcher, dr := f.spawnRequest(t, "change-dispatcher", "dispatcher")
	ws, worker, wr := f.spawnRequest(t, "change-worker", "worker")
	if ls != 201 || ds != 201 || ws != 201 {
		t.Fatalf("agents: lead=%d %v dispatcher=%d %v worker=%d %v", ls, lr, ds, dr, ws, wr)
	}
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f, lead, dispatcher, worker
}

func TestPersonStopCopiesExistingLeadNoticeToDispatcher(t *testing.T) {
	f, lead, dispatcher, worker := personChangeFixture(t)
	var sessionID string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM session WHERE agent_id=? LIMIT 1`, worker.ID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle,started_at)
			VALUES ('trn_person_stop',?,?,0,?,1,'normal','exited','completed','settled',?)`, worker.ID, sessionID, f.room.ID, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	personChangeControl(t, f, worker.ID, "stopped")
	for _, recipient := range []store.AgentCard{lead, dispatcher} {
		count, body := personChangeNotes(t, f, recipient.ID, "worker_stopped")
		if count != 1 || !strings.Contains(body, "A person (owner) stopped") || !strings.Contains(body, worker.ID) || !strings.Contains(body, "trn_person_stop") {
			t.Fatalf("%s stop copy: count=%d body=%q", recipient.RoleKey, count, body)
		}
	}
}

func TestPersonResumeNotesLeadAndDispatcherWithoutWakingAgent(t *testing.T) {
	f, lead, dispatcher, worker := personChangeFixture(t)
	personChangeControl(t, f, worker.ID, "stopped")
	personChangeControl(t, f, worker.ID, "active")
	personChangeControl(t, f, worker.ID, "stopped")
	personChangeControl(t, f, worker.ID, "active")
	for _, recipient := range []store.AgentCard{lead, dispatcher} {
		count, body := personChangeNotes(t, f, recipient.ID, "agent_changed")
		if count != 1 || strings.Count(body, "resumed") != 2 || !strings.Contains(body, "from stopped to active") || !strings.Contains(body, "@"+worker.ID) {
			t.Fatalf("%s resume: count=%d body=%q", recipient.RoleKey, count, body)
		}
	}
	if count, _ := personChangeNotes(t, f, worker.ID, "agent_changed"); count != 0 {
		t.Fatalf("changed agent woke itself: %d notes", count)
	}
	var selfRoomNotes int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE ?`, worker.ID, "%resumed @"+worker.ID+"%").Scan(&selfRoomNotes); err != nil {
		t.Fatal(err)
	}
	if selfRoomNotes != 0 {
		t.Fatalf("room line woke changed agent: %d notes", selfRoomNotes)
	}
}

func TestPersonSwitchNotifiesLeadOnceAndRetryDoesNotRepeat(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	ls, lead, lr := f.spawnRequest(t, "switch-lead", "leader")
	ws, worker, wr := f.spawnRequest(t, "switch-worker", "worker")
	if ls != 201 || ws != 201 {
		t.Fatalf("agents: lead=%d %v worker=%d %v", ls, lr, ws, wr)
	}
	post := func() int {
		body, _ := json.Marshal(map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "rev": worker.DesiredRev})
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+worker.ID+"/switch", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", "person-switch")
		req.AddCookie(f.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := post(); status != 202 {
		t.Fatalf("switch: %d", status)
	}
	if status := post(); status != 200 {
		t.Fatalf("switch replay: %d", status)
	}
	count, body := personChangeNotes(t, f, lead.ID, "agent_changed")
	if count != 1 || !strings.Contains(body, "switched") || !strings.Contains(body, "fake/test") || !strings.Contains(body, "claude/native") {
		t.Fatalf("switch notes=%d body=%q", count, body)
	}
}
