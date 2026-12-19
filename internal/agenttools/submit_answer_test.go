package agenttools

import (
	"strings"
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
