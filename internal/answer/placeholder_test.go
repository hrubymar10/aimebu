package answer

import (
	"errors"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// A final answer whose message body carries no content is refused, so it is never published: a body of one character, a
// placeholder word, or a body that is only a mention plus such a word. The refusal is one fixed sentence, so the held-reply note can
// carry it without quoting what the agent wrote. Short replies that carry something stay accepted.
func TestParseRefusesPlaceholderBodies(t *testing.T) {
	for _, refused := range []string{
		"x", "X", " x ", "a", ".",
		"placeholder", "PLACEHOLDER", " placeholder ", "todo", "TODO", "tbd", "TBD", "...",
		"@someone placeholder", "@leader PLACEHOLDER", "@agt_01M8JAPRV1 x", "@zeno TBD", "@name tbd",
	} {
		raw := []byte(`{"messages":[{"room":"room-1","body":` + quoteJSONString(refused) + `}]}`)
		parsed, err := Parse(raw, false)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "the body is a placeholder") {
			t.Fatalf("placeholder body %q was not refused: parsed=%+v err=%v", refused, parsed, err)
		}
		if strings.ContainsAny(err.Error(), `"'`) {
			t.Fatalf("placeholder refusal for %q quotes the body: %v", refused, err)
		}
	}
	for _, accepted := range []string{
		"done", "yes", "ok", "no", "Hi", "??", "Okay.", "The fix is in", "ok!", "x y", "TODO list", "@someone", "@leader todo list",
		"@someone shipped the fix", "@someone x,", "n/a",
	} {
		raw := []byte(`{"messages":[{"room":"room-1","body":` + quoteJSONString(accepted) + `}]}`)
		parsed, err := Parse(raw, false)
		if err != nil || len(parsed.Messages) != 1 {
			t.Fatalf("real short body %q was refused: parsed=%+v err=%v", accepted, parsed, err)
		}
	}
	// An empty body is refused as it always was, attachments or an ask aside; the placeholder rule adds nothing there.
	for _, raw := range []string{
		`{"messages":[{"room":"room-1","body":"","attachments":["att-1"]}]}`,
		`{"messages":[{"room":"room-1","body":"","ask":{"kind":"question","text":"Which?","options":["A","B"]}}]}`,
	} {
		if _, err := Parse([]byte(raw), false); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "needs a body") {
			t.Fatalf("empty body changed: %v", err)
		}
	}
	// A placeholder in one message holds the reply with the fixed reason; a real body beside it stays parseable.
	parsed, err := Parse([]byte(`{"messages":[{"room":"room-1","body":"x"},{"room":"room-1","body":"the review passed"}]}`), false)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "message 0: the body is a placeholder") {
		t.Fatalf("placeholder among real messages: parsed=%+v err=%v", parsed, err)
	}
}

// quoteJSONString encodes one body as a JSON string for the table above.
func quoteJSONString(body string) string {
	encoded, err := json.Marshal(body)
	if err != nil {
		return `""`
	}
	return string(encoded)
}
