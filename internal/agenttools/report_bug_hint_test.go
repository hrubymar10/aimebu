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

// The report_bug hint ends the error of a 4xx and of a 5xx, once, and is left off an error whose code says the agent corrects its own input.
func TestReportBugHintFollowsTheErrorClass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		hint   bool
	}{
		{"conflict names an action the agent cannot take", 409, `{"error":"team_flow_rule","message":"ask the lead"}`, true},
		{"forbidden", 403, `{"error":"forbidden","message":"forbidden"}`, true},
		{"server error", 500, `{"error":"internal_error","message":"internal server error"}`, true},
		{"answer without a code", 502, `bad gateway`, true},
		{"invalid request is the agent's to fix", 400, `{"error":"invalid_request","message":"limit must be between 1 and 100"}`, false},
		{"invalid answer is the agent's to fix", 400, `{"error":"invalid_answer","message":"invalid body"}`, false},
		{"report_bug's own rate limit", 429, `{"error":"bug_report_rate_limit","message":"too many"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := callFor(t, tc.status, tc.body, "list_rooms", `{}`)
			if !failed {
				t.Fatal("not an error result")
			}
			if got := strings.HasSuffix(text, "\n"+answer.ReportBugHint); got != tc.hint {
				t.Fatalf("hint=%v want %v: %q", got, tc.hint, text)
			}
			if strings.Count(text, answer.ReportBugHint) > 1 {
				t.Fatalf("hint repeated: %q", text)
			}
			if !strings.HasPrefix(text, "HTTP ") || !strings.Contains(text, tc.body) {
				t.Fatalf("the original error is kept first: %q", text)
			}
		})
	}
}

// A check the toolbox makes itself (a bad argument) never carries the hint, and report_bug is a listed tool.
func TestReportBugHintAbsentFromLocalValidation(t *testing.T) {
	text, failed := callFor(t, 200, `{}`, "room_history", `{"room_id":"nope"}`)
	if !failed || strings.Contains(text, "report_bug") {
		t.Fatalf("failed=%v %q", failed, text)
	}
	text, failed = callFor(t, 200, `{}`, "report_bug", `{"call":"x"}`)
	if !failed || strings.Contains(text, "report_bug") {
		t.Fatalf("failed=%v %q", failed, text)
	}
	found := false
	for _, d := range Definitions(false) {
		found = found || d.Name == "report_bug"
	}
	if !found {
		t.Fatal("report_bug is not in the catalog")
	}
}

// A report_bug failure never carries the hint that points at report_bug, whatever its status or code: it would send the agent in a circle.
func TestReportBugOwnFailuresCarryNoHint(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{403, `{"error":"forbidden","message":"an active agent is required"}`}, {500, `{"error":"internal_error","message":"internal server error"}`}, {502, `bad gateway`}, {429, `{"error":"bug_report_rate_limit","message":"too many"}`}} {
		text, failed := callFor(t, tc.status, tc.body, "report_bug", `{"summary":"s","call":"c","actual":"a","expected":"e"}`)
		if !failed || strings.Contains(text, answer.ReportBugHint) || !strings.HasPrefix(text, "HTTP ") {
			t.Fatalf("%d: failed=%v %q", tc.status, failed, text)
		}
	}
	// Another tool with the same failure still carries it.
	if text, _ := callFor(t, 500, `{"error":"internal_error"}`, "list_rooms", `{}`); !strings.Contains(text, answer.ReportBugHint) {
		t.Fatalf("other tools keep the hint: %q", text)
	}
}

// The exact set of codes that end an error without the hint, and a few that must keep it: stale_rev and idempotency_conflict are always the caller's
// own state to fix, while not_found and invalid_transition have hidden real defects and keep the line.
func TestReportBugHintCodeLists(t *testing.T) {
	without := []string{"invalid_request", "invalid_answer", "invalid_attachment", "invalid_scope", "invalid_kind", "stale_rev", "idempotency_conflict", "bug_report_rate_limit"}
	with := []string{"not_found", "invalid_transition", "forbidden", "team_flow_rule", "internal_error", "machine_unavailable", "project_archived", "room_closed"}
	if len(selfCorrectCodes) != len(without) {
		t.Fatalf("selfCorrectCodes has %d entries, want exactly %d: %v", len(selfCorrectCodes), len(without), selfCorrectCodes)
	}
	for _, code := range without {
		text, _ := callFor(t, 409, `{"error":"`+code+`","message":"x"}`, "list_rooms", `{}`)
		if strings.Contains(text, answer.ReportBugHint) {
			t.Errorf("%s carries the hint: %q", code, text)
		}
	}
	for _, code := range with {
		text, _ := callFor(t, 409, `{"error":"`+code+`","message":"x"}`, "list_rooms", `{}`)
		if !strings.HasSuffix(text, "\n"+answer.ReportBugHint) {
			t.Errorf("%s lacks the hint: %q", code, text)
		}
	}
}

// report_bug is in the catalog every connection serves (mcp.go catalog, no per-role, per-flow or per-harness filter), so an error hint may name it;
// a connection whose Server struct does not list the tool still gets the report_bug line, never a hint naming an action it cannot take.
func TestReportBugHintWithoutTheToolStillNamesIt(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden","message":"forbidden"}`))
	}))
	defer httpServer.Close()
	// A bare Server{} stands for any reduced-construction site: the catalog it serves still contains report_bug.
	server := Server{URL: httpServer.URL, Key: "aak_test"}
	response, _ := server.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_rooms","arguments":{}}}`))
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(response, &decoded); err != nil || len(decoded.Result.Content) != 1 {
		t.Fatalf("response=%s err=%v", response, err)
	}
	text := decoded.Result.Content[0].Text
	if !strings.HasSuffix(text, "\n"+answer.ReportBugHint) {
		t.Fatalf("the report_bug hint is missing: %q", text)
	}
	// report_bug's own failures stay bare.
	response, _ = server.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"report_bug","arguments":{"summary":"s","call":"c","actual":"a","expected":"e"}}}`))
	if err := json.Unmarshal(response, &decoded); err != nil || len(decoded.Result.Content) != 1 {
		t.Fatalf("response=%s err=%v", response, err)
	}
	if text := decoded.Result.Content[0].Text; strings.Contains(text, answer.ReportBugHint) || !strings.HasPrefix(text, "HTTP ") {
		t.Fatalf("%q", text)
	}
}
