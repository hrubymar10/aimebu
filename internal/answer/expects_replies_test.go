package answer

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestExpectsRepliesParsing(t *testing.T) {
	parsed, err := Parse([]byte(`{"messages":[{"room":"r","body":"@one @two work","expects_replies":["agt_one","agt_two"]},{"room":"r","body":"ordinary"}]}`), false)
	if err != nil || len(parsed.Messages) != 2 || len(parsed.Messages[0].ExpectsReplies) != 2 || parsed.Messages[0].ExpectsReplies[0] != "agt_one" || parsed.Messages[1].ExpectsReplies != nil {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
	for name, raw := range map[string]string{
		"duplicate":  `{"messages":[{"room":"r","body":"x","expects_replies":["agt_one","AGT_ONE"]}]}`,
		"empty":      `{"messages":[{"room":"r","body":"x","expects_replies":[""]}]}`,
		"whitespace": `{"messages":[{"room":"r","body":"x","expects_replies":[" agt_one"]}]}`,
		"wrong type": `{"messages":[{"room":"r","body":"x","expects_replies":"agt_one"}]}`,
	} {
		if _, err := Parse([]byte(raw), false); err == nil || !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: err=%v, want invalid", name, err)
		}
	}
	if strings.Contains(string(ResponseSchema), `"expects_replies"`) || len(ResponseSchema) > 4096 {
		t.Fatalf("worker response schema must not expect replies or exceed 4096 bytes: %d bytes", len(ResponseSchema))
	}
	if !strings.Contains(string(DispatcherResponseSchema), `"expects_replies"`) || !strings.Contains(string(DispatcherResponseSchema), `"required":["room"`) || len(DispatcherResponseSchema) > 4096 {
		t.Fatalf("dispatcher response schema expects_replies missing or too large: %d bytes", len(DispatcherResponseSchema))
	}
	if !strings.Contains(string(SchemaFor(true)), `"expects_replies"`) || strings.Contains(string(SchemaFor(false)), `"expects_replies"`) {
		t.Fatalf("SchemaFor did not pick by role")
	}
	if !IsDispatcherRole("dispatcher") || IsDispatcherRole("worker") {
		t.Fatalf("IsDispatcherRole mismatch")
	}
}

// The dispatcher schema requires expects_replies on every message; a worker's schema omits the field altogether.
func TestResponseSchemaDispatcherExpectsReplies(t *testing.T) {
	var dispatcher, worker struct {
		Properties struct {
			Messages struct {
				Items struct {
					Required   []string                   `json:"required"`
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"items"`
			} `json:"messages"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(DispatcherResponseSchema, &dispatcher); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(ResponseSchema, &worker); err != nil {
		t.Fatal(err)
	}
	hasRequired := func(list []string, want string) bool {
		for _, item := range list {
			if item == want {
				return true
			}
		}
		return false
	}
	if !hasRequired(dispatcher.Properties.Messages.Items.Required, "expects_replies") || dispatcher.Properties.Messages.Items.Properties["expects_replies"] == nil {
		t.Fatal("dispatcher schema does not require expects_replies")
	}
	if hasRequired(worker.Properties.Messages.Items.Required, "expects_replies") || worker.Properties.Messages.Items.Properties["expects_replies"] != nil {
		t.Fatal("worker schema must omit expects_replies")
	}
	if !IsDispatcherRole("dispatcher") || IsDispatcherRole("worker") || IsDispatcherRole("") {
		t.Fatal("IsDispatcherRole mismatch")
	}
}
