package server

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
)

// commitGuardLimit bounds the text one check carries: a commit message, or the added lines of a staged diff (a large generated file is megabytes).
const commitGuardLimit = 32 << 20

// agentCommitGuardRequest is the body of POST /api/agent/commit-guard as JSON.
type agentCommitGuardRequest struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// agentToolCommitGuard answers an agent's commit hook: does this commit message ("message") or this staged diff ("staged", `git diff --cached
// -U0`) hold a pattern of the owner's list? The server reads the list itself (commitguard.PatternsPath) at each call, so the list never reaches
// an agent or a container, and the answer names the matching substring, its place and the place of the matching pattern (server file or project
// setting, and its line), never the list. The calling agent's project's own patterns (settings_project.commit_guard_patterns) are checked on top
// of the file: the union of both lists, never another project's. No file and no project patterns, or no pattern in either, answers ok.
// A file that exists but cannot be read or compiled answers 409 (the hook refuses the commit, it does not pass it). The hook sends the text as is
// (text/plain, kind in the query) and asks for a plain-text answer, so it needs no JSON in a shell; JSON in and out is the same route.
func (s *Server) agentToolCommitGuard(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "an active agent is required")
		return
	}
	var kind, text string
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var req agentCommitGuardRequest
		if !readJSONLimit(w, r, &req, commitGuardLimit+4<<10) {
			return
		}
		kind, text = req.Kind, req.Text
	} else {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, commitGuardLimit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				apiError(w, http.StatusRequestEntityTooLarge, "request_too_large", "the text to check is over the limit")
				return
			}
			apiError(w, http.StatusBadRequest, "invalid_request", "the body could not be read")
			return
		}
		kind, text = r.URL.Query().Get("kind"), string(data)
	}
	if kind != "message" && kind != "staged" {
		apiError(w, http.StatusBadRequest, "invalid_request", `kind is "message" or "staged"`)
		return
	}
	plain := strings.HasPrefix(r.Header.Get("Accept"), "text/plain")
	patterns, err := commitguard.Load(commitguard.PatternsPath())
	if err != nil {
		code := "pattern_file_unreadable"
		if errors.Is(err, commitguard.ErrDoesNotCompile) {
			code = "pattern_file_does_not_compile"
		}
		if plain {
			commitGuardPlain(w, http.StatusConflict, "error\t"+code)
			return
		}
		apiError(w, http.StatusConflict, code, err.Error())
		return
	}
	// The project's own list is checked on top of the server-wide file. It was validated on save, so a text that no longer parses (a row
	// edited by hand) fails closed like a broken file: the hook refuses and names no pattern.
	projectText, perr := s.Store.ProjectCommitGuardPatterns(r.Context(), caller.ProjectID)
	var projectPatterns *commitguard.Patterns
	if perr == nil {
		projectPatterns, perr = commitguard.ParseSetting(projectText)
	}
	if perr != nil {
		code := "pattern_file_unreadable"
		if errors.As(perr, new(*commitguard.LineError)) {
			code = "pattern_file_does_not_compile"
		}
		if plain {
			commitGuardPlain(w, http.StatusConflict, "error\t"+code)
			return
		}
		apiError(w, http.StatusConflict, code, "the project's commit guard patterns cannot be used")
		return
	}
	patterns = commitguard.Union(patterns, projectPatterns)
	var hit commitguard.Hit
	var found bool
	if kind == "message" {
		hit, found = patterns.Message(text)
	} else {
		hit, found = patterns.Added(text)
	}
	switch {
	case plain && found:
		commitGuardPlain(w, http.StatusOK, "match\t"+oneLine(hit.Where)+"\t"+oneLine(hit.Match)+"\t"+oneLine(hit.Pattern))
	case plain:
		commitGuardPlain(w, http.StatusOK, "ok")
	case found:
		writeJSON(w, http.StatusOK, map[string]string{"match": hit.Match, "where": hit.Where, "pattern": hit.Pattern})
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func commitGuardPlain(w http.ResponseWriter, status int, line string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, line+"\n")
}

// oneLine keeps a field of the plain answer on its line: a tab or a line break in a file name or a match becomes a space.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, s)
}
