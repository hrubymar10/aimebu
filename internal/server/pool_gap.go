package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// emptySetupPools names the always-required roles (leader, worker) whose effective pool stays empty after a team setup applies its
// role defaults: a setup-provided non-empty pool counts, otherwise the project's override, otherwise the global pool. A project cannot
// be created (or a flow applied) while one of these is empty.
func (s *Server) emptySetupPools(ctx context.Context, projectID string, input store.TeamSetupInput) ([]store.PoolGap, error) {
	gaps, err := s.Store.PoolGaps(ctx, projectID)
	if err != nil {
		return nil, err
	}
	kept := make([]store.PoolGap, 0, len(gaps))
	for _, gap := range gaps {
		required := false
		for _, key := range store.RequiredRoleKeys() {
			required = required || gap.RoleKey == key
		}
		if !required {
			continue
		}
		if setup, ok := input.RoleDefaults[gap.RoleKey]; ok && len(setup.DefaultAgents) > 0 {
			continue
		}
		kept = append(kept, gap)
	}
	return kept, nil
}

// poolGaps answers the roles whose effective pool is empty while their project requires them, for every project the person belongs
// to (or only the named one). The web client shows the empty-pool popup from this and from the pool_gap_detected event.
type projectGaps struct {
	ProjectID   string          `json:"project_id"`
	ProjectName string          `json:"project_name"`
	Gaps        []store.PoolGap `json:"gaps"`
}

func (s *Server) poolGaps(w http.ResponseWriter, r *http.Request) {
	// A server with no listed model at all has nothing a pool could name and nothing Auto-decide could fill: its first-run path is the
	// onboarding, which creates the first project before any harness exists (the same rule the project-creation refusal follows), so the
	// login-time popup stays quiet there too. One listed model is enough for the popup to ask again.
	if models, err := s.Store.HasDetectedModels(r.Context()); err != nil {
		fail(w, err)
		return
	} else if !models {
		writeJSON(w, http.StatusOK, []projectGaps{})
		return
	}
	projects, err := s.Store.ProjectsForUser(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	if wanted := r.URL.Query().Get("project"); wanted != "" {
		found := false
		for _, project := range projects {
			found = found || project.ID == wanted
		}
		if !found {
			apiError(w, 404, "not_found", "project not found")
			return
		}
		projects = []store.Project{{ID: wanted}}
	}
	answer := []projectGaps{}
	for _, project := range projects {
		gaps, err := s.Store.PoolGaps(r.Context(), project.ID)
		if err != nil {
			fail(w, err)
			return
		}
		if len(gaps) == 0 {
			continue
		}
		answer = append(answer, projectGaps{ProjectID: project.ID, ProjectName: project.Name, Gaps: gaps})
	}
	writeJSON(w, 200, answer)
}

// poolGapDecide is Auto-decide: it fills the project's empty required pools from the recommended-models list. Writing a global pool
// needs the instance owner's or an admin's rights; writing a project override needs the project's owner or operator. The answer names
// what each role got, so the popup can show it.
func (s *Server) poolGapDecide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID string `json:"project_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.ProjectID == "" {
		apiError(w, 400, "invalid_request", "project_id required")
		return
	}
	if err := s.Store.ProjectAccess(r.Context(), userID(r), req.ProjectID); err != nil {
		definitionError(w, err)
		return
	}
	report, err := s.Store.AutoDecidePools(r.Context(), req.ProjectID, userID(r))
	if err != nil {
		if errors.Is(err, store.ErrForbidden) {
			apiError(w, 403, "forbidden", "auto-decide writes the instance pool for roles without a project override, which needs the instance owner or an admin")
			return
		}
		definitionError(w, err)
		return
	}
	gaps, err := s.Store.PoolGaps(r.Context(), req.ProjectID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"report": report, "gaps": gaps})
}

// recommendedModels answers the recommended-models list in force, with built_in saying whether it is the shipped one or the owner's copy.
func (s *Server) recommendedModels(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.RecommendedModels(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	builtin, err := s.Store.RecommendedModelsAreBuiltIn(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"groups": list, "built_in": builtin})
}

// recommendedModelsPut saves the owner's copy of the list; an empty body removes the copy, which is the Reset to built-in button.
func (s *Server) recommendedModelsPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Groups []store.RecommendedRoleModels `json:"groups"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.Store.SetRecommendedModels(r.Context(), userID(r), req.Groups); err != nil {
		if errors.Is(err, store.ErrForbidden) {
			apiError(w, 403, "forbidden", "only the instance owner or an admin edits the recommended models")
			return
		}
		apiError(w, 400, "invalid_recommended_models", err.Error())
		return
	}
	list, err := s.Store.RecommendedModels(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	builtin, err := s.Store.RecommendedModelsAreBuiltIn(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"groups": list, "built_in": builtin})
}
