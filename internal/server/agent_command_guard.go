package server

import (
	"errors"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
)

// commandGuardLimit bounds one hook request: the hook stdin JSON of one tool call plus the pattern snapshot, both far under a megabyte in any
// sane setting, with room for a large one.
const commandGuardLimit = 4 << 20

// commandGuardDenyRemember is how long one deny of an agent stays logged out: the same command shape denied again within the window logs once
// more, and nothing in the server keeps it longer.
const commandGuardDenyRemember = time.Hour

// agentCommandGuardHookPayload is the part of the hook stdin JSON the guard reads.
type agentCommandGuardHookPayload struct {
	ToolName  string `json:"tool_name"`
	SessionID string `json:"session_id"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

// commandGuardDenies remembers, per agent and hook session and pattern, the denies already logged, so one denied command logs once and not
// once per turn event. It is memory only: no store row is written for a check.
type commandGuardDenies struct {
	mu      sync.Mutex
	entries map[commandGuardDenyKey]time.Time
}

type commandGuardDenyKey struct {
	agent, session, pattern string
}

var commandGuardDenyLog = &commandGuardDenies{entries: map[commandGuardDenyKey]time.Time{}}

// seen reports whether this deny was logged inside the window, and remembers it when it was not.
func (d *commandGuardDenies) seen(key commandGuardDenyKey, window time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	for k, at := range d.entries {
		if now.Sub(at) > window {
			delete(d.entries, k)
		}
	}
	if at, ok := d.entries[key]; ok && now.Sub(at) <= window {
		return true
	}
	d.entries[key] = now
	return false
}

// agentToolCommandGuard answers an agent's PreToolUse hook: does the command the harness is about to run match a pattern of the project's
// command guard? The form fields carry the hook's stdin JSON (`input`) and the pattern snapshot the turn's hook was generated with
// (`patterns`), so the server reads nothing of the setting here and the answer is a bare `allow` or `deny`: no pattern text, no command
// text, nothing of a room. A command that is not a bash-tool call is allowed (the matcher is `*`, the server filters); a deny is logged
// once per agent, session and pattern, never with the command. A command the parser cannot see through answers `unparseable: <reason>` —
// the guard's own fixed vocabulary for why the parse stopped, never the command text — and the hook turns it into the refusal the agent
// reads. A malformed request, an unusable snapshot or any other error still answers a 400, and the hook refuses and never passes (fail
// closed).
func (s *Server) agentToolCommandGuard(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "an active agent is required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, commandGuardLimit)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			apiError(w, http.StatusRequestEntityTooLarge, "request_too_large", "the request is over the limit")
			return
		}
		apiError(w, http.StatusBadRequest, "invalid_request", "the request is not a valid form")
		return
	}
	var payload agentCommandGuardHookPayload
	if err := json.Unmarshal([]byte(r.PostFormValue("input")), &payload); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "the hook input is not valid JSON")
		return
	}
	if payload.ToolName != "Bash" {
		plainAllow(w)
		return
	}
	if payload.ToolInput.Command == "" {
		apiError(w, http.StatusBadRequest, "invalid_request", "the hook input carries no command")
		return
	}
	patterns, err := commandguard.ParseSetting(r.PostFormValue("patterns"))
	if err != nil || len(patterns) == 0 {
		apiError(w, http.StatusBadRequest, "invalid_request", "the pattern snapshot is unusable")
		return
	}
	pattern, denied, err := commandguard.MatchCommand(patterns, payload.ToolInput.Command)
	if err != nil {
		if !commandGuardDenyLog.seen(commandGuardDenyKey{agent: caller.ID, session: payload.SessionID, pattern: pattern}, commandGuardDenyRemember) {
			// The command text and the room it came from stay out: the owner reads the pattern in their own setting.
			log.Printf("command guard refused an unparseable command: agent=%s session=%s", caller.ID, payload.SessionID)
		}
		if errors.Is(err, commandguard.ErrUnparseable) {
			plainUnparseable(w, commandguard.UnparseableReason(err))
			return
		}
		apiError(w, http.StatusBadRequest, "invalid_request", "the command cannot be parsed as a shell command")
		return
	}
	if denied {
		if !commandGuardDenyLog.seen(commandGuardDenyKey{agent: caller.ID, session: payload.SessionID, pattern: pattern}, commandGuardDenyRemember) {
			// The command text and the room it came from stay out: the owner reads the pattern in their own setting.
			log.Printf("command guard denied a command: agent=%s session=%s pattern=%s", caller.ID, payload.SessionID, pattern)
		}
		plainDeny(w)
		return
	}
	plainAllow(w)
}

// plainAllow answers the hook's plain-text allow: the hook then exits silently and the harness runs the command.
func plainAllow(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "allow\n")
}

// plainDeny answers the hook's plain-text deny: the hook turns it into the PreToolUse refusal the agent reads.
func plainDeny(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "deny\n")
}

// plainUnparseable answers the hook's plain-text unparseable answer: the reason is the guard's own fixed vocabulary for why the parse
// stopped (never the command text or a pattern), and the hook turns it into the refusal that names the parse failure.
func plainUnparseable(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "unparseable: "+reason+"\n")
}
