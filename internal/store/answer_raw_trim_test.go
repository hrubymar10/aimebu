package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTrimAnswerRawKeepsRecentAndPendingValues(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	young := nextTurn(t, s, f, "ses_test", 0)
	pending := nextTurn(t, s, f, "ses_test", 0)
	held := nextTurn(t, s, f, "ses_test", 0)
	old := time.Now().Add(-11 * 24 * time.Hour).UTC().Format(timestampLayout)
	recent := time.Now().Add(-24 * time.Hour).UTC().Format(timestampLayout)
	for _, row := range []struct {
		turn          Turn
		stamp, settle string
	}{
		{f.turn, old, "settled"},
		{young, recent, "settled"},
		{pending, old, "pending"},
	} {
		if _, err := s.db.Exec(`UPDATE turn SET settle=? WHERE id=?`, row.settle, row.turn.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at)
			VALUES ('rcv_'||?, ?,0,'digest','{"result":"committed","candidate_raw":"raw answer"}',?)`, row.turn.ID, row.turn.ID, row.stamp); err != nil {
			t.Fatal(err)
		}
		for i, state := range []string{"committed", "held"} {
			if _, err := s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
				VALUES ('out_'||?||?, ?,0,?,?,?,'outbox answer','digest',?,'key_'||?||?)`, row.turn.ID, state, row.turn.ID, i,
				f.agent.ID, f.room.ID, state, row.turn.ID, state); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, held.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at)
		VALUES ('rcv_held',?,0,'digest','{"result":"held","candidate_raw":"malformed answer"}',?)`, held.ID, old); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-10 * 24 * time.Hour)
	receipts, outbox, bytes, err := s.AnswerRawPastRetention(ctx, cutoff)
	if err != nil || receipts != 1 || outbox != 1 || bytes != int64(len("raw answer")+len("outbox answer")) {
		t.Fatalf("candidates = %d/%d/%d, %v", receipts, outbox, bytes, err)
	}
	r, o, b, err := s.TrimAnswerRaw(ctx, cutoff)
	if err != nil || r != receipts || o != outbox || b != bytes {
		t.Fatalf("trim = %d/%d/%d, %v", r, o, b, err)
	}
	for _, row := range []struct {
		turn                   Turn
		wantRaw, wantCommitted string
	}{
		{f.turn, "", ""},
		{young, "raw answer", "outbox answer"},
		{pending, "raw answer", "outbox answer"},
	} {
		_, receipt, err := s.ReceiptByTurn(ctx, row.turn.ID, 0)
		if err != nil || !strings.Contains(receipt, `"candidate_raw":"`+row.wantRaw+`"`) {
			t.Fatalf("receipt %s = %s, %v", row.turn.ID, receipt, err)
		}
		if got := strings.Contains(receipt, `"candidate_raw_trimmed":true`); got != (row.turn.ID == f.turn.ID) {
			t.Fatalf("receipt %s trimmed marker = %v", row.turn.ID, got)
		}
		var body string
		if err := s.db.QueryRow(`SELECT body FROM outbox WHERE turn_id=? AND state='committed'`, row.turn.ID).Scan(&body); err != nil || body != row.wantCommitted {
			t.Fatalf("committed body %s = %q, %v", row.turn.ID, body, err)
		}
		if err := s.db.QueryRow(`SELECT body FROM outbox WHERE turn_id=? AND state='held'`, row.turn.ID).Scan(&body); err != nil || body != "outbox answer" {
			t.Fatalf("held body %s = %q, %v", row.turn.ID, body, err)
		}
	}
	if _, receipt, err := s.ReceiptByTurn(ctx, held.ID, 0); err != nil || !strings.Contains(receipt, `"candidate_raw":"malformed answer"`) || strings.Contains(receipt, `"candidate_raw_trimmed":true`) {
		t.Fatalf("held receipt lost its raw answer: %s, %v", receipt, err)
	}
	if r, o, _, err := s.TrimAnswerRaw(ctx, cutoff); err != nil || r != 0 || o != 0 {
		t.Fatalf("second trim = %d/%d, %v", r, o, err)
	}
}

func TestTrimmedAnswerDoesNotCountAsRepeatedEmptyAnswer(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at)
		VALUES ('rcv_old',?,0,'digest','{"result":"committed","candidate_raw":"real answer"}',?)`,
		f.turn.ID, trimOldStamp); err != nil {
		t.Fatal(err)
	}
	if n, _, _, err := s.TrimAnswerRaw(ctx, time.Now().Add(-10*24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("trimmed %d receipts, %v", n, err)
	}
	current := nextTurn(t, s, f, "ses_test", 0)
	var repeated bool
	if err := s.Tx(ctx, func(tx *Tx) error {
		turn, err := tx.answerTurn(current.ID)
		if err != nil {
			return err
		}
		repeated, err = tx.repeatedEmptyAnswer(turn)
		return err
	}); err != nil || repeated {
		t.Fatalf("trimmed prior answer counted as empty: repeated=%v, err=%v", repeated, err)
	}
}
