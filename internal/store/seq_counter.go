package store

import (
	"context"
	"database/sql"
	"fmt"
)

// CheckSeqCounter verifies the invariant the seq counter protects: the counter
// is not behind the highest sequence number stored in event or message. A
// database rolled back, or restored from an older copy, after the counter had
// already moved on would hand out sequence numbers the stored rows already
// use, so clients paging past them would lose events and wake-ups. The error
// names the counter value, the highest stored seq and the table that holds it;
// the same text is the doctor `seq counter` check's failure description.
func CheckSeqCounter(ctx context.Context, db *sql.DB) error {
	var counter int64
	if err := db.QueryRowContext(ctx, `SELECT value FROM seq_counter WHERE id=1`).Scan(&counter); err != nil {
		return fmt.Errorf("read seq_counter: %w", err)
	}
	var eventMax, messageMax sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT (SELECT MAX(seq) FROM event), (SELECT MAX(seq) FROM message)`).Scan(&eventMax, &messageMax); err != nil {
		return fmt.Errorf("read stored seq values: %w", err)
	}
	maxSeq, table := int64(0), ""
	if eventMax.Valid {
		maxSeq, table = eventMax.Int64, "event"
	}
	if messageMax.Valid && messageMax.Int64 > maxSeq {
		maxSeq, table = messageMax.Int64, "message"
	} else if messageMax.Valid && messageMax.Int64 == maxSeq && maxSeq > 0 {
		table = "event and message"
	}
	if counter < maxSeq {
		return fmt.Errorf("seq counter %d is behind the stored events: table %s holds seq up to %d; refusing to start (a rolled-back or restored database would hand out sequence numbers the stored rows already use, so clients would lose events and wake-ups); set seq_counter to the highest stored seq, or restore a newer database", counter, table, maxSeq)
	}
	return nil
}
