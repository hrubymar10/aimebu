package codex

// The per-turn command guard for Codex: a PreToolUse hook generated into the turn's per-agent runtime directory, passed to codex with `-c`
// for that turn only, so nothing outside the turn's own runtime (the person's shared CODEX_HOME in a container included) is touched. The
// hook script posts the command Codex hands it to the server's POST /api/agent/command-guard with the turn's agent key and the snapshot the
// turn carries, and turns the answer into the PreToolUse deny JSON — or refuses when it cannot get an answer, so the guard fails closed
// (docs/adapter.md, "Command guard"). The script needs only POSIX sh, curl and mktemp, which the harness image and a Mac both have, like the
// commit guard's hooks (internal/adapter/commitguard.go).
//
// A hook outside the user's config is not trusted by Codex, so the turn that installs it also bypasses hook trust for itself: the cold exec
// turn passes --dangerously-bypass-hook-trust, and a warm app-server turn carries bypass_hook_trust in its thread/start (warm_turn.go). The
// snapshot rides in the fingerprint (warm_launch.go), so a changed guard ends a warm process instead of outliving its turn.

import (
	"crypto/sha256"
	"encoding/hex"

	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
)

// commandGuardSubdir is the runtime subdirectory the hook's script and pattern snapshot live in, under the same per-agent directory the
// output schema uses.
const commandGuardSubdir = "command-guard"

// commandGuardFailReason is the deny reason of a hook that could not get an answer: the turn must not pass a command the guard could not
// look at. The refusal for a matched command is the shared one (commandguard.Refusal), and the refusal for a command the server could not
// parse names the parse failure (commandGuardParseReason, with the reason the server answered).
const commandGuardFailReason = "The command guard could not be asked; the command is refused; run it through the aimebu run_command tool."

// commandGuardParseReason is the deny reason the hook builds from an `unparseable: <reason>` answer: the agent reads why the parse stopped
// instead of a bare refusal. The reason is the server's fixed vocabulary, never the command text.
const commandGuardParseReason = "The command guard could not parse the command: "

// commandGuardHookTTL is the connect and total timeout of the hook's curl, in seconds: the hook must answer in seconds, never minutes, and
// any failure refuses.
const (
	commandGuardConnectSeconds = 2
	commandGuardMaxSeconds     = 5
)

// commandGuardJSON is a PreToolUse deny answer with the given reason, built once per generation instead of inside the script.
// Codex feeds a deny in the hook's own result shape, {"decision":"block","reason":…}, back to the model as the blocked tool
// call's output, so the model reads the refusal; the hookSpecificOutput permissionDecision shape only blocks, and the model
// never sees why (probed against codex 0.180.0).
func commandGuardJSON(reason string) string {
	data, err := json.Marshal(map[string]any{"decision": "block", "reason": reason})
	if err != nil {
		return `{"decision":"block","reason":"command guard denied"}`
	}
	return string(data)
}

// tomlString quotes a value as a TOML basic string: like strconv.Quote for the printable ASCII paths the runtime carries, and with \u
// escapes for anything else, which TOML accepts where strconv.Quote's \xNN form is outside its grammar.
func tomlString(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '"':
			b.WriteString(`\"`)
		case c == '\\':
			b.WriteString(`\\`)
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c < 0x20 || c == 0x7f:
			const digits = "0123456789abcdef"
			b.WriteString(`\u00` + string(digits[c>>4]) + string(digits[c&0xf]))
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// commandGuard prepares the hook in the runtime directory dir: it writes or removes the script and the snapshot, and returns the `-c`
// config overrides that install the hook for the turn, the digest the warm fingerprint folds in, and whether a hook is installed at all. A
// turn with no pattern, a non-normal mode or no agent access installs nothing and clears a stale hook, so an emptied setting stops applying
// at the next turn.
func (a *Adapter) commandGuard(spec adapter.TurnSpec, dir string) (configArgs []string, digest string, installed bool, err error) {
	sub := filepath.Join(dir, commandGuardSubdir)
	if spec.Mode != adapter.ModeNormal || len(spec.Agent.CommandGuardPatterns) == 0 || spec.AgentTools == nil {
		if err := os.RemoveAll(sub); err != nil {
			return nil, "", false, err
		}
		return nil, "", false, nil
	}
	if err := os.MkdirAll(sub, 0700); err != nil {
		return nil, "", false, err
	}
	docker := a.variant() == "docker"
	var base string
	if docker {
		base, _, err = adapter.DockerMCPAt(spec.AgentTools, spec.Agent.ID, spec.AgentServerURL)
	} else {
		base, _, err = adapter.NativeMCP(spec.AgentTools, spec.Agent.ID)
	}
	if err != nil {
		return nil, "", false, err
	}
	base = strings.TrimSuffix(base, "/api/agent/mcp")

	patternPath := filepath.Join(sub, "patterns")
	visiblePatterns, err := adapter.VisiblePath(spec, patternPath)
	if err != nil {
		return nil, "", false, err
	}
	scriptPath := filepath.Join(sub, "hook.sh")
	visibleScript, err := adapter.VisiblePath(spec, scriptPath)
	if err != nil {
		return nil, "", false, err
	}
	patterns := strings.Join(spec.Agent.CommandGuardPatterns, "\n") + "\n"
	script := commandGuardScript(base, visiblePatterns, commandGuardJSON(commandguard.Refusal), commandGuardJSON(commandGuardFailReason))

	if err := writePrivate(patternPath, []byte(patterns)); err != nil {
		return nil, "", false, err
	}
	if err := writePrivate(scriptPath, []byte(script)); err != nil {
		return nil, "", false, err
	}
	if err := os.Chmod(scriptPath, 0700); err != nil {
		return nil, "", false, err
	}
	sum := sha256.New()
	sum.Write([]byte(script))
	sum.Write([]byte{0})
	sum.Write([]byte(patterns))
	digest = hex.EncodeToString(sum.Sum(nil))
	// The hook command string is `sh '<script>'`, TOML-encoded, so a path with spaces or quotes survives the -c value byte for byte.
	command := "sh " + tomlString(visibleScript)
	value := `hooks.PreToolUse=[{matcher="*",hooks=[{type="command",command=` + tomlString(command) + `}]}]`
	return []string{"-c", value}, digest, true, nil
}

// commandGuardScript is the hook script's body. The base URL and the snapshot's visible path are embedded at generation time; the deny
// answers are built literals. Every failure path prints a deny, so the hook refuses whenever it cannot get an allow from the server. An
// `unparseable: <reason>` answer is denied with the parse failure and its reason, built around the reason the server sent.
func commandGuardScript(base, patternPath, denyJSON, failJSON string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# Generated by aimebu from the project's command guard setting on this turn; do not edit.\n")
	b.WriteString("refuse() { printf '%s\\n' " + shellSingleQuoted(failJSON) + "; exit 0; }\n")
	b.WriteString("unparseable() { printf '%s\\n' " + shellSingleQuoted(`{"decision":"block","reason":"`+commandGuardParseReason) + "\"$1\"" + shellSingleQuoted(`"}`) + "; }\n")
	b.WriteString(`[ -n "${AIMEBU_AGENT_KEY-}" ] || refuse` + "\n")
	b.WriteString(`in=$(mktemp "${TMPDIR:-/tmp}/aimebu-guard.XXXXXX") || refuse` + "\n")
	b.WriteString(`h=$(mktemp "${TMPDIR:-/tmp}/aimebu-guard.XXXXXX") || refuse` + "\n")
	b.WriteString("trap 'rm -f \"$in\" \"$h\"' EXIT\n")
	b.WriteString(`cat > "$in"` + "\n")
	b.WriteString(`printf 'Authorization: Bearer %s\n' "$AIMEBU_AGENT_KEY" > "$h"` + "\n")
	b.WriteString(`out=$(curl -sS --connect-timeout ` + strconv.Itoa(commandGuardConnectSeconds) +
		` --max-time ` + strconv.Itoa(commandGuardMaxSeconds) +
		` -H "@$h" --data-urlencode "input@$in" --data-urlencode "patterns@` + patternPath +
		`" -w '\n%{http_code}' ` + base + `/api/agent/command-guard 2>/dev/null)` + "\n")
	b.WriteString(`code=$(printf '%s' "$out" | tail -n 1)` + "\n")
	b.WriteString(`body=$(printf '%s' "$out" | sed '$d')` + "\n")
	b.WriteString(`if [ "$code" = 200 ] && [ "$body" = allow ]; then exit 0; fi` + "\n")
	b.WriteString(`if [ "$code" = 200 ] && [ "$body" = deny ]; then printf '%s\n' ` + shellSingleQuoted(denyJSON) + `; exit 0; fi` + "\n")
	b.WriteString(`case "$body" in 'unparseable: '*) unparseable "${body#unparseable: }"; exit 0;; esac` + "\n")
	b.WriteString("refuse\n")
	return b.String()
}

// shellSingleQuoted renders a value as one POSIX single-quoted shell word: a single quote in the value closes the word, holds an escaped
// quote and opens again.
func shellSingleQuoted(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// removeStaleCommandGuardRules deletes the execpolicy rules file an older build wrote into the agent's generated CODEX_HOME
// (`rules/aimebu-guard.rules`, written by the writeCommandGuardRules the per-turn PreToolUse hook replaced) and removes the `rules`
// directory when the deletion leaves it empty. Codex keeps reading the file for as long as it exists, so every prepared turn clears it,
// whatever the turn's mode or whether a guard is installed; the hook's own command-guard directory is managed per turn by commandGuard.
func removeStaleCommandGuardRules(dir string) error {
	rules := filepath.Join(dir, "rules")
	if err := os.Remove(filepath.Join(rules, "aimebu-guard.rules")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(rules)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(entries) == 0 {
		if err := os.Remove(rules); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
