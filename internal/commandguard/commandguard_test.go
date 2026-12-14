package commandguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSettingIgnoresCommentsAndBlanksAndRepeats(t *testing.T) {
	got, err := ParseSetting("# the overnight hang\n\n  *cargo test*  \n*go test*\n*cargo test*\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"*cargo test*", "*go test*"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("parsed %q, want %q", got, want)
	}
	if none, err := ParseSetting(""); err != nil || len(none) != 0 {
		t.Fatalf("an empty setting: %q %v", none, err)
	}
}

func TestParseSettingRefusesATextOverTheLimit(t *testing.T) {
	_, err := ParseSetting(strings.Repeat("x", MaxSettingBytes+1))
	if err != ErrSettingTooLarge {
		t.Fatalf("a text over the limit: %v", err)
	}
}

// Claude carries the patterns as one comma-joined --disallowedTools value, so a comma inside a pattern would end that entry there and deny
// something the person did not write: the setting refuses such a pattern, and names the line it sits on. A comment line's comma is no
// pattern, so it stays allowed.
func TestParseSettingRefusesACommaInAPattern(t *testing.T) {
	_, err := ParseSetting("*cargo test*\ngo test, ./...\n")
	if !errors.Is(err, ErrPatternComma) || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("a pattern with a comma: %v", err)
	}
	if _, err := ParseSetting("# a comment, with a comma\n*cargo test*\n"); err != nil {
		t.Fatalf("a comma in a comment line: %v", err)
	}
}

// The dialect is anchored to the whole command string, so the literal prefix a shell would accept is not enough: the pattern has to
// describe how the command actually reads when the model writes it (`timeout -k 10 300 cargo test ... | tail -8`).
func TestGlobMatchCoversTheWholeCommand(t *testing.T) {
	for _, tc := range []struct {
		pattern, command string
		want             bool
	}{
		{"*cargo test*", "timeout -k 10 300 cargo test ./... | tail -8", true},
		{"*cargo test*", "cd internal && cargo test", true},
		{"cargo test", "cargo test", true},
		{"cargo test", "cargo test ./...", false},
		{"cargo test*", "cargo test ./...", true},
		{"*cargo test", "cargo test ./...", false},
		{"*", "anything at all", true},
		{"*", "", true},
		{"go build", "go build", true},
		{"go build", "Go build", false},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXcYb", false},
		{"*aimebu run_command*", "aimebu run_command --cmd 'go test ./...'", true},
	} {
		if got := GlobMatch(tc.pattern, tc.command); got != tc.want {
			t.Fatalf("GlobMatch(%q, %q) = %t, want %t", tc.pattern, tc.command, got, tc.want)
		}
	}
}

func TestMatchNamesTheFirstPattern(t *testing.T) {
	got, ok := Match([]string{"*cargo test*", "*go test*"}, "timeout 300 cargo test")
	if !ok || got != "*cargo test*" {
		t.Fatalf("Match = %q %t", got, ok)
	}
	if _, ok := Match(nil, "cargo test"); ok {
		t.Fatal("an empty list matched")
	}
}

func TestOpenCodePermissionDeniesEveryPatternAndNothingElse(t *testing.T) {
	permission := OpenCodePermission([]string{"*cargo test*", "*go test*"})
	if len(permission) != 2 || permission["*cargo test*"] != "deny" || permission["*go test*"] != "deny" {
		t.Fatalf("permission %v", permission)
	}
	if _, catchAll := permission["*"]; catchAll {
		t.Fatal("a catch-all rule would deny every command")
	}
	if OpenCodePermission(nil) != nil {
		t.Fatal("a project with no pattern wrote a permission block")
	}
}

func TestCodexRulesCarryLiteralPrefixesAndSkipWildcardStarts(t *testing.T) {
	rules := CodexRules([]string{"*cargo test*", "timeout -k 10 300 *", "go test ./..."})
	for _, want := range []string{
		`prefix_rule(pattern=["timeout", "-k", "10", "300"], decision="forbidden", justification=` + `"This command is blocked`,
		`prefix_rule(pattern=["go", "test", "./..."], decision="forbidden"`,
		"Codex matches literal command prefixes only",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("rules %q lack %q", rules, want)
		}
	}
	if strings.Contains(rules, `pattern=["cargo"`) {
		t.Fatalf("a pattern that starts with * became a prefix rule: %q", rules)
	}
	if none := CodexRules([]string{"*cargo test*"}); none != "" {
		t.Fatalf("a project whose patterns Codex cannot carry wrote %q", none)
	}
}

func TestClaudeDisallowedTools(t *testing.T) {
	if got := ClaudeDisallowedTools([]string{"*cargo test*"}); got != "Bash(*cargo test*)" {
		t.Fatalf("one rule: %q", got)
	}
	if got := ClaudeDisallowedTools([]string{"*cargo test*", "go test ./..."}); got != "Bash(*cargo test*),Bash(go test ./...)" {
		t.Fatalf("two rules: %q", got)
	}
	if got := ClaudeDisallowedTools(nil); got != "" {
		t.Fatalf("no patterns: %q", got)
	}
}

func TestPiExtensionBlocksAndDefaultsTheTimeout(t *testing.T) {
	source := PiExtension([]string{"*cargo test*"})
	for _, want := range []string{
		`const patterns: string[] = ["*cargo test*"];`,
		`const defaultTimeoutSeconds = 600;`,
		`pi.on("tool_call"`,
		`return { block: true, reason: refusal };`,
		`event.input.timeout === undefined`,
		`export default function`,
		`"This command is blocked in the bash tool by the project's command guard; run it through the aimebu run_command tool."`,
	} {
		if !strings.Contains(source, want) {
			t.Fatalf("extension lacks %q:\n%s", want, source)
		}
	}
	if strings.Contains(source, "import ") {
		t.Fatal("the extension imports a module, which an agent directory outside the package cannot resolve")
	}
	// The timeout part holds for a project with no pattern at all: an inline command that never returns still ends in ten minutes.
	if source := PiExtension(nil); !strings.Contains(source, "const patterns: string[] = [];") || !strings.Contains(source, "defaultTimeoutSeconds") {
		t.Fatalf("an empty setting dropped the timeout: %s", source)
	}
}

// The generated rules file is checked by the harness's own parser when the binary is installed; the guard text itself is asserted above, so
// this test adds only what a hand-written expectation cannot: that Codex reads the file as the decision we meant.
func TestCodexRulesFileParsesAndForbids(t *testing.T) {
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("the codex binary is not installed")
	}
	rules := filepath.Join(t.TempDir(), "aimebu-guard.rules")
	if err := os.WriteFile(rules, []byte(CodexRules([]string{"timeout -k 10 300 *", "go test ./..."})), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(binary, "execpolicy", "check", "-r", rules, "timeout", "-k", "10", "300", "cargo", "test", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("execpolicy check: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"decision":"forbidden"`) {
		t.Fatalf("a matching command is not forbidden: %s", out)
	}
	// A command that matches nothing is not forbidden, so an unrelated inline command still runs.
	out, err = exec.Command(binary, "execpolicy", "check", "-r", rules, "go", "build", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("execpolicy check: %v\n%s", err, out)
	}
	if strings.Contains(string(out), `"decision":"forbidden"`) {
		t.Fatalf("an unrelated command is forbidden: %s", out)
	}
}
