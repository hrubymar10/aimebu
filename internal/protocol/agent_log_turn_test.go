package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// [compile-red / new-contract] The new wire fields keep their documented JSON names and omitempty behavior.
func TestAgentLogTurnFrameFields(t *testing.T) {
	frame := Frame{V: Version, Type: AgentLogRead, AgentID: "agt_a", LogStream: "conversation", LogTurnID: "trn_1"}
	raw := mustJSON(t, frame)
	for _, want := range []string{`"log_turn_id":"trn_1"`, `"log_stream":"conversation"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("AgentLogRead JSON %s lacks %s", raw, want)
		}
	}
	ack := Frame{V: Version, Type: Ack, Level: "accepted", ConversationStart: "failed"}
	if raw := mustJSON(t, ack); !strings.Contains(raw, `"conversation_start":"failed"`) {
		t.Fatalf("Ack JSON %s lacks conversation_start", raw)
	}
	hello := Frame{V: Version, Type: Hello, SupportsAgentLogTurn: true}
	if raw := mustJSON(t, hello); !strings.Contains(raw, `"supports_agent_log_turn":true`) {
		t.Fatalf("Hello JSON %s lacks supports_agent_log_turn", raw)
	}
	out := WorkerOutput{Withheld: "unreadable", Reason: "the reason"}
	if raw := mustJSON(t, out); !strings.Contains(raw, `"reason":"the reason"`) {
		t.Fatalf("WorkerOutput JSON %s lacks reason", raw)
	}
	var decoded Frame
	if err := unmarshalJSON(t, raw, &decoded); err != nil {
		t.Fatal(err)
	}
	encoded := mustJSON(t, Frame{V: Version, Type: Ping})
	for _, absent := range []string{"supports_agent_log_turn", "log_turn_id", "conversation_start"} {
		if strings.Contains(encoded, absent) {
			t.Fatalf("omitted field %q appeared in %s", absent, encoded)
		}
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func unmarshalJSON(t *testing.T, raw string, value any) error {
	t.Helper()
	return json.Unmarshal([]byte(raw), value)
}
