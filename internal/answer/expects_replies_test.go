package answer

import (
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
	if !strings.Contains(string(ResponseSchema), `"expects_replies"`) || len(ResponseSchema) > 4096 {
		t.Fatalf("response schema expects_replies missing or too large: %d bytes", len(ResponseSchema))
	}
}
