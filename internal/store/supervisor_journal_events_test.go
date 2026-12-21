package store

import (
	"context"
	"testing"
)

func TestJournalTurnEventsRecordEachKindOncePerMachineJournalTurn(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()

	if err := s.RecordSupervisorJournalUnknownTurns(ctx, "mch_test", "jrn_a", []string{"turn_1", "turn_2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSupervisorJournalStaleTurns(ctx, "mch_test", "jrn_a", []string{"turn_3"}); err != nil {
		t.Fatal(err)
	}
	// The same hello content again, and a different journal and machine that still count their own.
	if err := s.RecordSupervisorJournalUnknownTurns(ctx, "mch_test", "jrn_a", []string{"turn_1", "turn_2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSupervisorJournalStaleTurns(ctx, "mch_test", "jrn_a", []string{"turn_3"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSupervisorJournalUnknownTurns(ctx, "mch_test", "jrn_b", []string{"turn_1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSupervisorJournalUnknownTurns(ctx, "mch_other", "jrn_a", []string{"turn_1"}); err != nil {
		t.Fatal(err)
	}

	count := func(kind, machine, journal, turn string) int {
		t.Helper()
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.machine_id')=?
			AND json_extract(payload_json,'$.journal')=? AND json_extract(payload_json,'$.turn_id')=?`,
			kind, machine, journal, turn).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count("supervisor_journal_unknown_turn", "mch_test", "jrn_a", "turn_1"); n != 1 {
		t.Fatalf("unknown turn_1 recorded %d times, want 1", n)
	}
	if n := count("supervisor_journal_unknown_turn", "mch_test", "jrn_a", "turn_2"); n != 1 {
		t.Fatalf("unknown turn_2 recorded %d times, want 1", n)
	}
	if n := count("supervisor_journal_stale_turn", "mch_test", "jrn_a", "turn_3"); n != 1 {
		t.Fatalf("stale turn_3 recorded %d times, want 1", n)
	}
	if n := count("supervisor_journal_unknown_turn", "mch_test", "jrn_b", "turn_1"); n != 1 {
		t.Fatalf("other journal's turn_1 recorded %d times, want 1", n)
	}
	if n := count("supervisor_journal_unknown_turn", "mch_other", "jrn_a", "turn_1"); n != 1 {
		t.Fatalf("other machine's turn_1 recorded %d times, want 1", n)
	}
	// The kinds stay separate: a stale turn whose store row later disappears records its unknown-turn event too.
	if err := s.RecordSupervisorJournalUnknownTurns(ctx, "mch_test", "jrn_a", []string{"turn_3"}); err != nil {
		t.Fatal(err)
	}
	if n := count("supervisor_journal_unknown_turn", "mch_test", "jrn_a", "turn_3"); n != 1 {
		t.Fatalf("stale turn's unknown event recorded %d times, want 1", n)
	}
}

func TestJournalTurnEventsSkipEmptyTurnLists(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	if err := s.RecordSupervisorJournalUnknownTurns(context.Background(), "mch_test", "jrn_a", nil); err != nil {
		t.Fatal(err)
	}
}
