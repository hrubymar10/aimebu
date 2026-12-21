package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestAgentWithdrawAskRoute(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	key, err := f.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"messages":[{"room":"` + f.room.ID + `","body":"Choose","ask":{"kind":"question","text":"Which?","options":["A"]}}]}`
	parsed, err := answer.Parse([]byte(raw), false)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(raw))
	if receipt, err := f.db.ApplyAnswer(t.Context(), store.AnswerInput{TurnID: turn.ID, AgentID: agent.ID, Generation: turn.Generation, Digest: hex.EncodeToString(digest[:]), Candidate: []byte(raw), Parsed: &parsed}); err != nil || receipt.Result != "committed" {
		t.Fatalf("ask=%+v err=%v", receipt, err)
	}
	list := f.request(http.MethodGet, "/api/inbox", nil, false)
	defer list.Body.Close()
	var items []store.InboxEntry
	err = json.NewDecoder(list.Body).Decode(&items)
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	item := items[0]
	peer, peerKey := f.createToolAgentNamed(t, "role_t6", "peer")
	_ = peer
	call := func(auth, reason, idem string) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"reason": reason})
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/inbox/"+item.ID+"/withdraw", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		resp, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		content, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(content)
	}
	if status, body := call(key, "no key", ""); status != 400 || !strings.Contains(body, "Idempotency-Key") {
		t.Fatalf("missing key=%d %s", status, body)
	}
	if status, body := call(peerKey, "other did it", "k-peer"); status != 403 || !strings.Contains(body, "author") {
		t.Fatalf("peer=%d %s", status, body)
	}
	if status, body := call(key, " ", "k-blank"); status != 400 || !strings.Contains(body, "reason") {
		t.Fatalf("blank=%d %s", status, body)
	}
	if status, body := call(key, strings.Repeat("x", 501), "k-long"); status != 400 || !strings.Contains(body, "reason") {
		t.Fatalf("long=%d %s", status, body)
	}
	if status, body := call(key, "answered in room #123", "k-ok"); status != 204 {
		t.Fatalf("author=%d %s", status, body)
	}
	if status, body := call(key, "answered in room #123", "k-ok"); status != 204 {
		t.Fatalf("replay=%d %s", status, body)
	}
	if status, body := call(key, "another reason", "k-ok"); status != 409 || !strings.Contains(body, "conflict") {
		t.Fatalf("key conflict=%d %s", status, body)
	}
	messagesResp := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/messages", nil, false)
	defer messagesResp.Body.Close()
	var messages []map[string]any
	if err := json.NewDecoder(messagesResp.Body).Decode(&messages); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, message := range messages {
		if message["body"] == "Choose" {
			found = true
			if message["answer_state"] != "withdrawn" || message["answer_withdraw_reason"] != "answered in room #123" || message["answer_withdraw_author_name"] != agent.Slug {
				t.Fatalf("withdrawn message view=%v", message)
			}
		}
		if body, ok := message["body"].(string); ok && strings.Contains(body, item.ID) {
			t.Fatalf("room notice leaked Inbox ID: %q", body)
		}
	}
	if !found {
		t.Fatal("withdrawn question missing from room")
	}
	remaining := f.request(http.MethodGet, "/api/inbox", nil, false)
	defer remaining.Body.Close()
	var after []store.InboxEntry
	if err := json.NewDecoder(remaining.Body).Decode(&after); err != nil || len(after) != 0 {
		t.Fatalf("inbox after withdrawal=%+v err=%v", after, err)
	}
	answerBody, _ := json.Marshal(map[string]any{"body": "A", "rev": item.Rev + 1})
	answerReq, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/inbox/"+item.ID+"/answer", strings.NewReader(string(answerBody)))
	answerReq.Header.Set("Content-Type", "application/json")
	answerReq.Header.Set("X-CSRF-Token", f.csrf)
	answerReq.Header.Set("Idempotency-Key", "withdrawn-answer")
	answerReq.AddCookie(f.cookie)
	answerResp, err := f.http.Client().Do(answerReq)
	if err != nil {
		t.Fatal(err)
	}
	defer answerResp.Body.Close()
	answerResult, _ := io.ReadAll(answerResp.Body)
	if answerResp.StatusCode != 409 || !strings.Contains(string(answerResult), "already_withdrawn") {
		t.Fatalf("answer withdrawn=%d %s", answerResp.StatusCode, answerResult)
	}
	if status, body := call(key, "again", "k-again"); status != 409 || !strings.Contains(body, "withdrawn") {
		t.Fatalf("again=%d %s", status, body)
	}
}

// TestAgentWithdrawAskByNoRoute covers POST /api/agent/inbox/withdraw: an
// attention card the author closes by its message number, another agent's
// number unreachable, and the item-id/number exclusivity.
func TestAgentWithdrawAskByNoRoute(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	key, err := f.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Two rooms: a second card from the same agent in the same room supersedes the first (the newer-card rule), which would settle the card
	// item before the route could withdraw it.
	otherRoom, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "other task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), otherRoom.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	cardRaw := `{"messages":[{"room":"` + f.room.ID + `","body":"Card question","needs_attention":true,"proposed_answers":["yes","no"]},{"room":"` + otherRoom.ID + `","body":"Choose","ask":{"kind":"question","text":"Which?","options":["A"]}}]}`
	parsed, err := answer.Parse([]byte(cardRaw), false)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(cardRaw))
	if receipt, err := f.db.ApplyAnswer(t.Context(), store.AnswerInput{TurnID: turn.ID, AgentID: agent.ID, Generation: turn.Generation, Digest: hex.EncodeToString(digest[:]), Candidate: []byte(cardRaw), Parsed: &parsed}); err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 2 {
		t.Fatalf("card+ask=%+v err=%v", receipt, err)
	}
	var cardNo, askNo int64
	for _, roomID := range []string{f.room.ID, otherRoom.ID} {
		messages, err := f.db.ListMessagesAfter(t.Context(), roomID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range messages {
			switch m.Body {
			case "Card question":
				cardNo = m.No
			case "Choose":
				askNo = m.No
			}
		}
	}
	if cardNo == 0 || askNo == 0 {
		t.Fatalf("card/ask numbers not found: card=%d ask=%d", cardNo, askNo)
	}
	peer, peerKey := f.createToolAgentNamed(t, "role_t6", "peer")
	byNo := func(auth string, payload map[string]any, idem string) (int, string) {
		t.Helper()
		body, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/inbox/withdraw", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		resp, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		content, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(content)
	}
	if status, body := byNo(key, map[string]any{"no": cardNo, "reason": "no key"}, ""); status != 400 || !strings.Contains(body, "Idempotency-Key") {
		t.Fatalf("missing key=%d %s", status, body)
	}
	if status, body := byNo(peerKey, map[string]any{"no": cardNo, "reason": "not mine"}, "k-peer"); status != 404 {
		t.Fatalf("peer card no=%d %s", status, body)
	}
	if status, body := byNo(key, map[string]any{"no": cardNo, "item_id": "inb_x", "reason": "both"}, "k-both"); status != 400 {
		t.Fatalf("both=%d %s", status, body)
	}
	if status, body := byNo(key, map[string]any{"reason": "neither"}, "k-neither"); status != 400 || !strings.Contains(body, "no must be") {
		t.Fatalf("neither=%d %s", status, body)
	}
	if status, body := byNo(key, map[string]any{"no": cardNo, "reason": "moot, decided elsewhere"}, "k-card"); status != 204 {
		t.Fatalf("card by no=%d %s", status, body)
	}
	if status, body := byNo(key, map[string]any{"no": cardNo, "reason": "moot, decided elsewhere"}, "k-card"); status != 204 {
		t.Fatalf("card by no replay=%d %s", status, body)
	}
	if status, body := byNo(key, map[string]any{"no": cardNo, "reason": "different"}, "k-card"); status != 409 || !strings.Contains(body, "conflict") {
		t.Fatalf("card by no conflict=%d %s", status, body)
	}
	if status, body := byNo(key, map[string]any{"no": askNo, "reason": "answered elsewhere"}, "k-ask"); status != 204 {
		t.Fatalf("explicit ask by no=%d %s", status, body)
	}
	remaining := f.request(http.MethodGet, "/api/inbox", nil, false)
	defer remaining.Body.Close()
	var after []store.InboxEntry
	if err := json.NewDecoder(remaining.Body).Decode(&after); err != nil || len(after) != 0 {
		t.Fatalf("inbox after withdrawals=%+v err=%v", after, err)
	}
	// The withdrawn card is final: no answer controls, a second withdraw says already_withdrawn.
	if status, body := byNo(key, map[string]any{"no": cardNo, "reason": "again"}, "k-card-again"); status != 409 || !strings.Contains(body, "already_withdrawn") {
		t.Fatalf("again=%d %s", status, body)
	}
	_ = peer
}
