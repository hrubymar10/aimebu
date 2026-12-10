package server

import (
	"encoding/json"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A new project's reviewer setting defaults to off, and an existing stored value is never rewritten (there is no migration for this).
func TestReviewerAgentsDefaultOffAndStoredValuesStand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	resp := f.request("GET", "/api/projects/"+f.project.ID+"/settings", nil, false)
	defer resp.Body.Close()
	var settings store.ProjectRecoverySettings
	json.NewDecoder(resp.Body).Decode(&settings)
	if settings.ReviewerAgents != "off" || settings.ReviewerAgentsEnabled {
		t.Fatalf("a new project defaults to reviewers off: %+v", settings)
	}
	// A stored value stands: flipping the row to on is what the project reads, whatever created it.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp2 := f.request("GET", "/api/projects/"+f.project.ID+"/settings", nil, false)
	defer resp2.Body.Close()
	var settings2 store.ProjectRecoverySettings
	json.NewDecoder(resp2.Body).Decode(&settings2)
	if settings2.ReviewerAgents != "on" || !settings2.ReviewerAgentsEnabled {
		t.Fatalf("a stored value stands: %+v", settings2)
	}
}

// Turning reviewer agents on makes the reviewer role used, so the empty-pool popup asks for its pool; off does not.
func TestReviewerChoiceDrivesThePoolRequirement(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	clearPools(t, f, "leader", "worker", "reviewer")
	gaps := func() map[string]bool {
		t.Helper()
		resp := f.request("GET", "/api/pool-gaps", nil, false)
		defer resp.Body.Close()
		var answer []struct {
			Gaps []store.PoolGap `json:"gaps"`
		}
		json.NewDecoder(resp.Body).Decode(&answer)
		keys := map[string]bool{}
		for _, gap := range answer[0].Gaps {
			keys[gap.RoleKey] = true
		}
		return keys
	}
	if gaps()["reviewer"] {
		t.Fatal("reviewers off: the reviewer role is not used")
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !gaps()["reviewer"] {
		t.Fatal("reviewers on: the reviewer role is used and its empty pool is a gap")
	}
}
