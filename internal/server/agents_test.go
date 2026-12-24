package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

func (f *fixture) spawnRequest(t *testing.T, key, role string) (int, store.AgentCard, map[string]any) {
	t.Helper()
	f.enableReviewers(role)
	body, _ := json.Marshal(map[string]string{"role_key": role, "tool": "fake", "variant": "test", "model": "test"})
	req, _ := http.NewRequest("POST", f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(body))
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
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(raw)
	var card store.AgentCard
	_ = json.Unmarshal(data, &card)
	return resp.StatusCode, card, raw
}

// enableReviewers turns the project's reviewer switch on when a test spawns the reviewer role: the new project default is off, and
// these tests exercise the reviewer spawn path itself, not the switch.
func (f *fixture) enableReviewers(role string) {
	if role != "reviewer" || f.reviewerEnabled != nil {
		return
	}
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	f.reviewerEnabled = &trueValue
}

func TestListedAdapter(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	listedAdapter := func(req spawnRequest) bool {
		ok, err := f.srv.listedAdapter(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !listedAdapter(spawnRequest{Tool: "claude", Variant: "native", Model: "haiku", Provider: "anthropic"}) {
		t.Fatal("Claude adapter was rejected")
	}
	if !listedAdapter(spawnRequest{Tool: "codex", Variant: "native", Model: "gpt-6-luna", Provider: "openai"}) {
		t.Fatal("Codex adapter was rejected")
	}
	if listedAdapter(spawnRequest{Tool: "claude", Variant: "native", Provider: "openai"}) || listedAdapter(spawnRequest{Tool: "nonesuch", Variant: "native"}) {
		t.Fatal("an unsupported provider or tool was accepted")
	}
	if !listedAdapter(spawnRequest{Tool: "claude", Variant: "docker", Model: "sonnet"}) || !listedAdapter(spawnRequest{Tool: "codex", Variant: "docker", Model: "gpt-6-sol"}) {
		t.Fatal("Docker adapters were rejected")
	}
}

func TestLauncherLookupKeepsDatabaseFailuresDistinctFromMissingLaunchers(t *testing.T) {
	f := newFixture(t)
	if _, err := f.srv.resolveLauncher(t.Context(), f.machineID, "claude", "native", "missing"); !errors.Is(err, errLauncherUnavailable) {
		t.Fatalf("missing launcher = %v", err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.resolveLauncher(t.Context(), f.machineID, "claude", "native", "missing"); err == nil || errors.Is(err, errLauncherUnavailable) || !strings.Contains(err.Error(), "look up launcher") {
		t.Fatalf("database failure was disguised as missing launcher: %v", err)
	}
}

func TestLauncherSelectionErrorKeepsMissingAndStoreFailureSeparate(t *testing.T) {
	for _, test := range []struct {
		err  error
		code int
	}{
		{errLauncherUnavailable, 409},
		{fmt.Errorf("look up launcher: %w", sql.ErrConnDone), 500},
	} {
		response := httptest.NewRecorder()
		launcherSelectionError(response, test.err)
		if response.Code != test.code {
			t.Fatalf("%v: status = %d", test.err, response.Code)
		}
	}
}

func TestNativeCatalogDoesNotUseLegacyEnvGate(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "")
	f := newFixture(t)
	if ok, err := f.srv.listedAdapter(context.Background(), spawnRequest{Tool: "claude", Variant: "native", Model: "haiku"}); err != nil || !ok {
		t.Fatal("native Claude disappeared from the server-approved model list")
	}
	resp := f.request(http.MethodGet, "/api/spawn-catalog", nil, false)
	defer resp.Body.Close()
	var catalog struct {
		Tools []spawnCatalogTool `json:"tools"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	for _, item := range catalog.Tools {
		if item.Variant == "native" && item.Available {
			t.Fatalf("offline machine advertised native launcher: %+v", item)
		}
	}
}

func TestAgentSwitchEndpointIdempotencyAndCatalog(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "switch-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	originalCheckout, err := f.db.AgentCheckoutPath(t.Context(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	gitTest(t, f.project.Folder, "init", "-q")
	gitTest(t, f.project.Folder, "config", "user.name", "Test")
	gitTest(t, f.project.Folder, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(f.project.Folder, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, f.project.Folder, "add", "tracked.txt")
	gitTest(t, f.project.Folder, "commit", "-qm", "base")
	optIn := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	optIn.Body.Close()
	if optIn.StatusCode != http.StatusOK {
		t.Fatalf("worktree opt-in status=%d", optIn.StatusCode)
	}
	switchPost := func(key, model string, rev int64) (int, store.AgentCard, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": model, "rev": rev})
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+card.ID+"/switch", bytes.NewReader(body))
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
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(raw)
		var got store.AgentCard
		_ = json.Unmarshal(data, &got)
		return resp.StatusCode, got, raw
	}
	harness := f.harness(t, "claude", "native")
	if status, _, raw := switchPost("bad-model", "unlisted", card.DesiredRev); status != 400 || raw["error"] != "model_unlisted" {
		t.Fatalf("unlisted %d %+v", status, raw)
	}
	machine.capabilities = machine.capabilities[:1]
	if status, _, raw := switchPost("unavailable", "haiku", card.DesiredRev); status != 503 || raw["error"] != "machine_unavailable" {
		t.Fatalf("unavailable %d %+v", status, raw)
	}
	if unchanged, err := f.db.AgentCardByID(context.Background(), card.ID); err != nil || unchanged.Desired != "active" || unchanged.Switch != nil {
		t.Fatalf("unavailable mutated agent %+v %v", unchanged, err)
	}
	machine.capabilities = append(machine.capabilities, protocol.CapabilityReport{Tool: "claude", Environment: adapter.Environment{Variant: "native"}})
	previewResp := f.request(http.MethodPost, "/api/agents/"+card.ID+"/switch/preview", map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "rev": card.DesiredRev}, true)
	var preview map[string]any
	if err := json.NewDecoder(previewResp.Body).Decode(&preview); err != nil {
		t.Fatal(err)
	}
	previewResp.Body.Close()
	if previewResp.StatusCode != 200 || preview["handoff_status"] != "available" || preview["history_window"] != float64(40) || preview["handbook_included"] != false {
		t.Fatalf("preview %d %+v", previewResp.StatusCode, preview)
	}
	status, pending, raw := switchPost("switch-1", "haiku", card.DesiredRev)
	if status != 202 || pending.ID != card.ID || pending.Switch == nil || pending.Switch.State != "draining" || pending.Switch.HandoffStatus != "waiting" || pending.Desired != "active" {
		t.Fatalf("request %d %+v %+v", status, pending, raw)
	}
	progressResp := f.request(http.MethodGet, "/api/agents/"+card.ID+"/switch", nil, false)
	var progress map[string]any
	if err := json.NewDecoder(progressResp.Body).Decode(&progress); err != nil {
		t.Fatal(err)
	}
	progressResp.Body.Close()
	if progressResp.StatusCode != 200 || progress["desired_rev"] != float64(pending.DesiredRev) || progress["switch"] == nil {
		t.Fatalf("progress %d %+v", progressResp.StatusCode, progress)
	}
	if checkout, err := f.db.AgentCheckoutPath(t.Context(), card.ID); err != nil || checkout != originalCheckout {
		t.Fatalf("same-machine switch moved checkout to %q from %q: %v", checkout, originalCheckout, err)
	}
	status, replay, _ := switchPost("switch-1", "haiku", card.DesiredRev)
	if status != 200 || replay.DesiredRev != pending.DesiredRev || replay.Switch == nil {
		t.Fatalf("replay %d %+v", status, replay)
	}
	if status, _, raw := switchPost("switch-1", "sonnet", card.DesiredRev); status != 409 || raw["error"] != "idempotency_conflict" {
		t.Fatalf("key conflict %d %+v", status, raw)
	}
	if status, _, raw := switchPost("switch-2", "haiku", card.DesiredRev); status != 409 || raw["error"] != "stale_rev" {
		t.Fatalf("stale rev %d %+v", status, raw)
	}
	continueBody, _ := json.Marshal(map[string]any{"rev": pending.DesiredRev})
	continueReq, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+card.ID+"/switch/continue", bytes.NewReader(continueBody))
	continueReq.Header.Set("Content-Type", "application/json")
	continueReq.Header.Set("X-CSRF-Token", f.csrf)
	continueReq.Header.Set("Idempotency-Key", "continue-1")
	continueReq.AddCookie(f.cookie)
	continueResp, err := http.DefaultClient.Do(continueReq)
	if err != nil {
		t.Fatal(err)
	}
	continueResp.Body.Close()
	if continueResp.StatusCode != 200 {
		t.Fatalf("continue status=%d", continueResp.StatusCode)
	}
	controls, err := f.db.AdvanceAgentSwitches(context.Background())
	if err != nil || len(controls) != 1 || controls[0].Generation != 1 {
		t.Fatalf("advance %+v %v", controls, err)
	}
	if err := f.db.FailSpawn(context.Background(), card.ID, 1, "private supervisor path"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AdvanceAgentSwitches(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed, err := f.db.AgentCardByID(context.Background(), card.ID)
	if err != nil || failed.Switch == nil || failed.Switch.State != "failed" || strings.Contains(failed.Switch.Error, "private supervisor path") {
		t.Fatalf("failed card %+v %v", failed, err)
	}
	if status, replay, _ := switchPost("switch-1", "haiku", card.DesiredRev); status != 200 || replay.Switch == nil || replay.Switch.State != "failed" {
		t.Fatalf("late replay %d %+v", status, replay)
	}
	f.setHarnessModels(t, harness, store.HarnessModel{Slug: "sonnet", Label: "Sonnet", Default: true})
	if status, replay, _ := switchPost("switch-1", "haiku", card.DesiredRev); status != 200 || replay.Switch == nil {
		t.Fatalf("a keyed retry must replay the stored switch after the model left the harness's list: %d %+v", status, replay)
	}
	if status, _, raw := switchPost("switch-new", "haiku", card.DesiredRev); status != 400 || raw["error"] != "model_unlisted" {
		t.Fatalf("a new request for a removed model must be rejected: %d %+v", status, raw)
	}
}

// The switch POST's session_plan values are "keep", "fresh" and an absent field, and "keep" asks for the same plan the
// absent field does (docs/api.md): the route must accept it, record the kept status on a model-only switch, and replay a
// keyed retry of the empty form as the same request, while "fresh" stays its own request.
func TestAgentSwitchSessionPlanKeepReplaysAsTheEmptyPlan(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, supportsModelResume: true,
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "plan-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	// Turn the worker into a Claude agent whose session carries a started native handle, the shape a model-only keep needs.
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool='claude',variant='native',model='sonnet' WHERE id=?`, card.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE session SET native_session_id='thr_srv',native_session_started_at=? WHERE agent_id=?`, time.Now().UTC().Format(time.RFC3339Nano), card.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	switchPost := func(key, plan string, rev int64) (int, store.AgentCard, map[string]any) {
		t.Helper()
		body := map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "rev": rev}
		if plan != "" {
			body["session_plan"] = plan
		}
		encoded, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+card.ID+"/switch", bytes.NewReader(encoded))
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
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(raw)
		var got store.AgentCard
		_ = json.Unmarshal(data, &got)
		return resp.StatusCode, got, raw
	}
	status, kept, raw := switchPost("plan-keep", "keep", card.DesiredRev)
	if status != 202 || kept.Switch == nil || kept.Switch.HandoffStatus != "kept" || kept.Desired != "not_accepting" {
		t.Fatalf("a keep plan must record the kept switch: %d %+v %+v", status, kept.Switch, raw)
	}
	// The same key with the empty form is the same request: it replays the kept switch instead of conflicting.
	status, replay, _ := switchPost("plan-keep", "", card.DesiredRev)
	if status != 200 || replay.DesiredRev != kept.DesiredRev || replay.Switch == nil || replay.Switch.HandoffStatus != "kept" {
		t.Fatalf("the empty plan must replay the keep request: %d %+v", status, replay.Switch)
	}
	// "fresh" asks for a different plan, so the same key conflicts.
	if status, _, raw := switchPost("plan-keep", "fresh", card.DesiredRev); status != 409 || raw["error"] != "idempotency_conflict" {
		t.Fatalf("a fresh plan under the keep key must conflict: %d %+v", status, raw)
	}
	// An unknown plan is refused.
	if status, _, raw := switchPost("plan-bogus", "whenever", card.DesiredRev); status != 400 || raw["error"] != "invalid_request" {
		t.Fatalf("an unknown plan must be refused: %d %+v", status, raw)
	}
}

func TestReactivateQueuesSpawnWithoutWaitingForMachinePing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	receive := func() protocol.Frame {
		t.Helper()
		select {
		case frame := <-machine.sendQueue:
			return frame
		case <-time.After(machineWaitGuard):
			t.Fatal("expected immediate machine frame")
			return protocol.Frame{}
		}
	}
	status, card, raw := f.spawnRequest(t, "reactivate-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	receive() // Initial spawn.
	stop := f.request("POST", "/api/agents/"+card.ID+"/control", map[string]any{"desired": "stopped", "rev": card.DesiredRev}, true)
	if stop.StatusCode != 200 {
		t.Fatalf("stop %d", stop.StatusCode)
	}
	var stopped store.AgentCard
	if err := json.NewDecoder(stop.Body).Decode(&stopped); err != nil {
		t.Fatal(err)
	}
	stop.Body.Close()
	if stopped.Observed != "stopped" {
		t.Fatalf("stop %+v", stopped)
	}
	receive() // Stop control.
	resume := f.request("POST", "/api/agents/"+card.ID+"/control", map[string]any{"desired": "active", "rev": stopped.DesiredRev}, true)
	if resume.StatusCode != 200 {
		t.Fatalf("reactivate %d", resume.StatusCode)
	}
	var active store.AgentCard
	if err := json.NewDecoder(resume.Body).Decode(&active); err != nil {
		t.Fatal(err)
	}
	resume.Body.Close()
	if active.Generation != 1 || active.Desired != "active" || active.Observed != "idle" {
		t.Fatalf("reactivate %+v", active)
	}
	control, spawn := receive(), receive()
	if control.Type != protocol.Control || control.Generation != 1 || control.DesiredState != "active" || spawn.Type != protocol.Spawn || spawn.Generation != 1 || spawn.AgentID != card.ID {
		t.Fatalf("immediate frames: control=%+v spawn=%+v", control, spawn)
	}
}

func TestPausedSwitchSendsControlAfterSpawnConfirmation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "paused-switch-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	<-machine.sendQueue // Initial spawn.
	owner, err := f.db.UserByLogin(context.Background(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.SetAgentDesired(card.ID, owner.ID, "not_accepting", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.BeginAgentSwitch(card.ID, owner.ID, f.room.ID, "fake", "test", "other", "fake", nil, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dispatcher := NewDispatcher(f.srv)
	if _, err := dispatcher.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-machine.sendQueue:
		if frame.Type != protocol.Spawn || frame.Generation != 1 {
			t.Fatalf("switch spawn %+v", frame)
		}
	default:
		t.Fatal("switch spawn was not queued")
	}
	if err := f.db.ConfirmSpawn(ctx, card.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-machine.sendQueue:
		if frame.Type != protocol.Control || frame.Generation != 1 || frame.DesiredState != "not_accepting" {
			t.Fatalf("pause control %+v", frame)
		}
	default:
		t.Fatal("pause control was not queued")
	}
}

func TestSpawnCatalogSeparatesCLIVersionFromModels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The host's supervisor is connected but predates launchers.
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}}
	f.srv.machineMu.Unlock()
	resp := f.request(http.MethodGet, "/api/spawn-catalog", nil, false)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var catalog struct {
		Tools                  []spawnCatalogTool `json:"tools"`
		SupervisorUpdateNeeded bool               `json:"supervisor_update_needed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	if !catalog.SupervisorUpdateNeeded {
		t.Fatal("a connected supervisor without launcher support is told to update")
	}
	if len(catalog.Tools) != 10 || catalog.Tools[0].Tool != "claude" || catalog.Tools[0].Variant != "docker" || catalog.Tools[0].Available || catalog.Tools[0].CLIVersion != "" {
		t.Fatalf("catalog %+v", catalog.Tools)
	}
	if got := catalog.Tools[0].Models[0].ID; got != "haiku" {
		t.Fatalf("Claude model %q", got)
	}
	if got := catalog.Tools[1].Models[1].ID; got != "gpt-6-luna" {
		t.Fatalf("Codex model %q", got)
	}
	if got := catalog.Tools[2]; got.Tool != "pi" || got.Variant != "docker" || !got.Toolbox || got.ToolboxReason != "" || got.Models[0].ID != "ollama-cloud/gemma4:31b" {
		t.Fatalf("Pi Docker catalog %+v", got)
	}
	if got := catalog.Tools[5]; got.Tool != "pi" || got.Variant != "native" || !got.Toolbox {
		t.Fatalf("Pi native catalog %+v", got)
	}
}

func TestPiDockerRequiresReachableBindForCatalogSpawnSwitchAndReactivate(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "pi", Environment: adapter.Environment{Variant: "docker"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	post := func(path, key string, body any) (int, map[string]any) {
		t.Helper()
		encoded, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+path, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		req.AddCookie(f.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, result
	}
	pi := map[string]any{"role_key": "worker", "tool": "pi", "variant": "docker", "model": "ollama-cloud/gemma4:31b"}
	t.Setenv("AIMEBU_BIND", "")
	resp := f.request(http.MethodGet, "/api/spawn-catalog", nil, false)
	var catalog struct {
		Tools []spawnCatalogTool `json:"tools"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := catalog.Tools[2]; got.Available || got.UnavailableReason != dockerBindUnavailableMessage {
		t.Fatalf("Pi Docker catalog: %+v", got)
	}
	if status, got := post("/api/rooms/"+f.room.ID+"/agents", "pi-blocked", pi); status != 409 || got["message"] != dockerBindUnavailableMessage {
		t.Fatalf("spawn: %d %+v", status, got)
	}
	status, fake, _ := f.spawnRequest(t, "fake-for-switch", "reviewer")
	if status != 201 {
		t.Fatalf("fake spawn: %d", status)
	}
	if status, got := post("/api/agents/"+fake.ID+"/switch", "pi-switch", map[string]any{"room_id": f.room.ID, "tool": "pi", "variant": "docker", "model": "ollama-cloud/gemma4:31b", "rev": fake.DesiredRev}); status != 409 || got["message"] != dockerBindUnavailableMessage {
		t.Fatalf("switch: %d %+v", status, got)
	}
	// Create a Pi Docker agent while the bind is reachable, then restore the
	// default and ensure a direct reactivation request cannot bypass the gate.
	t.Setenv("AIMEBU_BIND", "0.0.0.0")
	status, created := post("/api/rooms/"+f.room.ID+"/agents", "pi-reachable", pi)
	if status != 201 {
		t.Fatalf("reachable spawn: %d %+v", status, created)
	}
	piID, _ := created["id"].(string)
	if piID == "" {
		t.Fatalf("missing Pi ID: %+v", created)
	}
	rev := int64(created["desired_rev"].(float64))
	status, stopped := post("/api/agents/"+piID+"/control", "", map[string]any{"desired": "stopped", "rev": rev})
	if status != 200 {
		t.Fatalf("stop: %d %+v", status, stopped)
	}
	t.Setenv("AIMEBU_BIND", "")
	status, blocked := post("/api/agents/"+piID+"/control", "", map[string]any{"desired": "active", "rev": int64(stopped["desired_rev"].(float64))})
	if status != 409 || blocked["message"] != dockerBindUnavailableMessage {
		t.Fatalf("reactivate: %d %+v", status, blocked)
	}
}

// A replayed spawn (the same Idempotency-Key and body) is answered from the stored result; the actor's right to spawn
// must be checked before the replay lookup, so an actor that has since lost it cannot re-deliver their own old spawn.
func TestSpawnReplayChecksAuthorizationFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	cookie, csrf := f.projectMember(t, "spawner", f.project.ID, "operator")
	spawner, err := f.db.UserByLogin(t.Context(), "spawner")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test"})
	post := func() int {
		t.Helper()
		req, _ := http.NewRequest("POST", f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Idempotency-Key", "replay-once")
		req.AddCookie(cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if got := post(); got != 201 {
		t.Fatalf("first spawn=%d", got)
	}
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/members/"+spawner.ID, map[string]string{"role": "viewer"}, true)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("demote=%d", resp.StatusCode)
	}
	if got := post(); got != 403 {
		t.Fatalf("replay after demotion=%d, want 403", got)
	}
}

func waitFor(t *testing.T, test func() bool) {
	waitForGuard(t, waitGuard, test)
}

func waitForGuard(t *testing.T, guard time.Duration, test func() bool) {
	t.Helper()
	deadline := time.Now().Add(guard)
	for time.Now().Before(deadline) {
		if test() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	dumpGoroutines("state did not arrive")
	t.Fatalf("timed out waiting for state within %s (the goroutines are on stderr)", guard)
}

func TestSpawnEchoIdempotencyWriterAndControl(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	journal, err := supervisor.OpenJournal(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	fake := adapter.NewFake()
	fake.SetEchoDefault(true)
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	select {
	case <-ready:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not connect")
	}
	status, card, raw := f.spawnRequest(t, "same", "worker")
	if status != 201 || card.ID == "" || card.Observed != "idle" {
		t.Fatalf("spawn %d %+v %+v", status, card, raw)
	}
	status, again, _ := f.spawnRequest(t, "same", "worker")
	if status != 201 || again.ID != card.ID {
		t.Fatalf("duplicate spawn %d %+v", status, again)
	}
	status, second, raw := f.spawnRequest(t, "second", "worker")
	if status != 201 || second.ID == card.ID {
		t.Fatalf("second worker should share the folder: %d %+v", status, raw)
	}
	if path, err := f.db.AgentCheckoutPath(t.Context(), second.ID); err != nil || path != f.project.Folder {
		t.Fatalf("shared checkout %q err=%v", path, err)
	}
	response := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "Hello demo"}, true)
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("human message %d", response.StatusCode)
	}
	dispatcher := NewDispatcher(f.srv)
	waitForGuard(t, machineWaitGuard, func() bool {
		_, _ = dispatcher.Pass(context.Background())
		messages, err := f.db.ListMessagesAfter(context.Background(), f.room.ID, 0)
		if err != nil {
			return false
		}
		for _, m := range messages {
			if m.AuthorID == card.ID && strings.Contains(m.Body, "Hello demo") {
				return true
			}
		}
		return false
	})
	waitForGuard(t, machineWaitGuard, func() bool {
		agent, err := f.db.AgentRuntimeByID(context.Background(), card.ID)
		if err != nil || agent.Observed != "idle" {
			return false
		}
		open, err := f.db.AgentOpenTurnCount(context.Background(), card.ID)
		return err == nil && open == 0
	})
	current, err := f.db.AgentCardByID(context.Background(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	response = f.request("POST", "/api/agents/"+card.ID+"/control", map[string]any{"desired": "stopped", "rev": current.DesiredRev}, true)
	if response.StatusCode != 200 {
		t.Fatalf("stop %d", response.StatusCode)
	}
	var stopped store.AgentCard
	json.NewDecoder(response.Body).Decode(&stopped)
	response.Body.Close()
	if stopped.Observed != "stopped" {
		t.Fatalf("idle stop %+v", stopped)
	}
	response = f.request("POST", "/api/agents/"+card.ID+"/control", map[string]any{"desired": "active", "rev": stopped.DesiredRev}, true)
	if response.StatusCode != 200 {
		t.Fatalf("reactivate %d", response.StatusCode)
	}
	var active store.AgentCard
	json.NewDecoder(response.Body).Decode(&active)
	response.Body.Close()
	if active.Generation != 1 || active.Observed != "idle" {
		t.Fatalf("reactivation %+v", active)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not stop")
	}
}

func TestStopRunningAgentConfirmsExit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	journal, err := supervisor.OpenJournal(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	fake := adapter.NewFake()
	fake.ScriptDefault(adapter.Step{Kind: adapter.StepHang})
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	select {
	case <-ready:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not connect")
	}
	status, card, raw := f.spawnRequest(t, "running", "worker")
	if status != 201 {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	response := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "do work"}, true)
	response.Body.Close()
	dispatcher := NewDispatcher(f.srv)
	waitForGuard(t, machineWaitGuard, func() bool {
		_, _ = dispatcher.Pass(context.Background())
		agent, err := f.db.AgentRuntimeByID(context.Background(), card.ID)
		return err == nil && agent.Observed == "in_turn"
	})
	current, err := f.db.AgentCardByID(context.Background(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	response = f.request("POST", "/api/agents/"+card.ID+"/control", map[string]any{"desired": "stopped", "rev": current.DesiredRev}, true)
	if response.StatusCode != 200 {
		t.Fatalf("stop %d", response.StatusCode)
	}
	var interrupt store.AgentCard
	json.NewDecoder(response.Body).Decode(&interrupt)
	response.Body.Close()
	if interrupt.Observed != "interrupting" {
		t.Fatalf("interrupt request %+v", interrupt)
	}
	waitForGuard(t, machineWaitGuard, func() bool {
		agent, err := f.db.AgentRuntimeByID(context.Background(), card.ID)
		return err == nil && agent.Observed == "stopped"
	})
	cancel()
	select {
	case <-done:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not stop")
	}
}

func TestStopPendingBeforeDispatchSettlesAndReleasesWriter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, note, _ := f.execution(t)
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET writer_agent_id=?,writer_state='reserved' WHERE id=?`, agent.ID, agent.CheckoutID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "stopped", "rev": 0}, true)
	if response.StatusCode != 200 {
		t.Fatalf("stop %d", response.StatusCode)
	}
	var card store.AgentCard
	json.NewDecoder(response.Body).Decode(&card)
	response.Body.Close()
	if card.Observed != "stopped" {
		t.Fatalf("stop card=%+v", card)
	}
	state, err := f.db.DeliveryState(context.Background(), turn.ID)
	if err != nil || state.Exec != "killed" || state.Settle != "settled" || state.NoteState != "dropped" {
		t.Fatalf("turn=%+v %v", state, err)
	}
	// A deliberate stop drops the agent's queued notes as undelivered: they wait for no reactivation that may never come.
	queued, err := f.db.NoteForAgentMessage(context.Background(), agent.ID, note.MessageID)
	if err != nil || queued.State != "dropped" {
		t.Fatalf("note=%+v %v", queued, err)
	}
	assertWriterReleased(t, f, agent.CheckoutID)
	response = f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "active", "rev": 0}, true)
	if response.StatusCode != 409 {
		t.Fatalf("stale control status=%d", response.StatusCode)
	}
	var body map[string]any
	json.NewDecoder(response.Body).Decode(&body)
	response.Body.Close()
	if body["error"] != "stale_rev" {
		t.Fatalf("stale control=%+v", body)
	}
}

func TestStopPendingAfterDispatchWaitsForNeverStartedProof(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, note, _ := f.execution(t)
	ctx := context.Background()
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET writer_agent_id=?,writer_state='reserved' WHERE id=?`, agent.ID, agent.CheckoutID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReconcileMachineHello(ctx, f.machineID, "stable-journal", []byte("[]"), nil); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AdmitTurn(ctx, store.Admission{TurnID: turn.ID, AgentID: agent.ID, MachineID: f.machineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AckTurn(ctx, turn.ID, agent.ID, 0, "persisted"); err != nil {
		t.Fatal(err)
	}
	response := f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "stopped", "rev": 0}, true)
	if response.StatusCode != 200 {
		t.Fatalf("stop %d", response.StatusCode)
	}
	var card store.AgentCard
	json.NewDecoder(response.Body).Decode(&card)
	response.Body.Close()
	if card.Observed != "idle" {
		t.Fatalf("pending stop=%+v", card)
	}
	state, err := f.db.DeliveryState(ctx, turn.ID)
	if err != nil || state.Exec != "pending" {
		t.Fatalf("before proof=%+v %v", state, err)
	}
	if _, err := f.db.ReconcileMachineHello(ctx, f.machineID, "stable-journal", []byte("[]"), nil); err != nil {
		t.Fatal(err)
	}
	state, err = f.db.DeliveryState(ctx, turn.ID)
	if err != nil || state.Exec != "killed" || state.Settle != "settled" || state.NoteState != "queued" {
		t.Fatalf("after proof=%+v %v", state, err)
	}
	card, err = f.db.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Observed != "stopped" {
		t.Fatalf("confirmed stop=%+v %v", card, err)
	}
	assertWriterReleased(t, f, agent.CheckoutID)
}

func assertWriterReleased(t *testing.T, f *fixture, checkoutID string) {
	t.Helper()
	state, owner, err := f.db.CheckoutWriterState(context.Background(), checkoutID)
	if err != nil {
		t.Fatal(err)
	}
	if state != "none" || owner != "" {
		t.Fatalf("writer state=%q owner=%q", state, owner)
	}
}

func TestStopLostKeepsWriterAndReactivateRespectsLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	ctx := context.Background()
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='lost',outcome='unknown' WHERE id=?`, turn.ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE agent SET observed='lost',recovery_block=1 WHERE id=?`, agent.ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE checkout SET writer_agent_id=?,writer_state='reserved' WHERE id=?`, agent.ID, agent.CheckoutID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "stopped", "rev": 0}, true)
	if response.StatusCode != 409 {
		t.Fatalf("lost stop %d", response.StatusCode)
	}
	response.Body.Close()
	writerState, _, err := f.db.CheckoutWriterState(ctx, agent.CheckoutID)
	if err != nil {
		t.Fatal(err)
	}
	if writerState != "reserved" {
		t.Fatalf("lost writer=%s", writerState)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='killed',settle='settled' WHERE id=?`, turn.ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE agent SET observed='idle',recovery_block=0 WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response = f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "stopped", "rev": 0}, true)
	if response.StatusCode != 200 {
		t.Fatalf("stop %d", response.StatusCode)
	}
	response.Body.Close()
	other, err := f.db.CreateAgent(ctx, store.Agent{Slug: "other", ProjectID: f.project.ID, RoleID: agent.RoleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: agent.CheckoutID, KeyHash: "hash", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	_ = other
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET max_live_agents=1 WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response = f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "active", "rev": 1}, true)
	if response.StatusCode != 429 {
		t.Fatalf("reactivate over limit %d", response.StatusCode)
	}
	var body map[string]any
	json.NewDecoder(response.Body).Decode(&body)
	response.Body.Close()
	if body["error"] != "spawn_limit" {
		t.Fatalf("limit error=%+v", body)
	}
}

func TestSpawnRetryAfterDeliveryFailureResendsUntilConfirmed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The full gate runs server shards concurrently. Wait for committed state
	// changes instead of giving the supervisor a four-second wall-clock window.
	changes := make(chan struct{}, 1)
	signalChange := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	closed := make(chan struct{})
	close(closed)
	dummy := &machineConn{id: f.machineID, done: closed, sendQueue: make(chan protocol.Frame, 1), bound: map[string]int{}, capabilities: []protocol.CapabilityReport{{Tool: "fake", Version: "test", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = dummy
	f.srv.machineMu.Unlock()
	status, _, raw := f.spawnRequest(t, "lost-send", "worker")
	if status != 503 || raw["error"] != "machine_unavailable" {
		t.Fatalf("initial send=%d %+v", status, raw)
	}
	status, _, raw = f.spawnRequest(t, "lost-send", "worker")
	if status != 503 || raw["error"] != "machine_unavailable" {
		t.Fatalf("keyed resend before reconnect=%d %+v", status, raw)
	}
	f.srv.spawnMu.Lock()
	var issuedKey string
	for _, key := range f.srv.spawnKeys {
		issuedKey = key
	}
	f.srv.spawnMu.Unlock()
	if !strings.HasPrefix(issuedKey, "aak_") {
		t.Fatalf("expected a cached agent key, got %q", issuedKey)
	}
	f.srv.machineMu.Lock()
	delete(f.srv.machines, f.machineID)
	f.srv.machineMu.Unlock()
	journalDir := t.TempDir()
	journal, err := supervisor.OpenJournal(context.Background(), filepath.Join(journalDir, "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	fake := adapter.NewFake()
	fake.SetEchoDefault(true)
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
	// The supervisor's OnError runs on its own goroutines (a turn's goroutine outlives RunOnce), so the log is
	// written under a mutex: the test goroutine writes and reads it too, and -race would call that a data race.
	var supervisorLog struct {
		sync.Mutex
		bytes.Buffer
	}
	logLine := func(err error) {
		if err == nil {
			return
		}
		supervisorLog.Lock()
		defer supervisorLog.Unlock()
		fmt.Fprintln(&supervisorLog.Buffer, err)
	}
	logText := func() string {
		supervisorLog.Lock()
		defer supervisorLog.Unlock()
		return supervisorLog.Buffer.String()
	}
	client.OnError = logLine
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("supervisor stopped before connecting: %v", err)
	case <-t.Context().Done():
		t.Fatalf("test stopped before supervisor connected: %v", t.Context().Err())
	}
	f.db.SetDispatchWake(signalChange)
	awaitChange := func(state string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", state, err)
			}
			if ok {
				return
			}
			select {
			case <-changes:
			case err := <-done:
				t.Fatalf("supervisor stopped before %s: %v", state, err)
			case <-t.Context().Done():
				t.Fatalf("test stopped before %s: %v", state, t.Context().Err())
			}
		}
	}
	awaitChange("spawn confirmation", func() (bool, error) {
		pending, err := f.db.PendingSpawnsForMachine(context.Background(), f.machineID)
		return len(pending) == 0, err
	})
	status, card, raw := f.spawnRequest(t, "lost-send", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("replay=%d %+v %+v", status, card, raw)
	}
	cards, err := f.db.AgentCardsForRoom(context.Background(), f.room.ID)
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards=%+v %v", cards, err)
	}
	response := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "journal leakage probe"}, true)
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("probe message %d", response.StatusCode)
	}
	dispatcher := NewDispatcher(f.srv)
	f.db.SetDispatchWake(func() {
		dispatcher.Wake()
		signalChange()
	})
	awaitChange("echo reply", func() (bool, error) {
		if _, err := dispatcher.Pass(context.Background()); err != nil {
			return false, err
		}
		messages, err := f.db.ListMessagesAfter(context.Background(), f.room.ID, 0)
		if err != nil {
			return false, err
		}
		for _, message := range messages {
			if message.AuthorID == card.ID && strings.Contains(message.Body, "journal leakage probe") {
				return true, nil
			}
		}
		return false, nil
	})
	cancel()
	select {
	case err := <-done:
		logLine(err)
	case <-time.After(waitGuard):
		timedOut(t, "the supervisor stopping", waitGuard)
	}
	if strings.Contains(logText(), "aak_") || strings.Contains(logText(), issuedKey) {
		t.Fatal("raw agent key leaked to supervisor log")
	}
	entries, err := os.ReadDir(journalDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() { // per-agent MCP configs intentionally hold the key outside the journal
			continue
		}
		contents, err := os.ReadFile(filepath.Join(journalDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(contents, []byte("aak_")) || bytes.Contains(contents, []byte(issuedKey)) {
			t.Fatalf("raw agent key leaked to journal file %s", entry.Name())
		}
	}
}

func TestSpawnOnDisconnectedMachineReturnsUnavailable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	delete(f.srv.machines, f.machineID)
	f.srv.machineMu.Unlock()
	status, _, body := f.spawnRequest(t, "offline-machine", "worker")
	if status != 503 || body["error"] != "machine_unavailable" || !strings.Contains(body["message"].(string), "reconnect") {
		t.Fatalf("disconnected machine = %d %+v", status, body)
	}
}

func TestRoomWorktreeWithMissingHostProjectFolderReportsConflict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	if err := os.RemoveAll(f.project.Folder); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/worktree", map[string]any{"enabled": true}, true)
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 409 || body["error"] != "worktree_failed" || !strings.Contains(body["message"].(string), "project folder must exist") {
		t.Fatalf("missing host folder = %d %+v", resp.StatusCode, body)
	}
}

func TestHarnessModelsOwnerEditDrivesCatalogAndSpawnChecks(t *testing.T) {
	f := newFixture(t)
	otherCookie, otherCSRF := registerSecondUser(t, f, "second")
	codex := f.harness(t, "codex", "native")
	url := "/api/machines/" + f.machineID + "/launchers/" + codex.ID + "/models"
	edit := map[string]any{"models": []store.HarnessModel{{Slug: "gpt-host", Label: "Host pick", Note: "the machine's own pick"}, {Slug: "gpt-other", Label: "Other"}}}
	// The owner's list is on the harness listing.
	read := func() []store.HarnessModel {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/machines/"+f.machineID+"/launchers", nil, false)
		defer resp.Body.Close()
		var listed struct {
			Launchers []struct {
				Config store.Launcher       `json:"config"`
				Models []store.HarnessModel `json:"models"`
			} `json:"launchers"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&listed) != nil {
			t.Fatalf("listing: %d", resp.StatusCode)
		}
		for _, row := range listed.Launchers {
			if row.Config.ID == codex.ID {
				return row.Models
			}
		}
		t.Fatal("harness missing from the listing")
		return nil
	}
	if got := read(); len(got) != 3 || got[0].Slug != "gpt-6-sol" || got[0].Default {
		t.Fatalf("starting list: %+v", got)
	}
	resp := f.requestAs(t, otherCookie, otherCSRF, http.MethodPut, url, edit)
	if resp.StatusCode != 403 {
		t.Fatalf("non-owner edit: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request(http.MethodPut, url, edit, false)
	if resp.StatusCode != 403 {
		t.Fatalf("missing CSRF: %d", resp.StatusCode)
	}
	resp.Body.Close()
	for name, body := range map[string]any{
		"bad id":  map[string]any{"models": []store.HarnessModel{{Slug: "bad id", Label: "x"}}},
		"no slug": map[string]any{"models": []store.HarnessModel{{Slug: "", Label: "x"}}},
	} {
		resp = f.request(http.MethodPut, url, body, true)
		if resp.StatusCode != 400 {
			t.Fatalf("%s: %d", name, resp.StatusCode)
		}
		resp.Body.Close()
	}
	if got := read(); len(got) != 3 {
		t.Fatalf("a refused list must change nothing: %+v", got)
	}
	resp = f.request(http.MethodPut, "/api/machines/"+f.machineID+"/launchers/mln_missing/models", edit, true)
	if resp.StatusCode != 404 {
		t.Fatalf("unknown harness: %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request(http.MethodPut, url, edit, true)
	if resp.StatusCode != 200 {
		t.Fatalf("owner edit: %d", resp.StatusCode)
	}
	resp.Body.Close()
	if got := read(); len(got) != 2 || got[0].Note != "the machine's own pick" || got[0].Default {
		t.Fatalf("saved list: %+v", got)
	}
	// The spawn check follows this harness's own list; the pairing of tool and provider is fixed in code.
	listed := func(model string) bool {
		_, ok, err := f.srv.checkSpawnModel(context.Background(), f.machineID, "codex", "native", "", model)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !listed("gpt-host") || listed("gpt-6-sol") {
		t.Fatal("the spawn check must follow the edited list")
	}
	// A spawn that names the harness but no model is refused: with no default flag there is no pick to resolve.
	if _, ok, err := f.srv.checkSpawnModel(context.Background(), f.machineID, "codex", "native", "", ""); err == nil || ok {
		t.Fatalf("an empty model is refused, not resolved to a default: ok=%v err=%v", ok, err)
	}
	if ok, _ := f.srv.listedAdapter(context.Background(), spawnRequest{Tool: "codex", Provider: "anthropic"}); ok {
		t.Fatal("a provider that does not belong to the tool is not listed")
	}
}

func TestRemovedModelKeepsKeyedSpawnReplayButRejectsNewRequests(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	spawn := func(key string) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"role_key": "worker", "tool": "claude", "variant": "native", "model": "haiku"})
		req, _ := http.NewRequest("POST", f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(body))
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
		_ = json.NewDecoder(resp.Body).Decode(&raw)
		return resp.StatusCode, raw
	}
	status, first := spawn("keyed-spawn")
	if status != 201 {
		t.Fatalf("first spawn %d %+v", status, first)
	}
	f.setHarnessModels(t, f.harness(t, "claude", "native"), store.HarnessModel{Slug: "sonnet", Label: "Sonnet", Default: true})
	if status, replay := spawn("keyed-spawn"); status != 201 || replay["id"] != first["id"] {
		t.Fatalf("a keyed retry must replay the stored spawn after the model left the harness's list: %d %+v", status, replay)
	}
	if status, raw := spawn("new-spawn"); status != 400 || raw["error"] != "model_unlisted" {
		t.Fatalf("a new request for a removed model must be rejected: %d %+v", status, raw)
	}
}

// Workers may share a non-Git folder, including when worktree mode is off.
func TestWorkersShareFolderWithoutGit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	j, err := supervisor.OpenJournal(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, j, adapter.NewFake())
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = client.RunOnce(ctx) }()
	select {
	case <-ready:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not connect")
	}
	for i := 0; i < 3; i++ {
		status, card, raw := f.spawnRequest(t, fmt.Sprintf("worker-%d", i), "worker")
		if status != 201 {
			t.Fatalf("worker %d: %d %+v", i, status, raw)
		}
		if path, err := f.db.AgentCheckoutPath(t.Context(), card.ID); err != nil || path != f.project.Folder {
			t.Fatalf("checkout %q err=%v", path, err)
		}
		if _, found, err := f.db.AgentWorktreeOf(t.Context(), card.ID); err != nil || found {
			t.Fatalf("unexpected worktree found=%v err=%v", found, err)
		}
	}
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "off"}, true)
	resp.Body.Close()
	status, card, raw := f.spawnRequest(t, "worker-off", "worker")
	if status != 201 {
		t.Fatalf("mode off: %d %+v", status, raw)
	}
	if path, err := f.db.AgentCheckoutPath(t.Context(), card.ID); err != nil || path != f.project.Folder {
		t.Fatalf("mode-off checkout %q err=%v", path, err)
	}
}

func mustAgentID(t *testing.T, f *fixture, slug string) string {
	t.Helper()
	cards, err := f.db.AgentCardsForRoom(t.Context(), f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, card := range cards {
		if card.Slug == slug {
			return card.ID
		}
	}
	t.Fatalf("no agent %q", slug)
	return ""
}

// Reactivation keeps the existing checkout when another worker uses it.
func TestReactivatedWorkerSharesFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	j, err := supervisor.OpenJournal(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, j, adapter.NewFake())
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = client.RunOnce(ctx) }()
	select {
	case <-ready:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not connect")
	}
	_, first, _ := f.spawnRequest(t, "one", "worker")
	current, err := f.db.AgentCardByID(t.Context(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request("POST", "/api/agents/"+first.ID+"/control", map[string]any{"desired": "stopped", "rev": current.DesiredRev}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("stop: %d", resp.StatusCode)
	}
	status, _, raw := f.spawnRequest(t, "two", "worker")
	if status != 201 {
		t.Fatalf("second worker: %d %+v", status, raw)
	}
	current, err = f.db.AgentCardByID(t.Context(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	resp = f.request("POST", "/api/agents/"+first.ID+"/control", map[string]any{"desired": "active", "rev": current.DesiredRev}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("reactivate: %d", resp.StatusCode)
	}
	if path, err := f.db.AgentCheckoutPath(t.Context(), first.ID); err != nil || path != f.project.Folder {
		t.Fatalf("checkout %q err=%v", path, err)
	}
}

func TestSpawnCatalogIsOnlyForMachinesTheCallerCanSpawnOn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	remote := f.remoteMachine(t, true)
	// remoteMachine maps the project's folder on the machine; this test starts with nobody having mapped it.
	if _, err := f.exec(`DELETE FROM project_machine_folder WHERE project_id=? AND machine_id=?`, f.project.ID, remote); err != nil {
		t.Fatal(err)
	}
	viewerCookie, viewerCSRF := f.projectMember(t, "catalogviewer", f.project.ID, "viewer")
	operatorCookie, operatorCSRF := f.projectMember(t, "catalogoperator", f.project.ID, "operator")
	status := func(cookie *http.Cookie, csrf, machine string) int {
		t.Helper()
		resp := f.requestAs(t, cookie, csrf, "GET", "/api/spawn-catalog?machine_id="+machine, nil)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	// Nobody mapped the remote machine for the project yet.
	if got := status(operatorCookie, operatorCSRF, remote); got != 404 {
		t.Fatalf("an operator on a machine the project is not mapped to = %d", got)
	}
	if got := status(f.cookie, f.csrf, remote); got == 404 || got == 403 {
		t.Fatalf("the owner may look at any machine = %d", got)
	}
	if got := status(operatorCookie, operatorCSRF, "mch_does_not_exist"); got != 404 {
		t.Fatalf("a machine that does not exist = %d", got)
	}
	if _, err := f.exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, remote, "/srv/project"); err != nil {
		t.Fatal(err)
	}
	if got := status(operatorCookie, operatorCSRF, remote); got == 404 || got == 403 {
		t.Fatalf("an operator on a machine the project is mapped to = %d", got)
	}
	if got := status(viewerCookie, viewerCSRF, remote); got != 404 {
		t.Fatalf("a viewer cannot start agents there = %d", got)
	}
	if got := status(operatorCookie, operatorCSRF, f.machineID); got == 404 || got == 403 {
		t.Fatalf("the host belongs to every project = %d", got)
	}
}

// A spawn the project's limits refuse says which limit it hit, instead of a bare "a limit was reached": the max_live_agents cap names its
// count and the cap, the spawn rate names the rate and the wait, and both name the setting the project owner can change (a team's fourth
// refused spawn on 2026-12-04 read as a rate when the real cause was the cap).
func TestSpawnRefusalsNameTheLimitTheyHit(t *testing.T) {
	// Both subtests need the fixture machine connected and advertising the fake/test adapter the spawn requests.
	connectMachine := func(t *testing.T, f *fixture) {
		t.Helper()
		f.srv.machineMu.Lock()
		f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
			capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
		f.srv.machineMu.Unlock()
	}
	t.Run("rate", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.seed()
		connectMachine(t, f)
		if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE settings_project SET spawn_rate_per_min=1 WHERE project_id=?`, f.project.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		status, _, raw := f.spawnRequest(t, "rate-first", "worker")
		if status != 201 {
			t.Fatalf("first spawn %d %v", status, raw)
		}
		status, _, raw = f.spawnRequest(t, "rate-second", "worker")
		if status != 429 || raw["error"] != "spawn_limit" {
			t.Fatalf("second spawn %d %v", status, raw)
		}
		msg, _ := raw["message"].(string)
		if !strings.Contains(msg, "spawn rate is reached (a fixed limit of 1 agent per minute)") || !strings.Contains(msg, "fixed limit the project owner cannot change") {
			t.Fatalf("rate refusal %q", msg)
		}
		wait := regexp.MustCompile(`wait about (\S+);`).FindStringSubmatch(msg)
		if wait == nil {
			t.Fatalf("rate refusal says no wait: %q", msg)
		}
		duration, err := time.ParseDuration(wait[1])
		if err != nil || duration <= 0 || duration > time.Minute {
			t.Fatalf("wait %q is not inside the minute window: %v", wait[1], err)
		}
	})
	t.Run("cap", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.seed()
		connectMachine(t, f)
		if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE settings_project SET max_live_agents=1 WHERE project_id=?`, f.project.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		status, _, raw := f.spawnRequest(t, "cap-first", "worker")
		if status != 201 {
			t.Fatalf("first spawn %d %v", status, raw)
		}
		status, _, raw = f.spawnRequest(t, "cap-second", "reviewer")
		if status != 429 || raw["error"] != "spawn_limit" {
			t.Fatalf("second spawn %d %v", status, raw)
		}
		msg, _ := raw["message"].(string)
		if !strings.Contains(msg, "max_live_agents cap is reached (1 live agent, cap 1)") || !strings.Contains(msg, "the project owner can raise it in the project settings") {
			t.Fatalf("cap refusal %q", msg)
		}
		if strings.Contains(msg, "spawn rate") {
			t.Fatalf("a cap refusal must not read as a rate: %q", msg)
		}
	})
	t.Run("lead-route", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.seed()
		connectMachine(t, f)
		// The agent-key lead route shares the spawn path and the error mapping; the per-minute rate (unlike the cap, which a core lead role
		// is exempt from) applies to every spawn. The rate is 2 because creating the tool lead itself records an agent_created event
		// (execution.go): that is count 1, the first spawn is count 2, and the second spawn is refused.
		if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE settings_project SET spawn_rate_per_min=2 WHERE project_id=?`, f.project.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_, key := f.createToolAgent(t, "role_leader_default")
		// The spawn names an explicit fake/test choice: put it in the worker pool, so the model gate has nothing to refuse and the
		// subtest stays about the rate.
		seedFakePool(t, f, "worker")
		body := map[string]string{"room_id": f.room.ID, "role_key": "worker", "tool": "fake", "variant": "test", "model": "test"}
		first := f.toolPost(t, "/api/agent/agents", key, "lead-rate-first", body)
		firstRaw, _ := io.ReadAll(first.Body)
		first.Body.Close()
		if first.StatusCode != http.StatusCreated {
			t.Fatalf("lead route first spawn %d %s", first.StatusCode, firstRaw)
		}
		// A different role for the second spawn: an idle agent with the same role in the room answers 409 idle_agent_exists before the
		// limits are consulted, and this refusal is about the rate. The reviewer role needs the project's reviewer switch on.
		f.enableReviewers("reviewer")
		body["role_key"] = "reviewer"
		second := f.toolPost(t, "/api/agent/agents", key, "lead-rate-second", body)
		defer second.Body.Close()
		var raw map[string]any
		_ = json.NewDecoder(second.Body).Decode(&raw)
		if second.StatusCode != http.StatusTooManyRequests || raw["error"] != "spawn_limit" {
			t.Fatalf("lead route second spawn %d %v", second.StatusCode, raw)
		}
		msg, _ := raw["message"].(string)
		if !strings.Contains(msg, "spawn rate is reached (a fixed limit of 2 agents per minute)") || !strings.Contains(msg, "fixed limit the project owner cannot change") {
			t.Fatalf("lead route rate refusal %q", msg)
		}
	})
}

func TestPersonResumeRefusesRemovedRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	stop := f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "stopped", "rev": 0}, true)
	var stopped store.AgentCard
	if err := json.NewDecoder(stop.Body).Decode(&stopped); err != nil {
		t.Fatal(err)
	}
	stop.Body.Close()
	if stop.StatusCode != 200 || stopped.Desired != "stopped" {
		t.Fatalf("stop status=%d card=%+v", stop.StatusCode, stopped)
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	treePath := filepath.Join(f.project.Folder, "removed-tree")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id=?`, treePath, agent.CheckoutID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'abc123def456abc123def456abc123def456abc1','gone-branch','gone','removed',?,?)`, f.room.ID, ts, ts); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			SELECT ?,?,?, 'removed',?`, f.room.ID, agent.MachineID, treePath, ts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resume := f.request("POST", "/api/agents/"+agent.ID+"/control", map[string]any{"desired": "active", "rev": stopped.DesiredRev}, true)
	var failure map[string]any
	if err := json.NewDecoder(resume.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resume.Body.Close()
	if resume.StatusCode != http.StatusConflict || failure["error"] != "worktree_gone" ||
		failure["message"] != "the room's worktree was removed; reopen the room and start a worktree again before resuming the agent" {
		t.Fatalf("resume status=%d failure=%v", resume.StatusCode, failure)
	}
	after, err := f.db.AgentCardByID(context.Background(), agent.ID)
	if err != nil || after.Desired != "stopped" {
		t.Fatalf("refused resume changed the agent: %+v err=%v", after, err)
	}
}

func TestSpawnErrorMapsRemovedWorktreeToWorktreeGone(t *testing.T) {
	rec := httptest.NewRecorder()
	spawnError(rec, fmt.Errorf("wrapped: %w", store.ErrResumeWorktreeGone))
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || body["error"] != "worktree_gone" ||
		body["message"] != "the room's worktree was removed; reopen the room and start a worktree again before resuming the agent" {
		t.Fatalf("spawnError status=%d body=%v", rec.Code, body)
	}
}
