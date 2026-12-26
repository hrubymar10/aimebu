package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func TestUsageReadAndCompactionNoticeDedup(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	usageFrame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{
		"tokens_in": 5000, "tokens_out": 1200, "tokens_cache_read": 9000, "tokens_cache_write": 1000,
		"context_used": 180000, "context_window": 200000, "cost_estimate": 0.35,
	}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "usage-1", "usage", "", usageFrame); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "usage-1", "usage", "", usageFrame); err != nil {
		t.Fatal(err)
	}
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage == nil || usage.ContextUsed == nil || *usage.ContextUsed != 180000 || usage.ContextWindow == nil || *usage.ContextWindow != 200000 || usage.CostSoFar == nil || *usage.CostSoFar != 0.35 {
		t.Fatalf("usage=%+v err=%v", usage, err)
	}
	if usage.TokensCacheRead == nil || *usage.TokensCacheRead != 9000 || usage.TokensCacheWrite == nil || *usage.TokensCacheWrite != 1000 {
		t.Fatalf("latest usage cache categories: %+v", usage)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM usage_record WHERE agent_id=?`, f.agent.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("usage rows=%d err=%v", count, err)
	}
	compactFrame, _ := json.Marshal(map[string]any{"type": "compaction", "compaction": map[string]any{"pre_tokens": 180000, "post_tokens": 40000}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "compact-1", "compaction", "", compactFrame); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "compact-1", "compaction", "", compactFrame); err != nil {
		t.Fatal(err)
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[1].AuthorKind != "system" || !strings.Contains(messages[1].Body, "worker's context was compacted (180k → 40k tokens)") {
		t.Fatalf("messages=%+v", messages)
	}
	var compactEvents int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_context_compacted'`, f.agent.ID).Scan(&compactEvents); err != nil || compactEvents != 1 {
		t.Fatalf("deduped context event=%d err=%v", compactEvents, err)
	}
	unknownFrame, _ := json.Marshal(map[string]any{"type": "compaction", "compaction": map[string]any{"pre_tokens": 0, "post_tokens": 0}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "compact-2", "compaction", "", unknownFrame); err != nil {
		t.Fatal(err)
	}
	messages, err = s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 3 || !strings.Contains(messages[2].Body, "(— → — tokens)") {
		t.Fatalf("unknown compaction messages=%+v err=%v", messages, err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET generation=1 WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage == nil || usage.ContextUsed != nil || usage.CostSoFar == nil || *usage.CostSoFar != 0.35 {
		t.Fatalf("new generation usage=%+v err=%v", usage, err)
	}
}

func TestEstimatedCostIsNotReportedAsKnown(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	frame := usageFrame(map[string]any{"tokens_in": 20, "tokens_out": 7, "cost_estimate": 0.00012, "cost_source": "estimated"})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "estimated-1", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	var source string
	if err := s.db.QueryRow(`SELECT source FROM usage_record WHERE source_event_id='estimated-1'`).Scan(&source); err != nil || source != "estimated" {
		t.Fatalf("source=%q err=%v", source, err)
	}
	agent, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || agent == nil || !agent.CostEstimated {
		t.Fatalf("agent usage=%+v err=%v", agent, err)
	}
	totals, err := s.UsageTotalsFor(ctx, "project", f.project.ID, "all")
	if err != nil || totals.CostCoverage != "estimated" || totals.TurnsWithEstimatedCost != 1 || len(totals.ByModel) != 1 || !totals.ByModel[0].CostEstimated {
		t.Fatalf("totals=%+v err=%v", totals, err)
	}
	limit, err := s.UsageLimit(ctx, f.project.ID)
	if err != nil || limit.CostCoverage != "estimated" || limit.TurnsWithEstimatedCost != 1 {
		t.Fatalf("limit=%+v err=%v", limit, err)
	}
}

// The newest record of the agent's generation is the one with the latest timestamp, and the later insert when two share a timestamp.
func TestAgentUsageReadsTheNewestRecordOfTheGeneration(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	for i, used := range []int{100, 200} {
		frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": used, "context_window": 1000}})
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, fmt.Sprintf("usage-%d", i), "usage", "", frame); err != nil {
			t.Fatal(err)
		}
	}
	set := func(first, second string) int64 {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE usage_record SET created_at=? WHERE source_event_id='usage-0'`, first); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE usage_record SET created_at=? WHERE source_event_id='usage-1'`, second); err != nil {
			t.Fatal(err)
		}
		usage, err := s.AgentUsage(ctx, f.agent.ID)
		if err != nil || usage == nil || usage.ContextUsed == nil {
			t.Fatalf("usage=%+v err=%v", usage, err)
		}
		return *usage.ContextUsed
	}
	const early, late = "2026-01-01T10:00:00.000Z", "2026-01-01T10:05:00.000Z"
	if got := set(early, late); got != 200 {
		t.Fatalf("the later timestamp should win: %d", got)
	}
	if got := set(late, early); got != 100 {
		t.Fatalf("the order is by timestamp, not by insert order: %d", got)
	}
	if got := set(early, early); got != 200 {
		t.Fatalf("with equal timestamps the later insert should win: %d", got)
	}
	// A record of an older generation is never the newest, however late it is stamped.
	if _, err := s.db.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || (usage != nil && usage.ContextUsed != nil) {
		t.Fatalf("an earlier generation's record was read: %+v err=%v", usage, err)
	}
}

// A partial record (a turn that ended with no report) has no context, so the card keeps showing the last complete report.
func TestAgentUsageSkipsPartialRecords(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	full, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"tokens_in": 10, "context_used": 5000, "context_window": 200000}})
	partial, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"tokens_in": 3, "partial": true}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "full", "usage", "", full); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "partial", "usage", "", partial); err != nil {
		t.Fatal(err)
	}
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage == nil || usage.ContextUsed == nil || *usage.ContextUsed != 5000 || usage.TokensIn == nil || *usage.TokensIn != 10 {
		t.Fatalf("the card must show the last complete report: %+v %v", usage, err)
	}
}

// The memory bar divides by the first compaction threshold that names one: the one the harness's configuration carried on the
// latest usage report, else the pre-compaction context of the most recent compaction of the agent's harness and model from
// any agent in the project, else the model window.
func TestAgentUsageCompactionThresholdSources(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	record := func(sourceID string, usage map[string]any) {
		t.Helper()
		frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": usage})
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, sourceID, "usage", "", frame); err != nil {
			t.Fatal(err)
		}
	}
	compact := func(sourceID string, pre, post int64) {
		t.Helper()
		frame, _ := json.Marshal(map[string]any{"type": "compaction", "compaction": map[string]any{"pre_tokens": pre, "post_tokens": post}})
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, sourceID, "compaction", "", frame); err != nil {
			t.Fatal(err)
		}
	}
	// No threshold anywhere yet: the model window is the last fallback, and the card says so.
	record("thr-usage-1", map[string]any{"context_used": 150000, "context_window": 1000000})
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 1000000 || usage.CompactionThresholdSource != "model_window" {
		t.Fatalf("the model window is the last fallback: %+v err=%v", usage, err)
	}
	// A measured compaction is the learned threshold while the configuration names none (learning looks across all agents'
	// measured compactions on the harness and model; TestAgentUsageLearnsAcrossAgentsOnTheModel covers the cross-agent read).
	compact("thr-compact-1", 400000, 40000)
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("the last measured compaction is the learned threshold: %+v err=%v (threshold=%d)", usage, err, *usage.CompactionThreshold)
	}
	// The threshold the harness's configuration named travels with the latest usage report and wins over the learned one.
	record("thr-usage-2", map[string]any{"context_used": 390000, "context_window": 1000000, "compaction_threshold": 400000})
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "compaction_threshold" {
		t.Fatalf("the configured threshold wins: %+v err=%v", usage, err)
	}
	// A newer report without one, and a newest compaction whose counts were never measured (its "—" pre-count is
	// not a learned value, measuredTokenCount), fall back to the window again: only a MEASURED compaction teaches.
	compact("thr-compact-2", 0, 0)
	record("thr-usage-3", map[string]any{"context_used": 395000, "context_window": 1000000})
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 1000000 || usage.CompactionThresholdSource != "model_window" {
		t.Fatalf("an unmeasured compaction learns nothing: %+v err=%v", usage, err)
	}
	// The room's agent list carries the same resolution as the single-agent read.
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	states, err := s.AgentRoomStates(ctx, f.room.ID, "someone", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID != f.agent.ID {
			continue
		}
		if state.Usage == nil || state.Usage.CompactionThreshold == nil || *state.Usage.CompactionThreshold != 1000000 || state.Usage.CompactionThresholdSource != "model_window" {
			t.Fatalf("the room list resolves the threshold like the single read: %+v", state.Usage)
		}
	}
}

// A layered setting reported by the supervisor wins over the learned threshold, but only when the latest usage record
// carries the applied threshold and source: a harness that cannot apply it leaves the learned fallback in place, and a
// setting record never masks or resets the compaction-loop guard's evidence (the automatic compactions themselves).
func TestUsageCompactionSettingPrecedenceAndGuardInterplay(t *testing.T) {
	t.Parallel()
	s, f, epoch := compactionLoopFixture(t)
	ctx := context.Background()
	record := func(turnID, sourceID string, usage map[string]any, epoch int64) {
		t.Helper()
		frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": usage})
		if _, err := s.RecordTurnEventWithProgress(ctx, turnID, f.agent.ID, sourceID, "usage", "", frame, epoch); err != nil {
			t.Fatal(err)
		}
	}
	// Measure one automatic compaction so the learned fallback exists.
	record(f.turn.ID, "setting-usage-0", map[string]any{"context_used": 390000, "context_window": 1000000}, epoch)
	if out := recordAutoCompaction(t, s, f, epoch, "setting-compact-1"); out.Tripped {
		t.Fatalf("first compaction tripped: %+v", out)
	}
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 9000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("learned threshold=%+v err=%v", usage, err)
	}
	// The supervisor applied the agent layer and reported its threshold: it wins over the learned value.
	record(f.turn.ID, "setting-usage-1", map[string]any{"context_used": 100000, "context_window": 1000000, "compaction_threshold": 180000, "compaction_threshold_source": "setting_agent"}, epoch)
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 180000 || usage.CompactionThresholdSource != "setting_agent" {
		t.Fatalf("setting threshold=%+v err=%v", usage, err)
	}
	// A harness that cannot apply the setting reports no threshold: the learned one still shows, so the setting does not
	// mask it.
	record(f.turn.ID, "setting-usage-2", map[string]any{"context_used": 100000, "context_window": 1000000}, epoch)
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 9000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("learned fallback after a record without a threshold=%+v err=%v", usage, err)
	}
	// Setting-sourced usage reports neither reset nor mask the loop guard: two more automatic compactions still trip on
	// the third.
	record(f.turn.ID, "setting-usage-3", map[string]any{"context_used": 100000, "context_window": 1000000, "compaction_threshold": 180000, "compaction_threshold_source": "setting_agent"}, epoch)
	if out := recordAutoCompaction(t, s, f, epoch, "setting-compact-2"); out.Tripped {
		t.Fatalf("second automatic compaction tripped early: %+v", out)
	}
	if out := recordAutoCompaction(t, s, f, epoch, "setting-compact-3"); !out.Tripped {
		t.Fatalf("the layered setting masked the compaction-loop guard: %+v", out)
	}
	// The resolved card still reports the applied setting threshold for the agent.
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 180000 || usage.CompactionThresholdSource != "setting_agent" {
		t.Fatalf("setting threshold after trip=%+v err=%v", usage, err)
	}
}

// The learned threshold is taught only by an automatic compaction: a newer manual compaction request or a
// forced pre-start compaction (`compact_session` or the adapter's oversized-session check) must not replace the
// automatic one, and a compaction on a turn that settled a requested compaction must not teach even without a
// recorded trigger (events written before triggers were recorded). The single-agent read and the room card
// agree on the result.
func TestAgentUsageLearnedThresholdCountsOnlyAutomaticCompactions(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	compact := func(turnID, sourceID string, pre, post int64) {
		t.Helper()
		frame, _ := json.Marshal(map[string]any{"type": "compaction", "source_event_id": sourceID, "compaction": map[string]any{"pre_tokens": pre, "post_tokens": post}})
		if err := s.RecordTurnEvent(ctx, turnID, f.agent.ID, sourceID, "compaction", "", frame); err != nil {
			t.Fatal(err)
		}
	}
	usageFrame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": 390000, "context_window": 1000000}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "auto-usage", "usage", "", usageFrame); err != nil {
		t.Fatal(err)
	}
	// An automatic compaction fixes the learned threshold.
	auto := f.turn.ID + ":0001"
	compact(f.turn.ID, auto, 400000, 40000)
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("automatic compaction learned=%+v err=%v", usage, err)
	}
	// A newer manual compaction request does not replace it.
	compact(f.turn.ID, "manual-cmp_req_1", 600000, 60000)
	// A newer forced pre-start compaction on a compact_session turn does not replace it either.
	forced, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "exited", CompactSession: true})
	if err != nil {
		t.Fatal(err)
	}
	compact(forced.ID, forced.ID+":compact", 700000, 70000)
	// So does the Pi adapter's forced oversized-session compaction before its turn.
	oversize, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	compact(oversize.ID, oversize.ID+":precompact", 800000, 80000)
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("manual and forced compactions must not teach: %+v err=%v", usage, err)
	}
	// The stored events name the trigger the store derived for each.
	for _, row := range []struct{ turnID, pre, want string }{
		{f.turn.ID, "400k", "auto"},
		{f.turn.ID, "600k", "manual"},
		{forced.ID, "700k", "forced"},
		{oversize.ID, "800k", "forced"},
	} {
		var trigger string
		if err := s.db.QueryRow(`SELECT COALESCE(json_extract(payload_json,'$.trigger'),'')
			FROM event WHERE kind='agent_context_compacted' AND turn_id=? AND json_extract(payload_json,'$.pre_tokens')=?`, row.turnID, row.pre).Scan(&trigger); err != nil {
			t.Fatalf("event trigger for pre %s on %s: %v", row.pre, row.turnID, err)
		}
		if trigger != row.want {
			t.Fatalf("trigger for pre %s on %s=%q, want %q", row.pre, row.turnID, trigger, row.want)
		}
	}
	// A turn that settled a requested compaction teaches nothing, even an old event with no trigger, for either
	// the person's done event or an agent's result event.
	oldDone, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	oldAgent, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		turnID, settledKind, pre string
	}{
		{oldDone.ID, "agent_compact_done", "900k"},
		{oldAgent.ID, "agent_context_compact_result", "950k"},
	} {
		payload := `{"pre_tokens":"` + row.pre + `","post_tokens":"90k","tool":"codex","model":"test"}`
		if err := s.Tx(ctx, func(tx *Tx) error {
			if _, err := tx.AppendEvent(Event{Kind: "agent_context_compacted", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, TurnID: row.turnID, PayloadJSON: payload}); err != nil {
				return err
			}
			_, err := tx.AppendEvent(Event{Kind: row.settledKind, ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, TurnID: row.turnID, PayloadJSON: `{"status":"done"}`})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("an untriggered event on a settled turn must not teach: %+v err=%v", usage, err)
	}
	// An old event with no trigger on a turn that settled nothing still teaches.
	oldAuto, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "agent_context_compacted", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, TurnID: oldAuto.ID,
			PayloadJSON: `{"pre_tokens":"300k","post_tokens":"30k","tool":"codex","model":"test"}`})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 300000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("an untriggered automatic event still teaches: %+v err=%v", usage, err)
	}
	// The room card's resolution reads the same rule.
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	states, err := s.AgentRoomStates(ctx, f.room.ID, "someone", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID != f.agent.ID {
			continue
		}
		if state.Usage == nil || state.Usage.CompactionThreshold == nil || *state.Usage.CompactionThreshold != 300000 || state.Usage.CompactionThresholdSource != "learned" {
			t.Fatalf("the room card must apply the same filter: %+v", state.Usage)
		}
	}
}

// Learning is per harness and model, not per agent: the most recent compaction of the same harness and model from any agent
// in the project is every such agent's learned threshold, so on a default-only install the first observed compaction fixes
// every card on that model at once. A different model does not learn from it.
func TestAgentUsageLearnsAcrossAgentsOnTheModel(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	compact := func(sourceID string, pre, post int64) {
		t.Helper()
		frame, _ := json.Marshal(map[string]any{"type": "compaction", "compaction": map[string]any{"pre_tokens": pre, "post_tokens": post}})
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, sourceID, "compaction", "", frame); err != nil {
			t.Fatal(err)
		}
	}
	compact("x-compact-1", 400000, 40000)
	selfFrame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": 390000, "context_window": 1000000}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "x-usage-self", "usage", "", selfFrame); err != nil {
		t.Fatal(err)
	}
	sibling := func(slug, model string) string {
		t.Helper()
		agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex",
			Variant: "native", Model: model, Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		session := "ses-" + slug
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, session, agent.ID); err != nil {
			t.Fatal(err)
		}
		turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: session, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": 380000, "context_window": 1000000}})
		if err := s.RecordTurnEvent(ctx, turn.ID, agent.ID, "x-usage-"+slug, "usage", "", frame); err != nil {
			t.Fatal(err)
		}
		return agent.ID
	}
	// The same harness and model on another agent learns the first agent's compaction.
	same := sibling("worker2", "test")
	usage, err := s.AgentUsage(ctx, same)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("a second agent on the model learns the first one's compaction: %+v err=%v", usage, err)
	}
	// A different model does not: it falls back to its own model window.
	other := sibling("worker3", "gpt-6-other")
	usage, err = s.AgentUsage(ctx, other)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 1000000 || usage.CompactionThresholdSource != "model_window" {
		t.Fatalf("another model does not learn it: %+v err=%v", usage, err)
	}
	// And the first agent still reads the same learned value.
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("the compacting agent keeps its learned threshold: %+v err=%v", usage, err)
	}
}

// A compaction event records the tool and model it was observed under, and the learned threshold matches those, not the agent
// row's current columns: an agent switch rewrites the row in place (agent_switch.go), so after a model switch the old model's
// compactions must not count as the new model's learned threshold — the card falls back to the model window until the new
// model's own compaction is observed.
func TestAgentUsageLearnedThresholdSurvivesAModelSwitch(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	usageFrame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": 390000, "context_window": 1000000}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "sw-usage-1", "usage", "", usageFrame); err != nil {
		t.Fatal(err)
	}
	frame, _ := json.Marshal(map[string]any{"type": "compaction", "compaction": map[string]any{"pre_tokens": 400000, "post_tokens": 40000}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "sw-compact-1", "compaction", "", frame); err != nil {
		t.Fatal(err)
	}
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("the compaction is the learned threshold before the switch: %+v err=%v", usage, err)
	}
	// The switch rewrites the agent row's model in place; the recorded event keeps the model it was observed under.
	if _, err := s.db.Exec(`UPDATE agent SET model='gpt-6-other' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 1000000 || usage.CompactionThresholdSource != "model_window" {
		t.Fatalf("the old model's compaction is not the new model's learned threshold: %+v err=%v", usage, err)
	}
	// The room's agent list resolves the threshold the same way.
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	states, err := s.AgentRoomStates(ctx, f.room.ID, "someone", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID != f.agent.ID {
			continue
		}
		if state.Usage == nil || state.Usage.CompactionThreshold == nil || *state.Usage.CompactionThreshold != 1000000 || state.Usage.CompactionThresholdSource != "model_window" {
			t.Fatalf("the room list does not learn across the switch: %+v", state.Usage)
		}
	}
	// Switched back, the compaction teaches again.
	if _, err := s.db.Exec(`UPDATE agent SET model='test' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 400000 || usage.CompactionThresholdSource != "learned" {
		t.Fatalf("the learned threshold is back with the model it was observed under: %+v err=%v", usage, err)
	}
}

// measuredTokenCount reads back what the compaction notice was written with.
func TestMeasuredTokenCountReadsBack(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]int64{"900": 900, "180k": 180000, "9.1k": 9100} {
		got := measuredTokenCount(text)
		if want == 0 {
			if got != nil {
				t.Fatalf("measuredTokenCount(%q)=%v, want none", text, *got)
			}
			continue
		}
		if got == nil || *got != want {
			t.Fatalf("measuredTokenCount(%q)=%v, want %d", text, got, want)
		}
	}
	for _, text := range []string{"", "—", "abc", "0", "-4", "4k2", "1,200k"} {
		if got := measuredTokenCount(text); got != nil {
			t.Fatalf("measuredTokenCount(%q)=%v, want none", text, *got)
		}
	}
}

// The card's latest usage carries the effort snapshot of the turn the record belongs to, as the dispatch recorded it while
// the turn was pending: the level the supervisor asked for, the source, and the provider value it passed on. A turn from
// before the effort wiring records unknown and no level.
func TestAgentUsageCarriesTheTurnEffortSnapshot(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	high := "high"
	// The dispatch records the turn with the agent's preference as effort_requested, then the selection while it is pending;
	// seedExecution records the turn itself, so the test writes the same two columns the dispatch writes.
	if _, err := s.db.Exec(`UPDATE turn SET effort_requested='high' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTurnEffortSelection(ctx, f.turn.ID, &high, "launch_explicit", &high); err != nil {
		t.Fatal(err)
	}
	frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": 500, "context_window": 1000}})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "usage-effort", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	usage, err := s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage == nil {
		t.Fatalf("usage=%+v err=%v", usage, err)
	}
	if usage.EffortRequested == nil || *usage.EffortRequested != "high" || usage.EffortEffective == nil || *usage.EffortEffective != "high" ||
		usage.EffortSource != "launch_explicit" || usage.EffortProviderValue == nil || *usage.EffortProviderValue != "high" {
		t.Fatalf("the latest turn's effort snapshot: %+v", usage)
	}
	// The next turn has no selection: its snapshot is unknown and carries no level, and it is the one the card shows.
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 2, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	frame, _ = json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"context_used": 600, "context_window": 1000}})
	if err := s.RecordTurnEvent(ctx, second.ID, f.agent.ID, "usage-effort-2", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	usage, err = s.AgentUsage(ctx, f.agent.ID)
	if err != nil || usage == nil {
		t.Fatalf("usage=%+v err=%v", usage, err)
	}
	if usage.EffortRequested != nil || usage.EffortEffective != nil || usage.EffortProviderValue != nil || usage.EffortSource != "unknown" {
		t.Fatalf("an unwired turn records unknown: %+v", usage)
	}
	// The room's agent list carries the same snapshot as the single-agent read.
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	states, err := s.AgentRoomStates(ctx, f.room.ID, "someone", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID != f.agent.ID {
			continue
		}
		if state.Usage == nil || state.Usage.EffortSource != "unknown" || state.Usage.EffortRequested != nil {
			t.Fatalf("the room list carries the effort snapshot like the single read: %+v", state.Usage)
		}
	}
}
