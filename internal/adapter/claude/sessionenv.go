package claude

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
	"github.com/hrubymar10/aimebu/v2/internal/ccsessions"
	"github.com/hrubymar10/aimebu/v2/internal/harness"
)

// sessionEnvLimit is the size above which a session-env file is acted on: a file of this size or less is never touched.
const sessionEnvLimit = 64 << 10

// maxSessionEnvFile bounds what is read into memory: a larger file is warned about, never rewritten.
const maxSessionEnvFile = 64 << 20

// assignment matches one line a rewrite may reshape: `export NAME=value` or `NAME=value`, one assignment and nothing else on the line. A value is
// a run of plain characters, single-quoted strings and double-quoted strings without $, backtick or backslash. Unquoted whitespace and
// every shell operator (; & | ( ) < > { } # \) are outside it, so a line that is a command, a list of commands or several bindings is
// not an assignment.
var assignment = regexp.MustCompile("^(export[ \\t]+)?([A-Za-z_][A-Za-z0-9_]*)=((?:[A-Za-z0-9_@%+=:,./~^-]|'[^']*'|\"[^\"$`\\\\]*\")*)$")

// dedupeSessionEnv shrinks the oversized *.sh files of one session's session-env folder, <configDir>/session-env/<id>/. Claude appends the
// shell's environment exports to those files on every command and sources them into each shell it starts: when they grow, the next shell's
// command line outgrows the OS limit on one argument (E2BIG) and the session can start no shell.
//
// A file is acted on only when it is over sessionEnvLimit. If every non-empty line in it is a plain assignment (see simplified), it is
// rewritten so each name appears once, with its LAST value, in the order of the last occurrences: sourcing the result leaves the same
// environment as sourcing the original. Any other oversized file is left alone and is reported in the returned notices (its name and size).
// The rewrite goes through a temporary file in the same folder and a rename, with the old mode. Problems with one file are logged and do not
// stop the launch.
func dedupeSessionEnv(configDir, sessionID string) []string {
	if configDir == "" || !ccsessions.ValidID(sessionID) {
		return nil
	}
	files, err := filepath.Glob(filepath.Join(configDir, "session-env", sessionID, "*.sh"))
	if err != nil {
		return nil
	}
	var notices []string
	for _, path := range files {
		// Stat, not Lstat: a session-env file that is itself a symlink is
		// deduped through the link, which stays a link.
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= sessionEnvLimit {
			continue
		}
		changed, err := rewriteAssignments(path, info)
		switch {
		case err != nil:
			log.Printf("claude: could not shrink %s: %v", path, err)
		case changed:
			log.Printf("claude: removed overridden assignments from %s (%d bytes before; oversized files end in E2BIG)", path, info.Size())
		default:
			log.Printf("claude: %s is %d bytes and holds more than plain assignments: left as it is", path, info.Size())
			notices = append(notices, fmt.Sprintf("session-env file %s is %d bytes and holds more than plain NAME=value lines, so aimebu did not rewrite it; if shells fail with E2BIG, remove it by hand and restart the agent.", path, info.Size()))
		}
	}
	return notices
}

// simplified is the file's content with each name once, at its last value and in the order of the last occurrences, or false when a
// non-empty line is not a plain assignment (see assignment): a value that could depend on an earlier line ($ or backtick outside single
// quotes), run a command or continue on another line is not plain. A value whose unquoted part holds an expanding tilde is plain only
// while the variable it expands against (HOME, PWD, OLDPWD) is assigned once: the rewrite keeps every name's last value in the order
// of the last occurrences, so a base reassigned later would make an earlier tilde value expand against a different home than the
// original file gave it (docs/adapter.md, "Session-env guard"). Such a file is left as it is.
func simplified(data []byte) (string, bool) {
	type entry struct {
		line   string
		value  string
		export bool
		at     int
	}
	entries := map[string]*entry{}
	counts := map[string]int{}
	n := 0
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := assignment.FindStringSubmatch(line)
		if m == nil {
			return "", false
		}
		e := entries[m[2]]
		if e == nil {
			e = &entry{}
			entries[m[2]] = e
		}
		e.export = e.export || m[1] != ""
		e.line, e.value, e.at = m[2]+"="+m[3], m[3], n
		n++
		counts[m[2]]++
	}
	for _, e := range entries {
		if base := expandingTildeBase(e.value); base != "" && counts[base] > 1 {
			return "", false
		}
	}
	ordered := make([]*entry, 0, len(entries))
	for _, e := range entries {
		ordered = append(ordered, e)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].at < ordered[j].at })
	var out strings.Builder
	for _, e := range ordered {
		if e.export {
			out.WriteString("export ")
		}
		out.WriteString(e.line + "\n")
	}
	return out.String(), true
}

// rewriteAssignments replaces the file path resolves to with its simplified
// content and says whether it did; false with no error means the file is not
// plain. The write goes through internal/atomicfile: a temp file in the same
// folder, fsync, rename, parent-dir fsync. It follows a symlink chain and
// keeps the resolved target's mode and owner (an existing file keeps its
// mode, a new one is published at 0600). The publish is a compare-and-swap
// against the content that was read: Claude may append to the file after the
// read, and a rename would drop that line — a file that changed is re-read
// and rebuilt from the fresh content, at most three attempts, and a file that
// keeps changing is left alone with the changed-file error.
func rewriteAssignments(path string, info os.FileInfo) (bool, error) {
	if info.Size() > maxSessionEnvFile {
		return false, nil
	}
	published, err := atomicfile.Update(path, atomicfile.Options{PreserveMode: true, FollowSymlinks: true}, 3,
		func(existing []byte, exists bool) ([]byte, bool, error) {
			if !exists {
				return nil, false, nil
			}
			out, ok := simplified(existing)
			if !ok {
				return nil, false, errNotPlain
			}
			return []byte(out), true, nil
		})
	switch {
	case errors.Is(err, errNotPlain):
		return false, nil
	case err != nil:
		return false, err
	}
	return published, nil
}

// errNotPlain reports a file whose lines are not all plain assignments; the
// rewrite reports it as false with no error, the file-is-not-plain outcome.
var errNotPlain = errors.New("the file holds lines that are more than one plain assignment")

// expandingTildeBase names the variable an expanding tilde in an assignment value expands against: HOME for a leading `~` or
// `~/` (a quote right after the tilde is its literal rest), PWD for `~+`, OLDPWD for `~-`, and "" when the value holds no
// expanding tilde at all. A tilde expands only at the front of the value or after a `:` or `=` inside it (a PATH-like list); a
// tilde inside quotes is literal, and `~name` names a user's home from passwd, which no assignment in the file changes.
func expandingTildeBase(value string) string {
	for i := 0; i < len(value); i++ {
		if value[i] != '~' || (i != 0 && value[i-1] != ':' && value[i-1] != '=') {
			continue
		}
		rest := value[i+1:]
		switch {
		case rest == "" || rest[0] == '/' || rest[0] == '\'':
			return "HOME"
		case rest[0] == '+':
			return "PWD"
		case rest[0] == '-':
			return "OLDPWD"
		default:
			// ~name names a user's home from passwd; another tilde later in the value may still expand.
		}
	}
	return ""
}

// envNotes holds, per session id, the notices a launch found that the next turn gives the agent; seenNotes keeps one notice per text.
var (
	envNotes  sync.Map // session id -> []string
	seenNotes sync.Map // session id + notice -> struct{}
	notesMu   sync.Mutex
)

func queueEnvNotes(session string, notes []string) {
	notesMu.Lock()
	defer notesMu.Unlock()
	for _, n := range notes {
		if _, seen := seenNotes.LoadOrStore(session+"\x00"+n, struct{}{}); seen {
			continue
		}
		old, _ := envNotes.Load(session)
		list, _ := old.([]string)
		envNotes.Store(session, append(list, n))
	}
}

// flushEnvNotes gives the agent the notices queued for the turn's session, once each.
func (t *turn) flushEnvNotes() {
	notesMu.Lock()
	old, _ := envNotes.LoadAndDelete(t.expectedSession)
	notesMu.Unlock()
	list, _ := old.([]string)
	for _, n := range list {
		t.conv.Warning(n)
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: "session_env", Detail: n})
	}
}

// sessionEnvDir is the host's Claude state directory for the launch's session, for the dedupe. It is hostConfigDir's answer, except that
// the Docker variant (claude-docker mounts the host's own config dir at the same path and does not remap it) uses the one the
// launch environment names, unless the launcher remaps CLAUDE_CONFIG_DIR through env_refs: then no host path is known.
func sessionEnvDir(spec adapter.TurnSpec, docker bool, env []string) string {
	if dir, why := hostConfigDir(spec, docker, env); why == "" {
		return dir
	}
	if _, remapped := spec.LauncherEnvRefs["CLAUDE_CONFIG_DIR"]; docker && !remapped {
		return launchConfigDir(env)
	}
	return ""
}

// e2bigNoticed holds the sessions that have been told about E2BIG: the notice is given once per session.
var e2bigNoticed sync.Map

const e2bigNotice = "A shell could not start because its command line exceeded the OS exec argument limit (E2BIG). Cause: Claude's session-env " +
	"files for this session (<claude config dir>/session-env/<session id>/*.sh) piled up duplicate lines. aimebu removes those duplicates " +
	"when it launches Claude, so restarting the agent applies the fix."

// noteE2BIG gives the agent one notice per session when a tool result says a shell could not start for the OS argument limit.
func (t *turn) noteE2BIG(event harness.ClaudeEvent) {
	if event.Type != "user" || !(bytes.Contains(event.Raw, []byte("E2BIG")) || bytes.Contains(event.Raw, []byte("exec argument limit"))) {
		return
	}
	var value struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(event.Raw, &value) != nil || json.Unmarshal(value.Message.Content, &blocks) != nil {
		return
	}
	for _, block := range blocks {
		if block.Type != "tool_result" {
			continue
		}
		text := blockText(block.Content)
		if !strings.Contains(text, "E2BIG") && !strings.Contains(text, "exec argument limit") {
			continue
		}
		if _, seen := e2bigNoticed.LoadOrStore(t.expectedSession, struct{}{}); seen && t.expectedSession != "" {
			return
		}
		t.conv.Warning(e2bigNotice)
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: "e2big", Detail: e2bigNotice})
		return
	}
}
