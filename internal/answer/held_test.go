package answer

import (
	"errors"
	"strings"
	"testing"
)

func TestCanonicalHeldReasonParity(t *testing.T) {
	raw := `{"messages":[{"room":"r","body":"please send status","expects_replies":["agt_one","AGT_ONE"]}]}`
	_, err := Parse([]byte(raw), false)
	if err == nil {
		t.Fatal("duplicate expects_replies should fail")
	}
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("semantic error is not a ValidationError: %T %v", err, err)
	}
	if got := ErrorClass(err); got != "semantic" {
		t.Fatalf("semantic class=%q", got)
	}
	reason := CanonicalHeldReason(err.Error(), ErrorClass(err))
	if !strings.Contains(reason, "expects_replies") || strings.Contains(reason, "invalid_answer:") {
		t.Fatalf("canonical semantic reason=%q", reason)
	}
	_, decodeErr := Parse([]byte(`{"messages":[{"room":"r","body":"send status","ask":{"kind":"question","text":"proceed?","options":["yes","no"],"free_text":true,"secret":"value"}}]}`), false)
	var decoder *JSONDecodeError
	if !errors.As(decodeErr, &decoder) {
		t.Fatalf("decoder error is not a JSONDecodeError: %T %v", decodeErr, decodeErr)
	}
	if ErrorClass(decodeErr) != "json_decode" {
		t.Fatalf("decoder class=%q", ErrorClass(decodeErr))
	}
	if got := CanonicalHeldReason(decodeErr.Error(), ErrorClass(decodeErr)); got != RawDecoderHeldReason {
		t.Fatalf("decoder reason=%q", got)
	}
	for _, legacy := range []string{`invalid_answer: json: unknown field "secret value"`, `invalid_answer: invalid character 'x'`, `invalid_answer: unexpected end of JSON input`} {
		if got := CanonicalHeldReason(legacy, ""); got != RawDecoderHeldReason {
			t.Fatalf("legacy %q -> %q", legacy, got)
		}
	}
}

func TestSafeTokenBoundsAndReplaces(t *testing.T) {
	if got := SafeToken("agt_1:ok-2.3"); got != "agt_1:ok-2.3" {
		t.Fatalf("safe token changed %q", got)
	}
	got := SafeToken("agt\n\t\"'` ${x}" + strings.Repeat("a", 200))
	if len([]rune(got)) > 128 || strings.ContainsAny(got, "\n\t\"'` ${}") {
		t.Fatalf("unsafe token %q", got)
	}
	if got := SafeToken("dispatcher's"); got != "dispatcher?s" {
		t.Fatalf("apostrophe not replaced: %q", got)
	}
}
