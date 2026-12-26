package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// The stall evidence the supervisor sends for a turn its own watchdog killed: marked, and its evidence names the deadline.
var limitStallExit = adapter.ExitInfo{ExitCode: 124, ErrorEvent: "turn exceeded the 30m0s turn limit", LimitStall: true}

// A limit kill is continued once, on its own: the notes move to a child turn with a note that says why, the room gets a
// system event, and no recovery card blocks the agent.
func TestLimitStallContinuesOnceOnItsOwn(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limitStallExit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("a limit kill must not raise a recovery card: items=%+v err=%v", items, err)
	}
	var outcome, settle string
	var blocked bool
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if outcome != "unknown" || settle != "settled" {
		t.Fatalf("origin turn=%s/%s", outcome, settle)
	}
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil || blocked {
		t.Fatalf("recovery_block=%t err=%v", blocked, err)
	}
	var childID string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
		t.Fatalf("no continuation turn: %v", err)
	}
	var kind string
	if err := s.db.QueryRow(`SELECT kind FROM event WHERE turn_id=? AND kind='turn_limit_continuation'`, childID).Scan(&kind); err != nil {
		t.Fatalf("no system event in the room: %v", err)
	}
	var noteState, messageBody string
	if err := s.db.QueryRow(`SELECT n.state,m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&noteState, &messageBody); err != nil {
		t.Fatalf("no continuation note: %v", err)
	}
	want := "Turn " + f.turn.ID + " (normal) was stopped by the 30m turn cap while answering: hello. Check state and continue; keep commands short."
	if noteState != "queued" || messageBody != want {
		t.Fatalf("continuation note=%s body=%q, want %q", noteState, messageBody, want)
	}
	// The original note was re-queued on the child, not left unknown.
	if err := s.db.QueryRow(`SELECT n.state FROM note n JOIN turn_note tn ON tn.note_id=n.id WHERE tn.turn_id=? AND n.id=?`, childID, f.note.ID).Scan(&noteState); err != nil || noteState != "queued" {
		t.Fatalf("original note on the child=%s err=%v", noteState, err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || delivery.TurnID != childID {
		t.Fatalf("continuation dispatch ready=%t turn=%s err=%v", ready, delivery.TurnID, err)
	}
	if len(delivery.Notes) != 2 || delivery.Notes[0].NoteID != f.note.ID {
		t.Fatalf("notes=%+v", delivery.Notes)
	}
	var contextData map[string]any
	if err := json.Unmarshal(delivery.Context, &contextData); err != nil {
		t.Fatal(err)
	}
	if _, held := contextData["recovery_evidence"]; held {
		t.Fatal("a limit continuation is not a recovery")
	}
}

// The continuation is one per chain: when the continuation turn is limit-killed too, the agent falls back to the recovery
// card exactly as before the automatic continuation existed.
func TestSecondLimitStallRaisesTheRecoveryCard(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limitStallExit); err != nil {
		t.Fatal(err)
	}
	var childID string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, childID, f.agent.ID, 0, limitStallExit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" || items[0].TurnID != childID {
		t.Fatalf("the second limit kill must raise recovery: items=%+v err=%v", items, err)
	}
	var blocked bool
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil || !blocked {
		t.Fatalf("recovery_block=%t err=%v", blocked, err)
	}
}

// The marking is what separates a limit kill from a crash: the same failed exit without it takes the ordinary recovery path.
func TestFailureWithoutTheLimitMarkStillRaisesRecovery(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	crash := limitStallExit
	crash.LimitStall = false
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, crash); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	var blocked bool
	var noteState string
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil || !blocked {
		t.Fatalf("recovery_block=%t err=%v", blocked, err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil || noteState != "unknown" {
		t.Fatalf("note=%s err=%v", noteState, err)
	}
}

// An agent that is not active is not continued behind its own back: the exit takes the ordinary recovery path.
func TestLimitStallOfAStoppedAgentFallsBackToRecovery(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(f.agent.ID, "usr_recovery", "stopped", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limitStallExit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	var children int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=?`, f.turn.ID).Scan(&children); err != nil || children != 0 {
		t.Fatalf("children=%d err=%v", children, err)
	}
}

// The supervisor's description of the checkout at a limit kill rides the continuation: in the note the agent (and a dispatcher reading the
// room) sees, and in the room event's payload.
func TestLimitStallContinuationCarriesTheWorkTree(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	exit := limitStallExit
	exit.WorkTree = "tip ab31772 fix(web): lazy Settings, tree clean"
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, exit); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["work_tree"] != exit.WorkTree || fields["reason"] != exit.ErrorEvent {
		t.Fatalf("payload=%s", payload)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "work tree at the kill: tip ab31772") || !strings.Contains(body, "tree clean") || !strings.Contains(body, "Check state and continue") {
		t.Fatalf("note body=%q", body)
	}
}

// Without a description (no git checkout, git did not answer) the note is the plain one and the payload has no work_tree.
func TestLimitStallContinuationWithoutAWorkTree(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limitStallExit); err != nil {
		t.Fatal(err)
	}
	var payload, body string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "work_tree") {
		t.Fatalf("payload=%s", payload)
	}
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	want := "Turn " + f.turn.ID + " (normal) was stopped by the 30m turn cap while answering: hello. Check state and continue; keep commands short."
	if body != want {
		t.Fatalf("note body=%q, want %q", body, want)
	}
}

func TestLimitContinuationNamesDeadlineAndKeepsLegacyWording(t *testing.T) {
	for _, tc := range []struct {
		name, reason, event string
		want                func(turnID string) string
	}{
		{"wall clock", protocol.MaxTurnLimitReason(90 * time.Minute), "Stopped by the 1h30m turn cap", func(id string) string {
			return "Turn " + id + " (normal) was stopped by the 1h30m turn cap while answering: hello. Check state and continue; keep commands short."
		}},
		{"idle", protocol.IdleTurnLimitReason(30 * time.Minute), "Stopped after 30m without output", func(id string) string {
			return "Turn " + id + " (normal) was stopped after 30m without output while answering: hello. Check state and continue; keep commands short."
		}},
		{"ten seconds", protocol.IdleTurnLimitReason(10 * time.Second), "Stopped after 10s without output", func(id string) string {
			return "Turn " + id + " (normal) was stopped after 10s without output while answering: hello. Check state and continue; keep commands short."
		}},
		{"minutes and seconds", protocol.IdleTurnLimitReason(time.Minute + 50*time.Second), "Stopped after 1m50s without output", func(id string) string {
			return "Turn " + id + " (normal) was stopped after 1m50s without output while answering: hello. Check state and continue; keep commands short."
		}},
		{"hours and seconds", protocol.IdleTurnLimitReason(2*time.Hour + 10*time.Second), "Stopped after 2h0m10s without output", func(id string) string {
			return "Turn " + id + " (normal) was stopped after 2h0m10s without output while answering: hello. Check state and continue; keep commands short."
		}},
		{"prompt ack", protocol.PromptAckLimitReason(90 * time.Second), "Stopped after 1m30s because the warm harness did not acknowledge its prompt", func(id string) string {
			return "Turn " + id + " (normal) was stopped after 1m30s because the warm harness did not acknowledge its prompt while answering: hello. Check state and continue; keep commands short."
		}},
		{"old supervisor", "stalled", "", func(string) string { return turnLimitContinuationNote }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := recoveryFixture(t, false)
			exit := limitStallExit
			exit.ErrorEvent = tc.reason
			if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, exit); err != nil {
				t.Fatal(err)
			}
			var body, payload string
			if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			var fields map[string]string
			if err := json.Unmarshal([]byte(payload), &fields); err != nil {
				t.Fatal(err)
			}
			if want := tc.want(f.turn.ID); body != want || fields["limit_message"] != tc.event || fields["reason"] != tc.reason {
				t.Fatalf("body=%q payload=%s, want body %q", body, payload, want)
			}
		})
	}
}

// A stopped keep-alive or empty-answer non-work turn is dropped silently: no turn-limit notice, no continuation turn,
// and no recovery card. Both an empty committed answer and a turn that was given no notes classify as KeepAlive before
// recovery.
func TestStoppedKeepAliveTurnIsDroppedSilently(t *testing.T) {
	for _, tc := range []struct {
		name  string
		empty bool
	}{
		{"empty answer", true},
		{"no notes", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, owner := recoveryFixture(t, false)
			ctx := context.Background()
			if tc.empty {
				receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, `{"messages":[]}`)
				if err != nil || receipt.Result != "committed" {
					t.Fatalf("empty answer receipt=%+v err=%v", receipt, err)
				}
			} else if _, err := s.db.Exec(`DELETE FROM turn_note WHERE turn_id=?`, f.turn.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 124, ErrorEvent: protocol.IdleTurnLimitReason(30 * time.Minute), LimitStall: true}); err != nil {
				t.Fatal(err)
			}
			var children, limitEvents, limitNotes, recoveryItems int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=?`, f.turn.ID).Scan(&children); err != nil || children != 0 {
				t.Fatalf("children=%d err=%v, want none", children, err)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='turn_limit_continuation'`, f.turn.ID).Scan(&limitEvents); err != nil || limitEvents != 0 {
				t.Fatalf("limit events=%d err=%v, want none", limitEvents, err)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='turn_limit'`, f.agent.ID).Scan(&limitNotes); err != nil || limitNotes != 0 {
				t.Fatalf("limit notes=%d err=%v, want none", limitNotes, err)
			}
			items, err := s.InboxForUser(ctx, owner)
			if err != nil || len(items) != 0 {
				t.Fatalf("inbox items=%+v err=%v, want none", items, err)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE turn_id=? AND kind='recovery'`, f.turn.ID).Scan(&recoveryItems); err != nil || recoveryItems != 0 {
				t.Fatalf("recovery items=%d err=%v, want none", recoveryItems, err)
			}
			var outcome, settle string
			if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil || outcome != "completed" || settle != "settled" {
				t.Fatalf("turn outcome/settle=%s/%s err=%v, want completed/settled", outcome, settle, err)
			}
		})
	}
}

// A stopped normal turn's continuation notice names the exact origin turn id, the kind normal, and the source note.
func TestStoppedNormalTurnNoticeNamesTurnKindAndSource(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "first line\nsecond line", f.note.MessageID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 124, ErrorEvent: protocol.IdleTurnLimitReason(30 * time.Minute), LimitStall: true}); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	want := "Turn " + f.turn.ID + " (normal) was stopped after 30m without output while answering: first line second line. Check state and continue; keep commands short."
	if body != want {
		t.Fatalf("notice=%q, want %q", body, want)
	}
	var payload string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["origin_turn_id"] != f.turn.ID || fields["turn_kind"] != "normal" || fields["source_summary"] != "first line second line" {
		t.Fatalf("payload=%s, want origin_turn_id, turn_kind normal and source_summary", payload)
	}
}

// A scheduled note's stopped turn names the exact turn id, the kind scheduled, and the schedule's source body.
func TestStoppedScheduledTurnNoticeNamesTurnKindAndSource(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	now := time.Now().UTC().Add(-time.Minute)
	var item Schedule
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		item, err = tx.CreateSchedule(Schedule{RoomID: f.room.ID, ProjectID: f.project.ID, CreatorKind: "user", CreatorID: "usr_recovery", TargetAgentID: f.agent.ID, Body: "check the queue", Kind: "interval", Timezone: "UTC", IntervalSeconds: 300}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceSchedules(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var scheduledMessageID, scheduledNoteID, wakeReason string
	if err := s.db.QueryRow(`SELECT message_id FROM schedule_run WHERE schedule_id=? AND outcome='delivered'`, item.ID).Scan(&scheduledMessageID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT id,wake_reason FROM note WHERE agent_id=? AND message_id=?`, f.agent.ID, scheduledMessageID).Scan(&scheduledNoteID, &wakeReason); err != nil {
		t.Fatal(err)
	}
	if wakeReason != "scheduled" {
		t.Fatalf("scheduled note wake reason=%q, want scheduled", wakeReason)
	}
	if _, err := s.db.Exec(`DELETE FROM turn_note WHERE turn_id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, f.turn.ID, scheduledNoteID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE note SET state='in_turn' WHERE id=?`, scheduledNoteID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limitStallExit); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	want := "Turn " + f.turn.ID + " (scheduled) was stopped by the 30m turn cap while answering: check the queue. Check state and continue; keep commands short."
	if body != want {
		t.Fatalf("notice=%q, want %q", body, want)
	}
	var payload string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["origin_turn_id"] != f.turn.ID || fields["turn_kind"] != "scheduled" || fields["source_summary"] != "check the queue" {
		t.Fatalf("payload=%s, want origin_turn_id, turn_kind scheduled and source_summary", payload)
	}
}

// An old supervisor with no recognizable deadline evidence keeps the previous generic fallback wording.
func TestOldSupervisorStopNoticeKeepsFallbackWording(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	exit := limitStallExit
	exit.ErrorEvent = "stalled"
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, exit); err != nil {
		t.Fatal(err)
	}
	var body, payload string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatal(err)
	}
	if body != turnLimitContinuationNote || len(fields) != 2 || fields["reason"] != "stalled" || fields["origin_turn_id"] != f.turn.ID || strings.Contains(payload, "limit_message") || strings.Contains(payload, f.turn.ID+" (normal)") {
		t.Fatalf("fallback body=%q payload=%s", body, payload)
	}
}

// A source summary that already ends in a stop keeps one stop in the notice.
func TestStoppedTurnSourceEndingInPeriodKeepsOneStop(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "Already done.", f.note.MessageID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 124, ErrorEvent: protocol.IdleTurnLimitReason(30 * time.Minute), LimitStall: true}); err != nil {
		t.Fatal(err)
	}
	var body, payload string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='turn_limit'`, f.agent.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='turn_limit_continuation'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	want := "Turn " + f.turn.ID + " (normal) was stopped after 30m without output while answering: Already done. Check state and continue; keep commands short."
	if body != want {
		t.Fatalf("notice=%q, want %q", body, want)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["source_summary"] != "Already done." {
		t.Fatalf("payload=%s, want source_summary Already done.", payload)
	}
}
