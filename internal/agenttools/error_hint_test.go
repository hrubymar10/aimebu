package agenttools

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

func callFor(t *testing.T, status int, body, name, arguments string) (string, bool) {
	t.Helper()
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer httpServer.Close()
	response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+arguments+`}}`))
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(response, &decoded); err != nil || len(decoded.Result.Content) != 1 {
		t.Fatalf("response=%s err=%v", response, err)
	}
	return decoded.Result.Content[0].Text, decoded.Result.IsError
}

// The error hint ends the error of a 4xx and of a 5xx, once, and is left off an error whose code says the agent corrects its own input.
func TestErrorHintFollowsTheErrorClass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		hint   bool
	}{
		{"conflict names an action the agent cannot take", 409, `{"error":"team_flow_rule","message":"ask the lead"}`, true},
		{"forbidden", 403, `{"error":"forbidden","message":"forbidden"}`, true},
		{"shared note author explains remedy", 403, `{"error":"forbidden","message":"only the author agent or a person can change this shared note; ask a person in Settings → Memory & notes"}`, false},
		{"server error", 500, `{"error":"internal_error","message":"internal server error"}`, true},
		{"answer without a code", 502, `bad gateway`, true},
		{"invalid request is the agent's to fix", 400, `{"error":"invalid_request","message":"limit must be between 1 and 100"}`, false},
		{"invalid answer is the agent's to fix", 400, `{"error":"invalid_answer","message":"invalid body"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := callFor(t, tc.status, tc.body, "list_rooms", `{}`)
			if !failed {
				t.Fatal("not an error result")
			}
			if got := strings.HasSuffix(text, "\n"+answer.ErrorHint); got != tc.hint {
				t.Fatalf("hint=%v want %v: %q", got, tc.hint, text)
			}
			if strings.Count(text, answer.ErrorHint) > 1 {
				t.Fatalf("hint repeated: %q", text)
			}
			if !strings.HasPrefix(text, "HTTP ") || !strings.Contains(text, tc.body) {
				t.Fatalf("the original error is kept first: %q", text)
			}
		})
	}
}

// Local validation does not carry the server error hint, and the removed tool is absent from the catalog.
func TestErrorHintAbsentFromLocalValidation(t *testing.T) {
	text, failed := callFor(t, 200, `{}`, "room_history", `{"room_id":"nope"}`)
	if !failed || strings.Contains(text, answer.ErrorHint) {
		t.Fatalf("failed=%v %q", failed, text)
	}
	for _, d := range Definitions(false, false) {
		if d.Name == "report"+"_bug" {
			t.Fatal("removed tool remains in catalog")
		}
	}
}

// The exact set of codes that end an error without the hint, and a few that must keep it: stale_rev, idempotency_conflict, shared_room_exists and agent_has_running_commands are always the caller's
// own state to fix, while not_found and invalid_transition have hidden real defects and keep the line.
func TestErrorHintCodeLists(t *testing.T) {
	without := []string{"invalid_request", "invalid_answer", "invalid_attachment", "invalid_scope", "invalid_kind", "stale_rev", "idempotency_conflict", "shared_room_exists", "agent_has_running_commands"}
	with := []string{"not_found", "invalid_transition", "forbidden", "team_flow_rule", "internal_error", "machine_unavailable", "project_archived", "room_closed"}
	if len(selfCorrectCodes) != len(without) {
		t.Fatalf("selfCorrectCodes has %d entries, want exactly %d: %v", len(selfCorrectCodes), len(without), selfCorrectCodes)
	}
	for _, code := range without {
		text, _ := callFor(t, 409, `{"error":"`+code+`","message":"x"}`, "list_rooms", `{}`)
		if strings.Contains(text, answer.ErrorHint) {
			t.Errorf("%s carries the hint: %q", code, text)
		}
	}
	for _, code := range with {
		text, _ := callFor(t, 409, `{"error":"`+code+`","message":"x"}`, "list_rooms", `{}`)
		if !strings.HasSuffix(text, "\n"+answer.ErrorHint) {
			t.Errorf("%s lacks the hint: %q", code, text)
		}
	}
}
