package commandguard

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

type parsedCodexRule struct {
	pattern       []string
	decision      string
	justification string
}

func hexDigit(c byte) (uint64, bool) {
	switch {
	case c >= '0' && c <= '9':
		return uint64(c - '0'), true
	case c >= 'a' && c <= 'f':
		return uint64(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return uint64(c-'A') + 10, true
	}
	return 0, false
}

func parseHex(s string, at, n int) (uint64, int, error) {
	if at+n > len(s) {
		return 0, at, fmt.Errorf("want %d hexadecimal digits", n)
	}
	var v uint64
	for i := 0; i < n; i++ {
		d, ok := hexDigit(s[at+i])
		if !ok {
			return 0, at, fmt.Errorf("want %d hexadecimal digits", n)
		}
		v = v<<4 | d
	}
	return v, at + n, nil
}

// parseStarlarkStringLiteral parses one ordinary double-quoted Starlark string literal, following the string escapes in the Starlark
// specification (https://raw.githubusercontent.com/bazelbuild/starlark/master/spec.md): traditional escapes, octal and hexadecimal
// escapes up to decimal 127, Unicode escapes, escaped newlines, and the ban on unescaped newlines.
func parseStarlarkStringLiteral(s string, at int) (string, int, error) {
	if at >= len(s) || s[at] != '"' {
		return "", at, fmt.Errorf("expected a double-quoted string literal")
	}
	var b strings.Builder
	i := at + 1
	for i < len(s) {
		c := s[i]
		switch c {
		case '"':
			return b.String(), i + 1, nil
		case '\n', '\r':
			return "", at, fmt.Errorf("unescaped newline in an ordinary string literal")
		case '\\':
			i++
			if i >= len(s) {
				return "", at, fmt.Errorf("unfinished escape")
			}
			esc := s[i]
			i++
			switch esc {
			case 'a':
				b.WriteByte('\a')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'v':
				b.WriteByte('\v')
			case '\\', '\'', '"':
				b.WriteByte(esc)
			case '\n':
			case '\r':
				if i < len(s) && s[i] == '\n' {
					i++
				}
			case '0', '1', '2', '3', '4', '5', '6', '7':
				start := i - 1
				for i-start < 3 && i < len(s) && s[i] >= '0' && s[i] <= '7' {
					i++
				}
				v, err := strconv.ParseUint(s[start:i], 8, 16)
				if err != nil || v > 127 {
					return "", at, fmt.Errorf("octal escape \\%s exceeds decimal 127", s[start:i])
				}
				b.WriteByte(byte(v))
			case 'x':
				v, next, err := parseHex(s, i, 2)
				if err != nil {
					return "", at, fmt.Errorf("hexadecimal escape: %w", err)
				}
				if v > 127 {
					return "", at, fmt.Errorf("hexadecimal escape \\x%s exceeds decimal 127", s[i:next])
				}
				b.WriteByte(byte(v))
				i = next
			case 'u', 'U':
				n := 4
				if esc == 'U' {
					n = 8
				}
				v, next, err := parseHex(s, i, n)
				if err != nil {
					return "", at, fmt.Errorf("Unicode escape: %w", err)
				}
				if v >= 0xD800 && v <= 0xDFFF {
					return "", at, fmt.Errorf("Unicode escape denotes surrogate U+%04X", v)
				}
				if v > utf8.MaxRune {
					return "", at, fmt.Errorf("Unicode escape U+%X is beyond U+10FFFF", v)
				}
				b.WriteRune(rune(v))
				i = next
			default:
				return "", at, fmt.Errorf("invalid escape \\%c", esc)
			}
		default:
			if c < 0x20 || c == 0x7f {
				return "", at, fmt.Errorf("raw control byte 0x%02x in a string literal", c)
			}
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				return "", at, fmt.Errorf("invalid UTF-8 in a string literal")
			}
			b.WriteString(s[i : i+size])
			i += size
		}
	}
	return "", at, fmt.Errorf("unterminated string literal")
}

func parseCodexRulesFile(t *testing.T, rules string) []parsedCodexRule {
	t.Helper()
	if !utf8.ValidString(rules) {
		t.Fatalf("the generated rules file is not valid UTF-8:\n%q", rules)
	}
	var out []parsedCodexRule
	for n, line := range strings.Split(rules, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		pos := 0
		require := func(lit string) {
			if !strings.HasPrefix(trimmed[pos:], lit) {
				t.Fatalf("rules line %d: expected %q at byte %d:\n%s", n+1, lit, pos, line)
			}
			pos += len(lit)
		}
		literal := func() string {
			v, next, err := parseStarlarkStringLiteral(trimmed, pos)
			if err != nil {
				t.Fatalf("rules line %d: string literal at byte %d: %v:\n%s", n+1, pos, err, line)
			}
			pos = next
			return v
		}
		require("prefix_rule(pattern=[")
		var tokens []string
		if !strings.HasPrefix(trimmed[pos:], "]") {
			for {
				tokens = append(tokens, literal())
				if strings.HasPrefix(trimmed[pos:], ",") {
					pos++
					if pos < len(trimmed) && trimmed[pos] == ' ' {
						pos++
					}
					continue
				}
				break
			}
		}
		require("]")
		require(`, decision="forbidden", justification=`)
		justification := literal()
		require(")")
		if pos != len(trimmed) {
			t.Fatalf("rules line %d: unexpected text after the rule at byte %d:\n%s", n+1, pos, line)
		}
		out = append(out, parsedCodexRule{pattern: tokens, decision: "forbidden", justification: justification})
	}
	return out
}

func TestStarlarkStringLiteralGrammar(t *testing.T) {
	for _, tc := range []struct {
		literal string
		want    string
	}{
		{`"plain"`, "plain"},
		{`"two words"`, "two words"},
		{`"quote \" backslash \\ single \'"`, `quote " backslash \ single '`},
		{`"\a\b\f\n\r\t\v"`, "\a\b\f\n\r\t\v"},
		{`"\0\x41\x7f\177"`, "\x00A\x7f\x7f"},
		{`"\u00e9\U0001F600"`, "é😀"},
		{`"é😀"`, "é😀"},
	} {
		got, end, err := parseStarlarkStringLiteral(tc.literal, 0)
		if err != nil || end != len(tc.literal) || got != tc.want {
			t.Fatalf("parse %q = %q at %d, %v; want %q", tc.literal, got, end, err, tc.want)
		}
	}
	for _, bad := range []string{
		`"unterminated`,
		"\"raw\nnewline\"",
		"\"raw\rreturn\"",
		`"\x80"`,
		`"\xff"`,
		`"\x4"`,
		`"\x4g"`,
		`"\200"`,
		`"\377"`,
		`"\u12"`,
		`"\uD800"`,
		`"\U0000D800"`,
		`"\U00110000"`,
		`"\q"`,
		"\"raw\x00control\"",
	} {
		if got, _, err := parseStarlarkStringLiteral(bad, 0); err == nil {
			t.Fatalf("parse %q = %q, want a grammar error", bad, got)
		}
	}
}

func TestCodexRulesUseOnlyValidStarlarkStringLiterals(t *testing.T) {
	validPatterns := []string{
		`*cargo test*`,
		`timeout -k 10 300 *`,
		`go test ./...`,
		`unicode é 界 😀 *`,
		"zero\u200bwidth *",
		`echo "two words" 'single quote'`,
		`printf "a\b\n"`,
		"line one\nline two *",
		"special\x00\x01\x07\x08\x0b\x0c\x0d\x1b\x7f",
		`backslash\path and "quoted"`,
	}
	invalidPattern := "bad \xff bytes *"
	patterns := append(append([]string{}, validPatterns...), invalidPattern)
	rules := CodexRules(patterns)
	if !utf8.ValidString(rules) {
		t.Fatalf("the generated rules file is not valid UTF-8:\n%q", rules)
	}
	parsed := parseCodexRulesFile(t, rules)
	if len(parsed) != len(patterns)-1 {
		t.Fatalf("parsed %d rules, want %d:\n%s", len(parsed), len(patterns)-1, rules)
	}
	rule := 0
	for _, pattern := range validPatterns[1:] {
		tokens, ok := CodexPrefix(pattern)
		if !ok {
			t.Fatalf("pattern %q was unexpectedly skipped by CodexPrefix", pattern)
		}
		got := parsed[rule]
		rule++
		if strings.Join(got.pattern, "\x00") != strings.Join(tokens, "\x00") {
			t.Fatalf("pattern %q decoded to %q, want %q", pattern, got.pattern, tokens)
		}
		if got.decision != "forbidden" || got.justification != Refusal {
			t.Fatalf("rule for %q has decision %q and justification %q", pattern, got.decision, got.justification)
		}
	}
	bad := parsed[rule]
	if len(bad.pattern) != 3 || bad.pattern[0] != "bad" || bad.pattern[2] != "bytes" || !strings.Contains(bad.pattern[1], "\uFFFD") {
		t.Fatalf("the invalid UTF-8 pattern decoded to %q", bad.pattern)
	}
	if strings.Contains(rules, `\xff`) {
		t.Fatalf("the rules file contains a Starlark-invalid hex escape:\n%s", rules)
	}
	if !strings.Contains(rules, `\u200b`) {
		t.Fatalf("the rules file lacks the \\uXXXX escape for U+200B:\n%s", rules)
	}
}
