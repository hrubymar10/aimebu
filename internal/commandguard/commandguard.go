// Package commandguard holds the project's command guard: the patterns of the project setting `command_guard_patterns` and the per-harness
// text each adapter writes from them, so a bash command an agent would otherwise run inline is refused in the bash tool and has to go
// through the aimebu run_command tool instead (docs/adapter.md, "Command guard").
//
// The dialect is deliberately small. A pattern is an anchored glob over the WHOLE command string: `*` matches any run of characters,
// everything else is a literal, and there is no regex, no escape and no case folding. `*cargo test*` refuses `timeout -k 10 300 cargo test
// ./... | tail -8`, which is the shape that hung a turn (an orphaned test binary held the pipe open); `cargo test` alone would refuse only
// that exact command. An empty setting ships nothing: every project starts with the guard off.
//
// This is a slip guard, not a security boundary, like the commit guard: an agent can unset the environment, use another tool, or spell a
// command differently, and the refusal only makes the obvious slip unprofitable. Each harness carries it differently and each carrier has
// its own limit, which the docs state: OpenCode takes the patterns as its own whole-command globs; Pi runs one generated extension that
// blocks and also gives every bash call a default timeout; Codex matches literal prefixes only, so a pattern that starts with `*` is skipped
// there; Claude Code takes `Bash(<pattern>)` entries in --disallowedTools.
package commandguard

import (
	"bufio"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
)

// Refusal is the one sentence every harness gives for a blocked command, so an agent reads the same instruction wherever it runs.
const Refusal = "This command is blocked in the bash tool by the project's command guard; run it through the aimebu run_command tool."

// DefaultBashTimeoutSeconds is the per-call bash timeout the Pi extension puts on a bash tool call whose model gave none. An inline command
// that never returns then ends in ten minutes instead of running the turn into its cap, even when the project has no pattern at all.
const DefaultBashTimeoutSeconds = 600

// MaxSettingBytes bounds a project's pattern setting, so a save cannot make every turn's generated guard text enormous.
const MaxSettingBytes = 32 << 10

// ErrSettingTooLarge is the refusal of a setting over MaxSettingBytes.
var ErrSettingTooLarge = errors.New("the command guard patterns are too large")

// ErrPatternComma is the refusal of a pattern containing a comma: Claude carries the patterns as one comma-joined --disallowedTools value,
// so a comma inside a pattern would end that entry there and deny something the person did not write.
var ErrPatternComma = errors.New("a pattern may not contain a comma")

// ParseSetting reads the setting text: one glob per line, `#` comment lines and blank lines ignored, white space around a line trimmed, a
// repeated pattern kept once (the first place it appears). A pattern that contains a comma is refused with the line it sits on (N counts
// from 1 in the text sent), because the comma would end the pattern inside Claude's one comma-joined --disallowedTools value; a comment
// line's comma is no pattern, so it stays allowed. An empty text gives no pattern, which is the shipped state.
func ParseSetting(text string) ([]string, error) {
	patterns, _, err := parseSetting(text, false)
	return patterns, err
}

// ParseSettingLenient keeps what the dialect can parse of a stored setting and reports the line numbers it had to skip: the save
// path refuses a whole text with a bad line (the 400 tells the person which line to fix), but a line that reached the table anyway
// (a row an older build saved, or a hand edit) must not switch the whole guard off. The skipped lines are named so the log points
// at the row without carrying pattern text.
func ParseSettingLenient(text string) (patterns []string, skipped []int, err error) {
	return parseSetting(text, true)
}

func parseSetting(text string, lenient bool) ([]string, []int, error) {
	if len(text) > MaxSettingBytes {
		return nil, nil, ErrSettingTooLarge
	}
	var patterns []string
	var skipped []int
	seen := map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	n := 0
	for scanner.Scan() {
		n++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || seen[line] {
			continue
		}
		if strings.Contains(line, ",") {
			if !lenient {
				return nil, nil, fmt.Errorf("line %d: %w", n, ErrPatternComma)
			}
			skipped = append(skipped, n)
			continue
		}
		seen[line] = true
		patterns = append(patterns, line)
	}
	if scanner.Err() != nil {
		return nil, nil, ErrSettingTooLarge
	}
	return patterns, skipped, nil
}

// GlobMatch reports whether the whole command matches the anchored glob: `*` matches any run of characters, every other character stands for
// itself. Nothing is trimmed and no case is folded: the command string as the harness hands it over is what a pattern has to describe.
func GlobMatch(pattern, command string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == command
	}
	rest := command
	if !strings.HasPrefix(rest, parts[0]) {
		return false
	}
	rest = rest[len(parts[0]):]
	for _, part := range parts[1 : len(parts)-1] {
		if part == "" {
			continue
		}
		at := strings.Index(rest, part)
		if at < 0 {
			return false
		}
		rest = rest[at+len(part):]
	}
	last := parts[len(parts)-1]
	return len(rest) >= len(last) && strings.HasSuffix(rest, last)
}

// Match reports the first pattern that matches the command, and false when none does. A nil or empty list matches nothing.
func Match(patterns []string, command string) (string, bool) {
	for _, pattern := range patterns {
		if GlobMatch(pattern, command) {
			return pattern, true
		}
	}
	return "", false
}

// OpenCodePermission is the value of the configuration document's `permission.bash` for a normal turn: each pattern as its own key, every
// key "deny", and no catch-all `"*"` key, which would deny every command (OpenCode takes the last matching rule, so one `"*"` entry would
// swallow the ones beside it). OpenCode matches these patterns against the whole command string, the same dialect, so a pattern goes in as
// it was written. nil when the project has no pattern.
func OpenCodePermission(patterns []string) map[string]string {
	if len(patterns) == 0 {
		return nil
	}
	permission := make(map[string]string, len(patterns))
	for _, pattern := range patterns {
		permission[pattern] = "deny"
	}
	return permission
}

// CodexPrefix translates a glob into the literal leading tokens Codex's prefix rules can match, and false when the pattern starts with `*`:
// a prefix rule can only say "the command begins with these words", so a pattern that begins anywhere is skipped there rather than widened
// into a refusal that would block unrelated commands. A pattern with no `*` becomes all of its words, which a prefix rule matches more
// broadly than the glob did (it also matches the same words with more after them).
func CodexPrefix(pattern string) ([]string, bool) {
	if strings.HasPrefix(pattern, "*") {
		return nil, false
	}
	literal, _, _ := strings.Cut(pattern, "*")
	tokens := strings.Fields(literal)
	if len(tokens) == 0 {
		return nil, false
	}
	return tokens, true
}

// CodexRules is the text of $CODEX_HOME/rules/aimebu-guard.rules: one `prefix_rule` per pattern Codex can carry (see CodexPrefix), each
// forbidden with the shared refusal as its justification. A comment names the patterns that were skipped, without repeating them (a project
// can hold what it likes, and the file is generated on every turn). Empty when there is no pattern Codex can carry, in which case the caller
// writes no file at all.
func CodexRules(patterns []string) string {
	var b strings.Builder
	b.WriteString("# Generated by aimebu from the project's command guard setting on every turn; do not edit.\n")
	b.WriteString("# Codex matches literal command prefixes only: a pattern that starts with * is skipped here.\n")
	var wrote, skipped bool
	for _, pattern := range patterns {
		tokens, ok := CodexPrefix(pattern)
		if !ok {
			skipped = true
			continue
		}
		quoted := make([]string, 0, len(tokens))
		for _, token := range tokens {
			quoted = append(quoted, starlarkQuote(token))
		}
		b.WriteString("prefix_rule(pattern=[" + strings.Join(quoted, ", ") + `], decision="forbidden", justification=` + starlarkQuote(Refusal) + ")\n")
		wrote = true
	}
	if !wrote {
		return ""
	}
	if skipped {
		b.WriteString("# one or more patterns were skipped: Codex carries literal prefixes only\n")
	}
	return b.String()
}

// starlarkQuote quotes a value as a Starlark text string literal. A text literal can denote only valid UTF-8, and the Starlark
// specification rejects a hexadecimal escape above decimal 127: Go's strconv.Quote emits \xNN for an invalid byte, which is outside that
// grammar.
func starlarkQuote(value string) string {
	return strconv.Quote(strings.ToValidUTF8(value, "\uFFFD"))
}

// ClaudeToolRule is one entry of Claude Code's --disallowedTools for a pattern.
func ClaudeToolRule(pattern string) string {
	return "Bash(" + pattern + ")"
}

// ClaudeDisallowedTools is the comma-joined --disallowedTools additions for the project's patterns: one `Bash(<pattern>)` per entry. Empty
// when the project has no pattern, so the turn's own list is passed unchanged.
func ClaudeDisallowedTools(patterns []string) string {
	rules := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		rules = append(rules, ClaudeToolRule(pattern))
	}
	return strings.Join(rules, ",")
}

// jsonString is the JSON string literal of a value, for a generated document: it is what a TypeScript string literal and a Codex
// justification both accept.
func jsonString(value string) string {
	data, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(data)
}

// PiExtension is the source of the extension a Pi turn loads with --extension: it refuses a bash tool call whose command matches a pattern
// with the shared refusal, and it gives every bash call a default timeout when the model named none (the timeout part is on even for a
// project with no pattern). The file is generated for every turn, so a changed setting reaches a warm process at its next turn.
func PiExtension(patterns []string) string {
	quoted := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		quoted = append(quoted, jsonString(pattern))
	}
	var b strings.Builder
	b.WriteString("// Generated by aimebu from the project's command guard setting on every turn; do not edit.\n")
	b.WriteString("// A bash tool call that matches a pattern is blocked, and a bash call without a timeout gets one.\n")
	b.WriteString("const refusal = " + jsonString(Refusal) + ";\n")
	b.WriteString("const patterns: string[] = [" + strings.Join(quoted, ", ") + "];\n")
	b.WriteString("const defaultTimeoutSeconds = " + strconv.Itoa(DefaultBashTimeoutSeconds) + ";\n")
	b.WriteString(`
function globMatch(pattern: string, command: string): boolean {
  const parts = pattern.split("*");
  if (parts.length === 1) return pattern === command;
  let rest = command;
  if (!rest.startsWith(parts[0])) return false;
  rest = rest.slice(parts[0].length);
  for (let i = 1; i < parts.length - 1; i++) {
    if (parts[i] === "") continue;
    const at = rest.indexOf(parts[i]);
    if (at < 0) return false;
    rest = rest.slice(at + parts[i].length);
  }
  const last = parts[parts.length - 1];
  return rest.length >= last.length && rest.endsWith(last);
}

export default function (pi: any) {
  pi.on("tool_call", (event: any) => {
    if (event.toolName !== "bash" || !event.input) return;
    const command = String(event.input.command ?? "");
    for (const pattern of patterns) {
      if (globMatch(pattern, command)) return { block: true, reason: refusal };
    }
    if (event.input.timeout === undefined || event.input.timeout === null) event.input.timeout = defaultTimeoutSeconds;
  });
}
`)
	return b.String()
}
