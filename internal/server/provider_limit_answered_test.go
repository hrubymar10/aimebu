package server

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// The brief's named case end to end: a fake harness that answers a provider usage-limit 429 — it emits a final answer and exits 0 while its
// evidence carries the provider's cap wording — must not count as answered. The turn goes through the real supervisor client, journal, server
// and store, so the whole answered-429 path (answer receipt, process exit, settlement) runs as in production.
func TestFakeHarnessAnsweringProviderUsageLimitDoesNotCompleteTurn(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// The test's machine is the local supervisor: the server then trusts the client's hello build and does not mark the connection
	// retiring (machine.go restartPending), which would make Dispatch refuse the delivery with machine unavailable.
	f.srv.SetLocalSupervisorID(f.machineID)
	f.srv.Version = "aimebu-v2" // matches supervisor.NewClient's default SupervisorVersion
	worker, key := f.createToolAgentNamed(t, "role_worker_default", "limitworker")
	ctx := context.Background()
	// The fake harness's tool is "fake", which providerLimitEvidence does not read (provider_limit.go:25-27): the store-level tests prove the
	// settlement; this integration test proves the pipeline, so it runs the worker as codex whose wording class the evidence check reads, and
	// the fake adapter still runs its process because the fixture's machine lists every harness.
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET tool='codex' WHERE id=?`, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_limit_worker',?,0,'fresh_with_history','now')`, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	j, err := supervisor.OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	fake := adapter.NewFake()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, j, fake)
	if err := client.SetAgentKey(worker.ID, key); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(runCtx) }()
	select {
	case <-ready:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor not ready")
	}

	request := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "please check the usage"}, true)
	if request.StatusCode != 201 {
		request.Body.Close()
		t.Fatalf("message status=%d", request.StatusCode)
	}
	request.Body.Close()
	dispatch, dispatchReady, err := f.db.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !dispatchReady {
		t.Fatalf("dispatch ready=%v err=%v", dispatchReady, err)
	}
	fake.Script(dispatch.TurnID,
		adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer,
			Answer: []byte(`{"messages":[{"room":"` + f.room.ID + `","body":"done"}]}`)}},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0, TerminalEvent: true,
			ErrorEvent: `{"type":"error","message":"provider 429: session usage limit exceeded"}`}})
	if err := f.srv.Dispatch(ctx, dispatch); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(machineWaitGuard)
	for {
		state, err := f.db.DeliveryState(ctx, dispatch.TurnID)
		if err != nil {
			t.Fatal(err)
		}
		if state.Exec == "exited" && state.Settle == "settled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("turn %s did not settle: %+v", dispatch.TurnID, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	me := f.request(http.MethodGet, "/api/me", nil, false)
	var owner struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&owner); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	state, err := f.db.DeliveryState(ctx, dispatch.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Outcome != "failed" {
		t.Fatalf("a turn that ended on a provider usage limit must settle failed, got %s", state.Outcome)
	}
	if state.NoteState != "queued" {
		t.Fatalf("the turn's notes must stay queued: %s", state.NoteState)
	}
	limited, err := f.db.AgentProviderLimited(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !limited {
		t.Fatal("the provider limit must be on record")
	}
	events, err := f.db.RecentSystemEvents(ctx, owner.ID, 500)
	if err != nil {
		t.Fatal(err)
	}
	var detected int
	for _, event := range events {
		if event.TurnID == dispatch.TurnID && event.Kind == "provider_limit_detected" {
			detected++
		}
	}
	if detected != 1 {
		t.Fatalf("the provider_limit_detected event must be recorded once: %d", detected)
	}
	items, err := f.db.InboxForUser(ctx, owner.ID)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" || !strings.Contains(items[0].Question, "codex") {
		t.Fatalf("inbox=%+v error=%v", items, err)
	}
	cancel()
	<-done
}
