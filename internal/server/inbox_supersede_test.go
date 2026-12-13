package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A superseded ask is out of the Inbox but not over: it rides along with its state for the chat, and answering it resolves it and wakes the
// asking agent exactly as an open ask does.
func TestSupersededAskRidesAlongAndStaysAnswerable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	ctx := t.Context()
	raw := `{"messages":[{"room":"` + f.room.ID + `","body":"Choose","ask":{"kind":"question","text":"Which?","options":["A","B"]}}]}`
	parsed, err := answer.Parse([]byte(raw), false)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(raw))
	receipt, err := f.db.ApplyAnswer(ctx, store.AnswerInput{TurnID: turn.ID, AgentID: agent.ID, Generation: turn.Generation,
		Digest: hex.EncodeToString(digest[:]), Candidate: []byte(raw), Parsed: &parsed})
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	list := func() []store.InboxEntry {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/inbox", nil, false)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("inbox status=%d", resp.StatusCode)
		}
		var items []store.InboxEntry
		if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
			t.Fatal(err)
		}
		return items
	}
	items := list()
	if len(items) != 1 || items[0].State != "open" || items[0].MessageID == "" {
		t.Fatalf("open ask=%+v", items)
	}
	item := items[0]
	// A person's message, threaded or plain, no longer supersedes an explicit ask (the ask waits for its answer through the ask
	// itself), and neither does a plain message of the asking agent: the ask is superseded by the same question asked again.
	// The re-ask's own item stays open beside the superseded one.
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_t6b',?,1,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Only one pending turn per agent (the turn_one_active_per_agent index), so the first turn leaves the active set first.
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	second, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: "ses_t6b", Generation: 1, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	newer := `{"messages":[{"room":"` + f.room.ID + `","body":"Choose","ask":{"kind":"question","text":"Which?","options":["A","B"]}}]}`
	newerParsed, err := answer.Parse([]byte(newer), false)
	if err != nil {
		t.Fatal(err)
	}
	newerDigest := sha256.Sum256([]byte(newer))
	receipt, err = f.db.ApplyAnswer(ctx, store.AnswerInput{TurnID: second.ID, AgentID: agent.ID, Generation: second.Generation,
		Digest: hex.EncodeToString(newerDigest[:]), Candidate: []byte(newer), Parsed: &newerParsed})
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("newer message receipt=%+v err=%v", receipt, err)
	}
	items = list()
	if len(items) != 2 {
		t.Fatalf("inbox after the re-ask=%+v, want the superseded ask and the re-ask", items)
	}
	item = func() store.InboxEntry {
		for _, it := range items {
			if it.State == "superseded" {
				return it
			}
		}
		t.Fatalf("no superseded ask in %+v", items)
		return store.InboxEntry{}
	}()
	if item.ID == "" || item.Rev != 1 {
		t.Fatalf("superseded ask=%+v", item)
	}
	body, _ := json.Marshal(map[string]any{"body": "A", "rev": item.Rev})
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/inbox/"+item.ID+"/answer", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "superseded-answer")
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 201 {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("answer status=%d: %s", resp.StatusCode, data)
	}
	var view map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	id, _ := view["id"].(string)
	if id == "" || view["reply_to"] != item.MessageID {
		t.Fatalf("answer message=%v", view)
	}
	if items := list(); len(items) != 1 {
		t.Fatalf("inbox after the answer=%+v, want only the re-ask", items)
	}
	if _, err := f.db.NoteForAgentMessage(ctx, agent.ID, id); err != nil {
		t.Fatalf("asking agent was not woken: %v", err)
	}
}
