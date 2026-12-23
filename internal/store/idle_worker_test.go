package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestIdleNoticeMigrationMatchesFreshSchema(t *testing.T) {
	ctx := context.Background()
	old := databaseAtVersion(t, filepath.Join(t.TempDir(), "old.sqlite"), 177)
	defer old.Close()
	if err := migrateUpTo(ctx, old, 0); err != nil {
		t.Fatal(err)
	}
	fresh := databaseAtVersion(t, filepath.Join(t.TempDir(), "fresh.sqlite"), 0)
	defer fresh.Close()
	schema := func(db *sql.DB) []string {
		t.Helper()
		rows, err := db.Query(`SELECT type||':'||name||':'||sql FROM sqlite_master WHERE tbl_name='note' AND sql IS NOT NULL ORDER BY type,name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var result []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			result = append(result, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got, want := schema(old), schema(fresh); !slices.Equal(got, want) {
		t.Fatalf("migrated note schema differs from fresh: got %q; want %q", got, want)
	}
}

func TestIdleNoticeMigrationReplayKeepsOrdinaryNotesUnique(t *testing.T) {
	s, _, room, _, lead := wakeFixture(t)
	message, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: "notice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertNote(context.Background(), Note{AgentID: lead.ID, MessageID: message.ID, RoomID: room.ID, WakeReason: "mention"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version=178`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), s.db, 0); err != nil {
		t.Fatalf("replay migration: %v", err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND message_id=?`, lead.ID, message.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("ordinary notes after replay = %d, want 1", count)
	}
	if _, err := s.InsertNote(context.Background(), Note{AgentID: lead.ID, MessageID: message.ID, RoomID: room.ID, WakeReason: "mention"}); err == nil {
		t.Fatal("ordinary duplicate note was accepted")
	} else if errors.Is(err, ErrScopeMismatch) {
		t.Fatalf("ordinary duplicate failed for scope rather than uniqueness: %v", err)
	}
}

// idleNow is the sweep's pinned clock: 2026-12-03 10:55:00 UTC.
var idleNow = time.Date(2026, 12, 3, 10, 55, 0, 0, time.UTC)

// settleIdleTurn records one settled normal turn for the agent that ended minutesAgo before idleNow.
func settleIdleTurn(t *testing.T, s *Store, agent Agent, sessionID, roomID string, minutesAgo int) Turn {
	t.Helper()
	turn, err := s.RecordTurn(context.Background(), Turn{AgentID: agent.ID, SessionID: sessionID, Generation: 0, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	ended := idleNow.Add(-time.Duration(minutesAgo) * time.Minute).Format(timestampLayout)
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, ended, turn.ID); err != nil {
		t.Fatal(err)
	}
	turn.Exec = "exited"
	return turn
}

// idleNoticeCount counts the idle notices the sweep has raised for the agent.
func idleNoticeCount(t *testing.T, s *Store, agentID string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='worker_idle_notice' AND agent_id=?`, agentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// expectIdleNotice sweeps and checks exactly one notice reached the manager with the exact line, and returns its room.
func expectIdleNotice(t *testing.T, s *Store, worker, manager Agent, wantBody string) string {
	t.Helper()
	if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, worker.ID); got != 1 {
		t.Fatalf("idle notices for %s = %d, want 1", worker.ID, got)
	}
	var noticeRoom, body string
	if err := s.db.QueryRow(`SELECT n.room_id,m.body FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='worker_idle' ORDER BY n.created_at DESC LIMIT 1`, manager.ID).Scan(&noticeRoom, &body); err != nil {
		t.Fatalf("no worker_idle note for the manager: %v", err)
	}
	if body != wantBody {
		t.Fatalf("notice body = %q, want %q", body, wantBody)
	}
	return noticeRoom
}

// expectNoIdleNotice sweeps and checks the agent raised no notice at all.
func expectNoIdleNotice(t *testing.T, s *Store, worker Agent) {
	t.Helper()
	if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, worker.ID); got != 0 {
		t.Fatalf("idle notices for %s = %d, want 0", worker.ID, got)
	}
}

// idleSpawner makes the lead the worker's spawner, the common case the notice serves.
func idleSpawner(t *testing.T, s *Store, worker, spawner Agent) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE agent SET created_by=?,assigner_agent_id=? WHERE id=?`, spawner.ID, spawner.ID, worker.ID); err != nil {
		t.Fatal(err)
	}
}

// A worker spawned by the lead whose last turn ended without a handoff gets its spawner one notice after the configured interval,
// naming the idle-since time in UTC with a Z and the worker's last message.
func TestIdleWorkerNoticesItsSpawner(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	message, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "working on it"})
	if err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff, last message #"+strconv.Itoa(int(message.No)))
}

// A worker that moved to another task room is noticed in the room of its last turn, not in its home room, even when the manager is
// seated in both.
func TestIdleWorkerNoticeGoesToTheLastTurnRoom(t *testing.T) {
	t.Parallel()
	s, project, homeRoom, one, lead := wakeFixture(t)
	ctx := context.Background()
	idleSpawner(t, s, one, lead)
	turnRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "turn", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, turnRoom.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, homeRoom.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	message, err := s.InsertMessage(ctx, Message{RoomID: turnRoom.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "working in my task room"})
	if err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff, last message #"+strconv.Itoa(int(message.No)))
	if noticeRoom != turnRoom.ID {
		t.Fatalf("notice room = %q, want the last turn's room %q (home room is %q)", noticeRoom, turnRoom.ID, homeRoom.ID)
	}
}

// The notice names the worker's last message in the room of its last turn, never a later message the worker posted elsewhere.
func TestIdleWorkerNoticeNamesLastMessageFromTheTurnRoom(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	idleSpawner(t, s, one, lead)
	other, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "other", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, other.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	first, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "working here"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: other.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "and later there"}); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff, last message #"+strconv.Itoa(int(first.No)))
}

// The open check applies to the room chosen: a closed home room does not silence a notice while the last-turn room is open.
func TestIdleWorkerNoticeUsesOpenTurnRoomWhenHomeRoomIsClosed(t *testing.T) {
	t.Parallel()
	s, project, homeRoom, one, lead := wakeFixture(t)
	ctx := context.Background()
	idleSpawner(t, s, one, lead)
	turnRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "turn", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, turnRoom.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, homeRoom.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, homeRoom.ID); err != nil {
		t.Fatal(err)
	}
	message, err := s.InsertMessage(ctx, Message{RoomID: turnRoom.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "working in my task room"})
	if err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff, last message #"+strconv.Itoa(int(message.No)))
	if noticeRoom != turnRoom.ID {
		t.Fatalf("notice room = %q, want the last turn's room %q", noticeRoom, turnRoom.ID)
	}
}

// When the last-turn room is closing, the notice falls back to the open home room.
func TestIdleWorkerNoticeFallsBackToHomeRoomWhenTurnRoomIsClosing(t *testing.T) {
	t.Parallel()
	s, project, homeRoom, one, lead := wakeFixture(t)
	ctx := context.Background()
	idleSpawner(t, s, one, lead)
	turnRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "turn", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, turnRoom.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, homeRoom.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, turnRoom.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != homeRoom.ID {
		t.Fatalf("notice room = %q, want the open home room %q", noticeRoom, homeRoom.ID)
	}
}

// The notice waits for the whole interval: nineteen minutes raise nothing.
func TestIdleWorkerKeepsQuietBeforeTheInterval(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 19)
	expectNoIdleNotice(t, s, one)
}

// The sweep compares the cutoff it formats from its clock, as a string, against the worker's UTC-stored turn end, so the clock's
// zone must not reach the comparison: the same instant seen from a zone ahead of UTC (CET) puts the cutoff in the future and
// notices a freshly ended turn on the first sweep.
func TestIdleWorkerSweepClockAheadOfUTCNoticesAFreshTurnBeforeTheInterval(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 5)
	cet := time.FixedZone("CET", 60*60)
	if err := s.SweepIdleWorkers(context.Background(), idleNow.In(cet)); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 0 {
		t.Fatalf("idle notices under a CET sweep clock = %d, want 0", got)
	}
}

// The mirror case: with a wall clock behind UTC (EST) the formatted cutoff lands in the past, so a turn that ended after it clears
// the comparison and the worker is noticed long after its interval. A turn past the interval is noticed by the fixed sweep here;
// on the parent, where the EST clock pushed the cutoff two hours into the past, the same turn still clears the comparison and the
// sweep stays quiet.
func TestIdleWorkerSweepClockBehindUTCDueTurnIsNoticed(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	est := time.FixedZone("EST", -5*60*60)
	if err := s.SweepIdleWorkers(context.Background(), idleNow.In(est)); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 1 {
		t.Fatalf("idle notices under an EST sweep clock = %d, want 1", got)
	}
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff")
}

// Repeated sweeps do not wake twice, while a later stretch reuses the line until the worker writes again.
func TestIdleWorkerNoticedOncePerStretch(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff")
	if err := s.SweepIdleWorkers(context.Background(), idleNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 1 {
		t.Fatalf("idle notices after a repeat sweep = %d, want 1", got)
	}
	var firstMessage string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.message_id') FROM event WHERE kind='worker_idle_notice' AND agent_id=? ORDER BY seq DESC LIMIT 1`, one.ID).Scan(&firstMessage); err != nil {
		t.Fatal(err)
	}
	// A new turn (the worker was addressed again and answered without a handoff) starts a new stretch.
	second := settleIdleTurn(t, s, one, "ses_one", room.ID, 25)
	if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 2 {
		t.Fatalf("idle notices after a new stretch = %d, want 2", got)
	}
	var stretch string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.turn_id') FROM event WHERE kind='worker_idle_notice' AND agent_id=? ORDER BY seq DESC LIMIT 1`, one.ID).Scan(&stretch); err != nil {
		t.Fatal(err)
	}
	if stretch != second.ID {
		t.Fatalf("second stretch anchored to %q, want the new turn %q", stretch, second.ID)
	}
	var messages, notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE ?`, "worker @"+one.ID+" managed by %").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason='worker_idle' AND message_id=?`, firstMessage).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if messages != 1 || notes != 2 {
		t.Fatalf("two stretches: %d messages, %d wakes; want 1, 2", messages, notes)
	}
	var updatedBody, editedAt string
	if err := s.db.QueryRow(`SELECT body,COALESCE(edited_at,'') FROM message WHERE id=?`, firstMessage).Scan(&updatedBody, &editedAt); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(updatedBody, "idle since 10:30Z") || editedAt == "" {
		t.Fatalf("updated line = %q, edited at %q", updatedBody, editedAt)
	}
	if _, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "working again"}); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 24)
	if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE ?`, "worker @"+one.ID+" managed by %").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 2 {
		t.Fatalf("messages after worker output = %d, want 2", messages)
	}
}

// When the manager is not seated in the worker's last-turn room, the notice falls back to the manager's seat, yet a worker message in
// the turn room still ends the reuse stretch: the next stretch creates a fresh line instead of updating the old one in place.
func TestIdleWorkerNoticeStartsAFreshLineAfterWorkerPostsInItsTurnRoom(t *testing.T) {
	t.Parallel()
	s, project, homeRoom, one, _ := wakeFixture(t)
	ctx := context.Background()
	dispatcher := turnBudgetDispatcher(t, s, project, homeRoom, one.ID)
	turnRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "turn", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, turnRoom.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, dispatcher, "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != homeRoom.ID {
		t.Fatalf("notice room = %q, want the manager's fallback seat %q", noticeRoom, homeRoom.ID)
	}
	message, err := s.InsertMessage(ctx, Message{RoomID: turnRoom.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "still working"})
	if err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 25)
	if err := s.SweepIdleWorkers(ctx, idleNow); err != nil {
		t.Fatal(err)
	}
	var messages int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE ?`, "worker @"+one.ID+" managed by %").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 2 {
		t.Fatalf("messages after the worker posted in its turn room = %d, want 2", messages)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='worker_idle' ORDER BY m.no DESC LIMIT 1`, dispatcher.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	want := "worker @" + one.ID + " managed by @" + dispatcher.ID + " idle since 10:30Z with no handoff, last message #" + strconv.Itoa(int(message.No))
	if body != want {
		t.Fatalf("fresh notice body = %q, want %q", body, want)
	}
}

// A turn that committed a handoff ended the work: no notice, however long the silence.
func TestIdleWorkerHandoffIsQuiet(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	// The handoff the turn committed: an outbox row its message points back at, carrying an outcome (the parser only keeps one on a handoff).
	outID := "out_idle_handoff"
	if _, err := s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES (?,?,0,0,?,?,'done',?,'committed',?)`, outID, turn.ID, one.ID, room.ID, "d1", "dk1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "handed off", SourceOutID: outID, Outcome: "done"}); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
}

// A handoff wake note on the turn's message counts the same: the lead got the handoff even without an outcome field.
func TestIdleWorkerHandoffWakeNoteIsQuiet(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	outID := "out_idle_handoff_note"
	if _, err := s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES (?,?,0,0,?,?,'handed off',?,'committed',?)`, outID, turn.ID, one.ID, room.ID, "d2", "dk2"); err != nil {
		t.Fatal(err)
	}
	message, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "handed off", SourceOutID: outID, OnlyTargets: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at)
		VALUES ('note_idle_handoff',?,?,?,'queued','handoff',?)`, lead.ID, message.ID, room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
}

// idleHandoff records the turn's committed handoff: an outbox row its message points back at, carrying the outcome, plus the handoff
// wake note the manager got. A partial outcome leaves the work open; done and failed end it.
func idleHandoff(t *testing.T, s *Store, worker, manager Agent, roomID, turnID, outID, outcome string) Message {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES (?,?,0,0,?,?,'report',?,'committed',?)`, outID, turnID, worker.ID, roomID, "d-"+outID, "dk-"+outID); err != nil {
		t.Fatal(err)
	}
	message, err := s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: worker.ID, Body: "report", SourceOutID: outID, Outcome: outcome, OnlyTargets: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at)
		VALUES (?,?,?,?,'queued','handoff',?)`, "note_"+outID, manager.ID, message.ID, roomID, timestamp()); err != nil {
		t.Fatal(err)
	}
	return message
}

// A partial handoff says by definition that work remains: after the normal idle window the manager gets one notice that names the
// handoff message, instead of hearing nothing as it did while any outcome counted as a clean end.
func TestIdleWorkerPartialHandoffNoticesWithTheHandoffMessage(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	handoff := idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_partial", "partial")
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z after a partial handoff #"+strconv.Itoa(int(handoff.No)))
}

// done and failed handoffs ended the work: no notice, however long the silence (the handoff wake note does not change that either).
func TestIdleWorkerDoneAndFailedHandoffsAreQuiet(t *testing.T) {
	for _, outcome := range []string{"done", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			s, _, room, one, lead := wakeFixture(t)
			idleSpawner(t, s, one, lead)
			turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
			idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_"+outcome, outcome)
			expectNoIdleNotice(t, s, one)
		})
	}
}

// idleLaterTurn records the worker's later settled normal turn, the one that becomes the sweep's anchor after the handoff turn,
// woken by the named notes: the waker agent authors each note's message, except a command_finished note, which a system line
// authors. It marks every note the turn consumed done, the way a settling turn ends its in_turn notes, so the sweep's queued-note
// guard does not hold the notice back. No reasons is a turn woken by nothing at all.
func idleLaterTurn(t *testing.T, s *Store, worker, waker Agent, sessionID, roomID string, minutesAgo int, wakeReasons ...string) Turn {
	t.Helper()
	turn := settleIdleTurn(t, s, worker, sessionID, roomID, minutesAgo)
	for _, reason := range wakeReasons {
		authorKind, authorID := "agent", waker.ID
		if reason == "command_finished" {
			authorKind, authorID = "system", "system"
		}
		// OnlyTargets is empty so the message addresses nobody: an agent-authored message with no targets of its own is a
		// broadcast, whose auto note would collide with the manual one; the addressing predicates read the note's wake reason
		// and author, never the body or the targets.
		message, err := s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: authorKind, AuthorID: authorID, Body: "check the state", OnlyTargets: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		note, err := s.InsertNote(context.Background(), Note{AgentID: worker.ID, MessageID: message.ID, RoomID: roomID, WakeReason: reason})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=? AND state IN ('queued','dispatched','in_turn')`, worker.ID); err != nil {
		t.Fatal(err)
	}
	return turn
}

// A done, failed or legacy handoff ended the work, and a later normal turn that posts nothing must not lose it: a later turn woken
// by a group tag, a broadcast, a system note or by nothing consumed no address, so the worker stays quiet for good.
func TestIdleWorkerFinishedHandoffStaysQuietThroughALaterEmptyTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome string
		woken   []string
	}{
		{"done handoff, group-woken later turn", "done", []string{"group"}},
		{"done handoff, broadcast-woken later turn", "done", []string{"broadcast"}},
		{"done handoff, later turn woken by a system note", "done", []string{"command_finished"}},
		{"done handoff, later turn woken by nothing", "done", nil},
		{"failed handoff, group-woken later turn", "failed", []string{"group"}},
		{"legacy handoff, group-woken later turn", "", []string{"group"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _, room, one, lead := wakeFixture(t)
			idleSpawner(t, s, one, lead)
			turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
			idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_finished_"+strconv.Itoa(len(tc.woken)), tc.outcome)
			idleLaterTurn(t, s, one, lead, "ses_one", room.ID, 30, tc.woken...)
			expectNoIdleNotice(t, s, one)
		})
	}
}

// A later turn that consumed a mention from another agent reopened the work a done handoff had ended. Two sweeps make the stretch
// exact: before the address the finished handoff keeps the worker quiet, after it the worker is noticed once, with the plain
// no-handoff line that names its last message (the handoff report) — not a second stretch on top of the quiet one.
func TestIdleWorkerDoneHandoffReaddressedByAMentionNotices(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	handoff := idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_readdr_done", "done")
	expectNoIdleNotice(t, s, one)
	idleLaterTurn(t, s, one, lead, "ses_one", room.ID, 30, "mention")
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff, last message #"+strconv.Itoa(int(handoff.No)))
}

// The same reopening for a legacy handoff, one with no outcome that only drew a handoff wake note.
func TestIdleWorkerLegacyHandoffReaddressedByAMentionNotices(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	handoff := idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_readdr_legacy", "")
	expectNoIdleNotice(t, s, one)
	idleLaterTurn(t, s, one, lead, "ses_one", room.ID, 30, "mention")
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff, last message #"+strconv.Itoa(int(handoff.No)))
}

// A partial handoff one turn back is still the work's state: a later empty turn does not hide it, and the notice names that
// handoff instead of saying the worker never handed off.
func TestIdleWorkerPartialHandoffSurvivesALaterEmptyTurn(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	handoff := idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_partial_later", "partial")
	idleLaterTurn(t, s, one, lead, "ses_one", room.ID, 30, "group")
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z after a partial handoff #"+strconv.Itoa(int(handoff.No)))
}

// A reopened stretch notices once, like any other: after a done handoff and a later in-person address reopen the work, a repeat
// sweep stays quiet — the reopening does not arm a second notice on top of the first.
func TestIdleWorkerReopenedHandoffNoticedOncePerStretch(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	handoff := idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_readdr_once", "done")
	expectNoIdleNotice(t, s, one)
	idleLaterTurn(t, s, one, lead, "ses_one", room.ID, 30, "mention")
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff, last message #"+strconv.Itoa(int(handoff.No)))
	if err := s.SweepIdleWorkers(context.Background(), idleNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 1 {
		t.Fatalf("idle notices after a repeat sweep over a reopened stretch = %d, want 1", got)
	}
}

// A partial handoff still waits the whole idle interval.
func TestIdleWorkerPartialHandoffKeepsQuietBeforeTheInterval(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	turn := settleIdleTurn(t, s, one, "ses_one", room.ID, 19)
	idleHandoff(t, s, one, lead, room.ID, turn.ID, "out_idle_partial_early", "partial")
	expectNoIdleNotice(t, s, one)
}

// One notice per idle stretch: a repeat sweep stays quiet, and a new turn starts a new stretch whose notice names its own partial handoff.
func TestIdleWorkerPartialHandoffNoticedOncePerStretch(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	first := settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	firstHandoff := idleHandoff(t, s, one, lead, room.ID, first.ID, "out_idle_partial_1", "partial")
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z after a partial handoff #"+strconv.Itoa(int(firstHandoff.No)))
	if err := s.SweepIdleWorkers(context.Background(), idleNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 1 {
		t.Fatalf("idle notices after a repeat sweep = %d, want 1", got)
	}
	second := settleIdleTurn(t, s, one, "ses_one", room.ID, 24)
	secondHandoff := idleHandoff(t, s, one, lead, room.ID, second.ID, "out_idle_partial_2", "partial")
	if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 2 {
		t.Fatalf("idle notices after a new partial stretch = %d, want 2", got)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='worker_idle' ORDER BY n.created_at DESC LIMIT 1`, lead.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if want := "worker @" + one.ID + " managed by @" + lead.ID + " idle since 10:31Z after a partial handoff #" + strconv.Itoa(int(secondHandoff.No)); body != want {
		t.Fatalf("second stretch notice = %q, want %q", body, want)
	}
}

// A worker with a run_command of its own queued or running is not idle: its completion will wake it.
func TestIdleWorkerWithARunningCommandIsQuiet(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('cmd_idle',?,0,'mch_wake',?,?,?,?,600,'running',?)`, one.ID, room.ProjectID, room.ID, "./...", "/tmp", timestamp()); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
}

// A worker waiting on a person (an open ask of its own) is not idle.
func TestIdleWorkerWaitingOnAPersonIsQuiet(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_idle',?,?,?,'agent',?,'question',?)`, one.ProjectID, room.ID, one.ID, one.ID, one.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
}

// A queued note in an open room is a wakeup still coming: no notice.
func TestIdleWorkerWithAQueuedNoteIsQuiet(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	// A person's unaddressed room message wakes the worker by itself: its note is the queued one.
	if _, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "one more thing"}); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND state='queued'`, one.ID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued notes for the worker = %d, want 1 (err=%v)", queued, err)
	}
	expectNoIdleNotice(t, s, one)
}

// The quiet agent states: stopped, not accepting, recovery-blocked and revoked workers give no notice.
func TestIdleWorkerQuietAgentStates(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	for _, statement := range []string{
		`UPDATE agent SET desired='stopped',observed='stopped' WHERE id='` + one.ID + `'`,
		`UPDATE agent SET desired='not_accepting' WHERE id='` + one.ID + `'`,
		`UPDATE agent SET desired='active',recovery_block=1 WHERE id='` + one.ID + `'`,
		`UPDATE agent SET recovery_block=0,revoked_at='` + idleNow.Format(timestampLayout) + `' WHERE id='` + one.ID + `'`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
		expectNoIdleNotice(t, s, one)
	}
	// Back to healthy: the same stretch still notices (none of the states fired one).
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at=NULL,observed='idle' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff")
}

// A paused project gate — the state a usage-limit pause leaves the project in, with its agents still desired active and observed
// idle — silences the sweep: no notice and no dedup event, so the same stretch notices exactly once after the gate reopens.
func TestIdleWorkerQuietWhileTheProjectGateIsPaused(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	if _, err := s.db.Exec(`UPDATE project SET gate='paused' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
	if _, err := s.db.Exec(`UPDATE project SET gate='open' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff")
}

// A paused turn room raises no notice either, and the sweep does not fall back to an open home room around the pause: the paused
// scope emits neither notice nor dedup event, and after the gate reopens the same stretch notices once, in the turn room.
func TestIdleWorkerQuietWhileItsTurnRoomIsPaused(t *testing.T) {
	t.Parallel()
	s, project, homeRoom, one, lead := wakeFixture(t)
	ctx := context.Background()
	idleSpawner(t, s, one, lead)
	turnRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "turn", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, turnRoom.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, homeRoom.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 30)
	// The state a usage-limit pause leaves a room in: the gate is paused, the worker itself is still desired active and idle.
	if _, err := s.db.Exec(`UPDATE room SET gate='paused' WHERE id=?`, turnRoom.ID); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
	if _, err := s.db.Exec(`UPDATE room SET gate='open' WHERE id=?`, turnRoom.ID); err != nil {
		t.Fatal(err)
	}
	noticeRoom := expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff")
	if noticeRoom != turnRoom.ID {
		t.Fatalf("notice room = %q, want the turn room %q", noticeRoom, turnRoom.ID)
	}
}

// A manual pause of the worker's room through scope control flips the room's gate while the worker — a member whose home room is
// elsewhere — stays desired active and idle: the sweep stays quiet for the pause and notices once after the resume.
func TestIdleWorkerQuietThroughAManualRoomPauseAndResume(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	idleSpawner(t, s, one, lead)
	// The worker's home sits in its own open room, so the room pause below gates the turn room without touching the worker's own
	// desired state: only the gate stands between the stretch and its notice, which is what this test exercises.
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "worker home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, home.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, home.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_idle_scope','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(project.ID, "usr_idle_scope") }); err != nil {
		t.Fatal(err)
	}
	state, err := s.ScopeControl(ctx, "room", room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.ControlScope("room", room.ID, "pause", "usr_idle_scope", state.Rev)
		return err
	}); err != nil {
		t.Fatalf("manual pause: %v", err)
	}
	var gate string
	if err := s.db.QueryRow(`SELECT gate FROM room WHERE id=?`, room.ID).Scan(&gate); err != nil || gate != "paused" {
		t.Fatalf("room gate after the manual pause = %q err=%v", gate, err)
	}
	expectNoIdleNotice(t, s, one)
	state, err = s.ScopeControl(ctx, "room", room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.ControlScope("room", room.ID, "resume", "usr_idle_scope", state.Rev)
		return err
	}); err != nil {
		t.Fatalf("manual resume: %v", err)
	}
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:25Z with no handoff")
}

// The fallback routing respects gates too: a manager with no seat in the worker's turn room is told in an open, ungated seat of its
// own — never in a paused one, which dispatch would not deliver from while the dedup event shelved the stretch for good. With every
// seat of the manager and of the lead gated, the notice waits; reopening the seat lets the same stretch through exactly once.
func TestIdleWorkerFallbackSkipsPausedSeats(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	turnRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "turn", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, turnRoom.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	// The lead's seat in the turn room is an automatic join; drop it, so the lead's only seat is the room this test gates.
	if err := s.RemoveMember(ctx, turnRoom.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", turnRoom.ID, 30)
	// The dispatcher's only seat and the lead's only seat sit in one room, now gated: nobody can be reached, so nothing is said.
	if _, err := s.db.Exec(`UPDATE room SET gate='paused' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
	// Reopened, the same stretch notices once, in the manager's open seat.
	if _, err := s.db.Exec(`UPDATE room SET gate='open' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	noticeRoom := expectIdleNotice(t, s, one, dispatcher, "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:25Z with no handoff")
	if noticeRoom != room.ID {
		t.Fatalf("notice room = %q, want the manager's open seat %q", noticeRoom, room.ID)
	}
}

// A worker whose room is closing gives no notice.
func TestIdleWorkerInAClosingRoomIsQuiet(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	expectNoIdleNotice(t, s, one)
}

// An agent a person spawned is not watched at all: only agents spawned by other agents are.
func TestIdleWorkerOfAPersonIsNotWatched(t *testing.T) {
	t.Parallel()
	s, _, room, one, _ := wakeFixture(t)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	expectNoIdleNotice(t, s, one)
}

// When the spawning agent cannot act any more, the notice falls through to the active project lead.
func TestIdleWorkerOfAStoppedSpawnerGoesToTheLead(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != room.ID {
		t.Fatalf("notice room = %q, want the worker's room %q", noticeRoom, room.ID)
	}
}

// An unhealthy spawner (observed lost, the schema's error state) cannot take a turn for the notice: it falls through to the
// active project lead. Healthy means not in an error state, not merely desired active.
func TestIdleWorkerOfALostSpawnerGoesToTheLead(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != room.ID {
		t.Fatalf("notice room = %q, want the worker's room %q", noticeRoom, room.ID)
	}
}

// When the spawner and every other lead are unhealthy at once, nobody can be woken with the notice: no line is written at all,
// so a fallback that merely moves the notice to a lead that cannot take a turn does not paper over the gap.
func TestIdleWorkerWithAnUnhealthySpawnerAndLeadsStaysQuiet(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	expectNoIdleNotice(t, s, one)
	// Healthy again, the same stretch notices: the quiet stretch was the exclusion, not a lost notice. The spawner query now
	// succeeds, so the notice goes back to the spawner (the dispatcher), which is the manager rule working as designed.
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id IN (?,?)`, dispatcher.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	noticeRoom := expectIdleNotice(t, s, one, dispatcher, "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != room.ID {
		t.Fatalf("notice room = %q, want the worker's room %q", noticeRoom, room.ID)
	}
}

// A spawner mid-turn (observed in_turn, or the stopping-boundary interrupting) is healthy: it still gets the notice, whose note
// queues behind its running turn.
func TestIdleWorkerOfAMidTurnSpawnerStillGetsTheNotice(t *testing.T) {
	t.Parallel()
	s, project, room, one, _ := wakeFixture(t)
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	for i, observed := range []string{"in_turn", "interrupting"} {
		if _, err := s.db.Exec(`UPDATE agent SET observed=? WHERE id=?`, observed, dispatcher.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
			t.Fatal(err)
		}
		// One new notice per stretch: the count is i+1 because earlier stretches keep their events. The stretch's idle-since
		// moves with the new turn: 10:35Z for the first (20 minutes before the pinned now), 10:30Z for the second (25 before).
		if got := idleNoticeCount(t, s, one.ID); got != i+1 {
			t.Fatalf("observed=%s idle notices=%d, want %d", observed, got, i+1)
		}
		wantSince := "10:35Z"
		if i == 1 {
			wantSince = "10:30Z"
		}
		var body string
		if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id
			WHERE n.agent_id=? AND n.wake_reason='worker_idle' ORDER BY n.created_at DESC LIMIT 1`, dispatcher.ID).Scan(&body); err != nil {
			t.Fatalf("no worker_idle note for the spawner: %v", err)
		}
		if body != "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since "+wantSince+" with no handoff" {
			t.Fatalf("notice body = %q", body)
		}
		// The next observation needs a fresh stretch: a new turn for the worker starts one.
		settleIdleTurn(t, s, one, "ses_one", room.ID, 25)
	}
}

// A manager not seated in the worker's room is told in a room its dispatch reaches: a seat of the manager's own, its home room first, then
// its oldest seat in the project. Dispatch delivers a note only to a current member of its room, so a notice stored in a room the manager
// never joined — the project home room a plain fall-back used to name — would sit unread forever while the worker_idle_notice event
// deduped the stretch. The test asserts the delivery itself: PrepareDispatch hands the worker_idle note to the manager.
func TestIdleWorkerNoticeReachesAnAbsentManagerInARoomItBelongsTo(t *testing.T) {
	t.Parallel()
	s, project, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_idle_dispatch',?,0,'fresh_with_history',?)`, dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	// A project home room exists, as it does in a real flow: the old fall-back stored the notice there, where the dispatcher has no seat
	// and no dispatch ever delivered it.
	if _, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "home", CreatedBy: "owner"}); err != nil {
		t.Fatal(err)
	}
	// The worker works in its own room, which the dispatcher never joined; the dispatcher sits in the project's first task room.
	own, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "own", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, own.ID, "agent", one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, own.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", own.ID, 20)
	noticeRoom := expectIdleNotice(t, s, one, dispatcher, "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != room.ID {
		t.Fatalf("notice room = %q, want the dispatcher's own seat %q", noticeRoom, room.ID)
	}
	idleNoteReaches(t, s, dispatcher, room.ID, "")
	// A second stretch prefers the manager's home room once the manager has one it is seated in.
	homeSeat, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "dispatch home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, homeSeat.ID, "agent", dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, homeSeat.ID, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", own.ID, 40)
	if err := s.SweepIdleWorkers(ctx, idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 2 {
		t.Fatalf("idle notices for the second stretch = %d, want 2", got)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='worker_idle' ORDER BY n.created_at DESC LIMIT 1`, dispatcher.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:15Z with no handoff" {
		t.Fatalf("second notice body = %q", body)
	}
	idleNoteReaches(t, s, dispatcher, homeSeat.ID, room.ID)
}

// idleNoteReaches prepares the manager's dispatch and asserts the worker_idle note of noticeRoom is among it, then cancels the prepared
// turn so the note stays queued for whoever dispatches next. afterRoom is the room a previous dispatch delivered, when an older note's
// room would otherwise be picked first.
func idleNoteReaches(t *testing.T, s *Store, manager Agent, noticeRoom, afterRoom string) {
	t.Helper()
	delivery, ready, err := s.PrepareDispatch(context.Background(), manager.ID, afterRoom)
	if err != nil || !ready {
		t.Fatalf("dispatch for %s: ready=%t err=%v", manager.ID, ready, err)
	}
	reached := false
	for _, note := range delivery.Notes {
		if note.RoomID == noticeRoom && strings.Contains(note.Body, "idle since") {
			reached = true
		}
	}
	if err := s.CancelPreparedDispatch(context.Background(), delivery.TurnID); err != nil {
		t.Fatal(err)
	}
	if !reached {
		t.Fatalf("the dispatch of %s carries no idle notice for room %s: %+v", manager.ID, noticeRoom, delivery.Notes)
	}
}

// A custom role a lead spawned is watched too: what matters is being spawned by an agent, not the role key.
func TestIdleWorkerWatchesCustomRoles(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_integrator','integrator','Integrator','integrate','integrator')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET role_id='role_integrator',created_by=?,assigner_agent_id=? WHERE id=?`, lead.ID, lead.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, one, "ses_one", room.ID, 20)
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:35Z with no handoff")
}

// A lead is never watched, and neither is a flow's coordinator: in the leader-dispatcher flow a dispatcher a leader spawned is quiet.
func TestIdleWorkerSkipsLeadsAndCoordinators(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	dispatcher := turnBudgetDispatcher(t, s, project, room, one.ID)
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_dispatchtb',?,0,'fresh_with_history',?)`, dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	// The dispatcher: spawned by the lead (an agent), not a lead, but the flow's coordinator.
	if _, err := s.db.Exec(`UPDATE agent SET created_by=? WHERE id=?`, lead.ID, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, dispatcher, "ses_dispatchtb", room.ID, 30)
	// The lead itself: spawned by nobody (created_by stays a person), and a lead anyway.
	settleIdleTurn(t, s, lead, "ses_lead", room.ID, 30)
	// The worker, spawned by the dispatcher: watched, and the only notice of the sweep.
	settleIdleTurn(t, s, one, "ses_one", room.ID, 30)
	// The worker, spawned by the dispatcher: watched, and the only notice of the sweep.
	if err := s.SweepIdleWorkers(context.Background(), idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, dispatcher.ID); got != 0 {
		t.Fatalf("the flow coordinator was noticed %d times", got)
	}
	if got := idleNoticeCount(t, s, lead.ID); got != 0 {
		t.Fatalf("the lead was noticed %d times", got)
	}
	if got := idleNoticeCount(t, s, one.ID); got != 1 {
		t.Fatalf("idle notices for the worker = %d, want 1", got)
	}
}

// A project can move its interval; the sweep follows it.
func TestIdleWorkerIntervalSettingIsHonored(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	idleSpawner(t, s, one, lead)
	settleIdleTurn(t, s, one, "ses_one", room.ID, 45)
	five := 5
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_idle','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_idle','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectRecoverySettings(context.Background(), project.ID, "usr_idle", ProjectSettingsUpdate{WorkerIdleNoticeMinutes: &five}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.GetProjectRecoverySettings(context.Background(), project.ID, "usr_idle")
	if err != nil {
		t.Fatal(err)
	}
	if settings.WorkerIdleNoticeMinutes != 5 {
		t.Fatalf("worker_idle_notice_minutes = %d, want 5", settings.WorkerIdleNoticeMinutes)
	}
	expectIdleNotice(t, s, one, lead, "worker @"+one.ID+" managed by @"+lead.ID+" idle since 10:10Z with no handoff")
	// Out-of-range updates are refused.
	zero := 0
	if _, err := s.SetProjectRecoverySettings(context.Background(), project.ID, "usr_idle", ProjectSettingsUpdate{WorkerIdleNoticeMinutes: &zero}); err == nil {
		t.Fatal("zero minutes was accepted")
	}
}
