package commandguard

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The parser turns one command into every string a pattern may match: the raw text as written, each segment between separators, and the
// canonical simple commands behind wrappers, assignments, compounds and nested scripts — so an anchored whole-command pattern keeps its
// meaning on each form the shell could run.
func TestCandidatesCoverTheFormsTheShellCouldRun(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		want          []string
	}{
		{"simple", "cargo test ./...", []string{"cargo test ./..."}},
		{"raw spacing kept", "  cargo   test  ", []string{"cargo   test", "cargo test"}},
		{"chain", "true && touch marker", []string{"true && touch marker", "true", "touch marker"}},
		{"or chain", "false || touch marker", []string{"false || touch marker", "false", "touch marker"}},
		{"pipe", "cargo test | tail -8", []string{"cargo test | tail -8", "cargo test", "tail -8"}},
		{"semicolon list", "cd internal; go test", []string{"cd internal; go test", "cd internal", "go test"}},
		{"background", "sleep 30 &", []string{"sleep 30 &", "sleep 30"}},
		{"env wrapper", "env touch marker", []string{"env touch marker", "touch marker"}},
		{"env flags and assigns", "env -u GOFLAGS FOO=1 touch marker", []string{"env -u GOFLAGS FOO=1 touch marker", "touch marker"}},
		{"sudo wrapper", "sudo rm -rf /tmp/x", []string{"sudo rm -rf /tmp/x", "rm -rf /tmp/x"}},
		{"sudo -l runs nothing", "sudo -l", []string{"sudo -l"}},
		{"command wrapper", "command -v git", []string{"command -v git"}},
		{"nohup wrapper", "nohup make world", []string{"nohup make world", "make world"}},
		{"xargs wrapper", "find . -name '*.go' | xargs rm", []string{"find . -name '*.go' | xargs rm", "find . -name '*.go'", "find . -name *.go", "xargs rm", "rm"}},
		{"nice wrapper", "nice -n 10 cargo build", []string{"nice -n 10 cargo build", "cargo build"}},
		{"flock -c script", "flock /tmp/lock -c 'rm -rf build'", []string{"flock /tmp/lock -c 'rm -rf build'", "rm -rf build", "flock /tmp/lock -c rm -rf build"}},
		{"assignment prefix", "FOO=1 BAZ=2 touch marker", []string{"FOO=1 BAZ=2 touch marker", "touch marker"}},
		{"negation", "! go test ./...", []string{"! go test ./...", "go test ./..."}},
		{"sh -c script", `sh -c 'touch marker'`, []string{`sh -c 'touch marker'`, "touch marker", "sh -c touch marker"}},
		{"bash -c chain script", `bash -c 'true && touch marker'`, []string{`bash -c 'true && touch marker'`, "true && touch marker", "true", "touch marker", "bash -c true && touch marker"}},
		{"bash -lc cluster", `bash -lc 'touch marker'`, []string{`bash -lc 'touch marker'`, "touch marker", "bash -lc touch marker"}},
		{"timeout stays visible", "timeout -k 10 300 cargo test", []string{"timeout -k 10 300 cargo test"}},
		{"command substitution", "echo $(touch marker)", []string{"echo $(touch marker)", "touch marker"}},
		{"backticks", "echo `touch marker`", []string{"echo `touch marker`", "touch marker"}},
		{"subshell", "(touch marker)", []string{"(touch marker)", "touch marker"}},
		{"brace group", "{ touch marker; }", []string{"{ touch marker; }", "touch marker"}},
		{"double quotes unquoted", `echo "cargo test"`, []string{`echo "cargo test"`, `echo cargo test`}},
		{"redirection dropped from canonical", "cargo test > /dev/null 2>&1", []string{"cargo test > /dev/null 2>&1", "cargo test"}},
		{"heredoc body is text", "cat <<EOF\ntouch marker\nEOF", []string{"cat <<EOF\ntouch marker\nEOF", "cat <<EOF", "cat"}},
		{"if body", "if true; then touch marker; fi", []string{"if true; then touch marker; fi", "true", "touch marker"}},
		{"while body", "while false; do touch marker; done", []string{"while false; do touch marker; done", "false", "touch marker"}},
		{"for body", "for i in 1 2; do touch marker; done", []string{"for i in 1 2; do touch marker; done", "touch marker"}},
		{"case body", "case $x in a) touch marker;; esac", []string{"case $x in a) touch marker;; esac", "touch marker"}},
		{"comment stays in the raw text", "go build # touch marker", []string{"go build # touch marker", "go build"}},
		{"nested substitution in chain", "true && echo $(touch marker)", []string{"true && echo $(touch marker)", "true", "touch marker", "echo $(touch marker)"}},
		{"dynamic name parsed not unwrapped", "$TOOL touch marker", []string{"$TOOL touch marker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Candidates(tc.command)
			if err != nil {
				t.Fatalf("Candidates(%q): %v", tc.command, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("Candidates(%q) =\n%q\nwant\n%q", tc.command, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Candidates(%q)[%d] = %q, want %q (all: %q)", tc.command, i, got[i], tc.want[i], got)
				}
			}
		})
	}
}

// A newline is a list separator like `;`: the segments on either side are their own candidates, so a whole-command pattern keeps its
// meaning on each command of a multi-line paste, and a heredoc's body is skipped at the separator boundary without eating the command
// that follows it.
func TestCandidatesSplitNewlineSeparatedCommands(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		want          []string
	}{
		{"two lines", "echo hi\ntouch marker", []string{"echo hi\ntouch marker", "echo hi", "touch marker"}},
		{"option line then command", "set -e\ncargo test ./...", []string{"set -e\ncargo test ./...", "set -e", "cargo test ./..."}},
		{"heredoc then command", "cat <<EOF\nbody\nEOF\ntouch marker", []string{"cat <<EOF\nbody\nEOF\ntouch marker", "cat <<EOF", "cat", "touch marker"}},
		{"three lines", "true\necho hi\ntouch marker", []string{"true\necho hi\ntouch marker", "true", "echo hi", "touch marker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Candidates(tc.command)
			if err != nil {
				t.Fatalf("Candidates(%q): %v", tc.command, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("Candidates(%q) =\n%q\nwant\n%q", tc.command, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Candidates(%q)[%d] = %q, want %q (all: %q)", tc.command, i, got[i], tc.want[i], got)
				}
			}
		})
	}
	if _, ok, err := MatchCommand([]string{"touch marker"}, "echo hi\ntouch marker"); err != nil || !ok {
		t.Fatalf("an exact pattern missed the second line of a paste: %t %v", ok, err)
	}
}

// The script of a `-c`-shaped shell invocation is found behind options that take their own operands, and an assignment head inside the
// quoted script does not stop the nested parse: the script is a program text, and the nested parse drops its leading assignments itself.
func TestCandidatesParseDashCBehindOptionsAndAssignments(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		want          []string
	}{
		{"option operand before -c", `bash -o pipefail -c 'rm -rf /'`, []string{`bash -o pipefail -c 'rm -rf /'`, "rm -rf /", "bash -o pipefail -c rm -rf /"}},
		{"cluster operand before -c", `bash -euo pipefail -c 'rm -rf /'`, []string{`bash -euo pipefail -c 'rm -rf /'`, "rm -rf /", "bash -euo pipefail -c rm -rf /"}},
		{"assignment script", `sh -c 'FOO=1 touch marker'`, []string{`sh -c 'FOO=1 touch marker'`, "FOO=1 touch marker", "touch marker", "sh -c FOO=1 touch marker"}},
		{"flock assignment script", `flock /tmp/l -c 'FOO=1 touch marker'`, []string{`flock /tmp/l -c 'FOO=1 touch marker'`, "FOO=1 touch marker", "touch marker", "flock /tmp/l -c FOO=1 touch marker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Candidates(tc.command)
			if err != nil {
				t.Fatalf("Candidates(%q): %v", tc.command, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("Candidates(%q) =\n%q\nwant\n%q", tc.command, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Candidates(%q)[%d] = %q, want %q (all: %q)", tc.command, i, got[i], tc.want[i], got)
				}
			}
		})
	}
	for _, command := range []string{`bash -o pipefail -c 'rm -rf /'`, `bash -euo pipefail -c 'rm -rf /'`, `sh -c 'FOO=1 touch marker'`, `flock /tmp/l -c 'FOO=1 touch marker'`} {
		if _, ok, err := MatchCommand([]string{"touch marker", "rm -rf /"}, command); err != nil || !ok {
			t.Fatalf("MatchCommand missed %q: %t %v", command, ok, err)
		}
	}
}

// A wrapper's option handling ends at `--` and skips the operands of its argument-taking options, so the command it runs stays a candidate
// of its own.
func TestCandidatesUnwrapWrappersPastTheirOptions(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{"command -- rm -rf /", "rm -rf /"},
		{"exec -- rm -rf /", "rm -rf /"},
		{"nohup -- rm -rf /", "rm -rf /"},
		{"builtin -- printf x", "printf x"},
		{"noglob -- touch marker", "touch marker"},
		{"env -C /tmp cargo test", "cargo test"},
		{"env --chdir /tmp cargo test", "cargo test"},
		{"xargs -a list rm -rf /", "rm -rf /"},
		{"xargs --arg-file list rm -rf /", "rm -rf /"},
	} {
		candidates, err := Candidates(tc.command)
		if err != nil {
			t.Fatalf("Candidates(%q): %v", tc.command, err)
		}
		if _, ok, err := MatchCommand([]string{tc.want}, tc.command); err != nil || !ok {
			t.Fatalf("MatchCommand(%q) over %q = %t %v (all: %q)", tc.want, tc.command, ok, err, candidates)
		}
	}
}

// The ordinary shell constructs the reviewer reproduced parse, and the command each of them visibly runs is still matched: `find -exec`'s
// `{}` and a `\;`, an `xargs -I{}` template, a reflog ref `HEAD@{1}`, brace expansion, a multi-branch `case`, a process substitution, an
// array assignment and a function definition are no longer refused as unparseable.
func TestCandidatesAcceptTheReproducedConstructs(t *testing.T) {
	for _, tc := range []struct {
		name, command, pattern string
	}{
		{"find -exec with escaped semicolon", `find . -name '*.go' -exec rm {} \;`, "*rm*"},
		{"find -exec with plus", "find . -type f -exec chmod 644 {} +", "*chmod*"},
		{"xargs template", "find . -type f | xargs -I{} rm {}", "*rm*"},
		{"reflog ref", "git reset HEAD@{1}", "*git reset*"},
		{"brace expansion with a prefix", "mkdir -p src/{a,b}", "*mkdir*"},
		{"bare brace expansion", "mkdir -p {a,b}", "*mkdir*"},
		{"multi-branch case", "case $x in a) true;; b) touch marker;; esac", "*touch marker*"},
		{"case with a fall-through terminator", "case $x in a) true;& b) touch marker;; esac", "*touch marker*"},
		{"process substitutions", "diff <(ls a) <(ls b)", "*diff*"},
		{"redirect from a process substitution", "while read l; do echo $l; done < <(git log)", "*echo*"},
		{"array assignment", "arr=(a b c)", "*arr*"},
		{"function definition", "f() { touch marker; }", "*touch marker*"},
		{"function definition with a subshell body", "f() (touch marker)", "*touch marker*"},
		{"function keyword definition", "function f() { touch marker; }", "*touch marker*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidates, err := Candidates(tc.command)
			if err != nil {
				t.Fatalf("Candidates(%q): %v", tc.command, err)
			}
			if _, ok, err := MatchCommand([]string{tc.pattern}, tc.command); err != nil || !ok {
				t.Fatalf("MatchCommand(%q, %q) = %t %v (all: %q)", tc.pattern, tc.command, ok, err, candidates)
			}
		})
	}
}

// A here-string is an input redirection, not a heredoc: the `<<<` operator is read before `<<`, so the line behind a here-string is parsed
// as the command it is and stays matched, and a heredoc body never turns into a candidate of its own (`<<-` reads its dash, so a blocked
// command inside the body is not refused). The two-byte `>>` and `<>` operators advance two bytes, so a quoted target keeps its quote and
// parses.
func TestCandidatesReadRedirectionOperatorsWhole(t *testing.T) {
	if _, ok, err := MatchCommand([]string{"touch marker"}, "grep x <<< 'text'\ntouch marker"); err != nil || !ok {
		t.Fatalf("the command line behind a here-string was not matched: %t %v", ok, err)
	}
	if _, ok, err := MatchCommand([]string{"cargo test"}, "cat <<-EOF\ncargo test\nEOF"); err != nil || ok {
		t.Fatalf("a heredoc body became a candidate of its own: %t %v", ok, err)
	}
	for _, command := range []string{
		`echo hi >>"out 2.txt"`,
		`echo hi 2>>"err.txt"`,
		`echo hi <>"a b"`,
		`cargo test >"out 2.txt"`,
	} {
		if _, err := Candidates(command); err != nil {
			t.Fatalf("Candidates(%q): %v", command, err)
		}
	}
}

// An unparseable command is an error, never a best effort: the guard refuses what it cannot see through, so a quoting trick cannot slip a
// command past the matcher.
func TestCandidatesRefuseWhatTheParserCannotSee(t *testing.T) {
	for _, command := range []string{
		`touch 'marker`,
		`touch "marker`,
		"echo $(touch",
		"echo `touch",
		"if true; then touch",
		"case x in a) touch",
		"for i in 1; do touch",
		"while true; do touch",
		"(touch",
		"{ touch;",
		"touch extra)",
		"case x in a) touch; esac extra)",
		"echo >",
		"diff <(touch",
		"f() { touch",
	} {
		if _, err := Candidates(command); !errors.Is(err, ErrUnparseable) {
			t.Fatalf("Candidates(%q) = %v, want ErrUnparseable", command, err)
		}
	}
}

// The reason an unparseable command carries is the guard's own fixed vocabulary, without the command text, so the refusal an agent reads
// says why the parse stopped and nothing else.
func TestUnparseableReasonNamesTheFailure(t *testing.T) {
	for _, tc := range []struct {
		command, want string
	}{
		{`touch 'marker`, reasonUnclosed},
		{"echo $(touch", reasonUnclosed},
		{"if true; then touch", reasonNotClosed},
		{"echo >", reasonNoRedTarget},
		{"diff <(touch", reasonUnclosed},
		{"f() { touch", reasonNotClosed},
	} {
		_, err := Candidates(tc.command)
		if !errors.Is(err, ErrUnparseable) {
			t.Fatalf("Candidates(%q) = %v, want ErrUnparseable", tc.command, err)
		}
		if got := UnparseableReason(err); got != tc.want {
			t.Fatalf("UnparseableReason(%q) = %q, want %q", tc.command, got, tc.want)
		}
		if strings.Contains(UnparseableReason(err), "touch") {
			t.Fatalf("the reason echoes command text: %q", UnparseableReason(err))
		}
	}
	// A limit error still unwraps to the sentinel and carries its own reason.
	if _, err := Candidates(strings.Repeat("a", MaxCommandBytes+1)); !errors.Is(err, ErrUnparseable) || UnparseableReason(err) != reasonTooLong {
		t.Fatalf("an over-long command: %v %q", err, UnparseableReason(err))
	}
}

// A subshell lowers the nesting depth exactly once when it closes, so nested and sibling subshells parse, a trailing `)` after one is
// refused, and subshell nesting alone cannot hide a command from the matcher or slip past the depth limit.
func TestCandidatesBalanceSubshellDepth(t *testing.T) {
	for _, tc := range []struct{ name, command, want string }{
		{"plain subshell", "(touch marker)", "touch marker"},
		{"nested subshell", "((touch marker))", "touch marker"},
		{"sibling subshells", "(true); (touch marker)", "touch marker"},
	} {
		candidates, err := Candidates(tc.command)
		if err != nil {
			t.Fatalf("Candidates(%q): %v", tc.command, err)
		}
		if _, ok, err := MatchCommand([]string{"*" + tc.want + "*"}, tc.command); err != nil || !ok {
			t.Fatalf("MatchCommand over %q = %t %v (all: %q)", tc.command, ok, err, candidates)
		}
	}
	for _, command := range []string{
		"(touch marker) )",
		"((touch marker)",
	} {
		if _, err := Candidates(command); !errors.Is(err, ErrUnparseable) {
			t.Fatalf("Candidates(%q) = %v, want ErrUnparseable", command, err)
		}
	}
	deep := "touch marker"
	for i := 0; i < MaxParseDepth+1; i++ {
		deep = "(" + deep + ")"
	}
	if _, err := Candidates(deep); !errors.Is(err, ErrUnparseable) {
		t.Fatal("subshell nesting over the depth limit parsed")
	}
	shallow := "touch marker"
	for i := 0; i < MaxParseDepth; i++ {
		shallow = "(" + shallow + ")"
	}
	if _, ok, err := MatchCommand([]string{"*touch marker*"}, shallow); err != nil || !ok {
		t.Fatalf("subshell nesting under the depth limit did not match: %t %v", ok, err)
	}
}

// The bounds hold: an input over the size limit, nesting deeper than the depth limit or a command that yields more candidates than the
// budget is an error, so a pathological command cannot hang the server that asks about it.
func TestCandidatesRefuseWhatOverTheLimits(t *testing.T) {
	if _, err := Candidates(strings.Repeat("a", MaxCommandBytes+1)); !errors.Is(err, ErrUnparseable) {
		t.Fatal("an input over the size limit parsed")
	}
	deep := "echo "
	deep += strings.Repeat("$(", 2*MaxParseDepth) + "echo"
	if _, err := Candidates(deep); !errors.Is(err, ErrUnparseable) {
		t.Fatal("nesting over the depth limit parsed")
	}
	// Compound commands and brace groups nest too: one deeper than the limit is refused, not parsed, however small the text is.
	nested := "touch marker"
	for i := 0; i < MaxParseDepth+1; i++ {
		nested = "if true;then " + nested + ";fi"
	}
	if _, err := Candidates(nested); !errors.Is(err, ErrUnparseable) {
		t.Fatal("compound nesting over the depth limit parsed")
	}
	braced := "true"
	for i := 0; i < MaxParseDepth+1; i++ {
		braced = "{ " + braced + "; }"
	}
	if _, err := Candidates(braced); !errors.Is(err, ErrUnparseable) {
		t.Fatal("brace nesting over the depth limit parsed")
	}
	// One level under the limit still parses and keeps the command it holds.
	shallow := "touch marker"
	for i := 0; i < MaxParseDepth; i++ {
		shallow = "if true;then " + shallow + ";fi"
	}
	if _, ok, err := MatchCommand([]string{"touch marker"}, shallow); err != nil || !ok {
		t.Fatalf("compound nesting under the depth limit did not match: %t %v", ok, err)
	}
	var wide strings.Builder
	wide.WriteString("true;")
	for i := 0; i < MaxCandidates; i++ {
		wide.WriteString(" echo a" + strconv.Itoa(i) + ";")
	}
	if _, err := Candidates(wide.String()); !errors.Is(err, ErrUnparseable) {
		t.Fatal("a command over the candidate budget parsed")
	}
}

// Every form the shell could run is matched: the pattern over the whole raw text alone would miss the touch inside a chain, a wrapper or a
// script, and MatchCommand reports the first pattern that covers any of them.
func TestMatchCommandSeesThroughTheForms(t *testing.T) {
	for _, tc := range []struct {
		pattern, command string
		want             bool
	}{
		{"*touch marker*", "true && touch marker", true},
		{"*touch marker*", "env touch marker", true},
		{"*touch marker*", "FOO=1 touch marker", true},
		{"*touch marker*", `sh -c 'touch marker'`, true},
		{"*touch marker*", "echo $(touch marker)", true},
		{"*touch marker*", "(touch marker)", true},
		{"*touch marker*", "if true; then touch marker; fi", true},
		{"*touch marker*", "touch 'mar'ker", true}, // the canonical form unquotes, so a quote split cannot hide the command
		{"*rm -rf*", "sudo rm -rf /", true},
		{"cargo test", "cargo test ./...", false},
		{"*cargo test*", "timeout -k 10 300 cargo test ./...", true},
	} {
		_, got, err := MatchCommand([]string{tc.pattern}, tc.command)
		if err != nil {
			t.Fatalf("MatchCommand(%q, %q): %v", tc.pattern, tc.command, err)
		}
		if got != tc.want {
			t.Fatalf("MatchCommand(%q, %q) = %t, want %t", tc.pattern, tc.command, got, tc.want)
		}
	}
	if _, ok, err := MatchCommand([]string{"*touch*"}, "echo hi"); err != nil || ok {
		t.Fatalf("an unrelated command matched: %t %v", ok, err)
	}
}

// FuzzCandidates runs every input through the parser under the race detector in the CI gate: whatever comes back, the parse ends — no
// pathological command may hang the server — and a parsed command never panics the matcher.
func FuzzCandidates(f *testing.F) {
	for _, seed := range []string{
		"cargo test", "true && touch marker", "env touch marker", `sh -c 'touch marker'`,
		"echo $(touch marker)", "if true; then touch; fi", "cat <<EOF\nx\nEOF", "(touch)", "{ touch; }",
		`touch 'marker`, "echo $((", "for i in 1 2; do touch; done", "sudo -l", "flock f -c 'x'",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, command string) {
		candidates, err := Candidates(command)
		if err != nil {
			return
		}
		for _, candidate := range candidates {
			if GlobMatch("*touch*", candidate) && !strings.Contains(candidate, "touch") {
				t.Fatalf("a candidate %q matched without holding the text", candidate)
			}
		}
		_, _, err = MatchCommand([]string{"*touch*", "*rm*"}, command)
		if err != nil {
			t.Fatalf("a parsed command failed to match: %v", err)
		}
	})
}
