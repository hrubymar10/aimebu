package adapter

import "regexp"

// contextOverflowPattern matches what the harnesses and providers say when a conversation no longer fits the model's context window:
// OpenCode's ContextOverflowError, LiteLLM's ContextWindowExceededError, the API's "context_length_exceeded" code, Claude's "Prompt is
// too long", and Codex's and providers' "ran out of room in the model's context window", "exceeds the context window" and "maximum
// context length". It is deliberately narrow: a bare "context" or "too long" (a timeout, a long command line) must not match.
var contextOverflowPattern = regexp.MustCompile(`(?i)ContextOverflowError|ContextWindowExceeded(?:Error)?|context[_ ]length[_ ]exceeded|prompt is too long|` +
	`ran out of room in the model.?s context window|exceeds? the (?:model.?s )?context (?:window|length|limit)|maximum context length|` +
	`context (?:window|length|limit) (?:was |is )?(?:exceeded|reached)|` +
	// Provider gateways can reject an over-large request with their own routing
	// wording instead of a context-window sentence. The recorded incident line is
	// the JSON body `{"message":"sealed_routing_request_too_large",...}`; the
	// quoted-code form covers the generic `request_too_large` code without
	// matching a bare mention (the server's own 413 wording is `request_too_large`
	// without a JSON code field, and must not classify).
	`sealed[_ ]routing[_ ]request[_ ]too[_ ]large|"code"\s*:\s*"request_too_large"`)

// ContextOverflow says whether a harness's error text (its error result, error event or stderr) reports that the conversation outgrew the
// model's context window. Such a session cannot be resumed or retried: it fails the same way at once, so recovery offers a fresh session.
func ContextOverflow(texts ...string) bool {
	for _, text := range texts {
		if contextOverflowPattern.MatchString(text) {
			return true
		}
	}
	return false
}

// CompactionTriggerTokens is the context size the adapters steer a harness's own auto-compaction under (see the pi and OpenCode launch
// configuration), so a session compacts before the provider refuses the request as too large for routing.
//
// Derivation (recorded incident, 2026-12-03, pi): the largest request the provider accepted carried 915,714 tokens of context — the
// session's last successful turn reported 663 uncached input plus 914,688 cache-read input, and its reply added 363 output tokens, so the
// next request started from that total — and that next request, larger by the new turn's prompt alone, was rejected with
// `sealed_routing_request_too_large`. 80% of the accepted size is 732,571; the trigger is that, rounded down to a round number. This rests
// on that one recorded data point; the second incident's session had no usage record. It is a safety margin, not a measurement: the
// automatic continuation after an overflow (see the store's overflow continuation) is the backstop either way.
const CompactionTriggerTokens = 730000

// opencodeCompactionReservedTokens is the buffer OpenCode keeps out of its compaction trigger (its config `compaction.reserved`; the
// harness's own default is 20,000). With `limit.input` set the harness compacts at `limit.input - reserved`, so the launch configuration
// writes `limit.input = CompactionTriggerTokens + opencodeCompactionReservedTokens` to make the trigger land on the constant.
const opencodeCompactionReservedTokens = 20000

// OpencodeCompactionInputLimit is the per-model `limit.input` the OpenCode launch configuration writes for a custom provider's models, so
// the harness's auto-compaction fires at CompactionTriggerTokens.
func OpencodeCompactionInputLimit() int64 {
	return CompactionTriggerTokens + opencodeCompactionReservedTokens
}
