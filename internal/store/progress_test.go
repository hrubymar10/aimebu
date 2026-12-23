package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func compactionLoopFixture(t *testing.T) (*Store, executionFixture, int64) {
	t.Helper()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET desired='active' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='running' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	epoch, err := s.OpenProgressCapabilityEpoch(ctx, f.agent.MachineID, "journal-capable", true)
	if err != nil || epoch <= 0 {
		t.Fatalf("epoch=%d err=%v", epoch, err)
	}
	return s, f, epoch
}

func recordAutoCompaction(t *testing.T, s *Store, f executionFixture, epoch int64, sourceID string) CompactionGuardOutcome {
	t.Helper()
	out, err := s.RecordTurnEventWithProgress(context.Background(), f.turn.ID, f.agent.ID, sourceID, "compaction", "",
		[]byte(`{"type":"compaction","compaction":{"pre_tokens":9000,"post_tokens":900}}`), epoch)
	if err != nil {
		t.Fatalf("compaction %s: %v", sourceID, err)
	}
	return out
}

func TestCompactionLoopTripsOnceAndContinueResets(t *testing.T) {
	t.Parallel()
	s, f, epoch := compactionLoopFixture(t)
	ctx := context.Background()
	for i, id := range []string{"c1", "c2"} {
		if out := recordAutoCompaction(t, s, f, epoch, id); out.Tripped {
			t.Fatalf("compaction %d tripped early", i+1)
		}
	}
	out := recordAutoCompaction(t, s, f, epoch, "c3")
	if !out.Tripped || out.RecoveryItemID == "" || out.Interrupt == nil {
		t.Fatalf("third compaction outcome=%+v", out)
	}
	var desired, phase, options string
	if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "not_accepting" {
		t.Fatalf("desired=%q err=%v", desired, err)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(options_json,'') FROM inbox_item WHERE id=?`, out.RecoveryItemID).Scan(&options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(options, `"phase":"compaction_loop"`) || !strings.Contains(options, `"text":"`) {
		t.Fatalf("options=%s", options)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(json_extract(options_json,'$.phase'),'') FROM inbox_item WHERE id=?`, out.RecoveryItemID).Scan(&phase); err != nil || phase != compactionLoopReason {
		t.Fatalf("phase=%q err=%v", phase, err)
	}
	var interrupts, loopEvents, items int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='turn_interrupt_requested'`, f.turn.ID).Scan(&interrupts); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop'`, f.agent.ID).Scan(&loopEvents); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, f.agent.ID).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if interrupts != 1 || loopEvents != 1 || items != 1 {
		t.Fatalf("interrupts=%d loopEvents=%d items=%d", interrupts, loopEvents, items)
	}
	// A fourth automatic compaction while the item is open adds nothing and requests no second interrupt.
	if again := recordAutoCompaction(t, s, f, epoch, "c4"); again.Tripped {
		t.Fatalf("a second trip while open: %+v", again)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop'`, f.agent.ID).Scan(&loopEvents); err != nil || loopEvents != 1 {
		t.Fatalf("loopEvents=%d err=%v", loopEvents, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='turn_interrupt_requested'`, f.turn.ID).Scan(&interrupts); err != nil || interrupts != 1 {
		t.Fatalf("interrupts=%d err=%v", interrupts, err)
	}
	// Continue activates the agent and starts a fresh window.
	if _, _, err := s.DecideRecovery(ctx, out.RecoveryItemID, "usr_recovery", "continue-key", "continue", 0); err != nil {
		t.Fatalf("continue: %v", err)
	}
	if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "active" {
		t.Fatalf("desired after continue=%q err=%v", desired, err)
	}
	var resets int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop_reset' AND json_extract(payload_json,'$.reason')='continue'`, f.agent.ID).Scan(&resets); err != nil || resets != 1 {
		t.Fatalf("resets=%d err=%v", resets, err)
	}
	for _, id := range []string{"c5", "c6"} {
		if got := recordAutoCompaction(t, s, f, epoch, id); got.Tripped {
			t.Fatalf("after continue %s tripped early", id)
		}
	}
	second := recordAutoCompaction(t, s, f, epoch, "c7")
	if !second.Tripped {
		t.Fatalf("fresh three compactions did not trip: %+v", second)
	}
	// Abandon resolves the item without appending a guard reset.
	if _, _, err := s.DecideRecovery(ctx, second.RecoveryItemID, "usr_recovery", "abandon-key", "abandon", 0); err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop_reset'`, f.agent.ID).Scan(&resets); err != nil || resets != 1 {
		t.Fatalf("resets after abandon=%d err=%v", resets, err)
	}
}

func TestCompactionLoopEpochAndManualExclusions(t *testing.T) {
	t.Parallel()
	s, f, epoch := compactionLoopFixture(t)
	ctx := context.Background()
	// A manual compaction and a forced one neither count nor reset anything.
	if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, "manual-1", "compaction", "",
		[]byte(`{"type":"compaction","compaction":{"pre_tokens":9000,"post_tokens":900}}`), epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, f.turn.ID+":precompact", "compaction", "",
		[]byte(`{"type":"compaction","compaction":{"pre_tokens":9000,"post_tokens":900}}`), epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, "old-epoch", "compaction", "",
		[]byte(`{"type":"compaction","compaction":{"pre_tokens":9000,"post_tokens":900}}`), 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"auto-1", "auto-2"} {
		if out := recordAutoCompaction(t, s, f, epoch, id); out.Tripped {
			t.Fatalf("%s tripped early", id)
		}
	}
	// Manual and forced compactions interleaved in the window neither count nor reset the guard.
	if err := s.Tx(ctx, func(tx *Tx) error {
		for _, trigger := range []string{"manual", "forced"} {
			if _, err := tx.AppendEvent(Event{Kind: "agent_context_compacted", ProjectID: f.project.ID, RoomID: f.room.ID,
				AgentID: f.agent.ID, TurnID: f.turn.ID, PayloadJSON: payloadJSON(map[string]string{
					"pre_tokens": "9000", "post_tokens": "900", "trigger": trigger, "progress_epoch": fmt.Sprintf("%d", epoch),
				})}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out := recordAutoCompaction(t, s, f, epoch, "auto-3"); !out.Tripped {
		t.Fatalf("three automatic compactions did not trip: %+v", out)
	}
	// Epoch transitions: a capable epoch, an incapability gap and a new capable epoch start a fresh baseline.
	s2, f2, epoch1 := compactionLoopFixture(t)
	_ = recordAutoCompaction(t, s2, f2, epoch1, "e1-1")
	_ = recordAutoCompaction(t, s2, f2, epoch1, "e1-2")
	if got, err := s2.OpenProgressCapabilityEpoch(ctx, f2.agent.MachineID, "journal-incapable", false); err != nil || got != 0 {
		t.Fatalf("incapable epoch=%d err=%v", got, err)
	}
	epoch2, err := s2.OpenProgressCapabilityEpoch(ctx, f2.agent.MachineID, "journal-capable", true)
	if err != nil || epoch2 <= epoch1 {
		t.Fatalf("new capable epoch=%d want > %d err=%v", epoch2, epoch1, err)
	}
	if got := recordAutoCompaction(t, s2, f2, epoch2, "e2-1"); got.Tripped {
		t.Fatalf("epoch-1 compactions leaked across the gap: %+v", got)
	}
	_ = recordAutoCompaction(t, s2, f2, epoch2, "e2-2")
	if got := recordAutoCompaction(t, s2, f2, epoch2, "e2-3"); !got.Tripped {
		t.Fatalf("three unproductive epoch-2 compactions did not trip: %+v", got)
	}
	// The same capable journal reuses its epoch; a changed journal opens a new one.
	if got, err := s2.OpenProgressCapabilityEpoch(ctx, f2.agent.MachineID, "journal-capable", true); err != nil || got != epoch2 {
		t.Fatalf("reconnect epoch=%d want %d err=%v", got, epoch2, err)
	}
	if got, err := s2.OpenProgressCapabilityEpoch(ctx, f2.agent.MachineID, "journal-new", true); err != nil || got <= epoch2 {
		t.Fatalf("new journal epoch=%d want > %d err=%v", got, epoch2, err)
	}
}

func TestCompactionLoopIgnoresOldSupervisorRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seedOld := func(t *testing.T, s *Store, f executionFixture) {
		t.Helper()
		if err := s.Tx(ctx, func(tx *Tx) error {
			for i := 0; i < 2; i++ {
				if _, err := tx.AppendEvent(Event{Kind: "agent_context_compacted", ProjectID: f.project.ID, RoomID: f.room.ID,
					AgentID: f.agent.ID, TurnID: f.turn.ID, PayloadJSON: `{"pre_tokens":"9000","post_tokens":"900","trigger":"auto"}`}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("old rows never count after upgrade", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		seedOld(t, s, f)
		if out := recordAutoCompaction(t, s, f, epoch, "new-1"); out.Tripped {
			t.Fatalf("old rows counted: %+v", out)
		}
		if out := recordAutoCompaction(t, s, f, epoch, "new-2"); out.Tripped {
			t.Fatalf("old two plus new two tripped: %+v", out)
		}
		if out := recordAutoCompaction(t, s, f, epoch, "new-3"); !out.Tripped {
			t.Fatalf("three new unproductive compactions did not trip: %+v", out)
		}
	})
	t.Run("new tool progress bridges compactions after upgrade", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		seedOld(t, s, f)
		recordAutoCompaction(t, s, f, epoch, "new-t1")
		if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, "tool-done-old", "activity", "",
			[]byte(`{"type":"activity","tools":[{"done":true}]}`), epoch); err != nil {
			t.Fatal(err)
		}
		recordAutoCompaction(t, s, f, epoch, "new-t2")
		if out := recordAutoCompaction(t, s, f, epoch, "new-t3"); out.Tripped {
			t.Fatalf("progress between new compactions did not prevent the trip: %+v", out)
		}
	})
}

func TestCompactionLoopStaleEpochCannotTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, epoch1 := compactionLoopFixture(t)
	recordAutoCompaction(t, s, f, epoch1, "s1")
	recordAutoCompaction(t, s, f, epoch1, "s2")
	epoch2, err := s.OpenProgressCapabilityEpoch(ctx, f.agent.MachineID, "journal-second", true)
	if err != nil || epoch2 <= epoch1 {
		t.Fatalf("epoch2=%d want > %d err=%v", epoch2, epoch1, err)
	}
	// A retiring connection still reporting epoch 1 must not evaluate the guard after epoch 2 is current.
	if out := recordAutoCompaction(t, s, f, epoch1, "stale"); out.Tripped || out.Interrupt != nil || out.RecoveryItemID != "" {
		t.Fatalf("stale epoch tripped: %+v", out)
	}
	recordAutoCompaction(t, s, f, epoch2, "e2-1")
	recordAutoCompaction(t, s, f, epoch2, "e2-2")
	if out := recordAutoCompaction(t, s, f, epoch2, "e2-3"); !out.Tripped {
		t.Fatalf("epoch 2's own three compactions did not trip: %+v", out)
	}
}

func TestCompactionLoopProgressMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		setup    func(t *testing.T, s *Store, f executionFixture, epoch int64)
		wantTrip bool
	}{
		{"agent message", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "working"}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"answer committed", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.AppendEvent(Event{Kind: "answer_committed", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, TurnID: f.turn.ID})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"completed tool activity", func(t *testing.T, s *Store, f executionFixture, epoch int64) {
			if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, "tool-done", "activity", "ran a tool",
				[]byte(`{"type":"activity","tools":[{"done":true}]}`), epoch); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"synthetic probe finish", func(t *testing.T, s *Store, f executionFixture, epoch int64) {
			if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, "probe-done", "activity", "probe finished",
				[]byte(`{"type":"activity","tools":[{"id":"probe:turn","done":true}]}`), epoch); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command done exit zero", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: f.agent.ID, ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: f.agent.MachineID, Cmd: "true", CheckoutPath: f.project.Folder},
				RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: "done0", Digest: "d0"})
			if err != nil {
				t.Fatal(err)
			}
			code := 0
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"command done nonzero exit", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: f.agent.ID, ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: f.agent.MachineID, Cmd: "false", CheckoutPath: f.project.Folder},
				RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: "done1", Digest: "d1"})
			if err != nil {
				t.Fatal(err)
			}
			code := 3
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"user message", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_recovery", Body: "hello"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"system message", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if _, err := s.db.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at) VALUES ('msg_sys_progress',(SELECT value+1 FROM seq_counter WHERE id=1),?,'system','system','sys','[]',?)`, f.room.ID, timestamp()); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"answer held", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.AppendEvent(Event{Kind: "answer_held", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, TurnID: f.turn.ID})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"tool start only", func(t *testing.T, s *Store, f executionFixture, epoch int64) {
			if _, err := s.RecordTurnEventWithProgress(ctx, f.turn.ID, f.agent.ID, "tool-start", "activity", "started",
				[]byte(`{"type":"activity","tools":[{"done":false}]}`), epoch); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"timed out command", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: f.agent.ID, ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: f.agent.MachineID, Cmd: "sleep", CheckoutPath: f.project.Folder},
				RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: "timeout", Digest: "dt"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "timed_out"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"agent handoff message", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "handoff complete", Handoff: true}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"other agent message", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: "agt_other", Body: "other"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"other agent answer", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.AppendEvent(Event{Kind: "answer_committed", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: "agt_other"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"other agent tool activity", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if err := s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.AppendEvent(Event{Kind: "supervisor_activity", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: "agt_other", PayloadJSON: `{"tools_done":3}`})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command_started only", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			progressCommandJob(t, s, f, "only-started")
		}, true},
		{"completed command without wake", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "done-no-wake")
			if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID); err != nil {
				t.Fatal(err)
			}
			code := 0
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"command lost", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "lost")
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "lost"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command failed", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "failed")
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "failed"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command cancelled", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "cancelled")
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "cancelled"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command cancelled unconfirmed", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "cancelled-unconfirmed")
			if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "cancelled_unconfirmed"}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command start failed", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "start-failed")
			if _, err := s.FailCommandStart(ctx, job.ID, "refused by the machine"); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command cancelled before start", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "cancelled-before-start")
			if _, err := s.CancelCommand(ctx, job.ID); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"command cancelled by agent stop", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			progressCommandJob(t, s, f, "agent-stop")
			if err := s.Tx(ctx, func(tx *Tx) error {
				return tx.CancelAgentQueuedCommands(f.agent.ID, "agent_stopped")
			}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"reconciliation lost running command", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "reconcile-lost")
			if _, err := s.RecordCommandStarted(ctx, job.ID, "", timestamp(), "", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReconcileMachineCommands(ctx, f.agent.MachineID, "", nil, nil); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"reconciliation failed queued command", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "reconcile-failed")
			if _, err := s.db.Exec(`UPDATE command_job SET created_at=? WHERE id=?`, timestampAgo(2*time.Minute), job.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReconcileMachineCommands(ctx, f.agent.MachineID, "", nil, nil); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"fail unconfirmed command", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job := progressCommandJob(t, s, f, "fail-unconfirmed")
			if _, err := s.FailUnconfirmedCommand(ctx, job.ID); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"supervisor instance gone running command", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: f.agent.ID, JournalID: "journal-other", ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: f.agent.MachineID, Cmd: "sleep", CheckoutPath: f.project.Folder},
				RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: "lost-job", Digest: "dl"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.RecordCommandStarted(ctx, job.ID, "journal-other", timestamp(), "", ""); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.MarkSupervisorInstanceGone(ctx, f.agent.MachineID, "journal-other"); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"supervisor instance gone queued command", func(t *testing.T, s *Store, f executionFixture, _ int64) {
			if _, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: f.agent.ID, JournalID: "journal-other", ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: f.agent.MachineID, Cmd: "sleep", CheckoutPath: f.project.Folder},
				RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: "failed-job", Digest: "df"}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.MarkSupervisorInstanceGone(ctx, f.agent.MachineID, "journal-other"); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, f, epoch := compactionLoopFixture(t)
			recordAutoCompaction(t, s, f, epoch, "p1")
			tc.setup(t, s, f, epoch)
			recordAutoCompaction(t, s, f, epoch, "p2")
			out := recordAutoCompaction(t, s, f, epoch, "p3")
			if out.Tripped != tc.wantTrip {
				t.Fatalf("tripped=%t want %t outcome=%+v", out.Tripped, tc.wantTrip, out)
			}
		})
	}
}

func progressCommandJob(t *testing.T, s *Store, f executionFixture, key string) CommandJob {
	t.Helper()
	job, _, err := s.CreateCommandJob(context.Background(), CommandJob{AgentID: f.agent.ID, ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: f.agent.MachineID, Cmd: "true", CheckoutPath: f.project.Folder},
		RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: key, Digest: "digest-" + key})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestCompactionLoopWindowInactiveAndMigrating(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("inside window", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		recordAutoCompaction(t, s, f, epoch, "wi1")
		if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE seq=(SELECT MIN(seq) FROM event WHERE agent_id=? AND kind='agent_context_compacted')`,
			timestampAgo(9*time.Minute), f.agent.ID); err != nil {
			t.Fatal(err)
		}
		recordAutoCompaction(t, s, f, epoch, "wi2")
		if out := recordAutoCompaction(t, s, f, epoch, "wi3"); !out.Tripped {
			t.Fatalf("three compactions inside the window did not trip: %+v", out)
		}
	})
	t.Run("outside window", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		recordAutoCompaction(t, s, f, epoch, "w1")
		if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE seq=(SELECT MIN(seq) FROM event WHERE agent_id=? AND kind='agent_context_compacted')`,
			timestampAgo(11*time.Minute), f.agent.ID); err != nil {
			t.Fatal(err)
		}
		recordAutoCompaction(t, s, f, epoch, "w2")
		if out := recordAutoCompaction(t, s, f, epoch, "w3"); out.Tripped {
			t.Fatalf("a compaction outside the window counted: %+v", out)
		}
	})
	t.Run("inactive agent resets", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, f.agent.ID); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"i1", "i2", "i3"} {
			if out := recordAutoCompaction(t, s, f, epoch, id); out.Tripped {
				t.Fatalf("an inactive agent tripped: %+v", out)
			}
		}
		var resets int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_compaction_loop_reset' AND json_extract(payload_json,'$.reason')='agent_not_active'`, f.agent.ID).Scan(&resets); err != nil || resets == 0 {
			t.Fatalf("resets=%d err=%v", resets, err)
		}
	})
	t.Run("turn not running", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		s.db.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, f.turn.ID)
		recordAutoCompaction(t, s, f, epoch, "n1")
		recordAutoCompaction(t, s, f, epoch, "n2")
		out := recordAutoCompaction(t, s, f, epoch, "n3")
		if !out.Tripped || out.Interrupt != nil || out.NoInterruptReason != "turn_not_running" {
			t.Fatalf("outcome=%+v", out)
		}
	})
	t.Run("migrating agent defers", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.Exec(`INSERT INTO team_flow_migration(id,project_id,actor_id,from_key,to_key,flow_rev,state,input_json,created_at) VALUES ('mig_prog',?,?,'leader-workers','leader-dispatcher',1,'draining','{}',?)`, f.project.ID, "usr_recovery", timestamp())
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT INTO team_flow_migration_agent(migration_id,agent_id,slug,role_key,action,state) VALUES ('mig_prog',?,'worker','worker','notice','draining')`, f.agent.ID)
			return err
		}); err != nil {
			t.Fatalf("seed migration: %v", err)
		}
		for _, id := range []string{"m1", "m2", "m3"} {
			if out := recordAutoCompaction(t, s, f, epoch, id); out.Tripped {
				t.Fatalf("migrating agent tripped: %+v", out)
			}
		}
		if _, err := s.db.Exec(`UPDATE team_flow_migration SET state='done',finished_at=? WHERE id='mig_prog'`, timestamp()); err != nil {
			t.Fatal(err)
		}
		if out := recordAutoCompaction(t, s, f, epoch, "m4"); !out.Tripped {
			t.Fatalf("the next compaction after migration did not re-evaluate: %+v", out)
		}
	})
}

func TestCompactionLoopAbandonScopeAndRouting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, epoch := compactionLoopFixture(t)
	lead, err := s.CreateAgent(ctx, Agent{Slug: "looplead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "loop-lead-key", CreatedBy: "usr_recovery"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	// create a second room directly in this project.
	id, err := newID("room")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES (?,?,0,'task','other','usr_recovery',?)`, id, f.project.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	before := func(roomID string, body string) Note {
		msg, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		note, err := s.InsertNote(ctx, Note{AgentID: f.agent.ID, RoomID: roomID, MessageID: msg.ID})
		if err != nil {
			t.Fatal(err)
		}
		return note
	}
	oldSame := before(f.room.ID, "old same")
	oldOther := before(id, "old other")
	recordAutoCompaction(t, s, f, epoch, "a1")
	recordAutoCompaction(t, s, f, epoch, "a2")
	out := recordAutoCompaction(t, s, f, epoch, "a3")
	if !out.Tripped {
		t.Fatalf("no trip: %+v", out)
	}
	laterSame := before(f.room.ID, "later same")
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("worker non-home recovery does not reach the lead: %+v err=%v", recoveries, err)
	}
	if _, _, err := s.DecideRecoveryAsAgent(ctx, out.RecoveryItemID, lead.ID, "abandon-loop", "abandon", "", 0); err != nil {
		t.Fatalf("abandon: %v", err)
	}
	states := map[string]string{}
	rows, err := s.db.Query(`SELECT id,state FROM note WHERE id IN (?,?,?)`, oldSame.ID, oldOther.ID, laterSame.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var nid, state string
		if err := rows.Scan(&nid, &state); err != nil {
			t.Fatal(err)
		}
		states[nid] = state
	}
	rows.Close()
	if states[oldSame.ID] != "aborted" || states[oldOther.ID] != "queued" || states[laterSame.ID] != "queued" {
		t.Fatalf("abandon note states=%v", states)
	}
}

func TestCompactionLoopRoutingHomeAndLeadStayWithPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("home room stays with people", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		lead, err := s.CreateAgent(ctx, Agent{Slug: "homeloop", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "home-lead-key", CreatedBy: "usr_recovery"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, f.room.ID, "agent", lead.ID); err != nil {
			t.Fatal(err)
		}
		recordAutoCompaction(t, s, f, epoch, "h1")
		recordAutoCompaction(t, s, f, epoch, "h2")
		out := recordAutoCompaction(t, s, f, epoch, "h3")
		if !out.Tripped {
			t.Fatalf("no trip: %+v", out)
		}
		var leadID, leadDue string
		if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,''),COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, out.RecoveryItemID).Scan(&leadID, &leadDue); err != nil {
			t.Fatal(err)
		}
		if leadID != "" || leadDue != "" {
			t.Fatalf("a home-room pause was handed to %q (due %q), want people", leadID, leadDue)
		}
		if recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID); err != nil || len(recoveries) != 0 {
			t.Fatalf("home-room recovery reached the lead: %+v err=%v", recoveries, err)
		}
	})
	t.Run("lead's own pause stays with people", func(t *testing.T) {
		t.Parallel()
		s, f, epoch := compactionLoopFixture(t)
		if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
			t.Fatal(err)
		}
		lead, err := s.CreateAgent(ctx, Agent{Slug: "leadloop", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "lead-key", CreatedBy: "usr_recovery"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, f.room.ID, "agent", lead.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_leadloop',?,0,'fresh_with_history',?)`, lead.ID, timestamp())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		turn, err := s.RecordTurn(ctx, Turn{AgentID: lead.ID, SessionID: "ses_leadloop", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE turn SET exec='running' WHERE id=?`, turn.ID); err != nil {
			t.Fatal(err)
		}
		leadFixture := executionFixture{project: f.project, room: f.room, agent: lead, turn: turn}
		recordAutoCompaction(t, s, leadFixture, epoch, "l1")
		recordAutoCompaction(t, s, leadFixture, epoch, "l2")
		out := recordAutoCompaction(t, s, leadFixture, epoch, "l3")
		if !out.Tripped {
			t.Fatalf("no trip: %+v", out)
		}
		var leadID, leadDue string
		if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,''),COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, out.RecoveryItemID).Scan(&leadID, &leadDue); err != nil {
			t.Fatal(err)
		}
		if leadID != "" || leadDue != "" {
			t.Fatalf("a lead's pause was handed to %q (due %q), want people", leadID, leadDue)
		}
	})
}

func timestampAgo(d time.Duration) string {
	return time.Now().UTC().Add(-d).Format(timestampLayout)
}

func TestCompactionLoopSettingsDefaultsAndOverrides(t *testing.T) {
	t.Setenv("AIMEBU_COMPACTION_LOOP_LIMIT", "")
	t.Setenv("AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES", "")
	for _, bad := range []string{"0", "-4", "abc"} {
		t.Setenv("AIMEBU_COMPACTION_LOOP_LIMIT", bad)
		t.Setenv("AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES", bad)
		limit, window := compactionLoopSettings()
		if limit != defaultCompactionLoopLimit || window != time.Duration(defaultCompactionLoopWindowMinutes)*time.Minute {
			t.Fatalf("bad %q: limit=%d window=%s", bad, limit, window)
		}
	}
	t.Setenv("AIMEBU_COMPACTION_LOOP_LIMIT", "5")
	t.Setenv("AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES", "2")
	if limit, window := compactionLoopSettings(); limit != 5 || window != 2*time.Minute {
		t.Fatalf("overrides: limit=%d window=%s", limit, window)
	}
}
