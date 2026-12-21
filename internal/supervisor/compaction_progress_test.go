package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/opencode"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func progressStoreFixture(t *testing.T, checkout string) (*store.Store, store.Room, store.Agent, store.Turn, int64) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "api.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	project, err := s.CreateProject(ctx, store.Project{Name: "open-code-progress", Folder: checkout})
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, store.Room{ProjectID: project.ID, Kind: "task", Title: "task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		for _, statement := range []string{
			`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_worker_prog','worker','Worker','','worker')`,
			`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_prog','host','hash',1,1)`,
		} {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_prog',?,'mch_prog',?)`, project.ID, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := s.CreateAgent(ctx, store.Agent{Slug: "worker", ProjectID: project.ID, RoleID: "role_worker_prog",
		Tool: "opencode", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_prog",
		CheckoutID: "chk_prog", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_prog',?,0,'fresh_with_history','2026-01-01T00:00:00.000000000Z')`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='active' WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: "ses_prog", Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='running' WHERE id=?`, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := s.OpenProgressCapabilityEpoch(ctx, "mch_prog", "journal-opencode", true)
	if err != nil || epoch <= 0 {
		t.Fatalf("epoch=%d err=%v", epoch, err)
	}
	return s, room, agent, turn, epoch
}

func storeCount(t *testing.T, s *store.Store, query string, args ...any) int {
	t.Helper()
	count := 0
	if err := s.Tx(context.Background(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func feedProgressEvents(t *testing.T, s *store.Store, agent store.Agent, turn store.Turn, epoch int64, events []adapter.Event, includeActivity bool) []store.CompactionGuardOutcome {
	t.Helper()
	ctx := context.Background()
	var outcomes []store.CompactionGuardOutcome
	for _, event := range events {
		if event.Kind != adapter.EventActivity && event.Kind != adapter.EventUsage && event.Kind != adapter.EventCompaction {
			continue
		}
		if event.Kind == adapter.EventActivity && !includeActivity {
			continue
		}
		frame := turnEventFrame(agent.ID, 0, turn.ID, event)
		payload, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := s.RecordTurnEventWithProgress(ctx, turn.ID, agent.ID, frame.SourceEventID, frame.Type, frame.Summary, payload, epoch)
		if err != nil {
			t.Fatalf("record %s %s: %v", frame.SourceEventID, frame.Type, err)
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes
}

func openCodeProgressFixture(t *testing.T, checkout string, withTools bool) []adapter.Event {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	session := "ses_opencode_progress"
	stepStart := `{"type":"step_start","sessionID":"` + session + `","part":{"type":"step-start"}}`
	stepFinish := func(tokens [5]int64, reason string) string {
		return `{"type":"step_finish","sessionID":"` + session + `","part":{"type":"step-finish","reason":"` + reason +
			`","tokens":{"input":` + strconv.Itoa(int(tokens[0])) + `,"output":` + strconv.Itoa(int(tokens[1])) + `,"reasoning":` + strconv.Itoa(int(tokens[2])) +
			`,"cache":{"read":` + strconv.Itoa(int(tokens[3])) + `,"write":` + strconv.Itoa(int(tokens[4])) + `}},"cost":0.001}}`
	}
	tool := func(id string) string {
		return `{"type":"tool_use","sessionID":"` + session + `","part":{"type":"tool","tool":"bash","callID":"` + id +
			`","state":{"status":"completed","input":{"command":"true"},"output":"ok"}}}`
	}
	high := [5]int64{600, 100, 100, 100, 100}
	low := [5]int64{300, 100, 100, 50, 50}
	var lines []string
	steps := []struct {
		tokens [5]int64
		reason string
		final  bool
		tool   string
	}{
		{high, "tool-calls", false, "call_1"},
		{low, "tool-calls", false, "call_2"},
		{high, "tool-calls", false, "call_3"},
		{low, "tool-calls", false, "call_4"},
		{high, "tool-calls", false, "call_5"},
		{low, "stop", true, ""},
	}
	for i, step := range steps {
		lines = append(lines, stepStart)
		if i > 0 && withTools {
			lines = append(lines, tool(steps[i-1].tool))
		}
		if step.final {
			lines = append(lines, `{"type":"text","sessionID":"`+session+`","part":{"type":"text","text":"{\"messages\":[]}"}}`)
		}
		lines = append(lines, stepFinish(step.tokens, step.reason))
	}
	if withTools {
		lines = append(lines, tool("call_after"))
	}
	root := t.TempDir()
	fixture := filepath.Join(root, "fixture.jsonl")
	if err := os.WriteFile(fixture, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(root, "opencode")
	if err := testenv.WriteExecutable(command, []byte("#!/bin/sh\ncat "+fixture+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a := &opencode.Adapter{Command: command, RuntimeRoot: filepath.Join(root, "runtime")}
	turn, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "turn_progress",
		Agent:        adapter.AgentSpec{ID: "agt_progress", Tool: "opencode", Variant: "native", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: checkout, AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_progress", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"},
		Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	var events []adapter.Event
	for event := range turn.Events() {
		events = append(events, event)
	}
	exit, err := turn.Wait()
	if err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	compactions := 0
	for _, event := range events {
		if event.Kind == adapter.EventCompaction {
			compactions++
		}
	}
	if compactions != 3 {
		t.Fatalf("compactions=%d want 3: %+v", compactions, events)
	}
	return events
}

func TestOpenCodeCompactionGuardUsesCompletedToolProgress(t *testing.T) {
	t.Parallel()
	events := openCodeProgressFixture(t, t.TempDir(), true)
	t.Run("finished tool work prevents a false pause", func(t *testing.T) {
		t.Parallel()
		checkout := t.TempDir()
		// openCodeProgressFixture ran once for both subtests; the checkout only needs to exist for the store fixture.
		s, _, agent, turn, epoch := progressStoreFixture(t, checkout)
		outcomes := feedProgressEvents(t, s, agent, turn, epoch, events, true)
		if len(outcomes) == 0 {
			t.Fatal("no adapter events were fed")
		}
		for _, outcome := range outcomes {
			if outcome.Tripped {
				t.Fatalf("productive compaction fixture tripped: %+v", outcome)
			}
		}
		card, err := s.AgentCardByID(context.Background(), agent.ID)
		if err != nil || card.Desired != "active" {
			t.Fatalf("desired=%q err=%v", card.Desired, err)
		}
		if n := storeCount(t, s, `SELECT COUNT(*) FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, agent.ID); n != 0 {
			t.Fatalf("recovery items=%d", n)
		}
		if n := storeCount(t, s, `SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop'`, agent.ID); n != 0 {
			t.Fatalf("compaction-loop events=%d", n)
		}
	})
	t.Run("same fixture without completed tool work trips", func(t *testing.T) {
		t.Parallel()
		checkout := t.TempDir()
		s, _, agent, turn, epoch := progressStoreFixture(t, checkout)
		outcomes := feedProgressEvents(t, s, agent, turn, epoch, events, false)
		tripped := 0
		for _, outcome := range outcomes {
			if outcome.Tripped {
				tripped++
			}
		}
		if tripped != 1 {
			t.Fatalf("trips=%d want 1: %+v", tripped, outcomes)
		}
		card, err := s.AgentCardByID(context.Background(), agent.ID)
		if err != nil || card.Desired != "not_accepting" {
			t.Fatalf("desired=%q err=%v", card.Desired, err)
		}
		if n := storeCount(t, s, `SELECT COUNT(*) FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, agent.ID); n != 1 {
			t.Fatalf("recovery items=%d", n)
		}
		if n := storeCount(t, s, `SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop'`, agent.ID); n != 1 {
			t.Fatalf("compaction-loop events=%d", n)
		}
	})
}

func TestCompactionLoopReconnectReplayOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	checkout := t.TempDir()
	s, _, agent, turn, epoch := progressStoreFixture(t, checkout)
	journal, err := OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: turn.ID, AgentID: agent.ID, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	record := func(sourceID string, event adapter.Event) {
		event.SourceEventID = sourceID
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.RecordEvent(ctx, turn.ID, sourceID, string(event.Kind), event.Summary, payload); err != nil {
			t.Fatal(err)
		}
	}
	compaction := func(pre, post int64) adapter.Event {
		return adapter.Event{Kind: adapter.EventCompaction, Compaction: &adapter.Compaction{PreTokens: pre, PostTokens: post}}
	}
	activity := func(id string, done bool) adapter.Event {
		tools := []adapter.ToolEvent{{ID: id}}
		if done {
			tools = append(tools, adapter.ToolEvent{ID: id, Done: true})
		}
		return adapter.Event{Kind: adapter.EventActivity, Summary: "tool_use", Tools: tools}
	}
	record("01-comp1", compaction(9000, 900))
	record("02-tool-done", activity("call_a", true))
	record("03-comp2", compaction(9000, 900))
	record("04-tool-start", activity("call_b", false))
	record("05-tool-done", activity("call_b", true))
	record("06-comp3", compaction(9000, 900))
	replay, err := journal.PendingUsageEvents(ctx)
	if err != nil || len(replay) != 5 {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	wantKinds := []adapter.EventKind{adapter.EventCompaction, adapter.EventActivity, adapter.EventCompaction, adapter.EventActivity, adapter.EventCompaction}
	for i, event := range replay {
		if event.Event.Kind != wantKinds[i] {
			t.Fatalf("replay[%d]=%s want %s: %+v", i, event.Event.Kind, wantKinds[i], replay)
		}
		if event.Event.Kind == adapter.EventActivity && (len(event.Event.Tools) != 2 || !event.Event.Tools[1].Done) {
			t.Fatalf("replayed activity without a completed tool: %+v", event.Event)
		}
	}
	// Same capable journal reuses its epoch: the reconnect is still the same progress boundary.
	sameEpoch, err := s.OpenProgressCapabilityEpoch(ctx, "mch_prog", "journal-opencode", true)
	if err != nil || sameEpoch != epoch {
		t.Fatalf("reconnect epoch=%d want %d err=%v", sameEpoch, epoch, err)
	}
	for _, pending := range replay {
		frame := turnEventFrame(pending.AgentID, pending.Generation, pending.TurnID, pending.Event)
		payload, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := s.RecordTurnEventWithProgress(ctx, pending.TurnID, pending.AgentID, frame.SourceEventID, frame.Type, frame.Summary, payload, sameEpoch)
		if err != nil {
			t.Fatalf("replay %s: %v", frame.SourceEventID, err)
		}
		if outcome.Tripped {
			t.Fatalf("replayed progress did not prevent a trip: %+v", outcome)
		}
	}
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("desired=%q err=%v", card.Desired, err)
	}
	if n := storeCount(t, s, `SELECT COUNT(*) FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, agent.ID); n != 0 {
		t.Fatalf("recovery items=%d", n)
	}
	if n := storeCount(t, s, `SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop'`, agent.ID); n != 0 {
		t.Fatalf("compaction-loop events=%d", n)
	}
	nextEpoch, err := s.OpenProgressCapabilityEpoch(ctx, "mch_prog", "journal-changed", true)
	if err != nil || nextEpoch <= sameEpoch {
		t.Fatalf("changed journal epoch=%d want > %d err=%v", nextEpoch, sameEpoch, err)
	}
}
