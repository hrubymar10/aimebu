package harness

import "testing"

func TestParseClaude(t *testing.T) {
	event, known := ParseClaude([]byte(` {"type":"result","result":"{}"} `))
	if !known || event.Type != "result" {
		t.Fatalf("ParseClaude = %#v, %v", event, known)
	}
	if _, known := ParseClaude([]byte(`{"type":"future"}`)); known {
		t.Fatal("unknown type treated as known")
	}
	if _, known := ParseClaude([]byte(`not json`)); known {
		t.Fatal("non-json treated as known")
	}
}

func TestParseClaudeCompaction(t *testing.T) {
	event, _ := ParseClaude([]byte(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"pre_tokens":120,"post_tokens":40}}`))
	got, ok := ParseClaudeCompaction(event)
	if !ok || got.PreTokens != 120 || got.PostTokens != 40 {
		t.Fatalf("ParseClaudeCompaction = %#v, %v", got, ok)
	}
}

// A server tool call and its result block are tool activity too: the call
// carries its id on server_tool_use, and the result block's _tool_result type
// repeats that id as tool_use_id.
func TestClaudeToolUsesIncludesServerTools(t *testing.T) {
	event, _ := ParseClaude([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"searching"},{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"x"}},{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]},{"type":"server_tool_use","id":"srvtoolu_2","name":"web_fetch","input":{"url":"https://example.test"}}]}}`))
	started, finished := ClaudeToolUses(event)
	if len(started) != 2 || started[0].ID != "srvtoolu_1" || started[1].ID != "srvtoolu_2" || len(finished) != 1 || finished[0] != "srvtoolu_1" {
		t.Fatalf("started=%v finished=%v", started, finished)
	}
	if started[0].Name != "web_search" || string(started[0].Input) != `{"query":"x"}` {
		t.Fatalf("server tool call details: %+v", started[0])
	}
	user, _ := ParseClaude([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}}`))
	if started, finished := ClaudeToolUses(user); len(started) != 0 || len(finished) != 1 || finished[0] != "toolu_1" {
		t.Fatalf("local result: started=%v finished=%v", started, finished)
	}
}
