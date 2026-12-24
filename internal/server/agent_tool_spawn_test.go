package server

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// mcpToolCall calls one tool through the server's HTTP MCP endpoint, so the REST body is the one internal/agenttools builds from the
// arguments, byte for byte, and returns the text of the result and whether the tool reported an error.
func mcpToolCall(t *testing.T, f *fixture, key, name string, args map[string]any) (string, bool) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/mcp", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded.Result.Content) == 0 {
		t.Fatalf("MCP answer %s: %v", raw, err)
	}
	return decoded.Result.Content[0].Text, decoded.Result.IsError
}

// connectFakeSupervisor connects a supervisor with the fake adapter for the fixture's machine, so a spawn can start its agent. keys maps the
// test's tool agents to their keys: the supervisor holds them, and a connecting supervisor would otherwise have them reissued.
func connectFakeSupervisor(t *testing.T, f *fixture, keys map[string]string) {
	t.Helper()
	journal, err := supervisor.OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, adapter.NewFake())
	for agentID, key := range keys {
		if err := client.SetAgentKey(agentID, key); err != nil {
			t.Fatal(err)
		}
	}
	client.OnReady = func() {}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waitGuard):
			dumpGoroutines("supervisor did not stop")
			t.Errorf("supervisor did not stop within %s (the goroutines are on stderr)", waitGuard)
		}
		journal.Close()
	})
	// machineForID sees the connection as soon as it registers, before the
	// handshake queues HelloAck and marks it dispatchable; a spawn that runs in
	// between gets a disconnected-supervisor refusal.
	waitForGuard(t, machineWaitGuard, func() bool {
		_, err := f.srv.machineForDispatch(f.machineID)
		return err == nil
	})
}

// Holding spawnMu stalls the handshake in grantAgentKeys before it marks the
// machine hello-acknowledged; connectFakeSupervisor must not return while the
// machine is registered but ensureSpawnDelivery still refuses it.
func TestConnectFakeSupervisorWaitsForHelloAckBeforeReturning(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.spawnMu.Lock()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { f.srv.spawnMu.Unlock() }) }
	t.Cleanup(release)
	connected := make(chan struct{})
	go func() {
		defer close(connected)
		connectFakeSupervisor(t, f, nil)
	}()
	waitFor(t, func() bool { _, err := f.srv.machineForID(f.machineID); return err == nil })
	select {
	case <-connected:
		t.Fatal("connectFakeSupervisor returned before the hello acknowledgement was queued")
	case <-time.After(500 * time.Millisecond):
	}
	release()
	select {
	case <-connected:
	case <-time.After(machineWaitGuard):
		t.Fatal("connectFakeSupervisor did not return after the hello acknowledgement")
	}
	if _, err := f.srv.machineForDispatch(f.machineID); err != nil {
		t.Fatalf("machine not dispatchable after connectFakeSupervisor returned: %v", err)
	}
}

// generalRoom is the project's "general" task room.
func generalRoom(t *testing.T, f *fixture) store.Room {
	t.Helper()
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.Kind == "task" && (room.TeamFlowRoomKey == "general" || room.Title == "general") {
			return room
		}
	}
	t.Fatalf("no general room in %+v", rooms)
	return store.Room{}
}

// spawnViaTool spawns a worker or reviewer through the spawn_agent tool and returns the new agent's card, failing on a tool error.
func spawnViaTool(t *testing.T, f *fixture, key string, args map[string]any) store.AgentCard {
	t.Helper()
	text, failed := mcpToolCall(t, f, key, "spawn_agent", args)
	if failed {
		t.Fatalf("spawn_agent %v: %s", args, text)
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(text), &card); err != nil || card.ID == "" {
		t.Fatalf("spawn_agent answer %s: %v", text, err)
	}
	return card
}

func TestSpawnAgentToolIdleSameRoleGuard(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "idlelead")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "idleworker")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: leadKey})
	room := generalRoom(t, f)
	for _, id := range []string{lead.ID, worker.ID} {
		if err := f.db.AddMember(t.Context(), room.ID, "agent", id); err != nil {
			t.Fatal(err)
		}
	}
	args := map[string]any{"room_id": room.ID, "role_key": "worker", "request_key": "idle-worker-blocked"}
	if body, failed := mcpToolCall(t, f, leadKey, "spawn_agent", args); !failed ||
		!strings.Contains(body, "HTTP 409") || !strings.Contains(body, "idle_agent_exists") ||
		!strings.Contains(body, worker.Slug) || !strings.Contains(body, worker.ID) {
		t.Fatalf("duplicate guard: failed=%v body=%s", failed, body)
	}
	args["request_key"] = "idle-worker-reasoned"
	args["reason"] = "a second independent worker is needed"
	if body, failed := mcpToolCall(t, f, leadKey, "spawn_agent", args); failed {
		t.Fatalf("reasoned duplicate: %s", body)
	}
}

// TestSpawnAgentJoinParentIsRefused: join_parent was removed with the nested room hierarchy, and a request that still sends it is refused with
// 400 invalid_request and the reason, through the spawn_agent tool and through the room's own route.
func TestSpawnAgentJoinParentIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	args := map[string]any{"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test", "request_key": "jp-removed", "join_parent": true}
	text, failed := mcpToolCall(t, f, key, "spawn_agent", args)
	if !failed || !strings.HasPrefix(text, "HTTP 400") || !strings.Contains(text, "invalid_request") || !strings.Contains(text, "`join_parent` was removed: task rooms sit directly under the home room") {
		t.Fatalf("tool: failed=%v %s", failed, text)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/agents", map[string]any{"role_key": "reviewer", "join_parent": false}, true)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_request") || !strings.Contains(string(raw), "`join_parent` was removed") {
		t.Fatalf("room route: %d %s", resp.StatusCode, raw)
	}
}

// The invalid_request refusal of the spawn route lists the tool/variant pairs
// the role's configured pool offers, or says the role has none, so the caller
// can act on the refusal without another round trip.
func TestSpawnInvalidRequestNamesRolePoolChoices(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})

	text, failed := mcpToolCall(t, f, key, "spawn_agent", map[string]any{"room_id": f.room.ID, "role_key": "worker",
		"tool": "fake", "request_key": "pool-list-1"})
	if !failed || !strings.Contains(text, "invalid_request") {
		t.Fatalf("incomplete spawn accepted: failed=%v %s", failed, text)
	}
	if !strings.Contains(text, "worker accepts without approved_by: fake/test (model test, launcher lnch_fake)") {
		t.Fatalf("refusal does not list the pool choices: %s", text)
	}

	unknown, failed := mcpToolCall(t, f, key, "spawn_agent", map[string]any{"room_id": f.room.ID, "role_key": "researcher",
		"tool": "fake", "request_key": "pool-list-2"})
	if !failed || !strings.Contains(unknown, "invalid_request") {
		t.Fatalf("no-pool spawn accepted: failed=%v %s", failed, unknown)
	}
	if !strings.Contains(unknown, "no configured default pool") {
		t.Fatalf("refusal does not say the role has no pool: %s", unknown)
	}
}
