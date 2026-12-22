package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

func (f *stallFixture) manyRounds(t *testing.T, n int) []Message {
	t.Helper()
	rounds := make([]Message, 0, n)
	for i := 0; i < n; i++ {
		rounds = append(rounds, f.assignment(t, fmt.Sprintf("@stall-w1 round %d", i), []string{f.workers[0].ID}, ""))
	}
	return rounds
}

func (f *stallFixture) seedMessagesAndNotes(t *testing.T, count int) {
	t.Helper()
	noiseRoom, err := f.s.CreateRoom(context.Background(), Room{ProjectID: f.project.ID, Kind: "task", Title: "noise history", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	rawTx, err := f.s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer rawTx.Rollback()
	messageStmt, err := rawTx.Prepare(`INSERT INTO message(id,seq,no,room_id,author_kind,author_id,body,targets_json,created_at)
		VALUES (?,?,?,?,'system','system','noise','[]',?)`)
	if err != nil {
		t.Fatal(err)
	}
	noteStmt, err := rawTx.Prepare(`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at)
		VALUES (?,?,?,?,'done','mention',?)`)
	if err != nil {
		t.Fatal(err)
	}
	base := 1000000
	for i := 0; i < count; i++ {
		messageID := fmt.Sprintf("msg_perf_%06d", i)
		if _, err := messageStmt.Exec(messageID, base+i, base+i, noiseRoom.ID, timestamp()); err != nil {
			t.Fatal(err)
		}
		if _, err := noteStmt.Exec(fmt.Sprintf("note_perf_%06d", i), f.workers[0].ID, messageID, noiseRoom.ID, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	if err := messageStmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := noteStmt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rawTx.Exec(`UPDATE seq_counter SET value=CASE WHEN value<? THEN ? ELSE value END WHERE id=1`, base+count, base+count); err != nil {
		t.Fatal(err)
	}
	if _, err := rawTx.Exec(`UPDATE message_no_counter SET value=CASE WHEN value<? THEN ? ELSE value END WHERE id=1`, base+count, base+count); err != nil {
		t.Fatal(err)
	}
	if err := rawTx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestDispatcherRoundCommitManyRoundsAndNotesStayFast(t *testing.T) {
	f := newStallFixture(t)
	const rounds = 300
	older := f.manyRounds(t, rounds)
	f.seedMessagesAndNotes(t, 60000)
	target := older[0]
	commit := func(message Message, item answer.Message) time.Duration {
		t.Helper()
		var elapsed time.Duration
		err := f.s.Tx(context.Background(), func(tx *Tx) error {
			created, err := tx.InsertMessage(message)
			if err != nil {
				return err
			}
			meta := newAnswerMeta()
			start := time.Now()
			err = tx.recordDispatcherCommit(meta, answerTurn{agentID: f.dispatcher.ID, roomID: f.room.ID}, item, created)
			elapsed = time.Since(start)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return elapsed
	}
	const hangGuard = 30 * time.Second
	handoffBody := "handoff complete"
	f.resetDispatcherLookupCounters()
	handoffDuration := commit(Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: handoffBody,
		ReplyTo: target.ID, Outcome: "done", SourceOutID: "out_perf_handoff"},
		answer.Message{Room: f.room.ID, Body: handoffBody, ReplyTo: target.ID, Handoff: true, Outcome: "done"})
	handoffCounts := f.dispatcherLookupCounts()
	if handoffDuration > hangGuard {
		t.Errorf("handoff round commit took %s over %d rounds and 60000 notes, over the %s hang guard", handoffDuration, rounds, hangGuard)
	}
	// The role lookup is gone from the reply classification: responderRoundReplies takes no role key and
	// reply.completes = handoff || outcome != "" applies regardless of role (the plan's "a plain response from an
	// expected worker or reviewer is interim regardless of role"), so dispatcherRoundReplies no longer calls
	// meta.responderRoleKey and the role counter stays at 0 on both commit shapes.
	if want := [4]int64{0, 1, 0, 1}; handoffCounts != want {
		t.Errorf("handoff lookup counts [handoff,token,role,turn]=%v, want %v", handoffCounts, want)
	}
	assignmentBody := "@stall-w2 next batch"
	f.resetDispatcherLookupCounters()
	assignmentDuration := commit(Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: assignmentBody,
		SourceOutID: "out_perf_assignment"},
		answer.Message{Room: f.room.ID, Body: assignmentBody, ExpectsReplies: []string{f.workers[1].ID}})
	assignmentCounts := f.dispatcherLookupCounts()
	if assignmentDuration > hangGuard {
		t.Errorf("new-assignment round commit took %s over %d rounds and 60000 notes, over the %s hang guard", assignmentDuration, rounds, hangGuard)
	}
	if want := [4]int64{1, 1, 0, 1}; assignmentCounts != want {
		t.Errorf("new-assignment lookup counts [handoff,token,role,turn]=%v, want %v", assignmentCounts, want)
	}
	t.Logf("round commit timings: handoff=%s new-assignment=%s; lookup counts: handoff=%v new-assignment=%v", handoffDuration, assignmentDuration, handoffCounts, assignmentCounts)
	var total, canceled, open int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round WHERE canceled_at IS NOT NULL`).Scan(&canceled); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round WHERE superseded_at IS NULL AND canceled_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if total != rounds+1 || canceled != 1 || open != rounds {
		t.Fatalf("rounds total=%d canceled=%d open=%d, want %d, 1, %d", total, canceled, open, rounds+1, rounds)
	}
}
