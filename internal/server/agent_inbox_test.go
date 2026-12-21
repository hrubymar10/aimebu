package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// askToolFixture seeds a worker managed by an active lead, with a routed ask item waiting for the lead.
func askToolFixture(t *testing.T) (*fixture, store.Agent, store.Agent, string, string) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "asklead")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "askworker")
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET created_by=? WHERE id=?`, lead.ID, worker.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at) VALUES ('msg_ask_card',1,?,'agent',?,'Which branch?','[]','2026-01-01T00:00:00.000000000Z')`, f.room.ID, worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,options_json,lead_due_at,recovery_lead_id,created_at)
			VALUES ('inb_ask_routed',?,?, 'msg_ask_card',?,'agent',?,'question','{"text":"Which branch?","options":["main","next"],"free_text":false}','2099-01-01T00:00:00.000000000Z',?,?)`,
			f.project.ID, f.room.ID, worker.ID, worker.ID, lead.ID, "2026-01-01T00:00:00.000000000Z")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, lead, worker, leadKey, workerKey
}

func TestAgentAnswerAskEndpoint(t *testing.T) {
	t.Parallel()
	f, _, _, leadKey, workerKey := askToolFixture(t)
	path := "/api/agent/inbox/inb_ask_routed/answer"

	resp := f.toolPost(t, path, workerKey, "worker-answer", map[string]any{"body": "mine"})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker answer status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, path, leadKey, "lead-answer", map[string]any{})
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("bodyless answer status=%d, want 400", resp.StatusCode)
	}
	resp = f.toolPost(t, path, leadKey, "lead-answer", map[string]any{"body": "take main"})
	if resp.StatusCode != 201 {
		t.Fatalf("lead answer status=%d", resp.StatusCode)
	}
	var answer store.AskAnswer
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if answer.Escalated || answer.MessageID == "" || answer.RoomID != f.room.ID {
		t.Fatalf("answer=%+v", answer)
	}
	if answer.MessageNo == 0 {
		t.Fatalf("answer=%+v, want the message number", answer)
	}
	resp = f.toolPost(t, path, leadKey, "lead-answer", map[string]any{"body": "take main"})
	if resp.StatusCode != 200 {
		t.Fatalf("lead replay status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAgentAnswerAskErrorMapping(t *testing.T) {
	t.Parallel()
	f, lead, _, leadKey, workerKey := askToolFixture(t)
	other, otherKey := f.createToolAgentNamed(t, "role_leader_default", "otherasklead")
	path := "/api/agent/inbox/inb_ask_routed/answer"
	errorBody := func(resp *http.Response) (int, string) {
		t.Helper()
		defer resp.Body.Close()
		var body struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode error body: %v", err)
		}
		return resp.StatusCode, body.Error + " " + body.Message
	}
	// An ineligible caller still gets the permission refusal.
	status, text := errorBody(f.toolPost(t, path, workerKey, "worker-answer", map[string]any{"body": "mine"}))
	if status != 403 || !strings.Contains(text, "required") {
		t.Fatalf("worker answer=%d %q, want 403 permission refusal", status, text)
	}
	// An active lead who is not the assigned manager is told whom the ask waits for.
	status, text = errorBody(f.toolPost(t, path, otherKey, "other-open", map[string]any{"body": "mine"}))
	if status != 403 || !strings.Contains(text, "assigned to "+lead.ID) {
		t.Fatalf("other lead open=%d %q, want 403 assigned to %s", status, text, lead.ID)
	}
	// A wrong-kind item is a bad request, not a permission refusal.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,kind,state,requester_kind,requester_id,lead_due_at,recovery_lead_id,created_at)
			VALUES ('inb_wrong_kind',?,?,?,'recovery','open','agent',?,'2099-01-01T00:00:00.000000000Z',?,'now')`, f.project.ID, f.room.ID, lead.ID, lead.ID, lead.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, text = errorBody(f.toolPost(t, "/api/agent/inbox/inb_wrong_kind/answer", leadKey, "wrong-kind", map[string]any{"body": "mine"}))
	if status != 400 || !strings.Contains(text, "question or approval") {
		t.Fatalf("wrong kind=%d %q, want 400 not an ask", status, text)
	}
	// A missing item is not found.
	status, text = errorBody(f.toolPost(t, "/api/agent/inbox/inb_missing/answer", leadKey, "missing", map[string]any{"body": "mine"}))
	if status != 404 || !strings.Contains(text, "not_found") {
		t.Fatalf("missing=%d %q, want 404 not_found", status, text)
	}
	// Closed asks report their state whatever manager was assigned.
	for _, state := range []string{"resolved", "withdrawn"} {
		itemID := "inb_closed_" + state
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,options_json,state,lead_due_at,recovery_lead_id,created_at)
				VALUES (?,?,?,'msg_ask_card',?,'agent',?,'question','{"text":"Which branch?","options":["main","next"]}',?,'2099-01-01T00:00:00.000000000Z',?,'2026-01-01T00:00:00.000000000Z')`, itemID, f.project.ID, f.room.ID, lead.ID, lead.ID, state, lead.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		status, text = errorBody(f.toolPost(t, "/api/agent/inbox/"+itemID+"/answer", otherKey, "closed-"+state, map[string]any{"body": "mine"}))
		if status != 409 || !strings.Contains(text, "already_"+state) {
			t.Fatalf("%s ask for another lead=%d %q, want 409 already_%s", state, status, text, state)
		}
	}
	_ = other
}

func TestAgentEscalateAskEndpoint(t *testing.T) {
	t.Parallel()
	f, _, _, leadKey, _ := askToolFixture(t)
	path := "/api/agent/inbox/inb_ask_routed/answer"
	resp := f.toolPost(t, path, leadKey, "lead-escalate", map[string]any{"escalate": true})
	if resp.StatusCode != 201 {
		t.Fatalf("escalate status=%d", resp.StatusCode)
	}
	var answer store.AskAnswer
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !answer.Escalated || answer.MessageID != "" {
		t.Fatalf("escalation=%+v", answer)
	}
	// The escalated ask answers like any person card: it shows in the Inbox and a person's answer route resolves it.
	resp = f.request(http.MethodGet, "/api/inbox", nil, false)
	var items []store.InboxEntry
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(items) != 1 || items[0].ID != "inb_ask_routed" {
		t.Fatalf("people inbox=%+v", items)
	}
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/inbox/inb_ask_routed/answer", strings.NewReader(`{"body":"main it is","rev":1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "person-after-escalate")
	req.AddCookie(f.cookie)
	req.Header.Set("X-CSRF-Token", f.csrf)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("person answer after escalation status=%d", resp.StatusCode)
	}
}

func TestPersonCannotAnswerARoutedAsk(t *testing.T) {
	t.Parallel()
	f, _, _, _, _ := askToolFixture(t)
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/inbox/inb_ask_routed/answer", strings.NewReader(`{"body":"mine","rev":0}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "person-early")
	req.AddCookie(f.cookie)
	req.Header.Set("X-CSRF-Token", f.csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("person answer on a routed ask status=%d", resp.StatusCode)
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error != "with_manager" {
		t.Fatalf("error body=%+v err=%v", body, err)
	}
}
