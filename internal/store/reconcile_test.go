package store

import (
	"context"
	"testing"
	"time"
)

// A stop that cut a running turn waits for the supervisor's process exit. The
// exit and the stop confirmation are two writes; when the confirmation is lost,
// the turn is already settled and only a reconnect can settle the agent. A hello
// that does not report the agent holds nothing for it, so the stop is final.
func TestReconnectSettlesAStopWhoseConfirmationWasLost(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var observed string
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "interrupting" {
		t.Fatalf("after the stop observed=%q err=%v", observed, err)
	}
	// The exit reaches the server, but the separate stop confirmation does not.
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 143, false, true); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "interrupting" {
		t.Fatalf("lost confirmation observed=%q err=%v", observed, err)
	}
	var openTurns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE agent_id=? AND exec IN ('pending','running')`, f.agent.ID).Scan(&openTurns); err != nil || openTurns != 0 {
		t.Fatalf("open turns=%d err=%v", openTurns, err)
	}
	// The supervisor reconnects with a journal that holds nothing for the agent.
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "stopped" {
		t.Fatalf("after the reconnect observed=%q err=%v", observed, err)
	}
	var stopped int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_stopped'`, f.agent.ID).Scan(&stopped); err != nil || stopped != 1 {
		t.Fatalf("agent_stopped events=%d err=%v", stopped, err)
	}
}

// The journal is the authority on a live process: a hello that still reports the
// agent leaves the stop waiting, whatever the server already recorded.
func TestReconnectLeavesAReportedAgentThatMayStillRun(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 143, false, true); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: true}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var observed string
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "interrupting" {
		t.Fatalf("a reported live process settled the stop: observed=%q err=%v", observed, err)
	}
}

// A hello that reports a journaled answer's turn dead does not lose it: the
// answer is durable and the supervisor that owns the journal owes the turn's
// exit, which its answer-stop grace settles as answered. Losing it here would
// mark a finished turn lost and block the agent's recovery for work already
// done.
func TestHelloKeepsAnAnsweredTurnItsJournalStillRuns(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	// The journal owns the turn and the machine already answers to it, so this hello is not a journal change: the exception has to hold
	// for the ordinary same-journal hello a supervisor sends after its restart.
	if _, err := s.db.Exec(`UPDATE machine SET journal_id='same-journal' WHERE id=?`, f.agent.MachineID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET journal_id='same-journal' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: false, HasAnswer: true, AnswerRev: 1, Digest: "abc"}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var exec, outcome string
	if err := s.db.QueryRow(`SELECT exec,outcome FROM turn WHERE id=?`, f.turn.ID).Scan(&exec, &outcome); err != nil {
		t.Fatal(err)
	}
	if exec != "running" || outcome != "none" {
		t.Fatalf("the answered turn was lost on hello: exec=%q outcome=%q", exec, outcome)
	}
	var lost int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='turn_lost'`, f.turn.ID).Scan(&lost); err != nil {
		t.Fatal(err)
	}
	if lost != 0 {
		t.Fatalf("the hello recorded %d turn_lost events for an answered turn", lost)
	}
	var blocked int
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 {
		t.Fatalf("the hello blocked the agent's recovery over an answered turn")
	}
}

// The answered-turn exception holds only while the journal still reports the
// turn: a later hello that no longer lists it (a journal reset or lost) takes
// the ordinary lost path again, so the exception can never leave a turn stuck
// for ever.
func TestHelloLosesAnAnsweredTurnItsJournalNoLongerReports(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	// Same setup as the keeps-test: the journal owns the turn and the machine answers to it, so only the hello payload decides.
	if _, err := s.db.Exec(`UPDATE machine SET journal_id='same-journal' WHERE id=?`, f.agent.MachineID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET journal_id='same-journal' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: false, HasAnswer: true, AnswerRev: 1, Digest: "abc"}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var exec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil || exec != "running" {
		t.Fatalf("precondition: the answered turn was not left running: exec=%q err=%v", exec, err)
	}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil {
		t.Fatal(err)
	}
	if exec != "lost" {
		t.Fatalf("a turn the journal no longer reports stayed %q, want lost", exec)
	}
	var outcome string
	if err := s.db.QueryRow(`SELECT outcome FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if outcome != "unknown" {
		t.Fatalf("the lost turn's outcome=%q, want unknown", outcome)
	}
}

// A held answer is not a settled answer: the server closed it without
// committing, so the journal owes the turn no exit and the hello loses it like
// any other unanswered dead turn, blocking the agent's recovery.
func TestHelloLosesAnAnsweredTurnTheServerHeld(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	// Same setup as the keeps-test: the journal owns the turn and the machine answers to it, so only the held receipt decides.
	if _, err := s.db.Exec(`UPDATE machine SET journal_id='same-journal' WHERE id=?`, f.agent.MachineID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET journal_id='same-journal' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	candidate := []byte(`{"messages":[]}`)
	if _, _, err := s.HoldAnswer(ctx, HeldAnswer{TurnID: f.turn.ID, AgentID: f.agent.ID, Generation: 0, AnswerRev: 1, Digest: "abc", Candidate: candidate, Reason: "not_validated"}); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: false, HasAnswer: true, AnswerRev: 1, Digest: "abc"}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var exec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil {
		t.Fatal(err)
	}
	if exec != "lost" {
		t.Fatalf("a held answer kept its dead turn %q, want lost", exec)
	}
	var blocked int
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != 1 {
		t.Fatalf("the hello did not block the agent's recovery over a held answer")
	}
}

// A committed receipt keeps the answered-turn exception: the answer stands,
// the journal owes the exit, and the answer-stop grace settles the turn
// answered — the hello leaves the dead turn alone.
func TestHelloKeepsAnAnsweredTurnTheServerCommitted(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	// Same setup as the keeps-test: the journal owns the turn and the machine answers to it, so only the receipt decides.
	if _, err := s.db.Exec(`UPDATE machine SET journal_id='same-journal' WHERE id=?`, f.agent.MachineID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET journal_id='same-journal' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES ('rcv-test-committed',?,1,'abc','{"result":"committed"}',?)`, f.turn.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: false, HasAnswer: true, AnswerRev: 1, Digest: "abc"}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var exec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil {
		t.Fatal(err)
	}
	if exec != "running" {
		t.Fatalf("a committed receipt lost its answered turn on hello: exec=%q", exec)
	}
	var blocked int
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 {
		t.Fatalf("the hello blocked the agent's recovery over a committed answer")
	}
}

// A requested-correction receipt is a settled answer the endpoint reports as
// accepted (the submitted candidate stands): the journal still owes the exit,
// so the hello keeps the turn for the answer-stop grace instead of losing it.
func TestHelloKeepsAnAnsweredTurnWhoseCorrectionWasRequested(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	// Same setup as the keeps-test: the journal owns the turn and the machine answers to it, so only the receipt decides.
	if _, err := s.db.Exec(`UPDATE machine SET journal_id='same-journal' WHERE id=?`, f.agent.MachineID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET journal_id='same-journal' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES ('rcv-test-correction',?,1,'abc','{"result":"correction_requested"}',?)`, f.turn.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: false, HasAnswer: true, AnswerRev: 1, Digest: "abc"}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var exec string
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil {
		t.Fatal(err)
	}
	if exec != "running" {
		t.Fatalf("a requested-correction receipt lost its answered turn on hello: exec=%q", exec)
	}
	var blocked int
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 {
		t.Fatalf("the hello blocked the agent's recovery over a requested correction")
	}
	// The keep holds only while the journal still reports the turn: a later hello without it takes the ordinary lost path
	// even though the receipt settled the answer.
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, f.turn.ID).Scan(&exec); err != nil {
		t.Fatal(err)
	}
	if exec != "lost" {
		t.Fatalf("a kept answered turn its journal stopped reporting stayed %q, want lost", exec)
	}
}
