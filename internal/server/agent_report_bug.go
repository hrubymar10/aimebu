package server

import (
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// bugReportTargetEnvVar names the agent that receives report_bug reports: an agent ID, or slug@project as dm_agent reads it. Unset, unresolvable,
// the reporter itself or not active, the report goes to the instance owner instead, never to the reporter's own lead. Read at each report, like
// remoteMachinesEnvVar, so a restart is not needed to change it.
const bugReportTargetEnvVar = "AIMEBU_BUG_REPORT_TARGET"

// agentBugReportRequest is the body of POST /api/agent/bug-reports, the report_bug tool.
type agentBugReportRequest struct {
	Summary  string `json:"summary"`
	Call     string `json:"call"`
	Actual   string `json:"actual"`
	Expected string `json:"expected"`
	Tool     string `json:"tool"`
	Code     string `json:"error_code"`
}

var bugReportCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var bugReportToolPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// actualErrorCode reads the code out of an error result as the toolbox returned it ("HTTP 409: {"error":"code",...}"), for a report that did
// not name the code itself.
var actualErrorCode = regexp.MustCompile(`"error"\s*:\s*"([a-z][a-z0-9_]{0,63})"`)

// agentToolReportBug is the report_bug tool: any active agent files a bug report. The free text is redacted (adapter.RedactSecrets) and cut
// before it is stored, the reporter is rate limited and a report of the same tool, error code and summary is answered with a link to the first one.
func (s *Server) agentToolReportBug(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "an active agent is required")
		return
	}
	var req agentBugReportRequest
	if !readJSON(w, r, &req) {
		return
	}
	req.Summary = strings.TrimSpace(req.Summary)
	if req.Summary == "" || len(req.Call)+len(req.Actual)+len(req.Expected)+len(req.Summary) > 64<<10 {
		apiError(w, 400, "invalid_request", "summary is required, and the report must be under 64 KB")
		return
	}
	if req.Tool != "" && !bugReportToolPattern.MatchString(req.Tool) || req.Code != "" && !bugReportCodePattern.MatchString(req.Code) {
		apiError(w, 400, "invalid_request", "tool and error_code are lowercase names such as dm_agent and idempotency_conflict")
		return
	}
	if req.Code == "" {
		if m := actualErrorCode.FindStringSubmatch(req.Actual); m != nil {
			req.Code = m[1]
		}
	}
	cut := func(text string, max int) string { return store.TruncateRunes(adapter.RedactSecrets(text), max) }
	report := store.BugReport{
		Summary: cut(req.Summary, store.MaxBugReportSummary), Call: cut(req.Call, store.MaxBugReportCall),
		Actual: cut(req.Actual, store.MaxBugReportActual), Expected: cut(req.Expected, store.MaxBugReportExpected),
		Tool: req.Tool, Code: req.Code,
	}
	var result store.BugReportResult
	err := s.Store.Tx(r.Context(), func(tx *store.Tx) error {
		var err error
		result, err = tx.ReportBug(caller.ID, os.Getenv(bugReportTargetEnvVar), report)
		return err
	})
	switch {
	case errors.Is(err, store.ErrBugReportRateLimit):
		apiError(w, 429, "bug_report_rate_limit", "you filed as many bug reports this hour as allowed; the people already have them, so go on with your task")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", "an active agent is required")
	case err != nil:
		fail(w, err)
	default:
		writeJSON(w, 200, result)
	}
}
