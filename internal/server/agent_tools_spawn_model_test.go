package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func toolSpawnCard(t *testing.T, response *http.Response) (store.AgentCard, string) {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var card store.AgentCard
	_ = json.Unmarshal(body, &card)
	return card, string(body)
}

// A keyed retry of the spawn_agent tool replays the stored card even when the model has left the harness's list since: the replay
// lookup (spawnAgentRequest) must not come after the model check in agentToolSpawn.
func TestToolSpawnKeyedRetryReplaysAfterTheModelLeavesTheList(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='reviewer'`, `[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	_, key := f.createToolAgent(t, "role_leader_default")
	body := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "codex", "variant": "native", "model": "gpt-6-sol"}
	first, raw := toolSpawnCard(t, f.toolPost(t, "/api/agent/agents", key, "keyed-tool-spawn", body))
	if first.ID == "" {
		t.Fatalf("first spawn: %s", raw)
	}
	f.setHarnessModels(t, codex, store.HarnessModel{Slug: "gpt-other", Label: "Other", Default: true})
	response := f.toolPost(t, "/api/agent/agents", key, "keyed-tool-spawn", body)
	replay, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || replay.ID != first.ID {
		t.Fatalf("a keyed retry must replay the stored card: %d %s", response.StatusCode, raw)
	}
}

// With machine_id omitted, a spawn that matches a role default on a remote machine is checked against that machine's list, not the host's.
func TestToolSpawnResolvesTheModelOnTheRoleDefaultMachine(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-default", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote.ID, "/remote/project"); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at) SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote.ID, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	launcher, err := f.db.SaveLauncher(t.Context(), "owner", store.Launcher{MachineID: remote.ID, Tool: "codex", Name: "native", Command: "codex", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ReplaceHarnessModels(t.Context(), "owner", remote.ID, launcher.ID, []store.HarnessModel{{Slug: "gpt-6-sol", Label: "GPT-6 Sol", Default: true}}); err != nil {
		t.Fatal(err)
	}
	// The host's launcher for the same harness does not list the slug the remote one has.
	host := f.harness(t, "codex", "native")
	f.setHarnessModels(t, host, store.HarnessModel{Slug: "gpt-host", Label: "Host", Default: true})
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`, `[{"launcher_id":"`+launcher.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: remote.ID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		supportsPathProbe: true, capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[remote.ID] = machine
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(machine.done) })
	go func() {
		for {
			select {
			case request := <-machine.sendQueue:
				if request.Type != protocol.PathProbe {
					continue
				}
				machine.harnessMu.Lock()
				waiter := machine.pathPending[request.ReqID]
				machine.harnessMu.Unlock()
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
			case <-machine.done:
				return
			}
		}
	}()
	_, key := f.createToolAgent(t, "role_leader_default")
	response := f.toolPost(t, "/api/agent/agents", key, "tool-remote-default", map[string]string{
		"room_id": f.room.ID, "role_key": "worker", "tool": "codex", "variant": "native", "model": "gpt-6-sol",
	})
	card, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || card.MachineID != remote.ID || !card.DefaultUsed {
		t.Fatalf("a spawn matching a remote role default must resolve on that machine: %d %s", response.StatusCode, raw)
	}
}

// codexReviewerLead sets up a lead whose reviewer role has codex/native gpt-6-sol as its only pool entry, and returns the lead's key.
func codexReviewerLead(t *testing.T, f *fixture) (store.Launcher, string) {
	t.Helper()
	f.enableReviewers("reviewer")
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='reviewer'`, `[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	_, key := f.createToolAgent(t, "role_leader_default")
	return codex, key
}

// A replay returns what the earlier spawn did: a pool that changed since must not turn that success into model_not_approved.
func TestToolSpawnKeyedRetryReplaysAfterThePoolChanged(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex, key := codexReviewerLead(t, f)
	body := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "codex", "variant": "native", "model": "gpt-6-sol"}
	first, raw := toolSpawnCard(t, f.toolPost(t, "/api/agent/agents", key, "keyed-pool", body))
	if first.ID == "" {
		t.Fatalf("first spawn: %s", raw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='reviewer'`, `[{"launcher_id":"`+codex.ID+`","model":"gpt-6-luna"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.toolPost(t, "/api/agent/agents", key, "keyed-pool", body)
	replay, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || replay.ID != first.ID {
		t.Fatalf("a keyed retry must replay after the pool changed: %d %s", response.StatusCode, raw)
	}
	response = f.toolPost(t, "/api/agent/agents", key, "new-pool-key", body)
	_, raw = toolSpawnCard(t, response)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("a new request outside the pool must still be refused: %d %s", response.StatusCode, raw)
	}
}

// A row stored before the digest took the model as written holds the digest of the resolved slug: a retry of the same request is still a
// replay, and a different request under the key says what to do.
func TestToolSpawnKeyedRetryMatchesARowStoredUnderTheOldDigest(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := codexReviewerLead(t, f)
	body := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "codex", "variant": "native", "model": "GPT-6 Sol"}
	first, raw := toolSpawnCard(t, f.toolPost(t, "/api/agent/agents", key, "keyed-old", body))
	if first.ID == "" {
		t.Fatalf("first spawn (a label, resolved to the slug): %s", raw)
	}
	old, _ := json.Marshal(struct {
		Room    string       `json:"room"`
		Request spawnRequest `json:"request"`
	}{f.room.ID, spawnRequest{RoleKey: "reviewer", Tool: "codex", Variant: "native", Model: "gpt-6-sol"}})
	sum := sha256.Sum256(old)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE request_key SET request_digest=? WHERE kind='spawn' AND key='keyed-old'`, hex.EncodeToString(sum[:]))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.toolPost(t, "/api/agent/agents", key, "keyed-old", body)
	replay, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || replay.ID != first.ID {
		t.Fatalf("a retry of a row stored under the old digest must replay: %d %s", response.StatusCode, raw)
	}
	body["model"] = "gpt-6-luna"
	response = f.toolPost(t, "/api/agent/agents", key, "keyed-old", body)
	_, raw = toolSpawnCard(t, response)
	if response.StatusCode != http.StatusConflict || !strings.Contains(raw, "use a new request key") {
		t.Fatalf("a different request under the key must be a conflict that names the way out: %d %s", response.StatusCode, raw)
	}
}

// A keyed retry in a priority pool replays the card the first spawn stored, even when the request pinned only the harness and its model
// was filled by the pool: the digest is over the request as sent, not a fresh pool pick.
func TestToolSpawnKeyedReplayKeepsPriorityPoolPick(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_pick_mode='priority' WHERE role_key='worker'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, key := f.createToolAgent(t, "role_leader_default")
	body := map[string]string{"room_id": f.room.ID, "role_key": "worker", "tool": "codex", "variant": "native"}
	response := f.toolPost(t, "/api/agent/agents", key, "priority-keyed-replay", body)
	first, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || first.ID == "" {
		t.Fatalf("first spawn: %d %s", response.StatusCode, raw)
	}
	response = f.toolPost(t, "/api/agent/agents", key, "priority-keyed-replay", body)
	replay, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || replay.ID != first.ID {
		t.Fatalf("a keyed retry must replay the priority pool's stored card: %d %s", response.StatusCode, raw)
	}
}

// A keyed retry replays the stored card even after the launcher it named has been disabled since: the replay is never refused by the
// launcher check, and the launcher's canonical tool and variant are still reconstructed for the digest.
func TestToolSpawnKeyedReplayAfterLauncherDisabledUsesStoredPick(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex")
	codex := f.harness(t, "codex", "native")
	_, key := f.createToolAgent(t, "role_leader_default")
	body := map[string]string{"room_id": f.room.ID, "role_key": "worker", "launcher_id": codex.ID, "model": "gpt-6-sol"}
	response := f.toolPost(t, "/api/agent/agents", key, "launcher-disabled", body)
	first, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || first.ID == "" {
		t.Fatalf("first spawn: %d %s", response.StatusCode, raw)
	}
	if _, err := f.exec(`UPDATE machine_launcher SET enabled=0 WHERE id=?`, codex.ID); err != nil {
		t.Fatal(err)
	}
	response = f.toolPost(t, "/api/agent/agents", key, "launcher-disabled", body)
	replay, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || replay.ID != first.ID {
		t.Fatalf("a keyed retry must replay the stored card after the launcher is disabled: %d %s", response.StatusCode, raw)
	}
}

// Only an exact replay skips the gates: under a known key a different model or a different approval is not a replay, so it is a conflict and
// nothing is spawned.
func TestToolSpawnKnownKeyWithADifferentRequestIsAConflict(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := codexReviewerLead(t, f)
	body := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "codex", "variant": "native", "model": "gpt-6-sol"}
	first, raw := toolSpawnCard(t, f.toolPost(t, "/api/agent/agents", key, "keyed-different", body))
	if first.ID == "" {
		t.Fatalf("first spawn: %s", raw)
	}
	for name, change := range map[string]map[string]string{
		"model":       {"model": "gpt-6-luna"},
		"approved_by": {"approved_by": "99999999"},
	} {
		different := map[string]string{}
		for k, v := range body {
			different[k] = v
		}
		for k, v := range change {
			different[k] = v
		}
		response := f.toolPost(t, "/api/agent/agents", key, "keyed-different", different)
		_, raw := toolSpawnCard(t, response)
		if response.StatusCode != http.StatusConflict || !strings.Contains(raw, "idempotency_conflict") {
			t.Errorf("a different %s under a known key must be a conflict: %d %s", name, response.StatusCode, raw)
		}
	}
}

// A keyed replay answers the stored result even after the role has been deleted since: the replay lookup in spawnAgentRequest must not
// come after the role's default-pool resolution in resolveSpawnChoice, so a request that names harness fields still replays (556).
func TestToolSpawnKeyedReplayAfterRoleDeletedAnswersTheStoredResult(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := codexReviewerLead(t, f)
	body := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "codex", "variant": "native", "model": "gpt-6-sol"}
	first, raw := toolSpawnCard(t, f.toolPost(t, "/api/agent/agents", key, "keyed-role-deleted", body))
	if first.ID == "" {
		t.Fatalf("first spawn: %s", raw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET deleted_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'), key='deleted:'||id, rev=rev+1 WHERE role_key='reviewer'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.toolPost(t, "/api/agent/agents", key, "keyed-role-deleted", body)
	replay, raw := toolSpawnCard(t, response)
	if response.StatusCode != http.StatusCreated || replay.ID != first.ID {
		t.Fatalf("a keyed retry must replay the stored card after the role was deleted: %d %s", response.StatusCode, raw)
	}
}
