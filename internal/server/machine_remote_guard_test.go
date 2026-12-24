package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// postJSON is a fixture request with a CSRF token and an idempotency key, for the writes that need one.
func postJSON(t *testing.T, f *fixture, path string, body map[string]any, key string) (int, map[string]any) {
	t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", key)
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw map[string]any
	if resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatalf("%s %s: %v", http.MethodPost, path, err)
		}
	}
	return resp.StatusCode, raw
}

func refusalIsRemoteMachinesDisabled(t *testing.T, status int, raw map[string]any) {
	t.Helper()
	message, _ := raw["message"].(string)
	if status != http.StatusConflict || raw["error"] != "remote_machines_disabled" ||
		!strings.Contains(message, "AIMEBU_FORCE_ENABLE_REMOTE_MACHINES") || !strings.Contains(message, "v2.1") {
		t.Fatalf("refusal = %d %v", status, raw)
	}
}

// remoteMachineWithKey adds a connected-capable machine that is not the host, with a real machine key the
// websocket endpoint accepts, and returns the machine id and the plaintext key.
func (f *fixture) remoteMachineWithKey(t *testing.T) (string, string) {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	key := "amk_" + base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(key))
	var machine store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		machine, err = tx.CreateMachine(store.Machine{Name: "remote-keyed", KeyHash: hex.EncodeToString(digest[:]), Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return machine.ID, key
}

func TestPairingRefusedWhileRemoteMachinesDisabled(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// Default: no pairing can be created and no token can be redeemed, whatever the token.
	status, raw := postJSON(t, f, "/api/machine-pairings", map[string]any{"name": "laptop"}, "pair-1")
	refusalIsRemoteMachinesDisabled(t, status, raw)
	resp := f.request(http.MethodPost, "/api/machine-pairings/redeem", map[string]string{"token": "whatever"}, false)
	defer resp.Body.Close()
	var redeemRaw map[string]any
	json.NewDecoder(resp.Body).Decode(&redeemRaw)
	refusalIsRemoteMachinesDisabled(t, resp.StatusCode, redeemRaw)
	// The env switch restores the old behaviour.
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	status, raw = postJSON(t, f, "/api/machine-pairings", map[string]any{"name": "laptop"}, "pair-2")
	if status != http.StatusCreated || raw["token"] == "" {
		t.Fatalf("enabled pairing = %d %v", status, raw)
	}
}

func TestRedeemAndApproveFollowTheSwitch(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	status, raw := postJSON(t, f, "/api/machine-pairings", map[string]any{"name": "laptop"}, "pair-1")
	if status != http.StatusCreated {
		t.Fatalf("pairing %d %v", status, raw)
	}
	token, _ := raw["token"].(string)
	resp := f.request(http.MethodPost, "/api/machine-pairings/redeem", map[string]string{"token": token}, false)
	var credential struct {
		MachineID string `json:"machine_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&credential); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || credential.MachineID == "" {
		t.Fatalf("redeem %d %+v", resp.StatusCode, credential)
	}
	// The switch goes off again before the approval: the pending machine stays pending.
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "")
	status, raw = postJSON(t, f, "/api/machines/"+credential.MachineID+"/approve", map[string]any{}, "approve-1")
	refusalIsRemoteMachinesDisabled(t, status, raw)
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	status, raw = postJSON(t, f, "/api/machines/"+credential.MachineID+"/approve", map[string]any{}, "approve-2")
	if status != http.StatusOK {
		t.Fatalf("enabled approve = %d %v", status, raw)
	}
}

func TestSpawnSwitchAndResumeRefusedOnRemoteMachine(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	// The host spawns as before in the default mode.
	status, card, raw := f.spawnRequest(t, "host-spawn", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("host spawn = %d %v", status, raw)
	}
	// A remote machine is refused in the default mode, and passes the guard with the switch set (the bare
	// fixture machine lists no harness, so the refusal there is the ordinary unavailable one).
	remoteSpawn := func(key string) (int, map[string]any) {
		return postJSON(t, f, "/api/rooms/"+f.room.ID+"/agents", map[string]any{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test", "machine_id": remote}, key)
	}
	status, raw = remoteSpawn("remote-spawn")
	refusalIsRemoteMachinesDisabled(t, status, raw)
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	if status, raw := remoteSpawn("remote-spawn-enabled"); status != http.StatusServiceUnavailable || raw["error"] != "machine_unavailable" {
		t.Fatalf("enabled remote spawn = %d %v", status, raw)
	}
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "")
	// The switch refuses a remote target like a spawn does.
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/switch", map[string]any{"room_id": f.room.ID, "tool": "fake", "variant": "test", "model": "test", "machine_id": remote, "rev": card.DesiredRev}, "switch-1")
	refusalIsRemoteMachinesDisabled(t, status, raw)
	// Resuming (a stopped agent started again) is refused on a remote machine: move the host agent there by hand.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/control", map[string]any{"desired": "stopped", "rev": card.DesiredRev}, "stop-1")
	if status != http.StatusOK {
		t.Fatalf("stop = %d %v", status, raw)
	}
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/control", map[string]any{"desired": "active", "rev": card.DesiredRev + 1}, "resume-1")
	refusalIsRemoteMachinesDisabled(t, status, raw)
	// With the switch set, the same resume passes the guard: the refusal, if any, is not the remote-machines one.
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/control", map[string]any{"desired": "active", "rev": card.DesiredRev + 1}, "resume-2")
	if raw["error"] == "remote_machines_disabled" {
		t.Fatalf("enabled resume = %d %v", status, raw)
	}
}

func TestClaudeSessionListRefusedOnRemoteMachine(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	resp := f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/claude-sessions?machine_id="+remote, nil, false)
	var raw map[string]any
	json.NewDecoder(resp.Body).Decode(&raw)
	resp.Body.Close()
	refusalIsRemoteMachinesDisabled(t, resp.StatusCode, raw)
	// The host is not refused for being the host: whatever it answers, it is not the remote-machines refusal.
	resp = f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/claude-sessions", nil, false)
	var hostRaw map[string]any
	json.NewDecoder(resp.Body).Decode(&hostRaw)
	resp.Body.Close()
	if resp.StatusCode == http.StatusConflict && hostRaw["error"] == "remote_machines_disabled" {
		t.Fatalf("host sessions refused as remote machines: %d %v", resp.StatusCode, hostRaw)
	}
}

func TestSelectedMachineForProjectGuardAndTeamSetup(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	// Team setup resolves its targets through the same helper: it refuses a remote machine in the default mode.
	if _, _, err := f.srv.selectedMachineForProject(t.Context(), f.project.ID, remote, "fake", "test"); err == nil {
		t.Fatal("team-setup path picked a remote machine while remote machines are disabled")
	}
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	if _, _, err := f.srv.selectedMachineForProject(t.Context(), f.project.ID, remote, "fake", "test"); err == nil || err.Error() == errRemoteMachinesDisabled.Error() {
		t.Fatalf("enabled selection = %v", err)
	}
}

func TestMachineListCarriesRemoteMachinesEnabled(t *testing.T) {
	f := newFixture(t)
	f.seed()
	resp := f.request(http.MethodGet, "/api/machines", nil, false)
	var raw map[string]any
	json.NewDecoder(resp.Body).Decode(&raw)
	resp.Body.Close()
	if raw["remote_machines_enabled"] != false {
		t.Fatalf("default machines response = %v", raw)
	}
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	resp = f.request(http.MethodGet, "/api/machines", nil, false)
	json.NewDecoder(resp.Body).Decode(&raw)
	resp.Body.Close()
	if raw["remote_machines_enabled"] != true {
		t.Fatalf("enabled machines response = %v", raw)
	}
}

func TestAgentCardCarriesMachineIsHost(t *testing.T) {
	f := newFixture(t)
	f.seed()
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	if status, raw := postJSON(t, f, "/api/rooms/"+f.room.ID+"/agents", map[string]any{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test"}, "card-spawn"); status != http.StatusCreated {
		t.Fatalf("spawn = %d %v", status, raw)
	}
	resp := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/agents", nil, false)
	var cards []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&cards); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(cards) != 1 || cards[0]["machine_is_host"] != true {
		t.Fatalf("agent cards = %v", cards)
	}
}

// A successful approve answers with the approved machine, not the pending one it read before approving.
func TestApproveAnswersWithTheApprovedMachine(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	status, raw := postJSON(t, f, "/api/machine-pairings", map[string]any{"name": "laptop"}, "pair-1")
	if status != http.StatusCreated {
		t.Fatalf("pairing %d %v", status, raw)
	}
	token, _ := raw["token"].(string)
	resp := f.request(http.MethodPost, "/api/machine-pairings/redeem", map[string]string{"token": token}, false)
	var credential struct {
		MachineID string `json:"machine_id"`
	}
	json.NewDecoder(resp.Body).Decode(&credential)
	resp.Body.Close()
	status, raw = postJSON(t, f, "/api/machines/"+credential.MachineID+"/approve", map[string]any{}, "approve-1")
	if status != http.StatusOK {
		t.Fatalf("approve = %d %v", status, raw)
	}
	if raw["approved"] != true || raw["redeemed_from"] != nil || raw["key_fingerprint"] != nil {
		t.Fatalf("approved answer must say approved and carry no pending fields: %v", raw)
	}
}

// Only the start into a running process is refused on a disabled remote machine: pause and stop keep working there,
// so the agent can be wound down; a start of a stopped agent is refused (it would load the machine again).
func TestControlOnRemoteAgentAllowsPauseAndRefusesStart(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	status, card, raw := f.spawnRequest(t, "pause-spawn", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn = %d %v", status, raw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Pause goes through: the machine is not loaded for it.
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/control", map[string]any{"desired": "not_accepting", "rev": card.DesiredRev}, "pause-1")
	if status != http.StatusOK {
		t.Fatalf("pause on remote agent = %d %v", status, raw)
	}
	// Starting the paused agent again is refused: it would load the disabled remote machine.
	status, raw = postJSON(t, f, "/api/agents/"+card.ID+"/control", map[string]any{"desired": "active", "rev": card.DesiredRev + 1}, "start-1")
	refusalIsRemoteMachinesDisabled(t, status, raw)
}

// A lead of one project resuming an agent of another project that sits on a remote machine is answered 404 (the
// store's project check), not 409 remote_machines_disabled: the mode must not disclose machine types by id.
func TestResumeOfForeignProjectRemoteAgentIsNotFound(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// A second project whose agent sits on a remote machine.
	resp := f.request(http.MethodPost, "/api/projects", map[string]string{"name": "other", "folder": f.t.TempDir()}, true)
	var other store.Project
	json.NewDecoder(resp.Body).Decode(&other)
	resp.Body.Close()
	remote := f.remoteMachine(t, true)
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "foreignlead")
	// Move the lead to the other project and put the foreign agent on the remote machine.
	foreign, _ := f.createToolAgentNamed(t, "role_worker_default", "foreignagent")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET project_id=? WHERE id=?`, other.ID, lead.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, foreign.ID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = leadKey
	// The other project's lead resumes the foreign agent: the store's project check answers not found before the guard.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if err := tx.AddMember(f.room.ID, "agent", foreign.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.room.ID, foreign.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, foreign.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/agents/"+foreign.ID+"/resume", leadKey, "foreign-resume", map[string]string{"reason": "continue"})
	defer resp.Body.Close()
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusNotFound || body["error"] == "remote_machines_disabled" {
		t.Fatalf("foreign remote resume = %d %v (want 404, not the machine refusal)", resp.StatusCode, body)
	}
}

// A switch whose persisted draining state names a remote target is failed with a clear reason by the next
// advance when the switch is off: the agent keeps its old tool, session and checkout, and no spawn is dispatched.
func TestPersistedDrainingSwitchToRemoteMachineFailsWhenDisabled(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	remoteLauncher, err := f.db.SaveLauncher(t.Context(), "owner", store.Launcher{
		MachineID: remote, Tool: "claude", Name: "native", Command: "claude", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	status, card, raw := f.spawnRequest(t, "drain-remote", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn = %d %v", status, raw)
	}
	// Map and admit the project folder on the remote machine, so the switch's own boundary check passes and the
	// policy predicate is the only thing standing between the switch and the remote target.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`,
			f.project.ID, remote, "/remote/project"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at)
			SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Persist the switch state by hand: a draining switch toward the remote machine, as a server restart with the
	// switch since turned off would find it.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO agent_switch(agent_id,room_id,state,tool,variant,launcher_id,model,provider,machine_id,checkout_path,requested_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, card.ID, f.room.ID, "draining", "claude", "native", remoteLauncher.ID, "sonnet", "anthropic", remote, "/remote/project/work", "2026-01-01T00:00:00Z"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO agent_boundary_grant(agent_id,machine_id,canonical_path,approved_by,approved_at)
			SELECT ?,?,?,id,? FROM user WHERE login='owner'`, card.ID, remote, "/remote/project/work", "now"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET desired='not_accepting' WHERE id=?`, card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The policy refuses the remote target: the switch fails with a clear reason and the agent keeps its old machine.
	controls, err := f.srv.Store.AdvanceAgentSwitchesAllowed(t.Context(), f.srv.machineAllowedForDispatch)
	if err != nil {
		t.Fatal(err)
	}
	for _, control := range controls {
		if control.MachineID == remote {
			t.Fatalf("the refused switch moved the agent onto the remote machine: %+v", control)
		}
	}
	var switchState, switchError string
	err = f.db.Tx(t.Context(), func(tx *store.Tx) error {
		switchState, switchError, err = tx.AgentSwitchStateByID(card.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if switchState != "" && switchState != "failed" {
		t.Fatalf("switch state after the refusal = %q (want failed or gone)", switchState)
	}
	if switchError != "" && !strings.Contains(switchError, "server policy") {
		t.Fatalf("switch error = %q (want the policy reason)", switchError)
	}
	after, err := f.db.AgentCardByID(t.Context(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.MachineID == remote || after.Tool != "fake" {
		t.Fatalf("the agent moved or changed tool: %+v", after)
	}
}

// A team setup whose leader target names a remote machine is refused with 409 remote_machines_disabled at the HTTP
// layer, not a 500: teamSetupError knows the mode's refusal.
func TestTeamSetupRefusedOnRemoteMachineAtTheHTTPLayer(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	path := "/api/projects/" + f.project.ID + "/team-setup"
	body := map[string]any{"flow_key": "leader-workers", "flow_rev": 0, "leader": map[string]any{"machine_id": remote, "tool": "fake", "variant": "test", "model": "test"}}
	preview := f.request(http.MethodPost, path+"/preview", body, true)
	var previewData map[string]any
	json.NewDecoder(preview.Body).Decode(&previewData)
	preview.Body.Close()
	if preview.StatusCode != http.StatusConflict || previewData["error"] != "remote_machines_disabled" {
		t.Fatalf("preview = %d %v (want 409 remote_machines_disabled)", preview.StatusCode, previewData)
	}
	encoded, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+path, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "team-setup-remote")
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw map[string]any
	json.NewDecoder(resp.Body).Decode(&raw)
	if resp.StatusCode != http.StatusConflict || raw["error"] != "remote_machines_disabled" {
		t.Fatalf("create = %d %v (want 409 remote_machines_disabled)", resp.StatusCode, raw)
	}
}

// A scope resume with the switch off resumes only the host agents; an agent whose machine is remote stays
// stopped with the refusal recorded as the scope's failure for it.
func TestScopeResumeSkipsRemoteAgentAndRecordsTheRefusal(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	status, host, raw := f.spawnRequest(t, "scope-host", "worker")
	if status != http.StatusCreated {
		t.Fatalf("host spawn = %d %v", status, raw)
	}
	status, remoteAgent, raw := f.spawnRequest(t, "scope-remote", "worker")
	if status != http.StatusCreated {
		t.Fatalf("remote spawn = %d %v", status, raw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, remoteAgent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Stop the whole room scope with both agents on it.
	current := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/control", nil, false)
	var scopeNow store.ScopeControl
	json.NewDecoder(current.Body).Decode(&scopeNow)
	current.Body.Close()
	stopStatus, stopRaw := postJSON(t, f, "/api/rooms/"+f.room.ID+"/control", map[string]any{"action": "stop", "rev": scopeNow.Rev}, "scope-stop")
	if stopStatus != http.StatusOK {
		t.Fatalf("stop = %d %v", stopStatus, stopRaw)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	afterStop := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/control", nil, false)
	var stopped store.ScopeControl
	json.NewDecoder(afterStop.Body).Decode(&stopped)
	afterStop.Body.Close()
	// The guarded resume skips the remote agent and names the reason.
	if err := f.db.ClearScopeFailuresForTest(t.Context(), "room", f.room.ID); err != nil {
		t.Fatal(err)
	}
	var scopeState store.ScopeControl
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		state, err := tx.ControlScopeAllowed("room", f.room.ID, "resume", owner.ID, stopped.Rev, func(agentID, machineID string) bool {
			isHost, err := tx.MachineIsHostByID(machineID)
			if err != nil {
				return false
			}
			return isHost || remoteMachinesEnabled()
		})
		if err != nil {
			return err
		}
		scopeState = state
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	remoteCard, err := f.db.AgentCardByID(t.Context(), remoteAgent.ID)
	if err != nil {
		t.Fatal(err)
	}
	hostCard, err := f.db.AgentCardByID(t.Context(), host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if remoteCard.Desired != "stopped" {
		t.Fatalf("the remote agent was resumed: %+v", remoteCard)
	}
	if hostCard.Desired == "stopped" {
		t.Fatalf("the host agent was not resumed: %+v", hostCard)
	}
	var refused bool
	for _, item := range scopeState.Results {
		if item.Agent == nil && strings.Contains(item.Error, "server policy") {
			refused = true
		}
	}
	if !refused {
		t.Fatalf("the response does not name the refusal: %+v", scopeState.Results)
	}
	// The skip is persisted: it survives the resume's failure cleanup, so a reload still shows why the agent is not running.
	if len(scopeState.Failures) == 0 || !strings.Contains(scopeState.Failures[0].Error, "server policy") {
		t.Fatalf("the skip was not persisted: %+v", scopeState.Failures)
	}
}

// A context clear on an agent already running on a remote machine cannot start its fresh process while the
// switch is off: the dispatcher's clear-advance path refuses the machine, so no spawn is sent for it.
func TestContextClearDispatchRefusesRemoteMachine(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	// The seam the clear advance uses refuses the machine.
	if _, err := f.srv.machineForDispatchAllowed(remote); err == nil {
		t.Fatal("machineForDispatchAllowed allowed a remote machine while remote machines are disabled")
	} else if err.Error() != errRemoteMachinesDisabled.Error() {
		t.Fatalf("refusal = %v", err)
	}
}

// The policy refusal of a draining switch restores the source agent's pause: a switch requested while the agent
// was paused (resume_desired not_accepting) leaves it not_accepting when the switch fails on the policy.
func TestPolicyRefusedSwitchRestoresThePausedSource(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	remoteLauncher, err := f.db.SaveLauncher(t.Context(), "owner", store.Launcher{
		MachineID: remote, Tool: "claude", Name: "native", Command: "claude", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	status, card, raw := f.spawnRequest(t, "paused-drain", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn = %d %v", status, raw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote, "/remote/project"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at) SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote, "now"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO agent_switch(agent_id,room_id,state,tool,variant,launcher_id,model,provider,machine_id,checkout_path,requested_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, card.ID, f.room.ID, "draining", "claude", "native", remoteLauncher.ID, "sonnet", "anthropic", remote, "/remote/project/work", "2026-01-01T00:00:00Z"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO agent_boundary_grant(agent_id,machine_id,canonical_path,approved_by,approved_at) SELECT ?,?,?,id,? FROM user WHERE login='owner'`, card.ID, remote, "/remote/project/work", "now"); err != nil {
			return err
		}
		// The switch was requested while the agent was paused, so it resumes to not_accepting.
		if _, err := tx.AppendEvent(store.Event{Kind: "agent_switch_requested", ProjectID: f.project.ID, AgentID: card.ID,
			PayloadJSON: `{"resume_desired":"not_accepting"}`}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET desired='not_accepting' WHERE id=?`, card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	controls, err := f.srv.Store.AdvanceAgentSwitchesAllowed(t.Context(), f.srv.machineAllowedForDispatch)
	if err != nil {
		t.Fatal(err)
	}
	after, err := f.db.AgentCardByID(t.Context(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Desired != "not_accepting" {
		t.Fatalf("the paused source came back as %q (want not_accepting)", after.Desired)
	}
	if len(controls) == 0 {
		t.Fatalf("the refusal did not re-assert the paused source (no control card)")
	}
	if after.MachineID == remote || after.Tool != "fake" {
		t.Fatalf("the agent moved or changed tool: %+v", after)
	}
	var switchState, switchError string
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		switchState, switchError, err = tx.AgentSwitchStateByID(card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if switchState != "failed" || !strings.Contains(switchError, "server policy") {
		t.Fatalf("switch after the refusal = %q %q", switchState, switchError)
	}
}

// With remote machines disabled, a remote supervisor's connection is not admitted at all: the hello is answered
// with remote_machines_disabled and closed, so no pending spawn (or any frame) can reach that machine, whatever
// path queued it.
func TestRemoteMachineConnectionRefusedWhileDisabled(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote, key := f.remoteMachineWithKey(t)
	header := http.Header{}
	header.Set("X-Machine-ID", remote)
	header.Set("Authorization", "Bearer "+key)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: remote, JournalID: "journal-remote"})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, raw, err = readWithin(t, conn, "answer to the refused hello")
	if err != nil {
		t.Fatalf("no answer to the refused hello: %v", err)
	}
	var response protocol.Frame
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Type != protocol.Error || response.Code != "remote_machines_disabled" || !strings.Contains(response.Message, "AIMEBU_FORCE_ENABLE_REMOTE_MACHINES") {
		t.Fatalf("refused hello response=%+v", response)
	}
	// The machine was never admitted: it is not connected, so a pending spawn stays queued for a real reconnection
	// and nothing was delivered.
	f.srv.machineMu.Lock()
	_, admitted := f.srv.machines[remote]
	f.srv.machineMu.Unlock()
	if admitted {
		t.Fatal("the refused machine was admitted")
	}
}

// With the switch set, the remote supervisor's connection is admitted and a pending spawn is delivered to it, as before.
func TestRemoteMachineConnectionAdmittedWhenForceEnabled(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	remote, key := f.remoteMachineWithKey(t)
	remoteConn := &machineConn{id: remote, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		supportsPathProbe: true, capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[remote] = remoteConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(remoteConn.done) })
	go func() {
		for {
			select {
			case request := <-remoteConn.sendQueue:
				if request.Type != protocol.PathProbe {
					continue
				}
				remoteConn.harnessMu.Lock()
				waiter := remoteConn.pathPending[request.ReqID]
				remoteConn.harnessMu.Unlock()
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
			case <-remoteConn.done:
				return
			}
		}
	}()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote, "/remote/project"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at) SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	spawnBody, _ := json.Marshal(map[string]string{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test", "machine_id": remote})
	spawnReq, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(spawnBody))
	spawnReq.Header.Set("Content-Type", "application/json")
	spawnReq.Header.Set("X-CSRF-Token", f.csrf)
	spawnReq.Header.Set("Idempotency-Key", "force-spawn")
	spawnReq.AddCookie(f.cookie)
	spawnResp, err := http.DefaultClient.Do(spawnReq)
	if err != nil {
		t.Fatal(err)
	}
	spawnRespBody, _ := io.ReadAll(spawnResp.Body)
	spawnResp.Body.Close()
	var card store.AgentCard
	json.Unmarshal(spawnRespBody, &card)
	var spawnRaw map[string]any
	json.Unmarshal(spawnRespBody, &spawnRaw)
	status := spawnResp.StatusCode
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn = %d %v", status, spawnRaw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	header.Set("X-Machine-ID", remote)
	header.Set("Authorization", "Bearer "+key)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	rawHello, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: remote, JournalID: "journal-remote"})
	if err := conn.Write(ctx, websocket.MessageText, rawHello); err != nil {
		t.Fatal(err)
	}
	_, frameRaw, err := readWithin(t, conn, "answer to the admitted hello")
	if err != nil {
		t.Fatal(err)
	}
	var response protocol.Frame
	if err := json.Unmarshal(frameRaw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Type == protocol.Error {
		t.Fatalf("admitted hello answered with an error: %+v", response)
	}
	// The admitted connection is delivered its pending spawn: the next frames on the websocket name it (hello_ack and
	// the machine's desired state may come first).
	deadline := time.Now().Add(waitGuard)
	for {
		if time.Now().After(deadline) {
			dumpGoroutines("pending spawn delivery")
			t.Fatalf("the pending spawn was not delivered to the admitted machine within %s (the goroutines are on stderr)", waitGuard)
		}
		_, frameRaw, err := readWithin(t, conn, "pending spawn frame")
		if err != nil {
			t.Fatalf("reading the admitted connection: %v", err)
		}
		var frame protocol.Frame
		if err := json.Unmarshal(frameRaw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == protocol.Spawn && frame.AgentID == card.ID {
			return
		}
	}
}

// A scope resume applies the machine policy only to agents the scope holds and
// whose desired state the resume would change: a remote agent the scope never
// held gets no error and no forced change, a held remote agent keeps its hold
// (the gate stays closed) and the refusal names the agent, and a retry does not
// post another change.
func TestScopeResumePolicyIsScopedAndPersisted(t *testing.T) {
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	status, held, raw := f.spawnRequest(t, "scope-held", "worker")
	if status != http.StatusCreated {
		t.Fatalf("held spawn = %d %v", status, raw)
	}
	// The held agent sits on the remote machine: its resume is what the policy refuses.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, held.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Stop the scope while only the held agent exists: the scope holds it.
	current := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/control", nil, false)
	var scopeNow store.ScopeControl
	json.NewDecoder(current.Body).Decode(&scopeNow)
	current.Body.Close()
	if _, stopRaw := postJSON(t, f, "/api/rooms/"+f.room.ID+"/control", map[string]any{"action": "stop", "rev": scopeNow.Rev}, "policy-scope-stop"); stopRaw["error"] != nil {
		t.Fatalf("stop refused: %v", stopRaw)
	}
	// The stranger is spawned after the stop, on the remote machine: the scope never held it.
	status, stranger, raw := f.spawnRequest(t, "scope-stranger", "worker")
	if status != http.StatusCreated {
		t.Fatalf("stranger spawn = %d %v", status, raw)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, stranger.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	afterStop := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/control", nil, false)
	var stopped store.ScopeControl
	json.NewDecoder(afterStop.Body).Decode(&stopped)
	afterStop.Body.Close()
	// Resume the scope with the policy: the held remote agent is refused with its id, the scope keeps holding it.
	var first store.ScopeControl
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		state, err := tx.ControlScopeAllowed("room", f.room.ID, "resume", owner.ID, stopped.Rev, func(agentID, machineID string) bool {
			isHost, err := tx.MachineIsHostByID(machineID)
			if err != nil {
				return false
			}
			return isHost || remoteMachinesEnabled()
		})
		if err != nil {
			return err
		}
		first = state
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var refusal string
	for _, item := range first.Results {
		if item.Agent == nil && strings.Contains(item.Error, "server policy") {
			refusal = item.Error
		}
	}
	if !strings.Contains(refusal, held.ID) {
		t.Fatalf("the refusal does not name the agent: %+v", first.Results)
	}
	// The gate did not open over the refused agent: the scope still holds it (its ledger row remains).
	var holds int
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COUNT(*) FROM scope_control_agent WHERE scope_kind='room' AND scope_id=? AND agent_id=?`, f.room.ID, held.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&holds)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if holds != 1 {
		t.Fatalf("the scope dropped its hold on the refused agent (%d rows)", holds)
	}
	heldCard, err := f.db.AgentCardByID(t.Context(), held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if heldCard.Desired != "stopped" {
		t.Fatalf("the held remote agent was resumed: %+v", heldCard)
	}
	// A retry after the refused resume does not post another change for the held agent: the refusal is idempotent.
	var second store.ScopeControl
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		state, err := tx.ControlScopeAllowed("room", f.room.ID, "resume", owner.ID, first.Rev, func(agentID, machineID string) bool {
			isHost, err := tx.MachineIsHostByID(machineID)
			if err != nil {
				return false
			}
			return isHost || remoteMachinesEnabled()
		})
		if err != nil {
			return err
		}
		second = state
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var refusals int
	for _, item := range second.Results {
		if item.Agent == nil && strings.Contains(item.Error, "server policy") {
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("the retry posted %d refusals for the held agent (want 1): %+v", refusals, second.Results)
	}
	// The retry did not bump the gate revision: the scope state is unchanged by the refused retry.
	if second.Rev != first.Rev {
		t.Fatalf("the retry bumped the gate rev: %d -> %d", first.Rev, second.Rev)
	}
	// The skip is still persisted after the retry (it survives the failure cleanup).
	if len(second.Failures) == 0 || !strings.Contains(second.Failures[0].Error, "server policy") {
		t.Fatalf("the skip did not survive the retry: %+v", second.Failures)
	}
}
