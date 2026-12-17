package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func abandonedLostRecovery(t *testing.T) (*Store, executionFixture, string) {
	t.Helper()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].TurnExec != "lost" {
		t.Fatalf("lost recovery item=%+v %v", items, err)
	}
	decision, _, err := s.DecideRecovery(ctx, items[0].ID, owner, "lost-abandon", "abandon", int(items[0].Rev))
	if err != nil || decision.TurnID != "" {
		t.Fatalf("abandon decision=%+v %v", decision, err)
	}
	return s, f, owner
}

// runningRecoveryContinuation starts a continuation after an explicit overlap
// override of a lost origin's quiescence wait.
func runningRecoveryContinuation(t *testing.T) (*Store, executionFixture, string, string) {
	t.Helper()
	s, f, owner, continuationID := lostRecoveryDecision(t)
	ctx := context.Background()
	waiting, err := s.InboxForUser(ctx, owner)
	if err != nil || len(waiting) != 1 {
		t.Fatalf("waiting item=%+v %v", waiting, err)
	}
	if _, _, err := s.DecideRecovery(ctx, waiting[0].ID, owner, "override", "override", int(waiting[0].Rev)); err != nil {
		t.Fatalf("override=%v", err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || delivery.TurnID != continuationID {
		t.Fatalf("override delivery=%+v ready=%t %v", delivery, ready, err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: continuationID, AgentID: f.agent.ID, MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{f.note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, continuationID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	return s, f, owner, continuationID
}

// quiescentRunningContinuation starts a continuation after the hello journal
// positively confirmed the old process gone.
func quiescentRunningContinuation(t *testing.T) (*Store, executionFixture, string, string) {
	t.Helper()
	s, f, owner, continuationID := lostRecoveryDecision(t)
	ctx := context.Background()
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "exited", ProcessAlive: false}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || delivery.TurnID != continuationID {
		t.Fatalf("quiescent delivery=%+v ready=%t %v", delivery, ready, err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: continuationID, AgentID: f.agent.ID, MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{f.note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, continuationID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	return s, f, owner, continuationID
}

func completeNormalTurn(t *testing.T, s *Store, f executionFixture, turnID string) {
	t.Helper()
	ctx := context.Background()
	if err := s.RecordProcess(ctx, turnID, f.agent.ID, 0, 0, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := applyCandidate(t, s, Turn{ID: turnID, Mode: "normal", Generation: 0}, f.agent.ID, 0, `{"messages":[]}`); err != nil {
		t.Fatal(err)
	}
}

func requireAgentState(t *testing.T, s *Store, agentID string, wantBlock int, wantObserved string) {
	t.Helper()
	var block int
	var observed string
	if err := s.db.QueryRow(`SELECT recovery_block,observed FROM agent WHERE id=?`, agentID).Scan(&block, &observed); err != nil {
		t.Fatal(err)
	}
	if block != wantBlock || observed != wantObserved {
		t.Fatalf("agent recovery_block=%d observed=%q, want %d and %q", block, observed, wantBlock, wantObserved)
	}
}

func processExitEvidence(t *testing.T, s *Store, turnID string) (string, int) {
	t.Helper()
	var payload string
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*),COALESCE((SELECT payload_json FROM event WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1),'') FROM event WHERE turn_id=? AND kind='turn_process_exit'`, turnID, turnID).Scan(&count, &payload); err != nil {
		t.Fatal(err)
	}
	return payload, count
}

func openRecoveryItems(t *testing.T, s *Store, agentID string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, agentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func insertOpenRecoveryHold(t *testing.T, s *Store, f executionFixture, phase string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,created_at)
		VALUES (?,?,?,?,'agent',?,'recovery',?,'open',?)`, "inb_hold_"+phase, f.project.ID, f.room.ID, f.agent.ID, f.agent.ID,
		`{"text":"independent hold","options":["Continue","Abandon"],"phase":"`+phase+`"}`, timestamp()); err != nil {
		t.Fatal(err)
	}
}

func insertLostTurn(t *testing.T, s *Store, f executionFixture, id string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle)
		VALUES (?,?,'ses_test',0,?,3,'normal','lost','unknown','pending')`, id, f.agent.ID, f.room.ID); err != nil {
		t.Fatal(err)
	}
}

func insertProviderLimitHold(t *testing.T, s *Store, turnID, agentID string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool,login) VALUES (?,?,?,?,'codex','')`,
		agentID, turnID, timestamp(), "2099-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
}

func reopenStore(t *testing.T, s *Store) *Store {
	t.Helper()
	path := s.DatabasePath()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	return opened
}

// A non-terminal late exit of a lost origin whose continuation is already running is evidence only: it must not re-block the agent or
// overwrite the running continuation's observed state.
func TestLateExitAfterRetryWithRunningChild(t *testing.T) {
	t.Parallel()
	s, f, owner, childID := quiescentRunningContinuation(t)
	ctx := context.Background()
	requireAgentState(t, s, f.agent.ID, 0, "in_turn")
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137, StderrTail: "late-exit-stderr"}); err != nil {
		t.Fatal(err)
	}
	requireAgentState(t, s, f.agent.ID, 0, "in_turn")
	var childExec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, childID).Scan(&childExec); err != nil || childExec != "running" {
		t.Fatalf("continuation exec=%q %v", childExec, err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("late exit recovery items=%+v %v", items, err)
	}
	payload, _ := processExitEvidence(t, s, f.turn.ID)
	if !strings.Contains(payload, "Process exited with code 137.") || !strings.Contains(payload, "late-exit-stderr") {
		t.Fatalf("late exit evidence=%q", payload)
	}
	completeNormalTurn(t, s, f, childID)
	var state string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&state); err != nil || state != "done" {
		t.Fatalf("recovered note=%q %v", state, err)
	}
}

// Explicitly overriding the quiescence wait of a lost origin and then receiving the origin's non-terminal exit must not poison the agent.
func TestLateExitAfterExplicitOverlapOverride(t *testing.T) {
	t.Parallel()
	s, f, owner, childID := runningRecoveryContinuation(t)
	ctx := context.Background()
	requireAgentState(t, s, f.agent.ID, 0, "in_turn")
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137, StderrTail: "after-override"}); err != nil {
		t.Fatal(err)
	}
	requireAgentState(t, s, f.agent.ID, 0, "in_turn")
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("override late exit items=%+v %v", items, err)
	}
	var childExec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, childID).Scan(&childExec); err != nil || childExec != "running" {
		t.Fatalf("continuation exec=%q %v", childExec, err)
	}
	completeNormalTurn(t, s, f, childID)
	var state string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&state); err != nil || state != "done" {
		t.Fatalf("recovered note=%q %v", state, err)
	}
}

// A late exit after the recovered continuation has finished leaves the agent unblocked and queued work dispatchable.
func TestLateExitAfterRetryWithFinishedChild(t *testing.T) {
	t.Parallel()
	s, f, _, childID := runningRecoveryContinuation(t)
	ctx := context.Background()
	completeNormalTurn(t, s, f, childID)
	requireAgentState(t, s, f.agent.ID, 0, "idle")
	queued := queueUnrelatedNote(t, s, f)
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137}); err != nil {
		t.Fatal(err)
	}
	requireAgentState(t, s, f.agent.ID, 0, "idle")
	var state string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&state); err != nil || state != "done" {
		t.Fatalf("recovered note=%q %v", state, err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || len(delivery.Notes) != 1 || delivery.Notes[0].NoteID != queued.ID {
		t.Fatalf("queued delivery=%+v ready=%t %v", delivery, ready, err)
	}
}

// Abandoning a lost recovery resolves the origin without a child; a later non-terminal exit is only evidence and must not block the agent.
func TestLateExitAfterAbandon(t *testing.T) {
	t.Parallel()
	s, f, owner := abandonedLostRecovery(t)
	ctx := context.Background()
	queued := queueUnrelatedNote(t, s, f)
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137, StderrTail: "after-abandon"}); err != nil {
		t.Fatal(err)
	}
	requireAgentState(t, s, f.agent.ID, 0, "idle")
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("abandon late exit items=%+v %v", items, err)
	}
	var desired string
	if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "active" {
		t.Fatalf("desired=%q %v", desired, err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || len(delivery.Notes) != 1 || delivery.Notes[0].NoteID != queued.ID {
		t.Fatalf("queued delivery=%+v ready=%t %v", delivery, ready, err)
	}
}

// Duplicate identical exits are idempotent and an opposite terminal target is refused without mutation, neither re-blocking nor adding a turn.
func TestLateExitDuplicateAndOppositeTargets(t *testing.T) {
	t.Parallel()
	for _, firstCancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "exited-then-killed", true: "killed-then-exited"}[firstCancel], func(t *testing.T) {
			t.Parallel()
			s, f, _ := abandonedLostRecovery(t)
			ctx := context.Background()
			first := adapter.ExitInfo{ExitCode: 137, CancelIntent: firstCancel, StderrTail: "late-exit"}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, first); err != nil {
				t.Fatal(err)
			}
			requireAgentState(t, s, f.agent.ID, 0, "idle")
			_, events := processExitEvidence(t, s, f.turn.ID)
			if events != 1 {
				t.Fatalf("first exit events=%d, want 1", events)
			}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, first); err != nil {
				t.Fatalf("duplicate exit=%v", err)
			}
			if _, events := processExitEvidence(t, s, f.turn.ID); events != 1 {
				t.Fatalf("duplicate exit events=%d, want 1", events)
			}
			opposite := adapter.ExitInfo{ExitCode: 137, CancelIntent: !firstCancel, StderrTail: "conflicting"}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, opposite); !errors.Is(err, ErrAlreadyTerminal) {
				t.Fatalf("opposite exit=%v, want ErrAlreadyTerminal", err)
			}
			requireAgentState(t, s, f.agent.ID, 0, "idle")
			if _, events := processExitEvidence(t, s, f.turn.ID); events != 1 {
				t.Fatalf("opposite exit events=%d, want 1", events)
			}
			wantExec := "exited"
			if firstCancel {
				wantExec = "killed"
			}
			var exec string
			if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil || exec != wantExec {
				t.Fatalf("turn exec=%q %v, want %q", exec, err, wantExec)
			}
			var turns int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE agent_id=?`, f.agent.ID).Scan(&turns); err != nil || turns != 1 {
				t.Fatalf("turns=%d %v, want 1", turns, err)
			}
			if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
				t.Fatalf("unexpected dispatch ready=%t %v", ready, err)
			}
		})
	}
}

// A queued command completion dispatches exactly once after legitimate recovery and a late origin exit.
func TestQueuedCommandCompletionDispatchesExactlyOnceAfterLateExit(t *testing.T) {
	t.Parallel()
	s, f, _, childID := runningRecoveryContinuation(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: f.agent.ID, Generation: 0, MachineID: f.agent.MachineID,
		ProjectID: f.project.ID, RoomID: f.room.ID, Label: "gate", Cmd: "make gate", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: f.agent.ID, Kind: "command_run", Key: "late-exit-gate", Digest: "d1"})
	if err != nil {
		t.Fatal(err)
	}
	code := 0
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code, Tail: "gate ok"}); err != nil {
		t.Fatal(err)
	}
	completeNormalTurn(t, s, f, childID)
	requireAgentState(t, s, f.agent.ID, 0, "idle")
	var commandNoteID, commandNoteState string
	if err := s.db.QueryRow(`SELECT id,state FROM note WHERE agent_id=? AND wake_reason='command_finished'`, f.agent.ID).Scan(&commandNoteID, &commandNoteState); err != nil || commandNoteState != "queued" {
		t.Fatalf("command note=%q %v", commandNoteState, err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137, StderrTail: "after-command"}); err != nil {
		t.Fatal(err)
	}
	requireAgentState(t, s, f.agent.ID, 0, "idle")
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || len(delivery.Notes) != 1 || delivery.Notes[0].NoteID != commandNoteID {
		t.Fatalf("command delivery=%+v ready=%t %v", delivery, ready, err)
	}
	if again, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("second dispatch=%+v ready=%t %v", again, ready, err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: delivery.TurnID, AgentID: f.agent.ID, MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{commandNoteID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, delivery.TurnID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	completeNormalTurn(t, s, f, delivery.TurnID)
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, commandNoteID).Scan(&commandNoteState); err != nil || commandNoteState != "done" {
		t.Fatalf("command note after completion=%q %v", commandNoteState, err)
	}
	var commandTurns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn_note WHERE note_id=?`, commandNoteID).Scan(&commandTurns); err != nil || commandTurns != 1 {
		t.Fatalf("command note turns=%d %v, want 1", commandTurns, err)
	}
	if again, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("post-completion dispatch=%+v ready=%t %v", again, ready, err)
	}
}

// Legitimate failures still block and raise their own recovery card: a fresh unresolved lost turn and a failing continuation child.
func TestLegitimateRecoveryBlocksRemain(t *testing.T) {
	t.Parallel()
	t.Run("unresolved-lost-turn", func(t *testing.T) {
		t.Parallel()
		s, f, owner := recoveryFixture(t, false)
		ctx := context.Background()
		if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
			t.Fatal(err)
		}
		requireAgentState(t, s, f.agent.ID, 1, "lost")
		if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137}); err != nil {
			t.Fatal(err)
		}
		requireAgentState(t, s, f.agent.ID, 1, "idle")
		if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 1 || items[0].TurnID != f.turn.ID {
			t.Fatalf("unresolved recovery items=%+v %v", items, err)
		}
	})
	t.Run("continuation-child-failure", func(t *testing.T) {
		t.Parallel()
		s, f, owner, childID := runningRecoveryContinuation(t)
		ctx := context.Background()
		if err := s.RecordProcessInfo(ctx, childID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137, StderrTail: "child failed"}); err != nil {
			t.Fatal(err)
		}
		requireAgentState(t, s, f.agent.ID, 1, "idle")
		items, err := s.InboxForUser(ctx, owner)
		if err != nil || len(items) != 1 || items[0].TurnID != childID {
			t.Fatalf("child recovery items=%+v %v", items, err)
		}
		// The resolved parent's late exit must not lift the child's independent hold.
		if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137}); err != nil {
			t.Fatal(err)
		}
		requireAgentState(t, s, f.agent.ID, 1, "idle")
		if got := openRecoveryItems(t, s, f.agent.ID); got != 1 {
			t.Fatalf("open recovery items=%d, want 1", got)
		}
	})
}

// Quiescence verification for a resolved origin clears the block only when no independent hold needs it.
func TestQuiescenceClearPreservesIndependentHolds(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"open-recovery", "provider-limit", "unresolved-lost"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			s, f, _, _ := lostRecoveryDecision(t)
			ctx := context.Background()
			switch hold {
			case "open-recovery":
				insertOpenRecoveryHold(t, s, f, "turn_budget")
			case "provider-limit":
				insertProviderLimitHold(t, s, f.turn.ID, f.agent.ID)
			case "unresolved-lost":
				insertLostTurn(t, s, f, "turn_other_lost")
			}
			if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, f.agent.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137}); err != nil {
				t.Fatal(err)
			}
			var block int
			var observed string
			if err := s.db.QueryRow(`SELECT recovery_block,observed FROM agent WHERE id=?`, f.agent.ID).Scan(&block, &observed); err != nil {
				t.Fatal(err)
			}
			if block != 1 {
				t.Fatalf("independent hold %s: recovery_block=%d observed=%q, want 1", hold, block, observed)
			}
			if hold == "open-recovery" {
				var state string
				if err := s.db.QueryRow(`SELECT state FROM inbox_item WHERE id='inb_hold_turn_budget'`).Scan(&state); err != nil || state != "open" {
					t.Fatalf("independent item=%q %v", state, err)
				}
			}
		})
	}
}

// Startup repair clears only demonstrably orphaned blocks and is idempotent.
func TestStartupRepairClearsOrphanedRecoveryBlock(t *testing.T) {
	t.Parallel()
	s, f, _ := abandonedLostRecovery(t)
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1,observed='idle' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileMachineHello(context.Background(), f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	requireAgentState(t, s, f.agent.ID, 1, "idle")
	opened := reopenStore(t, s)
	requireAgentState(t, opened, f.agent.ID, 0, "idle")
	var desired string
	if err := opened.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "active" {
		t.Fatalf("desired=%q %v", desired, err)
	}
	again := reopenStore(t, opened)
	requireAgentState(t, again, f.agent.ID, 0, "idle")
	if got := openRecoveryItems(t, again, f.agent.ID); got != 0 {
		t.Fatalf("repair created recovery items=%d", got)
	}
	var turns int
	if err := again.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE agent_id=?`, f.agent.ID).Scan(&turns); err != nil || turns != 1 {
		t.Fatalf("turns after repair=%d %v, want 1", turns, err)
	}
}

// Startup repair leaves every legitimate hold's block in place across a restart.
func TestStartupRepairPreservesLegitimateHolds(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"open-recovery", "provider-limit", "pending-diagnostic", "unresolved-lost", "active-pending-turn"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			s, f, owner := abandonedLostRecovery(t)
			ctx := context.Background()
			switch hold {
			case "open-recovery":
				insertOpenRecoveryHold(t, s, f, "turn_budget")
			case "provider-limit":
				insertProviderLimitHold(t, s, f.turn.ID, f.agent.ID)
			case "pending-diagnostic":
				if _, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID,
					ParentTurnID: f.turn.ID, Attempt: 2, Mode: "diagnostic", Exec: "pending"}); err != nil {
					t.Fatal(err)
				}
			case "unresolved-lost":
				insertLostTurn(t, s, f, "turn_other_lost")
			case "active-pending-turn":
				if _, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID,
					Attempt: 3, Mode: "normal", Exec: "pending"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1,observed='idle' WHERE id=?`, f.agent.ID); err != nil {
				t.Fatal(err)
			}
			opened := reopenStore(t, s)
			requireAgentState(t, opened, f.agent.ID, 1, "idle")
			var desired string
			if err := opened.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&desired); err != nil || desired != "active" {
				t.Fatalf("desired=%q %v", desired, err)
			}
			if hold == "open-recovery" {
				if got := openRecoveryItems(t, opened, f.agent.ID); got != 1 {
					t.Fatalf("open recovery items=%d, want 1", got)
				}
				if items, err := opened.InboxForUser(ctx, owner); err != nil || len(items) != 1 {
					t.Fatalf("owner inbox=%+v %v", items, err)
				}
			}
			if hold == "provider-limit" {
				var count int
				if err := opened.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&count); err != nil || count != 1 {
					t.Fatalf("provider_limit rows=%d %v", count, err)
				}
			}
		})
	}
}

// Hello reconciliation uses the same resolved-turn guard for its own lost transition: a resolved turn's loss is evidence only,
// while a continuation child's own loss still blocks and raises its own card.
func TestHelloReconciliationResolvedGuardAndChildRecovery(t *testing.T) {
	t.Parallel()
	t.Run("resolved-turn-lost-is-evidence-only", func(t *testing.T) {
		t.Parallel()
		s, f, owner := recoveryFixture(t, false)
		ctx := context.Background()
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.AppendEvent(Event{Kind: "recovery_override", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: f.agent.ID, TurnID: f.turn.ID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
			t.Fatal(err)
		}
		requireAgentState(t, s, f.agent.ID, 0, "in_turn")
		if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
			t.Fatalf("resolved loss recovery items=%+v %v", items, err)
		}
	})
	t.Run("child-loss-still-recovers", func(t *testing.T) {
		t.Parallel()
		s, f, owner, childID := runningRecoveryContinuation(t)
		ctx := context.Background()
		if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
			t.Fatal(err)
		}
		requireAgentState(t, s, f.agent.ID, 1, "lost")
		items, err := s.InboxForUser(ctx, owner)
		if err != nil || len(items) != 1 || items[0].TurnID != childID {
			t.Fatalf("child loss recovery items=%+v %v", items, err)
		}
	})
}

// A mixed database: restart repair clears the orphaned block on one agent and preserves every hold on another.
func TestStartupRepairClearsOnlyMixedStateOrphan(t *testing.T) {
	t.Parallel()
	s, f, _ := abandonedLostRecovery(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1,observed='idle' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	held, err := s.CreateAgent(ctx, Agent{Slug: "held", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test",
		Provider: "test", MachineID: f.agent.MachineID, CheckoutID: "chk_test", KeyHash: "hash-held", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_held',?,0,'fresh_with_history',?)`, held.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle)
		VALUES ('turn_held_resolved',?,'ses_held',0,?,1,'normal','lost','unknown','settled')`, held.ID, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "recovery_override", ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: held.ID, TurnID: "turn_held_resolved"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// An unresolved lost turn, a live pending diagnostic, an independent open recovery and a provider-limit hold.
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle)
		VALUES ('turn_held_lost',?,'ses_held',0,?,2,'normal','lost','unknown','pending')`, held.ID, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordTurn(ctx, Turn{AgentID: held.ID, SessionID: "ses_held", Generation: 0, RoomID: f.room.ID,
		ParentTurnID: "turn_held_resolved", Attempt: 3, Mode: "diagnostic", Exec: "pending"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,created_at)
		VALUES ('inb_held_open',?,?,?,'agent',?,'recovery',?,'open',?)`, f.project.ID, f.room.ID, held.ID, held.ID,
		`{"text":"independent hold","options":["Continue","Abandon"],"phase":"turn_budget"}`, timestamp()); err != nil {
		t.Fatal(err)
	}
	insertProviderLimitHold(t, s, "turn_held_resolved", held.ID)
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1,observed='idle' WHERE id=?`, held.ID); err != nil {
		t.Fatal(err)
	}
	opened := reopenStore(t, s)
	requireAgentState(t, opened, f.agent.ID, 0, "idle")
	requireAgentState(t, opened, held.ID, 1, "idle")
	var diagnosticExec, lostExec, state string
	var providerRows int
	if err := opened.db.QueryRow(`SELECT exec FROM turn WHERE agent_id=? AND mode='diagnostic'`, held.ID).Scan(&diagnosticExec); err != nil || diagnosticExec != "pending" {
		t.Fatalf("held diagnostic exec=%q %v", diagnosticExec, err)
	}
	if err := opened.db.QueryRow(`SELECT exec FROM turn WHERE id='turn_held_lost'`).Scan(&lostExec); err != nil || lostExec != "lost" {
		t.Fatalf("held unresolved turn=%q %v", lostExec, err)
	}
	if err := opened.db.QueryRow(`SELECT state FROM inbox_item WHERE id='inb_held_open'`).Scan(&state); err != nil || state != "open" {
		t.Fatalf("held open item=%q %v", state, err)
	}
	if err := opened.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, held.ID).Scan(&providerRows); err != nil || providerRows != 1 {
		t.Fatalf("held provider rows=%d %v", providerRows, err)
	}
	var desired string
	if err := opened.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, held.ID).Scan(&desired); err != nil || desired != "active" {
		t.Fatalf("held desired=%q %v", desired, err)
	}
}
