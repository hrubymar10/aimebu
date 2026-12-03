package server

import (
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

type commitGuardFixture struct {
	*fixture
	worker    store.Agent
	workerKey string
}

func newCommitGuardFixture(t *testing.T) commitGuardFixture {
	t.Helper()
	f := newFixture(t)
	f.seed()
	worker, key := f.createToolAgentNamed(t, "role_worker_default", "guardworker")
	return commitGuardFixture{fixture: f, worker: worker, workerKey: key}
}

func (b commitGuardFixture) secondProjectAgent(t *testing.T, slug string) (store.Agent, string) {
	t.Helper()
	firstProject, firstRoom := b.project, b.room
	defer func() { b.project, b.room = firstProject, firstRoom }()
	resp := b.request("POST", "/api/projects", map[string]string{"name": "second-" + slug, "folder": t.TempDir()}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("project: %d", resp.StatusCode)
	}
	var project struct{ ID string }
	if err := json.NewDecoder(resp.Body).Decode(&project); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var agent store.Agent
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_'||?,?,?,'/tmp/toolbox-'||?)`, slug, project.ID, b.machineID, slug); err != nil {
			return err
		}
		var err error
		agent, err = tx.CreateAgent(store.Agent{Slug: slug, ProjectID: project.ID, RoleID: "role_worker_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: b.machineID, CheckoutID: "chk_" + slug, KeyHash: "placeholder", CreatedBy: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key, err := b.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return agent, key
}
