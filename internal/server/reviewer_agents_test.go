package server

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestReviewerSpawnError(t *testing.T) {
	w := httptest.NewRecorder()
	spawnError(w, store.ErrReviewerAgentsDisabled)
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"reviewer_agents_disabled"`) || !strings.Contains(w.Body.String(), "Reviewer agents are disabled for this project") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestSetRoleRejectsDisabledReviewer(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "reviewlead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "reviewworker")
	if err := f.db.SetGlobalSettingValue(t.Context(), store.ReviewerAgentsGlobalKey, "0"); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/agents/"+worker.ID+"/role", leadKey, "blocked-reviewer-role", map[string]any{"role_key": "reviewer", "rev": 0})
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 409 || !strings.Contains(string(body), `"reviewer_agents_disabled"`) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

// With reviewer agents off, spawning a reviewer role answers 409 reviewer_agents_disabled even when the role has no configured default pool
// and the request names no harness: the refusal comes before the pool is resolved, so it never asks for a tool and model that an explicit
// spawn would be refused with anyway. A worker spawn with the same empty request still answers the pool error.
func TestDisabledReviewerSpawnAnswersBeforeThePoolIsResolved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	if err := f.db.SetGlobalSettingValue(t.Context(), store.ReviewerAgentsGlobalKey, "0"); err != nil {
		t.Fatal(err)
	}
	empty := map[string]any{"tool": "", "variant": "", "model": "", "machine_id": ""}
	for _, role := range []string{"reviewer", "sec-reviewer"} {
		body := map[string]any{"role_key": role}
		for k, v := range empty {
			body[k] = v
		}
		if status, got := f.spawnSession(t, "off-"+role, body); status != 409 || got["error"] != "reviewer_agents_disabled" {
			t.Errorf("%s: %d %v, want 409 reviewer_agents_disabled", role, status, got)
		}
	}
	body := map[string]any{"role_key": "worker"}
	for k, v := range empty {
		body[k] = v
	}
	if status, got := f.spawnSession(t, "off-worker", body); status == 409 && got["error"] == "reviewer_agents_disabled" {
		t.Errorf("a worker spawn was refused as a reviewer: %d %v", status, got)
	}
}
