package adapter

import (
	"strings"
)

// The commit guard refuses an agent's commit whose message, or whose added lines, match a pattern the owner keeps in a local file. The owner's
// prohibited-substring list used to live only in briefs and in his own pre-push hook, so a slip was found late; the guard finds it at commit
// time. It rides on the same environment-injected git config as the checkout guard (checkoutguard.go): a commit-msg hook and a pre-commit hook
// that exist only in the agent's process, run in addition to the repository's own hooks, and need git 2.54. (That injected config also carries
// the checkout guard's reference-transaction hook and the local author guard's pre-commit hook, which need no server; they are described in
// checkoutguard.go.)
//
// The hooks do no matching. They post the commit message, or the staged diff (`git diff --cached -U0`), with curl to the server's
// POST /api/agent/commit-guard (internal/server/agent_commit_guard.go) as the agent, and the server matches against the pattern file it reads
// itself (internal/commitguard): one matcher on every platform, and the file never enters a container. A hook needs only git, curl, mktemp and
// POSIX sh, which the harness image has and a Mac has. The hook refuses when it cannot get an answer. `--no-verify` skips both hooks: this is a
// slip guard, not a security boundary.

// commitGuardURLEnvName names the variable that holds the server's address as the agent's process reaches it (the host's address natively,
// host.docker.internal or the launcher's address from a container). The key is the agent's own AIMEBU_AGENT_KEY.
const commitGuardURLEnvName = "AIMEBU_COMMIT_GUARD_URL"

// commitGuardFunction is both hooks' body. Its first argument is the kind (message or staged), its second the message file for a message. It builds
// the text with git alone, posts it with the key in a header file (so the key is in no argument list), and turns the answer into a refusal.
// A refusal names the matching text, its place and the pattern's place in its list (never the pattern). The answer's first line is `ok`, `match<TAB>where<TAB>substring<TAB>pattern place` or
// `error<TAB>code` (HTTP 200 or 409); anything else is a failure to get an answer, and refuses.
const commitGuardFunction = `g() { ` +
	`no() { echo "commit guard could not reach aimebu${1:+ ($1)}; tell the person in your home room" >&2; }; ` +
	`[ -n "$` + commitGuardURLEnvName + `" ] && [ -n "$AIMEBU_AGENT_KEY" ] || { no "no server address or key"; return 1; }; ` +
	`d=$(mktemp -d 2>/dev/null) || { no "no temporary directory"; return 1; }; trap 'rm -rf "$d"' EXIT; trap 'exit 1' INT TERM HUP; ` +
	`if [ "$1" = message ]; then cat "$2" >"$d/in"; else git -c core.quotePath=false diff --cached -U0 --no-color --no-ext-diff --no-renames --diff-filter=ACMR >"$d/in" 2>/dev/null || { rm -rf "$d"; echo "commit guard: git diff failed; tell the person in your home room" >&2; return 1; }; [ -s "$d/in" ] || { rm -rf "$d"; return 0; }; fi; ` +
	`printf 'Authorization: Bearer %s\n' "$AIMEBU_AGENT_KEY" >"$d/h"; ` +
	`out=$(curl -sS --max-time 30 -H "@$d/h" -H 'Accept: text/plain' -H 'Content-Type: text/plain' --data-binary "@$d/in" -w '\n%{http_code}' "$` + commitGuardURLEnvName + `/api/agent/commit-guard?kind=$1" 2>/dev/null); rm -rf "$d"; ` +
	`code=$(printf '%s\n' "$out" | tail -n 1); body=$(printf '%s\n' "$out" | sed '$d' | head -n 1); ` +
	`case "$code" in 200|409) ;; 413) echo "commit guard: the text to check is too large; tell the person in your home room" >&2; return 1;; 000|"") no "no answer"; return 1;; *) no "HTTP $code"; return 1;; esac; ` +
	`tab=$(printf '\t'); verdict=$(printf '%s\n' "$body" | cut -d "$tab" -f 1); where=$(printf '%s\n' "$body" | cut -d "$tab" -f 2); text=$(printf '%s\n' "$body" | cut -d "$tab" -f 3); pat=$(printf '%s\n' "$body" | cut -d "$tab" -f 4-); ` +
	`case "$verdict" in ok) return 0;; ` +
	`match) if [ "$where" = message ]; then printf 'commit guard: refused: the commit message contains "%s"%s: reword or remove it. This check is a slip guard, not a security boundary.\n' "$text" "${pat:+ (pattern: $pat)}" >&2; else printf 'commit guard: refused: the added line %s contains "%s"%s: reword or remove it. This check is a slip guard, not a security boundary.\n' "$where" "$text" "${pat:+ (pattern: $pat)}" >&2; fi; return 1;; ` +
	`error) case "$where" in pattern_file_does_not_compile) echo "commit guard: the owner's pattern file does not compile; tell the person in your home room" >&2;; *) echo "commit guard: the owner's pattern file cannot be read; tell the person in your home room" >&2;; esac; return 1;; ` +
	`*) no "unexpected answer"; return 1;; esac; }; `

// commitGuardSettings are the git config entries (key, value) that define the commit guard's two hooks.
func commitGuardSettings() [][2]string {
	return [][2]string{
		{"hook.aimebu-commit-msg.event", "commit-msg"}, {"hook.aimebu-commit-msg.command", commitGuardFunction + `g message "$1"`},
		{"hook.aimebu-pre-commit.event", "pre-commit"}, {"hook.aimebu-pre-commit.command", commitGuardFunction + `g staged`},
	}
}

// commitGuardURL is the server's address as the agent's process reaches it: the turn's server URL natively, and for a container the address the
// harness's MCP endpoint uses (DockerMCPAt: host.docker.internal for a loopback server, or the launcher's own). Empty when the turn has no
// agent access (nothing can be asked), and then the guard is not set.
func commitGuardURL(spec TurnSpec, docker bool) string {
	if spec.AgentTools == nil {
		return ""
	}
	var endpoint string
	var err error
	if docker {
		endpoint, _, err = DockerMCPAt(spec.AgentTools, spec.Agent.ID, spec.AgentServerURL)
	} else {
		endpoint, _, err = NativeMCP(spec.AgentTools, spec.Agent.ID)
	}
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(endpoint, "/api/agent/mcp")
}
