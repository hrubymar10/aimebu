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

// CompactionTriggerTokens is the ceiling on auto-compaction, including when a
// model's declared context window is unknown.
//
// Derivation (recorded incident, 2026-12-03, pi): the largest request the provider accepted carried 915,714 tokens of context — the
// session's last successful turn reported 663 uncached input plus 914,688 cache-read input, and its reply added 363 output tokens, so the
// next request started from that total — and that next request, larger by the new turn's prompt alone, was rejected with
// `sealed_routing_request_too_large`. 80% of the accepted size is 732,571; the trigger is that, rounded down to a round number. This rests
// on that one recorded data point; the second incident's session had no usage record. It is a safety margin, not a measurement: the
// automatic continuation after an overflow (see the store's overflow continuation) is the backstop either way.
const CompactionTriggerTokens = 730000

// compactionWindowPercent is the share of each declared context window kept for
// requests. The recorded incident above supplied the 80% safety margin.
const compactionWindowPercent = 80

// CompactionSetting is the raw setting selected for a turn. A zero window can
// only resolve a token count; percentage settings need a declared window.
type CompactionSetting struct {
	Percent   int    `json:"percent,omitempty"`
	Tokens    int64  `json:"tokens,omitempty"`
	CapTokens int64  `json:"cap_tokens"`
	Source    string `json:"source"`
}

// IsDefaultCompactionSetting identifies the unchanged instance default. A
// harness with its own native compaction behavior keeps that behavior until
// the person edits the setting.
func IsDefaultCompactionSetting(setting *CompactionSetting) bool {
	return setting != nil && setting.Source == "global" && setting.Percent == 80 && setting.Tokens == 0 && setting.CapTokens == CompactionTriggerTokens
}

// ResolveCompactionSetting returns the effective ceiling, or zero when a
// percentage has no window to apply to. The cap applies to every layer.
func ResolveCompactionSetting(setting *CompactionSetting, window int64) int64 {
	if setting == nil {
		return CompactionTriggerFor(window)
	}
	trigger := setting.Tokens
	if trigger <= 0 && window > 0 && setting.Percent > 0 {
		trigger = window/100*int64(setting.Percent) + window%100*int64(setting.Percent)/100
	}
	if setting.CapTokens > 0 && trigger > setting.CapTokens {
		trigger = setting.CapTokens
	}
	return trigger
}

// CompactionTriggerFor uses the lower of 80% of a declared window and the
// incident-based ceiling. A provider can refuse requests before its declared
// window fills. Splitting the division avoids overflow for large windows.
func CompactionTriggerFor(window int64) int64 {
	if window <= 0 {
		return CompactionTriggerTokens
	}
	trigger := window/100*compactionWindowPercent + window%100*compactionWindowPercent/100
	if trigger > CompactionTriggerTokens {
		return CompactionTriggerTokens
	}
	return trigger
}

// opencodeCompactionReservedTokens is OpenCode's default buffer. With
// `limit.input` set, OpenCode compacts at `limit.input - reserved`.
const opencodeCompactionReservedTokens = 20000

// OpencodeCompactionInputLimit is the fallback window when no model context is
// declared and the default reserved buffer applies.
func OpencodeCompactionInputLimit() int64 {
	return CompactionTriggerTokens + opencodeCompactionReservedTokens
}
