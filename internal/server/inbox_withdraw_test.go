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
	call := func(auth, reason string) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"reason": reason})
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/inbox/"+item.ID+"/withdraw", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		resp, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		content, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(content)
	}
	if status, body := call(peerKey, "other did it"); status != 403 || !strings.Contains(body, "author") {
		t.Fatalf("peer=%d %s", status, body)
	}
	if status, body := call(key, " "); status != 400 || !strings.Contains(body, "reason") {
		t.Fatalf("blank=%d %s", status, body)
	}
	if status, body := call(key, strings.Repeat("x", 501)); status != 400 || !strings.Contains(body, "reason") {
		t.Fatalf("long=%d %s", status, body)
	}
	if status, body := call(key, "answered in room #123"); status != 204 {
		t.Fatalf("author=%d %s", status, body)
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
	if status, body := call(key, "again"); status != 409 || !strings.Contains(body, "withdrawn") {
		t.Fatalf("again=%d %s", status, body)
	}
}
