package agenttools

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

func TestSubmitAnswerSchemaAndValidation(t *testing.T) {
	var schema any
	if err := json.Unmarshal(answer.ResponseSchema, &schema); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range (Server{AnswerTool: true}).tools() {
		if item.Name != "submit_answer" {
			continue
		}
		found = true
		got, err := json.Marshal(item.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(got, &decoded); err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(schema, decoded) {
			t.Fatalf("tool schema differs from response schema")
		}
	}
	if !found {
		t.Fatal("submit_answer missing from catalog")
	}
	for _, tc := range []struct {
		input    string
		failed   bool
		contains string
	}{
		{`{"messages":[]}`, false, "accepted"},
		{`{"messages":[{"room":"r","body":123}]}`, true, "body"},
	} {
		response, _ := (Server{AnswerTool: true}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_answer","arguments":`+tc.input+`}}`))
		var decoded struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(response, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Result.IsError != tc.failed || len(decoded.Result.Content) != 1 || !strings.Contains(strings.ToLower(decoded.Result.Content[0].Text), tc.contains) || strings.Contains(decoded.Result.Content[0].Text, "123") {
			t.Fatalf("result=%s", response)
		}
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestSubmitAnswerIsOfferedOnlyWhenAdapterReadsIt(t *testing.T) {
	names := func(s Server) map[string]bool {
		response, _ := s.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		var decoded struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(response, &decoded); err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, item := range decoded.Result.Tools {
			out[item.Name] = true
		}
		return out
	}
	if got := names(Server{}); got["submit_answer"] || !got["list_rooms"] {
		t.Fatalf("default catalog (Claude, Codex, Vibe) must lack submit_answer: %v", got)
	}
	if got := names(Server{AnswerTool: true}); !got["submit_answer"] || !got["list_rooms"] {
		t.Fatalf("opted-in catalog (OpenCode, Pi) must carry submit_answer: %v", got)
	}
	response, _ := (Server{}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_answer","arguments":{"messages":[]}}}`))
	if !strings.Contains(string(response), `"isError":true`) || strings.Contains(string(response), "accepted") {
		t.Fatalf("a harness that does not read the tool must never be told it was accepted: %s", response)
	}
}

// submit_answer carries the dispatcher schema only for a dispatcher connection; a worker never sees expects_replies.
func TestMCPServerSubmitAnswerSchemaByRole(t *testing.T) {
	schemaOf := func(defs []Definition) map[string]any {
		for _, def := range defs {
			if def.Name == "submit_answer" {
				return def.InputSchema
			}
		}
		t.Fatal("submit_answer missing")
		return nil
	}
	for _, tc := range []struct {
		dispatcher bool
		want       []byte
	}{{false, answer.ResponseSchema}, {true, answer.DispatcherResponseSchema}} {
		schema := schemaOf(Definitions(true, tc.dispatcher))
		got, _ := json.Marshal(schema)
		var decoded any
		if err := json.Unmarshal(tc.want, &decoded); err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(decoded, schema) {
			t.Fatalf("dispatcher=%t schema differs from answer.SchemaFor: %s", tc.dispatcher, got)
		}
		response, _ := (Server{AnswerTool: true, Dispatcher: tc.dispatcher}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		var decodedList struct {
			Result struct {
				Tools []Definition `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(response, &decodedList); err != nil {
			t.Fatal(err)
		}
		listed, _ := json.Marshal(schemaOf(decodedList.Result.Tools))
		if string(listed) != string(got) {
			t.Fatalf("dispatcher=%t tools/list schema differs: %s", tc.dispatcher, listed)
		}
	}
}

// The catalogue revision names the role-specific submit_answer schema, so a role change invalidates a warm harness's cached tool list.
func TestCatalogRevisionRoleAware(t *testing.T) {
	worker := CatalogRevision(true, false)
	dispatcher := CatalogRevision(true, true)
	if len(worker) != 16 || len(dispatcher) != 16 || worker == dispatcher {
		t.Fatalf("worker=%q dispatcher=%q", worker, dispatcher)
	}
	if worker != CatalogRevision(true, false) || dispatcher != CatalogRevision(true, true) {
		t.Fatal("role-aware catalog revisions are not stable")
	}
	if CatalogRevision(false, false) != CatalogRevision(false, true) {
		t.Fatal("without submit_answer the served catalogue does not depend on the role")
	}
}

// submitAnswerEndpointStub is a stand-in for the turn's answer endpoint: it answers each POST with the next status and
// body, repeating the last one.
func submitAnswerEndpointStub(t *testing.T, responses ...string) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		index := calls
		if index >= len(responses) {
			index = len(responses) - 1
		}
		calls++
		status, body := responses[index], responses[index]
		mu.Unlock()
		code := http.StatusOK
		if _, err := fmt.Sscanf(status, "%d", &code); err != nil {
			t.Errorf("bad stub response %q", status)
			return
		}
		payload := body
		if i := strings.IndexByte(payload, ' '); i >= 0 {
			payload = payload[i+1:]
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return server, func() int { mu.Lock(); defer mu.Unlock(); return calls }
}

// TestSubmitAnswerEndpointResponseMapping drives submitAnswerToEndpoint against a stand-in endpoint for every response
// the endpoint answers with: the unrouted fallback, a settled receipt, the conflict error body, a retryable
// unavailability that recovers, one that never does, and a refusal.
func TestSubmitAnswerEndpointResponseMapping(t *testing.T) {
	candidate := json.RawMessage(`{"messages":[]}`)
	for _, tc := range []struct {
		name      string
		responses []string
		want      string
		failed    bool
	}{
		{"unrouted", []string{`200 {"routed":false}`}, AnswerAccepted, false},
		{"committed", []string{`200 {"routed":true,"result":"committed"}`}, AnswerAccepted, false},
		{"held", []string{`200 {"routed":true,"result":"held"}`}, AnswerAccepted, false},
		{"conflict", []string{`409 {"error":"answer_conflict","message":"a different answer is already recorded for this turn: the first durable candidate wins"}`},
			"a different answer is already recorded for this turn", true},
		{"retry recovers", []string{`503 {"error":"answer_submit_unavailable"}`, `200 {"routed":true,"result":"committed"}`}, AnswerAccepted, false},
		{"retry exhausted", []string{`503 {"error":"answer_submit_unavailable"}`}, "not submitted (HTTP 503)", true},
		{"refused", []string{`404 {"error":"no_open_turn","message":"no such open turn"}`}, "not submitted (HTTP 404)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := submitAnswerEndpointStub(t, tc.responses...)
			s := Server{URL: server.URL, Key: "aak_test", AnswerTool: true, TurnID: "turn=turn_map"}
			result := s.submitAnswerToEndpoint(t.Context(), candidate)
			decoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			if err := json.Unmarshal(decoded, &body); err != nil || len(body.Content) != 1 {
				t.Fatalf("tool result %s: %v", decoded, err)
			}
			if body.IsError != tc.failed || !strings.Contains(body.Content[0].Text, tc.want) {
				t.Fatalf("tool text %q (isError %t), want %q (isError %t)", body.Content[0].Text, body.IsError, tc.want, tc.failed)
			}
		})
	}
}

// TestSubmitAnswerEndpointConflictIsNotALeakedErrorBody keeps the conflict branch's own text: a conflict answer must
// never surface the endpoint's raw JSON error body or its HTTP status line.
func TestSubmitAnswerEndpointConflictIsNotALeakedErrorBody(t *testing.T) {
	server, _ := submitAnswerEndpointStub(t, `409 {"error":"answer_conflict","message":"a different answer is already recorded for this turn: the first durable candidate wins"}`)
	s := Server{URL: server.URL, Key: "aak_test", AnswerTool: true, TurnID: "turn=turn_map"}
	result := s.submitAnswerToEndpoint(t.Context(), json.RawMessage(`{"messages":[]}`))
	decoded, _ := json.Marshal(result)
	if strings.Contains(string(decoded), "answer_conflict") || strings.Contains(string(decoded), "HTTP 409") {
		t.Fatalf("the conflict answer leaked the error body: %s", decoded)
	}
}
