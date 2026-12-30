package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

// idleHandoffLegacySQL is the handoff probe the sweep ran before the split: one statement over outbox joined message, the
// outcome arm ORed against the handoff-note arm, ordered newest first. No index leads with outbox.agent_id, so its outer loop
// was the whole outbox table for every watched agent, once a minute on the writer connection. The tests pin the split's
// handoff and plan shape against it, so a change to either side that changes the probed handoff or reintroduces the outbox
// scan fails there.
var idleHandoffLegacySQL = `SELECT COALESCE(m.outcome,''),m.no,o.turn_id FROM outbox o JOIN message m ON m.source_out_id=o.id
	WHERE o.agent_id=? AND o.state='committed' AND (m.outcome<>''
	OR EXISTS(SELECT 1 FROM note n WHERE n.message_id=m.id AND n.wake_reason='handoff'))
	ORDER BY m.created_at DESC,m.seq DESC LIMIT 1`

// idleHandoffProbeCheck runs both the earlier one-statement probe and the split's two arms for one worker, and requires the
// same handoff: the same found-ness, outcome, message no and turn id. wantTurn, when not empty, is the turn id both must name.
type idleHandoffProbeCheck struct {
	t      *testing.T
	s      *Store
	stages int
}

func (c *idleHandoffProbeCheck) compare(stage, agentID, wantTurn string) {
	c.t.Helper()
	var legacyOutcome string
	var legacyNo sql.NullInt64
	var legacyTurn string
	legacyErr := c.s.db.QueryRow(idleHandoffLegacySQL, agentID).Scan(&legacyOutcome, &legacyNo, &legacyTurn)
	if legacyErr != nil && !errors.Is(legacyErr, sql.ErrNoRows) {
		c.t.Fatalf("%s: legacy handoff probe: %v", stage, legacyErr)
	}
	err := c.s.Tx(context.Background(), func(tx *Tx) error {
		outcome, no, turnID, found, err := tx.newestIdleHandoff(agentID)
		if err != nil {
			return err
		}
		if found != (legacyErr == nil) {
			c.t.Fatalf("%s: split found handoff = %v, legacy found = %v", stage, found, legacyErr == nil)
		}
		if legacyErr == nil && (outcome != legacyOutcome || no.Int64 != legacyNo.Int64 || no.Valid != legacyNo.Valid || turnID != legacyTurn) {
			c.t.Fatalf("%s: split handoff (%q,%d,%q) != legacy handoff (%q,%d,%q)", stage, outcome, no.Int64, turnID, legacyOutcome, legacyNo.Int64, legacyTurn)
		}
		if wantTurn != "" && turnID != wantTurn {
			c.t.Fatalf("%s: split named turn %q, want %q", stage, turnID, wantTurn)
		}
		return nil
	})
	if err != nil {
		c.t.Fatalf("%s: split handoff probe: %v", stage, err)
	}
	c.stages++
}

// backdateHandoff pins the ordering the probes sort by: InsertMessage stamps the wall clock, so the test writes the
// created_at of a staged handoff message explicitly.
func backdateHandoff(t *testing.T, s *Store, messageID string, at time.Time) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE message SET created_at=? WHERE id=?`, at.Format(timestampLayout), messageID); err != nil {
		t.Fatal(err)
	}
}

// TestIdleWorkerHandoffProbeMatchesThePerRowQuery stages the handoff shapes the sweep judges and requires the split's two
// arms to return the same newest handoff the earlier one-statement probe returns at every stage.
func TestIdleWorkerHandoffProbeMatchesThePerRowQuery(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	c := &idleHandoffProbeCheck{t: t, s: s}
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	c.compare("no handoff yet", one.ID, "")

	// An ordinary message with no outbox row is not a handoff for either probe.
	if _, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "progress", OnlyTargets: []string{}}); err != nil {
		t.Fatal(err)
	}
	c.compare("ordinary message ignored", one.ID, "")

	// A committed handoff with an outcome is found by both.
	done := idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_probe_done", "done")
	backdateHandoff(t, s, done.ID, idleNow.Add(-30*time.Minute))
	c.compare("done handoff with outcome", one.ID, turn.ID)

	// A newer handoff that only the note arm sees (a legacy handoff without an outcome field) wins over the older outcome one.
	later := settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	if _, err := s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES ('out_probe_legacy',?,0,0,?,?,'done',?,'committed',?)`, later.ID, one.ID, room.ID, "d-legacy", "dk-legacy"); err != nil {
		t.Fatal(err)
	}
	legacyMessage, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "done", SourceOutID: "out_probe_legacy", OnlyTargets: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	backdateHandoff(t, s, legacyMessage.ID, idleNow.Add(-20*time.Minute))
	if _, err := s.db.Exec(`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at)
		VALUES ('note_probe_legacy',?,?,?,'queued','handoff',?)`, lead.ID, legacyMessage.ID, room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	c.compare("newer note-only handoff wins", one.ID, later.ID)

	// A partial handoff newer still is the one both probes name.
	newest := settleIdleTurn(t, s, one, "ses_one", room.ID, 10)
	partial := idleHandoff(t, s, one, lead, room.ID, newest.ID, "out_probe_partial", "partial")
	backdateHandoff(t, s, partial.ID, idleNow.Add(-10*time.Minute))
	c.compare("newest partial handoff wins", one.ID, newest.ID)
	if partial.Outcome != "partial" {
		t.Fatalf("staging slipped: newest handoff outcome = %q, want partial", partial.Outcome)
	}
	if _, err := s.db.Exec(`UPDATE outbox SET state='proposed' WHERE id='out_probe_partial'`); err != nil {
		t.Fatal(err)
	}
	c.compare("uncommitted row drops back to the note-only handoff", one.ID, later.ID)

	// An outbox row of another agent is excluded even when a message of this worker points at it: the outbox conditions stay
	// in both arms, so the author key alone never widens the set.
	if _, err := s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES ('out_probe_foreign',?,1,0,?,?,'done',?,'committed',?)`, newest.ID, lead.ID, room.ID, "d-foreign", "dk-foreign"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "foreign", SourceOutID: "out_probe_foreign", Outcome: "done", OnlyTargets: []string{}}); err != nil {
		t.Fatal(err)
	}
	c.compare("another agent's outbox row excluded", one.ID, later.ID)

	// A committed handoff backdated below every other staged one stays behind: the newest handoff is still the note-only one.
	first := settleIdleTurn(t, s, one, "ses_one", room.ID, 40)
	oldHandoff := idleHandoff(t, s, one, lead, room.ID, first.ID, "out_probe_old", "done")
	backdateHandoff(t, s, oldHandoff.ID, idleNow.Add(-45*time.Minute))
	c.compare("older handoff stays behind the newer one", one.ID, later.ID)
	if oldHandoff.Outcome != "done" {
		t.Fatalf("staging slipped: old handoff outcome = %q, want done", oldHandoff.Outcome)
	}
	if c.stages == 0 {
		t.Fatal("no stages compared")
	}
}

// TestIdleWorkerHandoffProbePlansAvoidTheOutboxScan pins the split's plan shape: both arms reach the worker's messages through
// the author index, the outbox row through its key, and the note arm through note_message, so no arm scans a whole table and
// none compiles a subquery. The control half asserts the detector still sees the earlier probe's full scan and its subquery,
// so the clean-plan assertions cannot pass vacuously.
func TestIdleWorkerHandoffProbePlansAvoidTheOutboxScan(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	explain := func(query string, args ...any) string {
		t.Helper()
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(details, " | ")
	}
	for _, query := range []string{idleHandoffOutcomeSQL, idleHandoffNoteSQL} {
		if plan := explain(query, "agent-id", "agent-id"); strings.Contains(plan, "SCAN") || strings.Contains(plan, "SUBQUERY") {
			t.Fatalf("the handoff probe arm scans a whole table or compiles a subquery; plan = %q", plan)
		}
	}
	if plan := explain(idleHandoffLegacySQL, "agent-id"); !strings.Contains(plan, "SCAN") || !strings.Contains(plan, "SUBQUERY") {
		t.Fatalf("the earlier probe no longer shows its outbox scan and subquery; the clean-plan assertions above prove nothing; plan = %q", plan)
	}
}
