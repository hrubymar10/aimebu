package server

import (
	"net/http"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// usageInsightsRange reads ?range= (7d, 30d or 90d; 30d when absent) and answers 400 for anything else.
func usageInsightsRange(w http.ResponseWriter, r *http.Request) (string, bool) {
	rng := "30d"
	if r.URL.Query().Has("range") {
		rng = r.URL.Query().Get("range")
	}
	if _, ok := store.UsageInsightsRanges[rng]; !ok {
		apiError(w, 400, "invalid_request", "range must be 7d, 30d or 90d")
		return "", false
	}
	return rng, true
}

// GET /api/usages/insights?range=7d|30d|90d&tz=Europe/Prague: the Usage tab's Insights view of the projects the signed-in person belongs to.
// The range defaults to 30d and the zone to UTC; an unknown range or an unknown IANA zone answers 400. Every figure is aimebu's own data,
// scoped to the caller's projects: another project's name or room never appears. The account and quota sections are filled only for the
// owner and the global admins, because an account is the instance's, not a project's.
func (s *Server) usageInsights(w http.ResponseWriter, r *http.Request) {
	rng, ok := usageInsightsRange(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			apiError(w, 400, "invalid_request", "tz must be an IANA time zone")
			return
		}
	}
	projects, err := s.Store.ProjectsForUser(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	ids := make([]string, 0, len(projects))
	for _, project := range projects {
		ids = append(ids, project.ID)
	}
	admin, err := s.Store.IsGlobalAdmin(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	insights, err := s.Store.UsageInsights(r.Context(), store.UsageInsightsOptions{Range: rng, TZ: tz, ProjectIDs: ids, Accounts: admin})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, insights)
}
