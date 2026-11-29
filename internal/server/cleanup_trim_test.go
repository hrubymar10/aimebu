package server

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The cleanup trims the supervisor activity and usage events past the keep window off their settled turns: the dry run shows the entry
// and removes nothing, the run removes the rows and logs them, the newest activity row of the turn stays, and a message is never touched.
func TestCleanupTrimsSupervisorEventsOnSettledTurns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	ctx := f.t.Context()
	for _, id := range []string{"old-1", "old-2"} {
		if err := f.db.RecordTurnEvent(ctx, turn.ID, agent.ID, id, "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.db.RecordTurnEvent(ctx, turn.ID, agent.ID, "new-1", "activity", "assistant", []byte(`{"summary":"assistant"}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordTurnEvent(ctx, turn.ID, agent.ID, "old-use", "usage", "", []byte(`{"usage":{"tokens_in":5}}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE turn SET exec='exited',settle='settled' WHERE id=?`, turn.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE event SET created_at=? WHERE turn_id=? AND json_extract(payload_json,'$.source_event_id')<>'new-1'`,
			time.Now().Add(-72*time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z"), turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dry := f.cleanup(true)
	found := false
	for _, item := range dry.Items {
		if item.Category == "event" {
			found = true
			if item.Action != "would_remove" {
				t.Fatalf("dry run says %q for %+v", item.Action, item)
			}
		}
	}
	if !found {
		t.Fatalf("dry run shows no event entry: %+v", dry.Items)
	}
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	count := func(query string) int {
		var n int
		if err := reader.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if events := count(`SELECT COUNT(*) FROM event WHERE kind LIKE 'supervisor_%'`); events != 4 {
		t.Fatalf("the dry run removed events: %d supervisor rows left of 4", events)
	}

	plan := f.cleanup(false)
	var entry *store.CleanupEntry
	for i, item := range plan.Items {
		if item.Category == "event" {
			entry = &plan.Items[i]
		}
	}
	if entry == nil || entry.Action != "removed" {
		t.Fatalf("the run's event entry is %+v, want removed", entry)
	}
	if got := count(`SELECT COUNT(*) FROM event WHERE kind LIKE 'supervisor_%'`); got != 1 {
		t.Fatalf("%d supervisor rows left, want only the newest activity row of the settled turn", got)
	}
	if got := count(`SELECT COUNT(*) FROM event WHERE kind='supervisor_activity' AND json_extract(payload_json,'$.source_event_id')='new-1'`); got != 1 {
		t.Fatalf("the newest activity row of the settled turn did not stay")
	}
	if got := count(`SELECT COUNT(*) FROM message`); got == 0 {
		t.Fatalf("messages vanished")
	}
	log, err := f.db.CleanupLog(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var logged bool
	for _, item := range log {
		if item.Category == "event" && item.Action == "removed" {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("the cleanup log has no event entry: %+v", log)
	}
}

func TestCleanupTrimsOldAnswerCopies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	ctx := f.t.Context()
	stamp := time.Now().Add(-11 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE turn SET exec='exited',settle='settled' WHERE id=?`, turn.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at)
			VALUES ('rcv_cleanup',?,0,'digest','{"result":"committed","candidate_raw":"old raw"}',?)`, turn.ID, stamp); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
			VALUES ('out_cleanup',?,0,0,?,?,'old body','digest','committed','cleanup-key')`, turn.ID, agent.ID, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRaw := func(want string) {
		t.Helper()
		_, receipt, err := f.db.ReceiptByTurn(ctx, turn.ID, 0)
		if err != nil || !strings.Contains(receipt, `"candidate_raw":"`+want+`"`) {
			t.Fatalf("receipt = %q, %v", receipt, err)
		}
	}
	dry := f.cleanup(true)
	found := false
	for _, item := range dry.Items {
		if item.Category == "answer_raw" {
			found = item.Action == "would_remove"
		}
	}
	if !found {
		t.Fatalf("dry cleanup did not plan raw trim: %+v", dry.Items)
	}
	assertRaw("old raw")
	run := f.cleanup(false)
	found = false
	for _, item := range run.Items {
		if item.Category == "answer_raw" {
			found = item.Action == "removed"
		}
	}
	if !found {
		t.Fatalf("cleanup did not trim raw copy: %+v", run.Items)
	}
	assertRaw("")
}
