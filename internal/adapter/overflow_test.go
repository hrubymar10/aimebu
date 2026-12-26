package adapter

import "testing"

// Recorded (and shortened) error lines of each harness when the conversation no longer fits the model's context window.
func TestContextOverflowRecognisesEachHarness(t *testing.T) {
	for name, line := range map[string]string{
		"claude":            `{"type":"result","subtype":"success","is_error":true,"result":"Prompt is too long"}`,
		"codex":             `{"type":"error","message":"Codex ran out of room in the model's context window. Start a new thread or clear earlier history before retrying."}`,
		"codex2":            `{"type":"turn.failed","error":{"message":"Your input exceeds the context window of this model. Please adjust your input and try again."}}`,
		"opencode":          `{"name":"ContextOverflowError","data":{"message":"Input exceeds context window of this model"}}`,
		"litellm":           `litellm.ContextWindowExceededError: ContextWindowExceededError: AnthropicException - prompt is too long: 213456 tokens > 200000 maximum`,
		"opencode captured": `OpenCode error: ContextOverflowError: litellm.BadRequestError: OpenAIException - Requested token count exceeds the model's maximum context length of 1048576 tokens. You requested a total of 1051866 tokens: 1019866 tokens from the input messages and 32000 tokens for the completion. Please reduce the number of tokens in the input messages or the completion to fit within the limit.`,
		"api":               `{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 128000 tokens."}}`,
		"gateway routing":   `Pi provider error: 400: {"message":"sealed_routing_request_too_large","type":"invalid_request_error","param":"routing","code":"400"}`,
		"gateway code":      `OpenCode error: APIError (HTTP 400): {"error":{"code":"request_too_large","message":"this request is too large for routing"}}`,
	} {
		if !ContextOverflow("", line) {
			t.Errorf("%s: %q not classified as context overflow", name, line)
		}
	}
}

func TestContextOverflowLeavesOtherErrorsAlone(t *testing.T) {
	for _, line := range []string{
		"", "Failed to authenticate: OAuth session expired · Please run /login", "Overloaded: try again later",
		"exit status 1", "the command line is too long", "context deadline exceeded", "rate limit reached, context unchanged",
		"Process exited with code 137.",
		// A bare mention of the generic code (the server's own 413 wording) is not a provider refusal.
		"413 request_too_large: the message body is over the route's limit",
	} {
		if ContextOverflow(line) {
			t.Errorf("%q wrongly classified as context overflow", line)
		}
	}
}

// The per-model trigger is 80% of the declared window, capped at the
// incident-based ceiling; an unknown window uses that ceiling too.
func TestCompactionTriggerFor(t *testing.T) {
	for window, want := range map[int64]int64{0: CompactionTriggerTokens, -5: CompactionTriggerTokens, 1000: 800, 50000: 40000,
		128000: 102400, 262144: 209715, 912500: 730000, 1048576: 730000, 2000000: 730000,
		1<<63 - 1: 730000} {
		if got := CompactionTriggerFor(window); got != want {
			t.Errorf("CompactionTriggerFor(%d) = %d, want %d", window, got, want)
		}
	}
}

func TestResolveCompactionSetting(t *testing.T) {
	for _, test := range []struct {
		setting      CompactionSetting
		window, want int64
	}{
		{CompactionSetting{Percent: 60, CapTokens: 730000}, 1000000, 600000},
		{CompactionSetting{Percent: 90, CapTokens: 730000}, 1000000, 730000},
		{CompactionSetting{Percent: 40, Tokens: 250000, CapTokens: 730000}, 1000000, 250000},
		{CompactionSetting{Tokens: 900000, CapTokens: 730000}, 0, 730000},
		{CompactionSetting{Percent: 50, CapTokens: 730000}, 0, 0},
	} {
		if got := ResolveCompactionSetting(&test.setting, test.window); got != test.want {
			t.Errorf("resolved=%d want %d", got, test.want)
		}
	}
}
