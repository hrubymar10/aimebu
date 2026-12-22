package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stallFixture struct {
	s          *Store
	path       string
	project    Project
	room       Room
	dispatcher Agent
	lead       Agent
	workers    []Agent
}

func newStallFixture(t *testing.T) *stallFixture {
	t.Helper()
	s, path := testStore(t, Options{})
	project, room, _ := fixture(t, s)
	ctx := context.Background()
	for _, statement := range []string{
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_test','worker','Worker','body','worker')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_stall_lead','stall-lead','Lead','body','leader',1,1)`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_stall_disp','stall-dispatcher','Dispatcher','body','dispatcher',0,1)`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_test','host','hash',1,1,'` + timestamp() + `')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path)
		VALUES ('chk_test',?,'mch_test',?)`, project.ID, filepath.Join(project.Folder, "checkout")); err != nil {
		t.Fatal(err)
	}
	mk := func(slug, roleID, hash string) Agent {
		t.Helper()
		agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: project.ID, RoleID: roleID, Tool: "codex",
			Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test",
			KeyHash: hash, CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	f := &stallFixture{s: s, path: path, project: project, room: room}
	f.dispatcher = mk("stall-dispatcher", "role_stall_disp", "hash-stall-dispatcher")
	f.lead = mk("stall-lead", "role_stall_lead", "hash-stall-lead")
	for i := 1; i <= 4; i++ {
		worker := mk(fmt.Sprintf("stall-w%d", i), "role_test", fmt.Sprintf("hash-stall-w%d", i))
		if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, f.dispatcher.ID, worker.ID); err != nil {
			t.Fatal(err)
		}
		f.workers = append(f.workers, worker)
	}
	return f
}

func (f *stallFixture) assignment(t *testing.T, body string, expected []string, replyTo string) Message {
	return f.assignmentIn(t, f.room.ID, body, expected, replyTo)
}

func (f *stallFixture) assignmentIn(t *testing.T, roomID, body string, expected []string, replyTo string) Message {
	t.Helper()
	m, err := f.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: body, ReplyTo: replyTo})
	if err != nil {
		t.Fatal(err)
	}
	if len(expected) > 0 {
		data, _ := json.Marshal(expected)
		if _, err := f.s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at)
			VALUES (?,?,?,?,?,?)`, m.ID, f.project.ID, roomID, f.dispatcher.ID, string(data), timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func (f *stallFixture) reply(t *testing.T, worker Agent, assignment Message, body string) Message {
	t.Helper()
	roomID := assignment.RoomID
	if roomID == "" {
		roomID = f.room.ID
	}
	m, err := f.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: worker.ID, Body: body, ReplyTo: assignment.ID, Outcome: "done"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *stallFixture) plainReply(t *testing.T, worker Agent, assignment Message, body string) Message {
	t.Helper()
	roomID := assignment.RoomID
	if roomID == "" {
		roomID = f.room.ID
	}
	m, err := f.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: worker.ID, Body: body, ReplyTo: assignment.ID})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *stallFixture) dispatcherMessage(t *testing.T, roomID, body string, replyTo, outcome string) Message {
	t.Helper()
	m, err := f.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: body, ReplyTo: replyTo, Outcome: outcome, Handoff: outcome != ""})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// dispatcherTurnMessage commits a dispatcher message whose originating turn was woken by wokenBy's note for the
// dispatcher, with an explicit reply_to and outcome when given: the assignment-specific causal link the sweep and the
// commit path require for an advance.
func (f *stallFixture) dispatcherTurnMessage(t *testing.T, roomID, body, outcome string, wokenBy Message, replyTo string) Message {
	return f.agentTurnMessage(t, f.dispatcher, roomID, body, outcome, replyTo, wokenBy)
}

// agentTurnMessage commits a message whose originating turn was woken by each woken-by message's note for the agent,
// with an explicit reply_to and outcome when given: the assignment-specific causal link the sweep and the commit path
// require for an advance. Several woken-by messages model one turn that consumed batched notes.
func (f *stallFixture) agentTurnMessage(t *testing.T, agent Agent, roomID, body, outcome, replyTo string, wokenBy ...Message) Message {
	t.Helper()
	ctx := context.Background()
	var notes []Note
	for _, woken := range wokenBy {
		note, err := f.s.NoteForAgentMessage(ctx, agent.ID, woken.ID)
		if err != nil {
			t.Fatal(err)
		}
		notes = append(notes, note)
	}
	var gen int
	if err := f.s.db.QueryRow(`SELECT COALESCE(MAX(generation),-1)+1 FROM session WHERE agent_id=?`, agent.ID).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	sessionID, err := newID("ses")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,?,'fresh_with_history',?)`, sessionID, agent.ID, gen, timestamp()); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: sessionID, Generation: gen, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		if _, err := f.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			t.Fatal(err)
		}
	}
	outID, err := newID("out")
	if err != nil {
		t.Fatal(err)
	}
	var replyToAny any
	if replyTo != "" {
		replyToAny = replyTo
	}
	if _, err := f.s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,reply_to,digest,state,dedupe_key)
		VALUES (?,?,0,0,?,?,?,?,'d','committed',?)`, outID, turn.ID, agent.ID, roomID, body, replyToAny, outID); err != nil {
		t.Fatal(err)
	}
	m, err := f.s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "agent", AuthorID: agent.ID, Body: body, ReplyTo: replyTo, Outcome: outcome, Handoff: outcome != "", SourceOutID: outID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	return m
}

// workerTurnMessage commits a worker's mention-only message (no reply_to) whose originating turn consumed each
// woken-by message's note for the worker: the responder side of the stall linkage rules.
func (f *stallFixture) workerTurnMessage(t *testing.T, agent Agent, roomID, body string, wokenBy ...Message) Message {
	return f.agentTurnMessage(t, agent, roomID, body, "done", "", wokenBy...)
}

func (f *stallFixture) events(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=?`, dispatcherStallEventKind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *stallFixture) settleDispatcher(t *testing.T) {
	t.Helper()
	if _, err := f.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=? AND state IN ('queued','dispatched','in_turn','unknown')`, f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
}

func (f *stallFixture) sweep(t *testing.T) {
	t.Helper()
	f.settleDispatcher(t)
	if err := f.s.SweepDispatcherStalls(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (f *stallFixture) expectNotice(t *testing.T) (Message, Note) {
	t.Helper()
	if got := f.events(t); got != 1 {
		t.Fatalf("dispatcher stall events = %d, want 1", got)
	}
	var message Message
	var note Note
	if err := f.s.db.QueryRow(`SELECT n.id,n.agent_id,n.message_id,n.room_id,n.wake_reason,m.body
		FROM note n JOIN message m ON m.id=n.message_id WHERE n.wake_reason=? AND n.agent_id=?`, dispatcherStallWakeReason, f.lead.ID).
		Scan(&note.ID, &note.AgentID, &note.MessageID, &note.RoomID, &note.WakeReason, &message.Body); err != nil {
		t.Fatalf("no dispatcher_stall note for lead: %v", err)
	}
	message.ID, message.RoomID = note.MessageID, note.RoomID
	return message, note
}

func (f *stallFixture) expectNoNotice(t *testing.T) {
	t.Helper()
	if got := f.events(t); got != 0 {
		t.Fatalf("dispatcher stall events = %d, want 0", got)
	}
}

func TestDispatcherStallFourRepliesThenSilenceAndReactions(t *testing.T) {
	f := newStallFixture(t)
	expected := []string{f.workers[0].ID, f.workers[1].ID, f.workers[2].ID, f.workers[3].ID}
	// Historical mentions with no persisted round never alert.
	f.dispatcherMessage(t, f.room.ID, "@stall-lead a historical status", "", "")
	assignment := f.assignment(t, "@stall-w1 @stall-w2 @stall-w3 @stall-w4 review the patch", expected, "")
	var replies []Message
	for i, worker := range f.workers {
		replies = append(replies, f.reply(t, worker, assignment, fmt.Sprintf("review %d done", i+1)))
		if i < 3 {
			f.sweep(t)
			f.expectNoNotice(t)
		}
	}
	// A reaction-only turn on the last reply is no advance: no dispatcher message exists and the round is still owed action.
	if _, err := f.s.db.Exec(`INSERT INTO reaction(message_id,member_kind,member_id,emoji,created_at) VALUES (?,?,?,?,?)`,
		replies[3].ID, "agent", f.dispatcher.ID, "👍", timestamp()); err != nil {
		t.Fatal(err)
	}
	// The dispatcher has an empty settled turn (zero messages) after the replies; it does not clear or satisfy the round.
	session := "ses_stall_dispatch_empty"
	if _, err := f.s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, session, f.dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(context.Background(), Turn{AgentID: f.dispatcher.ID, SessionID: session, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	message, note := f.expectNotice(t)
	if note.RoomID != f.room.ID {
		t.Fatalf("notice room = %s, want assignment room %s", note.RoomID, f.room.ID)
	}
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", assignment.No)) || !strings.Contains(message.Body, f.dispatcher.ID) || !strings.Contains(message.Body, f.workers[0].ID) {
		t.Fatalf("notice body lacks safe assignment/dispatcher/responder references: %q", message.Body)
	}
	for _, r := range replies {
		if !strings.Contains(message.Body, fmt.Sprintf("#%d", r.No)) {
			t.Fatalf("notice body lacks reply #%d: %q", r.No, message.Body)
		}
	}
	// Exactly once: repeated sweeps and a restart after the durable event say nothing again.
	f.sweep(t)
	f.sweep(t)
	if got := f.events(t); got != 1 {
		t.Fatalf("events after repeated sweeps = %d, want 1", got)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background(), f.path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.SweepDispatcherStalls(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := reopened.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=?`, dispatcherStallEventKind).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events after restart = %d, %v; want 1", events, err)
	}
}

func TestDispatcherStallIncompleteDuplicateAndNonReplyEvidence(t *testing.T) {
	f := newStallFixture(t)
	assignment := f.assignment(t, "@stall-w1 @stall-w2 report", []string{f.workers[0].ID, f.workers[1].ID}, "")
	first := f.reply(t, f.workers[0], assignment, "first")
	duplicate := f.reply(t, f.workers[0], assignment, "again")
	f.sweep(t)
	f.expectNoNotice(t)

	// Thread root alone, a reaction, a held outbox row and an unrelated reply do not count for w2.
	side, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[2].ID, Body: "side conversation"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[1].ID, Body: "reply in the thread", ReplyTo: side.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO reaction(message_id,member_kind,member_id,emoji,created_at) VALUES (?,?,?,?,?)`,
		assignment.ID, "agent", f.workers[1].ID, "👍", timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,reply_to,thread_root,digest,state,dedupe_key)
		SELECT 'out_held_stall',id,0,0,?,?,?,?,?,'d','held','held_stall' FROM turn WHERE agent_id=? LIMIT 1`,
		f.workers[1].ID, f.room.ID, "held reply", assignment.ID, assignment.ID, f.workers[1].ID); err != nil {
		t.Fatal(err)
	}
	// A message with thread_root equal to the assignment but reply_to pointing at a non-assignment is not a reply to it.
	if _, err := f.s.db.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,reply_to,thread_root,targets_json,created_at)
		VALUES ('msg_thread_only',(SELECT COALESCE(MAX(seq),0)+1 FROM message),?,'agent',?,?,?,?, '{}',?)`,
		f.room.ID, f.workers[1].ID, "thread root only", side.ID, assignment.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	f.expectNoNotice(t)

	second := f.reply(t, f.workers[1], assignment, "second")
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", first.No)) || strings.Contains(message.Body, fmt.Sprintf("#%d", duplicate.No)) {
		t.Fatalf("notice should reference first reply #%d once and not duplicate #%d: %q", first.No, duplicate.No, message.Body)
	}
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", second.No)) {
		t.Fatalf("notice lacks second responder reply #%d: %q", second.No, message.Body)
	}
}

func TestDispatcherStallMentionOnlyVote(t *testing.T) {
	f := newStallFixture(t)
	ctx := context.Background()
	assignment := f.assignment(t, "@stall-w1 vote please", []string{f.workers[0].ID}, "")
	note, err := f.s.NoteForAgentMessage(ctx, f.workers[0].ID, assignment.ID)
	if err != nil {
		t.Fatal(err)
	}
	session := "ses_stall_w1_vote"
	if _, err := f.s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, session, f.workers[0].ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.workers[0].ID, SessionID: session, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	outID, err := newID("out")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES (?,?,0,0,?,?,?,'d','committed','stall_mention_vote')`, outID, turn.ID, f.workers[0].ID, f.room.ID, "vote yes"); err != nil {
		t.Fatal(err)
	}
	vote, err := f.s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[0].ID, Body: "@stall-dispatcher vote yes", Outcome: "done", SourceOutID: outID})
	if err != nil {
		t.Fatal(err)
	}
	// A message in the same wake turn that does not target the dispatcher is not a vote.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[0].ID, Body: "@stall-w2 chatter"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", vote.No)) {
		t.Fatalf("mention-only vote #%d not referenced: %q", vote.No, message.Body)
	}
}

func TestDispatcherStallOverlappingSupersessionAndIndependentRounds(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 @stall-w2 round A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	b := f.assignment(t, "@stall-w3 round B", []string{f.workers[2].ID}, "")
	// A reply to B does not satisfy A's expectation for w1/w2.
	f.reply(t, f.workers[2], b, "B done")
	f.reply(t, f.workers[0], a, "A partial")
	f.sweep(t)
	// B is complete, but A — another incomplete declared round by the same
	// dispatcher in the same room — records a wait, so B alerts nothing.
	f.sweep(t)
	f.expectNoNotice(t)
	// An unrelated dispatcher message after B's completion cancels B, and once
	// w2 completes A the wait has cleared, so A alerts.
	f.dispatcherMessage(t, f.room.ID, "ordinary status note without a link", "", "")
	f.reply(t, f.workers[1], a, "A rest done")
	f.sweep(t)
	if got := f.events(t); got != 1 {
		t.Fatalf("events after A complete = %d, want 1 (A alerts; B was canceled by the note)", got)
	}
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", a.No)) {
		t.Fatalf("the alert is not for assignment #%d: %q", a.No, message.Body)
	}
	var bCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, b.ID).Scan(&bCanceled); err != nil || bCanceled == "" {
		t.Fatalf("B canceled_at=%q err=%v; the unrelated same-room message ends the completed round", bCanceled, err)
	}

	// A linked successor assignment posted before the older round completes
	// supersedes it once its last responder completes, and never alerts it.
	c := f.assignment(t, "@stall-w1 @stall-w2 round C", []string{f.workers[0].ID, f.workers[1].ID}, "")
	f.reply(t, f.workers[0], c, "C partial")
	next := f.assignment(t, "@stall-w3 @stall-w4 round D", []string{f.workers[2].ID, f.workers[3].ID}, c.ID)
	f.reply(t, f.workers[1], c, "C late reply must not alert the superseded round")
	f.reply(t, f.workers[2], next, "D partial")
	f.reply(t, f.workers[3], next, "D done")
	f.sweep(t)
	if got := f.events(t); got != 2 {
		t.Fatalf("events after superseding round D = %d, want 2 (A/D; C superseded)", got)
	}
	var superseded string
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, c.ID).Scan(&superseded); err != nil || superseded == "" {
		t.Fatalf("C superseded_at=%q err=%v", superseded, err)
	}
	var cEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.assignment_message_id')=?`, dispatcherStallEventKind, c.ID).Scan(&cEvents); err != nil || cEvents != 0 {
		t.Fatalf("superseded C events=%d err=%v", cEvents, err)
	}
	// The alert for D names its own round, not C.
	var dBody string
	if err := f.s.db.QueryRow(`SELECT body FROM message WHERE author_kind='system' ORDER BY created_at DESC LIMIT 1`).Scan(&dBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dBody, fmt.Sprintf("#%d", next.No)) {
		t.Fatalf("D alert lacks D assignment #%d: %q", next.No, dBody)
	}
}

func TestDispatcherStallLinkedAdvancesAndAckEndsCompletedRound(t *testing.T) {
	f := newStallFixture(t)
	// A bare dispatcher acknowledgement after every expected responder has
	// completed ends the round like any later same-room message: the round is
	// canceled and never alerts, even though the ack advanced nothing.
	a := f.assignment(t, "@stall-w1 @stall-w2 task A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	f.reply(t, f.workers[1], a, "A done")
	ack := f.dispatcherMessage(t, f.room.ID, "ack, picking this up", a.ID, "")
	_ = ack
	f.sweep(t)
	f.expectNoNotice(t)
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("ack after completion canceled_at=%q err=%v", aCanceled, err)
	}

	// A handoff outcome replying to a round reply is causally linked and cancels the round.
	b := f.assignment(t, "@stall-w1 task B", []string{f.workers[0].ID}, "")
	bReply := f.reply(t, f.workers[0], b, "B done")
	f.dispatcherMessage(t, f.room.ID, "handing B off", bReply.ID, "done")
	f.sweep(t)
	var bCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, b.ID).Scan(&bCanceled); err != nil || bCanceled == "" {
		t.Fatalf("linked handoff canceled_at=%q err=%v", bCanceled, err)
	}

	// A handoff whose originating turn was woken by a round reply is linked too.
	c := f.assignment(t, "@stall-w1 task C", []string{f.workers[0].ID}, "")
	cReply := f.reply(t, f.workers[0], c, "@stall-dispatcher C done")
	f.dispatcherTurnMessage(t, f.room.ID, "handing C off after the report", "done", cReply, "")
	f.sweep(t)
	var cCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, c.ID).Scan(&cCanceled); err != nil || cCanceled == "" {
		t.Fatalf("turn-linked handoff canceled_at=%q err=%v", cCanceled, err)
	}

	// A report/escalation to the lead in another room cancels the round when its turn was woken by the round.
	other, err := f.s.CreateRoom(context.Background(), Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "other room", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), other.ID, "agent", f.lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), other.ID, "agent", f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	d := f.assignment(t, "@stall-w1 task D", []string{f.workers[0].ID}, "")
	dReply := f.reply(t, f.workers[0], d, "@stall-dispatcher D done")
	f.dispatcherTurnMessage(t, other.ID, "@stall-lead task D is complete; please review", "", dReply, "")
	f.sweep(t)
	var dCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, d.ID).Scan(&dCanceled); err != nil || dCanceled == "" {
		t.Fatalf("turn-linked cross-room report canceled_at=%q err=%v", dCanceled, err)
	}
	var events int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=?`, dispatcherStallEventKind).Scan(&events); err != nil || events != 0 {
		t.Fatalf("events for linked advances = %d, %v; want 0 (the ack and the linked messages end every round before a sweep can alert it)", events, err)
	}
}

func TestDispatcherStallUnlinkedHandoffsEndSameRoomAndLeaveCrossRoom(t *testing.T) {
	f := newStallFixture(t)
	rounds := func(name string) Message {
		t.Helper()
		a := f.assignment(t, "@stall-w1 "+name, []string{f.workers[0].ID}, "")
		f.reply(t, f.workers[0], a, name+" done")
		return a
	}
	// A same-room handoff posted after the round completed ends it like any
	// later same-room message: canceled, never alerted, however unlinked.
	a := rounds("unlinked handoff")
	f.dispatcherMessage(t, f.room.ID, "handing other work off", "", "done")
	f.sweep(t)
	f.expectNoNotice(t) // the unlinked same-room handoff ends the completed round
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("unlinked same-room handoff canceled_at=%q err=%v", aCanceled, err)
	}
	// The commit path is held to the same rule: an unlinked committed handoff
	// in the round room ends a completed round.
	b := rounds("unlinked committed handoff")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handoff note for other work","handoff":true}]}`, f.room.ID)
	if receipt, _ := f.commitAnswer(t, f.dispatcher, raw); receipt.Result != "committed" {
		t.Fatalf("unlinked committed handoff receipt=%+v", receipt)
	}
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after unlinked committed handoff = %d, want 0", got)
	}
	var bCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, b.ID).Scan(&bCanceled); err != nil || bCanceled == "" {
		t.Fatalf("unlinked committed handoff canceled_at=%q err=%v", bCanceled, err)
	}
	// A cross-room handoff or lead report woken by something other than the round leaves it open.
	other, err := f.s.CreateRoom(context.Background(), Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "other room 2", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), other.ID, "agent", f.lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), other.ID, "agent", f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	c := rounds("unlinked cross-room report")
	distraction, err := f.s.InsertMessage(context.Background(), Message{RoomID: other.ID, AuthorKind: "agent", AuthorID: f.lead.ID, Body: "@stall-dispatcher unrelated request in the other room"})
	if err != nil {
		t.Fatal(err)
	}
	f.dispatcherTurnMessage(t, other.ID, "@stall-lead unrelated progress report", "", distraction, "")
	f.dispatcherMessage(t, other.ID, "unrelated handoff", "", "done")
	f.sweep(t)
	if got := f.events(t); got != 1 {
		t.Fatalf("events after unlinked cross-room report and handoff = %d, want 1", got)
	}
	var cCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, c.ID).Scan(&cCanceled); err != nil || cCanceled != "" {
		t.Fatalf("unlinked cross-room report canceled_at=%q err=%v", cCanceled, err)
	}
}

func TestDispatcherStallDurableWaitsAndUnrelatedAttention(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 run the command", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "reply")
	// Queued/running command job is a durable wait.
	if _, err := f.s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('job_stall_1',?,0,'mch_test',?,?,'test','sleep 1','/tmp',60,'running',?)`, f.dispatcher.ID, f.project.ID, f.room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	f.expectNoNotice(t)
	if _, err := f.s.db.Exec(`UPDATE command_job SET state='done' WHERE id='job_stall_1'`); err != nil {
		t.Fatal(err)
	}
	// The ask and the card live in another room: a later same-room dispatcher
	// message would end the completed round before the waits clear (the plan's
	// same-room end), and these checks are about waits and attention, not the
	// round's room.
	other, err := f.s.CreateRoom(context.Background(), Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "waits room", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), other.ID, "agent", f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	// Blocking ask inbox item is another durable wait, after wake it alerts.
	ask, err := f.s.InsertMessage(context.Background(), Message{RoomID: other.ID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: "Need a decision"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE message SET ask_json=? WHERE id=?`, `{"kind":"question","text":"Which?","options":["A","B"],"free_text":false}`, ask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,requester_kind,requester_id,kind,options_json,state,rev,created_at)
		VALUES ('inbox_stall_ask',?,?,?,'agent',?,'question','["A","B"]','open',0,?)`, f.project.ID, other.ID, ask.ID, f.dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	f.expectNoNotice(t)
	// An unrelated attention card (a needs_attention message from dispatcher) and a nonblocking item do not suppress.
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: other.ID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: "FYI not blocking", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE inbox_item SET state='resolved' WHERE id='inbox_stall_ask'`); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	_, _ = f.expectNotice(t)
}

func TestDispatcherStallQuietGatesStoppedAndInaccessibleLeadRetry(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 work", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "done")

	// Stopped/paused/gated/closed states stay quiet.
	checks := []struct {
		name string
		on   string
		off  string
	}{
		{"dispatcher not accepting", `UPDATE agent SET desired='not_accepting' WHERE id='` + f.dispatcher.ID + `'`, `UPDATE agent SET desired='active' WHERE id='` + f.dispatcher.ID + `'`},
		{"dispatcher stopped", `UPDATE agent SET desired='stopped',observed='stopped' WHERE id='` + f.dispatcher.ID + `'`, `UPDATE agent SET desired='active',observed='idle' WHERE id='` + f.dispatcher.ID + `'`},
		{"dispatcher in turn", `UPDATE agent SET observed='in_turn' WHERE id='` + f.dispatcher.ID + `'`, `UPDATE agent SET observed='idle' WHERE id='` + f.dispatcher.ID + `'`},
		{"dispatcher recovery blocked", `UPDATE agent SET recovery_block=1 WHERE id='` + f.dispatcher.ID + `'`, `UPDATE agent SET recovery_block=0 WHERE id='` + f.dispatcher.ID + `'`},
		{"dispatcher revoked", `UPDATE agent SET revoked_at='` + timestamp() + `' WHERE id='` + f.dispatcher.ID + `'`, `UPDATE agent SET revoked_at=NULL WHERE id='` + f.dispatcher.ID + `'`},
		{"room gated", `UPDATE room SET gate='paused' WHERE id='` + f.room.ID + `'`, `UPDATE room SET gate='open' WHERE id='` + f.room.ID + `'`},
		{"room control paused", `UPDATE room SET control_desired='paused' WHERE id='` + f.room.ID + `'`, `UPDATE room SET control_desired='active' WHERE id='` + f.room.ID + `'`},
		{"project gated", `UPDATE project SET gate='paused' WHERE id='` + f.project.ID + `'`, `UPDATE project SET gate='open' WHERE id='` + f.project.ID + `'`},
		{"project archived", `UPDATE project SET archived_at='` + timestamp() + `' WHERE id='` + f.project.ID + `'`, `UPDATE project SET archived_at=NULL WHERE id='` + f.project.ID + `'`},
	}
	for _, check := range checks {
		if _, err := f.s.db.Exec(check.on); err != nil {
			t.Fatalf("%s: %v", check.name, err)
		}
		f.sweep(t)
		if got := f.events(t); got != 0 {
			t.Fatalf("%s: events=%d, want 0", check.name, got)
		}
		if _, err := f.s.db.Exec(check.off); err != nil {
			t.Fatalf("%s restore: %v", check.name, err)
		}
	}
	// No accessible lead now: no alert, no recorded delivery; restore lead and the next sweep delivers.
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.lead.ID); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	f.expectNoNotice(t)
	var alerted string
	if err := f.s.db.QueryRow(`SELECT COALESCE(alerted_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&alerted); err != nil || alerted != "" {
		t.Fatalf("alerted_at with inaccessible lead = %q, %v; want empty", alerted, err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, f.lead.ID); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	_, _ = f.expectNotice(t)
}

func TestDispatcherStallConcurrentSweepsAlertOnce(t *testing.T) {
	f := newStallFixture(t)
	// Posted before any of their replies (a same-room reassignment posted after every expected reply supersedes the
	// older round), then answered, so the four rounds stay independent and all four alert.
	var assignments []Message
	for i := 0; i < 4; i++ {
		assignments = append(assignments, f.assignment(t, fmt.Sprintf("@stall-w%d independent work", i+1), []string{f.workers[i].ID}, ""))
	}
	for i, a := range assignments {
		f.reply(t, f.workers[i], a, "done")
	}
	f.settleDispatcher(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- f.s.SweepDispatcherStalls(context.Background(), time.Now())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var events, notes int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=?`, dispatcherStallEventKind).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason=?`, dispatcherStallWakeReason).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if events != 4 || notes != 4 {
		t.Fatalf("events=%d notes=%d, want 4 and 4", events, notes)
	}
}

func TestDispatcherStallIgnoresSchedulesAndNonBlockingCards(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 work", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "done")
	if _, err := f.s.db.Exec(`INSERT INTO schedule(id,project_id,room_id,creator_kind,creator_id,target_lead,body,kind,timezone,next_run_at,created_at,updated_at)
		VALUES ('sch_stall_1',?,?,'user','usr_test',1,'unrelated reminder','once','UTC',?,?,?)`, f.project.ID, f.room.ID, timestamp(), timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	// Non-blocking attention card addressed to the dispatcher cannot suppress the round.
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.lead.ID, Body: "@stall-dispatcher nonblocking FYI", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	_, _ = f.expectNotice(t)
}

func (f *stallFixture) commitAnswer(t *testing.T, agent Agent, raw string) (AnswerReceipt, Turn) {
	return f.commitAnswerWithNotes(t, agent, raw, nil)
}

// commitAnswerWithNotes commits raw through the real answer path on a turn that consumed each woken-by message's note
// for the agent, so the commit path sees the same batched-note turns the sweep re-derives.
func (f *stallFixture) commitAnswerWithNotes(t *testing.T, agent Agent, raw string, wokenBy []Message) (AnswerReceipt, Turn) {
	t.Helper()
	ctx := context.Background()
	var gen int
	if err := f.s.db.QueryRow(`SELECT COALESCE(MAX(generation),-1)+1 FROM session WHERE agent_id=?`, agent.ID).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	sessionID, err := newID("ses")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,?,'fresh_with_history',?)`, sessionID, agent.ID, gen, timestamp()); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: sessionID, Generation: gen, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	for _, woken := range wokenBy {
		note, err := f.s.NoteForAgentMessage(ctx, agent.ID, woken.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			t.Fatal(err)
		}
	}
	receipt, err := applyCandidate(t, f.s, turn, agent.ID, 0, raw)
	if err != nil {
		t.Fatalf("ApplyAnswer: %v", err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	return receipt, turn
}

func TestDispatcherExpectsRepliesValidationAndAtomicPersistence(t *testing.T) {
	f := newStallFixture(t)
	raw := func(body string, expects ...string) string {
		data, _ := json.Marshal(map[string]any{"messages": []map[string]any{{"room": f.room.ID, "body": body, "expects_replies": expects}}})
		return string(data)
	}
	validRaw := raw("@stall-w1 @stall-w2 review this", f.workers[0].ID, f.workers[1].ID)
	receipt, _ := f.commitAnswer(t, f.dispatcher, validRaw)
	if receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("valid assignment receipt=%+v, want committed", receipt)
	}
	assignmentID := receipt.MessageIDs[0]
	var expectedJSON string
	var rounds int
	if err := f.s.db.QueryRow(`SELECT COUNT(*),COALESCE(MAX(expected_json),'') FROM dispatcher_round`).Scan(&rounds, &expectedJSON); err != nil {
		t.Fatal(err)
	}
	var expected []string
	if rounds != 1 || json.Unmarshal([]byte(expectedJSON), &expected) != nil || len(expected) != 2 || expected[0] != f.workers[0].ID || expected[1] != f.workers[1].ID {
		t.Fatalf("rounds=%d expected=%v json=%s", rounds, expected, expectedJSON)
	}
	var storedKey string
	if err := f.s.db.QueryRow(`SELECT assignment_message_id FROM dispatcher_round`).Scan(&storedKey); err != nil || storedKey != assignmentID {
		t.Fatalf("round key=%q err=%v, want assignment message ID %s", storedKey, err, assignmentID)
	}
	// An ordinary dispatcher mention creates no round.
	receipt, _ = f.commitAnswer(t, f.dispatcher, raw("@stall-w1 status only"))
	if receipt.Result != "committed" {
		t.Fatalf("ordinary dispatcher message receipt=%+v", receipt)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&rounds); err != nil || rounds != 1 {
		t.Fatalf("ordinary mention created rounds=%d err=%v", rounds, err)
	}

	// Invalid declarations are rejected and leave no message or round behind.
	outsider, err := f.s.CreateAgent(context.Background(), Agent{Slug: "stall-outsider", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-stall-outsider", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, outsider.ID); err != nil {
		t.Fatal(err)
	}
	rejects := []struct{ name, raw string }{
		{"non-dispatcher", raw("@stall-w1 do it", f.workers[0].ID)},
		{"duplicate recipient", raw("@stall-w1 do it", f.workers[0].ID, f.workers[0].ID)},
		{"self", raw("@stall-dispatcher do it", f.dispatcher.ID)},
		{"non-member outsider", raw("@stall-outsider do it", outsider.ID)},
		{"not addressed", raw("do it with no mention", f.workers[0].ID)},
		{"malformed id", raw("@stall-w1 do it", " "+f.workers[0].ID)},
	}
	for _, tc := range rejects {
		agent := f.dispatcher
		if tc.name == "non-dispatcher" {
			agent = f.workers[0]
		}
		beforeMessages, beforeRounds := 0, 0
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='agent'`).Scan(&beforeMessages); err != nil {
			t.Fatal(err)
		}
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&beforeRounds); err != nil {
			t.Fatal(err)
		}
		receipt, _ := f.commitAnswer(t, agent, tc.raw)
		if receipt.Result == "committed" {
			t.Fatalf("%s: receipt=%+v committed", tc.name, receipt)
		}
		var afterMessages, afterRounds int
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='agent'`).Scan(&afterMessages); err != nil {
			t.Fatal(err)
		}
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&afterRounds); err != nil {
			t.Fatal(err)
		}
		if afterRounds != beforeRounds || afterMessages != beforeMessages {
			t.Fatalf("%s: rejected answer changed messages %d->%d or rounds %d->%d", tc.name, beforeMessages, afterMessages, beforeRounds, afterRounds)
		}
	}
	// Stopped recipient is rejected.
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.workers[2].ID); err != nil {
		t.Fatal(err)
	}
	receipt, _ = f.commitAnswer(t, f.dispatcher, raw("@stall-w3 work", f.workers[2].ID))
	if receipt.Result == "committed" {
		t.Fatalf("stopped recipient was committed: %+v", receipt)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, f.workers[2].ID); err != nil {
		t.Fatal(err)
	}
	// A multi-message answer with one invalid declaration is atomic: no message and no round is kept.
	multi := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@stall-w1 valid first","expects_replies":[%q]},{"room":%q,"body":"@stall-outsider invalid second","expects_replies":[%q]}]}`,
		f.room.ID, f.workers[0].ID, f.room.ID, outsider.ID)
	beforeMessages, beforeRounds := 0, 0
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='agent'`).Scan(&beforeMessages); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&beforeRounds); err != nil {
		t.Fatal(err)
	}
	receipt, _ = f.commitAnswer(t, f.dispatcher, multi)
	if receipt.Result == "committed" {
		t.Fatalf("atomic invalid multi-message committed: %+v", receipt)
	}
	var afterMessages, afterRounds int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='agent'`).Scan(&afterMessages); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&afterRounds); err != nil {
		t.Fatal(err)
	}
	if afterMessages != beforeMessages || afterRounds != beforeRounds {
		t.Fatalf("atomic invalid answer changed messages %d->%d or rounds %d->%d", beforeMessages, afterMessages, beforeRounds, afterRounds)
	}
}

func TestDispatcherExpectsRepliesWritePathSupersession(t *testing.T) {
	f := newStallFixture(t)
	raw := func(body string, replyTo string, expects ...string) string {
		msg := map[string]any{"room": f.room.ID, "body": body, "expects_replies": expects}
		if replyTo != "" {
			msg["reply_to"] = replyTo
		}
		data, _ := json.Marshal(map[string]any{"messages": []map[string]any{msg}})
		return string(data)
	}
	receipt, _ := f.commitAnswer(t, f.dispatcher, raw("@stall-w1 round A", "", f.workers[0].ID))
	if receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("round A receipt=%+v", receipt)
	}
	aID := receipt.MessageIDs[0]
	receipt, _ = f.commitAnswer(t, f.dispatcher, raw("@stall-w2 round B after A", aID, f.workers[1].ID))
	if receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("round B receipt=%+v", receipt)
	}
	bID := receipt.MessageIDs[0]
	// A round with an outstanding responder stays open even after a linked
	// successor: A has no replies yet, so the linked B does not erase the wait
	// at commit time.
	var aSuperseded string
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, aID).Scan(&aSuperseded); err != nil || aSuperseded != "" {
		t.Fatalf("A superseded_at=%q err=%v; want open while a responder is outstanding", aSuperseded, err)
	}
	// Once A's last responder completes, the sweep reevaluates the linked
	// successor and supersedes A; only B may alert.
	f.reply(t, f.workers[0], Message{ID: aID}, "A done")
	f.reply(t, f.workers[1], Message{ID: bID}, "B done")
	f.sweep(t)
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, aID).Scan(&aSuperseded); err != nil || aSuperseded == "" {
		t.Fatalf("A superseded_at=%q err=%v after the sweep", aSuperseded, err)
	}
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, "assignment message") && !strings.Contains(message.Body, fmt.Sprintf("#%d", 1)) {
		// Same room notice prints #N; query the assignment number to check B specifically.
		var bNo int64
		if err := f.s.db.QueryRow(`SELECT no FROM message WHERE id=?`, bID).Scan(&bNo); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(message.Body, fmt.Sprintf("#%d", bNo)) {
			t.Fatalf("only B should alert, notice=%q", message.Body)
		}
	}
	var aEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.assignment_message_id')=?`, dispatcherStallEventKind, aID).Scan(&aEvents); err != nil || aEvents != 0 {
		t.Fatalf("superseded A events=%d err=%v", aEvents, err)
	}
}

// A later dispatcher assignment in the same room, posted after every expected responder of the older round had at
// least one qualifying reply, ends the older round on the sweep path without any causal linkage between the
// two assignments (crab's third false-alert sequence: the reassignment went to a different worker). The recipients
// do not overlap, so the older round is canceled rather than superseded.
func TestDispatcherStallSameRoomReassignmentAfterAllRepliesEndsRound(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 @stall-w2 round A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	f.reply(t, f.workers[0], a, "A done from w1")
	f.reply(t, f.workers[1], a, "A done from w2")
	// A plain reassignment: same room, new round, no reply_to, no consumed notes.
	b := f.assignment(t, "@stall-w3 round B takes over", []string{f.workers[2].ID}, "")
	f.sweep(t)
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("A canceled_at=%q err=%v", aCanceled, err)
	}
	if got := f.events(t); got != 0 {
		t.Fatalf("events after same-room reassignment = %d, want 0 (A canceled, B incomplete)", got)
	}
	// B still alerts on its own once its responder has replied and the dispatcher stays idle.
	f.reply(t, f.workers[2], b, "B done")
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", b.No)) {
		t.Fatalf("B alert lacks its assignment #%d: %q", b.No, message.Body)
	}
}

// The same reassignment through the real answer commit path, with no reply_to and no consumed notes, ends the
// completed older round at commit time; without recipient overlap the end is a cancellation.
func TestDispatcherStallCommitPathReassignmentAfterAllRepliesEndsRound(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 round A", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@stall-w2 round B takes over","expects_replies":[%q]}]}`, f.room.ID, f.workers[1].ID)
	if receipt, _ := f.commitAnswer(t, f.dispatcher, raw); receipt.Result != "committed" {
		t.Fatalf("round B receipt=%+v", receipt)
	}
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("A canceled_at=%q err=%v", aCanceled, err)
	}
	if got := f.events(t); got != 0 {
		t.Fatalf("events after commit-path reassignment = %d, want 0", got)
	}
}

// A duplicate correction reply that lands after the reassignment must not resurrect the canceled round: the
// ordering predicate counts each responder's earliest qualifying reply, so the sweep and the commit path agree.
func TestDispatcherStallLateDuplicateReplyAfterReassignmentStillEndsRound(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 round A", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@stall-w2 round B takes over","expects_replies":[%q]}]}`, f.room.ID, f.workers[1].ID)
	if receipt, _ := f.commitAnswer(t, f.dispatcher, raw); receipt.Result != "committed" {
		t.Fatalf("round B receipt=%+v", receipt)
	}
	// The late duplicate arrives after B exists; it must not stop the cancellation or re-open the alert.
	f.reply(t, f.workers[0], a, "A duplicate correction")
	f.sweep(t)
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("A canceled_at=%q err=%v", aCanceled, err)
	}
	if got := f.events(t); got != 0 {
		t.Fatalf("events after late duplicate = %d, want 0 (sweep and commit agree)", got)
	}
}

// The next assignment in another room never supersedes the older round, however complete it is: the round alerts.
func TestDispatcherStallNextAssignmentInAnotherRoomKeepsRoundOpen(t *testing.T) {
	f := newStallFixture(t)
	other, err := f.s.CreateRoom(context.Background(), Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "other room", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, "@stall-w1 round A", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	next, err := f.s.InsertMessage(context.Background(), Message{RoomID: other.ID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: "@stall-w2 next assignment elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at)
		VALUES (?,?,?,?,?,?)`, next.ID, f.project.ID, other.ID, f.dispatcher.ID, `["`+f.workers[1].ID+`"]`, timestamp()); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", a.No)) {
		t.Fatalf("cross-room reassignment must not supersede A: %q", message.Body)
	}
}

// A new same-room assignment posted before the older round's replies were all in records a wait for the completed
// older round: another incomplete declared round by the same dispatcher in the same room is a recorded wait,
// including one issued before the completing reply, so round A stays open and alerts nothing while round B still
// owes its reply.
func TestDispatcherStallBeforeRepliesSameRoomReassignmentKeepsRoundOpen(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 @stall-w2 round A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	f.reply(t, f.workers[0], a, "A partial from w1 only")
	// The posting turn consumed no qualifying reply of A (a plain assignment carries no turn notes).
	f.assignment(t, "@stall-w3 round B in parallel", []string{f.workers[2].ID}, "")
	f.reply(t, f.workers[1], a, "A late reply from w2")
	f.sweep(t)
	var aSuperseded string
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aSuperseded); err != nil || aSuperseded != "" {
		t.Fatalf("A superseded_at=%q err=%v; want open before all replies", aSuperseded, err)
	}
	if got := f.events(t); got != 0 {
		t.Fatalf("events = %d, want 0 (B incomplete records the wait for A)", got)
	}
}

// A round row with an empty or malformed expected list is neither vacuously complete nor alertable: a reassignment
// leaves it open instead of treating it as satisfied.
func TestDispatcherStallEmptyOrMalformedExpectedRoundNotVacuouslySuperseded(t *testing.T) {
	f := newStallFixture(t)
	empty := f.assignment(t, "@stall-w1 empty-expected round", []string{f.workers[0].ID}, "")
	malformed := f.assignment(t, "@stall-w1 malformed-expected round", []string{f.workers[0].ID}, "")
	if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET expected_json='[]' WHERE assignment_message_id=?`, empty.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET expected_json='not-json' WHERE assignment_message_id=?`, malformed.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@stall-w2 round B takes over","expects_replies":[%q]}]}`, f.room.ID, f.workers[1].ID)
	if receipt, _ := f.commitAnswer(t, f.dispatcher, raw); receipt.Result != "committed" {
		t.Fatalf("round B receipt=%+v", receipt)
	}
	for _, id := range []string{empty.ID, malformed.ID} {
		var superseded string
		if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, id).Scan(&superseded); err != nil || superseded != "" {
			t.Fatalf("round %s superseded_at=%q err=%v; want open", id, superseded, err)
		}
	}
}

func (f *stallFixture) resetDispatcherLookupCounters() {
	f.s.dispatcherHandoffProbes.Store(0)
	f.s.dispatcherTokenLoads.Store(0)
	f.s.dispatcherRoleLoads.Store(0)
	f.s.dispatcherTurnEvidenceLoads.Store(0)
}

func (f *stallFixture) dispatcherLookupCounts() [4]int64 {
	return [4]int64{
		f.s.dispatcherHandoffProbes.Load(),
		f.s.dispatcherTokenLoads.Load(),
		f.s.dispatcherRoleLoads.Load(),
		f.s.dispatcherTurnEvidenceLoads.Load(),
	}
}

func TestDispatcherRoundCommitSkipsOrdinaryMessageRoundLookup(t *testing.T) {
	f := newStallFixture(t)
	rounds := f.manyRounds(t, 4)
	f.resetDispatcherLookupCounters()
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"status noted","reply_to":%q}]}`, f.room.ID, rounds[0].ID)
	receipt, _ := f.commitAnswer(t, f.dispatcher, raw)
	if receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("ordinary dispatcher receipt=%+v", receipt)
	}
	if got := f.dispatcherLookupCounts(); got != [4]int64{1, 0, 0, 0} {
		t.Fatalf("ordinary message lookups [handoff,token,role,turn]=%v, want [1 0 0 0]", got)
	}
	for _, round := range rounds {
		assertRoundCanceled(t, f, round, false, "ordinary message")
		var superseded string
		if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, round.ID).Scan(&superseded); err != nil || superseded != "" {
			t.Fatalf("ordinary message superseded_at=%q err=%v", superseded, err)
		}
	}
}

func TestDispatcherRoundCommitLookupCountsStayFlatAcrossRounds(t *testing.T) {
	state := func(t *testing.T, f *stallFixture) (total, canceled, superseded, open int) {
		t.Helper()
		if err := f.s.db.QueryRow(`SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN canceled_at IS NOT NULL THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN superseded_at IS NOT NULL THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN superseded_at IS NULL AND canceled_at IS NULL THEN 1 ELSE 0 END),0)
			FROM dispatcher_round`).Scan(&total, &canceled, &superseded, &open); err != nil {
			t.Fatal(err)
		}
		return total, canceled, superseded, open
	}
	cases := []struct {
		name       string
		raw        func(f *stallFixture, round Message) string
		want       [4]int64
		wantStates func(n int) (total, canceled, superseded, open int)
	}{
		{
			name: "handoff",
			raw: func(f *stallFixture, round Message) string {
				return fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing off","reply_to":%q,"handoff":true}]}`, f.room.ID, round.ID)
			},
			want: [4]int64{1, 1, 0, 1},
			wantStates: func(n int) (total, canceled, superseded, open int) {
				return n, 1, 0, n - 1
			},
		},
		{
			name: "new-assignment",
			raw: func(f *stallFixture, round Message) string {
				return fmt.Sprintf(`{"messages":[{"room":%q,"body":"@stall-w2 next batch","expects_replies":[%q]}]}`, f.room.ID, f.workers[1].ID)
			},
			want: [4]int64{1, 1, 0, 1},
			wantStates: func(n int) (total, canceled, superseded, open int) {
				return n + 1, 0, 0, n + 1
			},
		},
		{
			name: "ordinary",
			raw: func(f *stallFixture, round Message) string {
				return fmt.Sprintf(`{"messages":[{"room":%q,"body":"status noted","reply_to":%q}]}`, f.room.ID, round.ID)
			},
			want: [4]int64{1, 0, 0, 0},
			wantStates: func(n int) (total, canceled, superseded, open int) {
				return n, 0, 0, n
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var counts [2][4]int64
			for i, n := range []int{30, 300} {
				f := newStallFixture(t)
				rounds := f.manyRounds(t, n)
				f.resetDispatcherLookupCounters()
				receipt, _ := f.commitAnswer(t, f.dispatcher, tc.raw(f, rounds[0]))
				if receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
					t.Fatalf("%d rounds: %s receipt=%+v", n, tc.name, receipt)
				}
				counts[i] = f.dispatcherLookupCounts()
				if counts[i] != tc.want {
					t.Errorf("%d rounds: %s lookups [handoff,token,role,turn]=%v, want %v", n, tc.name, counts[i], tc.want)
				}
				total, canceled, superseded, open := state(t, f)
				wantTotal, wantCanceled, wantSuperseded, wantOpen := tc.wantStates(n)
				if total != wantTotal || canceled != wantCanceled || superseded != wantSuperseded || open != wantOpen {
					t.Errorf("%d rounds: %s state total=%d canceled=%d superseded=%d open=%d, want %d, %d, %d, %d",
						n, tc.name, total, canceled, superseded, open, wantTotal, wantCanceled, wantSuperseded, wantOpen)
				}
			}
			if counts[0] != counts[1] {
				t.Errorf("%s lookup counts grew with rounds: 30=%v 300=%v", tc.name, counts[0], counts[1])
			}
		})
	}
}

func TestDispatcherStallMigrationMatchesFreshSchemaAndPreservesEditedBody(t *testing.T) {
	ctx := context.Background()
	old := databaseAtVersion(t, filepath.Join(t.TempDir(), "old.sqlite"), 204)
	defer old.Close()
	if err := migrateUpTo(ctx, old, 0); err != nil {
		t.Fatal(err)
	}
	fresh := databaseAtVersion(t, filepath.Join(t.TempDir(), "fresh.sqlite"), 0)
	defer fresh.Close()
	schema := func(db interface {
		Query(string, ...any) (*sql.Rows, error)
	}) []string {
		t.Helper()
		rows, err := db.Query(`SELECT type||':'||name||':'||sql FROM sqlite_master WHERE tbl_name='dispatcher_round' AND sql IS NOT NULL ORDER BY type,name`)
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
	got, want := schema(old), schema(fresh)
	if strings.Join(got, "\n") != strings.Join(want, "\n") || len(got) == 0 {
		t.Fatalf("migrated dispatcher_round schema differs from fresh: got %q; want %q", got, want)
	}

	for _, tc := range []struct {
		name, before, want string
	}{
		{"unedited prior shipped body", silentTurnDispatcherRoleBody, dispatcherCloseNoteRoleBody},
		{"owner edited body", "my customized dispatcher instructions", "my customized dispatcher instructions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := testStore(t, Options{})
			if _, err := s.db.Exec(`UPDATE role SET body=? WHERE id='role_dispatcher_default'`, tc.before); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version>=206`); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, s.db, 0); err != nil {
				t.Fatal(err)
			}
			var body string
			if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_dispatcher_default'`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if body != tc.want {
				t.Fatalf("dispatcher body after 206 = %q, want %q", body, tc.want)
			}
		})
	}
}

func TestDispatcherStallSweepCoverageRotatesThroughAllRounds(t *testing.T) {
	f := newStallFixture(t)
	// The incomplete batch lives in another room: in the round's own room an
	// incomplete declared round records a wait that suppresses a completed
	// round's alert, which would hide the rotation this test exercises. Each
	// of the first dispatcherStallSweepLimit rounds there has a responder
	// message that is not a qualifying reply (it is a reply to a side thread),
	// so they stay open and keep passing the candidate prefilter; the later
	// rounds are complete. A bounded sweep must still reach the complete ones
	// instead of starving behind the same oldest window, so the rounds get
	// explicit, ordered created_at stamps.
	ctx := context.Background()
	sideRoom, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "stall side batch", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	side, err := f.s.InsertMessage(ctx, Message{RoomID: sideRoom.ID, AuthorKind: "agent", AuthorID: f.workers[2].ID, Body: "side thread root"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	stampIncomplete := now.Add(-2 * time.Hour).Format(timestampLayout)
	stampComplete := now.Add(-time.Hour).Format(timestampLayout)
	for i := 0; i < dispatcherStallSweepLimit; i++ {
		a := f.assignmentIn(t, sideRoom.ID, fmt.Sprintf("@stall-w1 stalled batch %d", i), []string{f.workers[0].ID}, "")
		if _, err := f.s.InsertMessage(ctx, Message{RoomID: sideRoom.ID, AuthorKind: "agent", AuthorID: f.workers[0].ID, Body: "noise", ReplyTo: side.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET created_at=? WHERE assignment_message_id=?`, stampIncomplete, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Posted before any of their replies (a same-room reassignment posted after every expected reply supersedes the
	// older round), then answered: the batch stays independent and every round alerts.
	var complete []Message
	for i := 0; i < 6; i++ {
		a := f.assignment(t, fmt.Sprintf("@stall-w2 complete batch %d", i), []string{f.workers[1].ID}, "")
		if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET created_at=? WHERE assignment_message_id=?`, stampComplete, a.ID); err != nil {
			t.Fatal(err)
		}
		complete = append(complete, a)
	}
	for _, a := range complete {
		f.reply(t, f.workers[1], a, "done")
	}
	sweep := func() {
		t.Helper()
		f.settleDispatcher(t)
		if err := f.s.SweepDispatcherStalls(context.Background(), now); err != nil {
			t.Fatal(err)
		}
	}
	// Two sweeps: the first judges the incomplete window, the second rotates to the complete ones.
	sweep()
	if got := f.events(t); got != 0 {
		t.Fatalf("events after first sweep = %d, want 0", got)
	}
	sweep()
	if got := f.events(t); got != len(complete) {
		t.Fatalf("events after second sweep = %d, want %d (complete rounds must not starve)", got, len(complete))
	}
	// The rotation keeps working: the incomplete rounds stay open and are judged again without alerting.
	sweep()
	if got := f.events(t); got != len(complete) {
		t.Fatalf("events after third sweep = %d, want %d", got, len(complete))
	}
	var open int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round WHERE superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != dispatcherStallSweepLimit {
		t.Fatalf("open rounds = %d, want %d", open, dispatcherStallSweepLimit)
	}
}

func TestDispatcherStallHistoriesBeyondTwoHundredMessages(t *testing.T) {
	f := newStallFixture(t)
	// A qualifying reply sitting beyond a capped history scan is still found: the round alerts.
	side, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[2].ID, Body: "side thread root for noise"})
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, "@stall-w1 long history", []string{f.workers[0].ID}, "")
	for i := 0; i < dispatcherStallHistoryPage+50; i++ {
		if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[0].ID, Body: fmt.Sprintf("noise %d", i), ReplyTo: side.ID}); err != nil {
			t.Fatal(err)
		}
	}
	late := f.reply(t, f.workers[0], a, "the real reply, late")
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", late.No)) {
		t.Fatalf("notice lacks the late reply #%d: %q", late.No, message.Body)
	}
	// An advancing dispatcher action beyond the cap still cancels the round: no false stall alert.
	b := f.assignment(t, "@stall-w2 long dispatcher history", []string{f.workers[1].ID}, "")
	bReply := f.reply(t, f.workers[1], b, "B done")
	for i := 0; i < dispatcherStallHistoryPage+50; i++ {
		f.dispatcherMessage(t, f.room.ID, fmt.Sprintf("unrelated dispatcher chatter %d", i), "", "")
	}
	f.dispatcherMessage(t, f.room.ID, "closing B after the chatter", bReply.ID, "done")
	f.sweep(t)
	var bEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.assignment_message_id')=?`, dispatcherStallEventKind, b.ID).Scan(&bEvents); err != nil || bEvents != 0 {
		t.Fatalf("events for B beyond the cap = %d, %v; want 0", bEvents, err)
	}
	var bCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, b.ID).Scan(&bCanceled); err != nil || bCanceled == "" {
		t.Fatalf("B canceled_at=%q err=%v; the late linked handoff must cancel", bCanceled, err)
	}
}

func TestDispatcherStallBatchedResponderNotesLeaveRoundsIndependent(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 vote on A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w1 vote on B", []string{f.workers[0].ID}, "")
	// One turn consumed both assignments' notes; its single mention-only message is ambiguous turn-only evidence:
	// it must not complete both rounds, which stay independent until a reply names its assignment explicitly.
	f.workerTurnMessage(t, f.workers[0], f.room.ID, "@stall-dispatcher vote yes", a, b)
	f.sweep(t)
	f.expectNoNotice(t)
	// An explicit reply completes exactly its own round — but B, another
	// incomplete declared round by the same dispatcher in the same room,
	// records a wait, so the completed A alerts nothing yet.
	f.reply(t, f.workers[0], a, "A answered")
	f.sweep(t)
	f.expectNoNotice(t)
	f.reply(t, f.workers[0], b, "B answered")
	f.sweep(t)
	// With no incomplete round left, both completed rounds alert independently.
	var aEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.assignment_message_id')=?`,
		dispatcherStallEventKind, a.ID).Scan(&aEvents); err != nil || aEvents != 1 {
		t.Fatalf("A events after both rounds completed = %d, %v; want 1", aEvents, err)
	}
	var bEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.assignment_message_id')=?`,
		dispatcherStallEventKind, b.ID).Scan(&bEvents); err != nil || bEvents != 1 {
		t.Fatalf("B events after its own explicit reply = %d, %v; want 1", bEvents, err)
	}
}

func TestDispatcherStallCommittedReplyToOneClosesBatchedRounds(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 task B", []string{f.workers[1].ID}, "")
	aReply := f.reply(t, f.workers[0], a, "A done")
	bReply := f.reply(t, f.workers[1], b, "B done")
	// The dispatcher's turn consumed both replies' notes, but its committed handoff explicitly replies to A's reply
	// only: explicit reply linkage closes A. B is complete too, and the handoff is a later same-room dispatcher
	// message, so per the plan's same-room end ("independent completed rounds remain independently alertable only
	// until a later message in their room ends them") it closes B as well; the batched turn's ambiguity decides
	// nothing once the same-room end applies.
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing A off","handoff":true,"reply_to":%q}]}`, f.room.ID, aReply.ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{aReply, bReply}); receipt.Result != "committed" {
		t.Fatalf("linked committed handoff receipt=%+v", receipt)
	}
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("explicitly answered A canceled_at=%q err=%v", aCanceled, err)
	}
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended by the same-room handoff)", got)
	}
	assertRoundCanceled(t, f, b, true, "B after the later same-room handoff")
}

func TestDispatcherStallSweepReplyToOneClosesBatchedRounds(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 sweep task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 sweep task B", []string{f.workers[1].ID}, "")
	aReply := f.reply(t, f.workers[0], a, "A done")
	bReply := f.reply(t, f.workers[1], b, "B done")
	// Same rule on the sweep path: the report explicitly replying to A's reply closes A, and B — complete and
	// followed by a later same-room dispatcher message — is closed by the same-room end as well.
	f.agentTurnMessage(t, f.dispatcher, f.room.ID, "handing A off after the report", "done", aReply.ID, aReply, bReply)
	f.sweep(t)
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("explicitly answered A canceled_at=%q err=%v", aCanceled, err)
	}
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended by the same-room report)", got)
	}
	assertRoundCanceled(t, f, b, true, "B after the later same-room report")
}

func TestDispatcherStallCommitParityForMentionOnlyReplies(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 report status", []string{f.workers[0].ID}, "")
	// A mention-only reply: its turn consumed the assignment note and the message targets the dispatcher without
	// replying to anything, so it is a qualifying seed of the round exactly as the sweep sees it.
	vote := f.workerTurnMessage(t, f.workers[0], f.room.ID, "@stall-dispatcher status done", a)
	// The dispatcher commits a linked handoff whose turn consumed that reply's note: the commit path must cancel the
	// round the same way the sweep would.
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing the report off","handoff":true}]}`, f.room.ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{vote}); receipt.Result != "committed" {
		t.Fatalf("mention-only parity handoff receipt=%+v", receipt)
	}
	var aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aCanceled); err != nil || aCanceled == "" {
		t.Fatalf("mention-only reply must seed the commit path too: canceled_at=%q err=%v", aCanceled, err)
	}
	f.sweep(t)
	f.expectNoNotice(t)
}

func assertRoundCanceled(t *testing.T, f *stallFixture, assignment Message, want bool, label string) {
	t.Helper()
	var canceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, assignment.ID).Scan(&canceled); err != nil {
		t.Fatalf("%s: round lookup: %v", label, err)
	}
	if (canceled != "") != want {
		t.Fatalf("%s: canceled_at=%q, want canceled=%v", label, canceled, want)
	}
}

func assertRoundAlerted(t *testing.T, f *stallFixture, assignment Message, label string) {
	t.Helper()
	var alerted string
	if err := f.s.db.QueryRow(`SELECT COALESCE(alerted_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, assignment.ID).Scan(&alerted); err != nil {
		t.Fatalf("%s: round lookup: %v", label, err)
	}
	if alerted == "" {
		t.Fatalf("%s: alerted_at is empty; the stall alert is missing", label)
	}
}

func TestDispatcherStallBatchedHandoffEndsCompletedRounds(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 task B", []string{f.workers[1].ID}, "")
	// Two mention-only replies, one per assignment, consumed by one dispatcher turn: the turn's evidence spans both
	// rounds, so batched ambiguity advances neither — but both parts completed, and the handoff is a later same-room
	// dispatcher message, so the plan's same-room end closes both completed rounds whatever the turn's evidence.
	replyA := f.workerTurnMessage(t, f.workers[0], f.room.ID, "@stall-dispatcher A done", a)
	replyB := f.workerTurnMessage(t, f.workers[1], f.room.ID, "@stall-dispatcher B done", b)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing the batch off","handoff":true}]}`, f.room.ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{replyA, replyB}); receipt.Result != "committed" {
		t.Fatalf("batched mention-only handoff receipt=%+v", receipt)
	}
	assertRoundCanceled(t, f, a, true, "A after the same-room batched handoff")
	assertRoundCanceled(t, f, b, true, "B after the same-room batched handoff")
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended before they could alert)", got)
	}
}

// The batched-ambiguity guard itself, out from under the same-room end: a cross-room handoff whose turn consumed the
// replies of two rounds advances neither, and the completed rounds alert on their own.
func TestDispatcherStallCrossRoomBatchedHandoffAdvancesNeither(t *testing.T) {
	f := newStallFixture(t)
	other, err := f.s.CreateRoom(context.Background(), Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "other room", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), other.ID, "agent", f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 task B", []string{f.workers[1].ID}, "")
	replyA := f.workerTurnMessage(t, f.workers[0], f.room.ID, "@stall-dispatcher A done", a)
	replyB := f.workerTurnMessage(t, f.workers[1], f.room.ID, "@stall-dispatcher B done", b)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing the batch off elsewhere","handoff":true}]}`, other.ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{replyA, replyB}); receipt.Result != "committed" {
		t.Fatalf("cross-room batched handoff receipt=%+v", receipt)
	}
	assertRoundCanceled(t, f, a, false, "A after the cross-room batched handoff")
	assertRoundCanceled(t, f, b, false, "B after the cross-room batched handoff")
	f.sweep(t)
	if got := f.events(t); got != 2 {
		t.Fatalf("events after sweep = %d, want 2 (ambiguous turn evidence advances neither)", got)
	}
	assertRoundAlerted(t, f, a, "A after its stall alert")
	assertRoundAlerted(t, f, b, "B after its stall alert")
}

func TestDispatcherStallMixedReplyBatchEndsCompletedRounds(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 task B", []string{f.workers[1].ID}, "")
	// A direct reply to A plus a mention-only reply for B in one dispatcher turn: the explicit reply closes A, and B —
	// completed by its mention reply's done outcome and followed by a later same-room dispatcher message — is closed by
	// the same-room end as well.
	aReply := f.reply(t, f.workers[0], a, "A done")
	bMention := f.workerTurnMessage(t, f.workers[1], f.room.ID, "@stall-dispatcher B done", b)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing the batch off","handoff":true}]}`, f.room.ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{aReply, bMention}); receipt.Result != "committed" {
		t.Fatalf("mixed batch handoff receipt=%+v", receipt)
	}
	assertRoundCanceled(t, f, a, true, "A after the mixed batch")
	assertRoundCanceled(t, f, b, true, "B after the same-room batched handoff")
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended before they could alert)", got)
	}
}

func TestDispatcherStallExplicitReplyBeatsBatchedConsumption(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 task B", []string{f.workers[1].ID}, "")
	aReply := f.reply(t, f.workers[0], a, "A done")
	// The dispatcher's turn consumed only B's mention reply, but its committed handoff explicitly replies to A's
	// reply: explicit reply linkage closes A even though the turn's evidence alone would have been ambiguous for A
	// (it names B's round too). B is completed by its mention reply's done outcome, and the handoff is a later
	// same-room dispatcher message, so the same-room end closes B as well.
	bMention := f.workerTurnMessage(t, f.workers[1], f.room.ID, "@stall-dispatcher B done", b)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"handing A off","handoff":true,"reply_to":%q}]}`, f.room.ID, aReply.ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{bMention}); receipt.Result != "committed" {
		t.Fatalf("explicit-reply handoff receipt=%+v", receipt)
	}
	assertRoundCanceled(t, f, a, true, "explicitly answered A")
	assertRoundCanceled(t, f, b, true, "B after the later same-room handoff")
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended before they could alert)", got)
	}
}

func TestDispatcherStallSweepBatchedHandoffEndsCompletedRounds(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 sweep task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 sweep task B", []string{f.workers[1].ID}, "")
	// Sweep-path parity: the committed dispatcher message the sweep judges spans both rounds through its turn's
	// consumed notes, so batched ambiguity advances neither — and both parts completed, so the same-room end closes
	// both completed rounds whatever the turn's evidence.
	replyA := f.workerTurnMessage(t, f.workers[0], f.room.ID, "@stall-dispatcher sweep A done", a)
	replyB := f.workerTurnMessage(t, f.workers[1], f.room.ID, "@stall-dispatcher sweep B done", b)
	f.agentTurnMessage(t, f.dispatcher, f.room.ID, "handing the batch off", "done", "", replyA, replyB)
	f.sweep(t)
	assertRoundCanceled(t, f, a, true, "A after the same-room batched report on the sweep path")
	assertRoundCanceled(t, f, b, true, "B after the same-room batched report on the sweep path")
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended before they could alert)", got)
	}
}

func TestDispatcherStallSweepExplicitReplyBeatsBatchedConsumption(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 sweep task A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 sweep task B", []string{f.workers[1].ID}, "")
	aReply := f.reply(t, f.workers[0], a, "A done")
	// Sweep-path parity for the precedence case: the explicit reply closes A even though the turn's evidence alone
	// would have been ambiguous for A, and B — completed by its mention reply's done outcome, followed by a later
	// same-room dispatcher message — is closed by the same-room end as well.
	bMention := f.workerTurnMessage(t, f.workers[1], f.room.ID, "@stall-dispatcher sweep B done", b)
	f.agentTurnMessage(t, f.dispatcher, f.room.ID, "handing A off", "done", aReply.ID, bMention)
	f.sweep(t)
	assertRoundCanceled(t, f, a, true, "explicitly answered A on the sweep path")
	assertRoundCanceled(t, f, b, true, "B after the later same-room report on the sweep path")
	f.sweep(t)
	if got := f.events(t); got != 0 {
		t.Fatalf("events after sweep = %d, want 0 (both completed rounds ended before they could alert)", got)
	}
}

// A worker forwarding the brief to another agent is not a completed assignment until it reports a handoff or outcome:
// the parent counted the explicit reply as completion and raised a false stall alert.
func TestDispatcherStallWorkerRelayBriefDoesNotComplete(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 relay the brief to @stall-w2", []string{f.workers[0].ID}, "")
	f.plainReply(t, f.workers[0], a, "Relayed the brief to @stall-w2")
	f.sweep(t)
	f.expectNoNotice(t)
}

// A worker's interim status does not complete the round even while its command job is still running; only a later
// handoff or outcome completes it, and repeated sweeps keep the alert idempotent.
func TestDispatcherStallInterimWorkerStatusDoesNotComplete(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 run the checks", []string{f.workers[0].ID}, "")
	if _, err := f.s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,created_at)
		VALUES ('job_stall_interim',?,0,'mch_test',?,?,'checks','go test ./...','/tmp',600,'running',?)`,
		f.workers[0].ID, f.project.ID, f.room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	f.plainReply(t, f.workers[0], a, "Still running the checks; next I will report.")
	f.sweep(t)
	f.expectNoNotice(t)
	// A real handoff completes it once; repeated sweeps do not alert again.
	f.reply(t, f.workers[0], a, "Checks are done.")
	f.sweep(t)
	f.expectNotice(t)
	f.sweep(t)
	if got := f.events(t); got != 1 {
		t.Fatalf("events after repeat sweep = %d, want 1", got)
	}
}

// A stopped worker's plain status line ("cora stopped mia") never completes its round, so repeated sweeps do not
// raise a stall notice for work that was never reported as handed off. The parent treated the first plain reply as
// completion and alerted.
func TestDispatcherStallStoppedWorkerPlainStatusDoesNotComplete(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 investigate", []string{f.workers[0].ID}, "")
	f.plainReply(t, f.workers[0], a, "cora stopped mia")
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.workers[0].ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		f.sweep(t)
		f.expectNoNotice(t)
	}
}

// A dispatcher handing a READY to its lead must not open an expected-reply round: validation refuses
// expects_replies naming a project lead, so no assignment message or round is committed.
func TestDispatcherExpectsRepliesRefusesLeadRecipient(t *testing.T) {
	f := newStallFixture(t)
	beforeMessages, beforeRounds := 0, 0
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='agent'`).Scan(&beforeMessages); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&beforeRounds); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@stall-lead READY for review","handoff":true,"outcome":"done","expects_replies":[%q]}]}`, f.room.ID, f.lead.ID)
	receipt, _ := f.commitAnswer(t, f.dispatcher, raw)
	if receipt.Result == "committed" {
		t.Fatalf("dispatcher expects_replies naming its lead committed: %+v", receipt)
	}
	if !strings.Contains(strings.ToLower(receipt.Error), "lead") {
		t.Fatalf("refusal reason should name the lead: %+v", receipt)
	}
	var afterMessages, afterRounds int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE author_kind='agent'`).Scan(&afterMessages); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM dispatcher_round`).Scan(&afterRounds); err != nil {
		t.Fatal(err)
	}
	if afterMessages != beforeMessages || afterRounds != beforeRounds {
		t.Fatalf("refused lead assignment changed messages %d->%d or rounds %d->%d", beforeMessages, afterMessages, beforeRounds, afterRounds)
	}
}

// A typo'd expects_replies id must not leave the dispatcher guessing: both
// not-a-member refusals append the room's current mention candidates (the
// missed-mention valid-mentions marker) so the assignment can be repaired in
// the same turn.
func TestDispatcherExpectsRepliesRefusalListsValidMentions(t *testing.T) {
	f := newStallFixture(t)
	stranger, err := f.s.CreateAgent(context.Background(), Agent{Slug: "stall-stranger", ProjectID: f.project.ID,
		RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test",
		MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-stall-stranger", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, stranger.ID); err != nil {
		t.Fatal(err)
	}
	raw := func(expects string) string {
		data, _ := json.Marshal(map[string]any{"messages": []map[string]any{{"room": f.room.ID, "body": "@stall-w1 review this", "expects_replies": []string{expects}}}})
		return string(data)
	}
	for _, tc := range []struct{ name, expects string }{
		{"absent id", "agt_01NOSUCHAGENT00000000000000"},
		{"agent of the project outside the room", stranger.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt, _ := f.commitAnswer(t, f.dispatcher, raw(tc.expects))
			if receipt.Result == "committed" {
				t.Fatalf("expects_replies naming %s committed: %+v", tc.expects, receipt)
			}
			if !strings.Contains(receipt.Error, unresolvedMentionMarker) {
				t.Fatalf("refusal should carry the valid-mentions marker: %+v", receipt)
			}
			want := fmt.Sprintf("@%s (%s)", f.workers[0].ID, f.workers[0].Slug)
			if !strings.Contains(receipt.Error, want) {
				t.Fatalf("valid mentions should name a live worker as id (slug) %q: %+v", want, receipt)
			}
		})
	}
}

// If a legacy round is open with its lead as an expected responder, the lead's plain reply closes it even without
// a handoff or outcome, so the sweep does not raise a false stall notice.
func TestDispatcherStallLeadPlainReplyClosesOpenRound(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-lead READY for review", []string{f.lead.ID}, "")
	f.plainReply(t, f.lead, a, "hold until 08:30Z, no new jobs")
	f.sweep(t)
	f.expectNoNotice(t)
	var canceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&canceled); err != nil {
		t.Fatal(err)
	}
	if canceled == "" {
		t.Fatalf("lead plain reply did not close the open round")
	}
}

// A lead's time-boxed hold order addressed to its dispatcher counts as a recorded wait while active, so the sweep
// stays quiet; once the hold expires, the still-completed round alerts.
func TestDispatcherStallLeadHoldOrderIsARecordedWait(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	hold, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.lead.ID, Body: "@stall-dispatcher hold until 08:30Z, no new jobs"})
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 19, 7, 55, 0, 0, time.UTC)
	if _, err := f.s.db.Exec(`UPDATE message SET created_at=? WHERE id=?`, created.Format(timestampLayout), hold.ID); err != nil {
		t.Fatal(err)
	}
	f.settleDispatcher(t)
	if err := f.s.SweepDispatcherStalls(context.Background(), time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	f.expectNoNotice(t)
	f.settleDispatcher(t)
	if err := f.s.SweepDispatcherStalls(context.Background(), time.Date(2026, 12, 19, 8, 31, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	f.expectNotice(t)
}

// A plain reply is interim whatever the responder's role: a reviewer's plain
// answer leaves the round open, and only the reviewer's handoff or nonempty
// outcome completes its part and lets the round alert.
func TestDispatcherStallReviewerPlainAnswerIsInterim(t *testing.T) {
	f := newStallFixture(t)
	if _, err := f.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_stall_reviewer','stall-reviewer','Reviewer','body','reviewer')`); err != nil {
		t.Fatal(err)
	}
	reviewer, err := f.s.CreateAgent(context.Background(), Agent{Slug: "stall-reviewer", ProjectID: f.project.ID, RoleID: "role_stall_reviewer", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-stall-reviewer", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), f.room.ID, "agent", reviewer.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, reviewer.ID); err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, "@stall-reviewer review this", []string{reviewer.ID}, "")
	f.plainReply(t, reviewer, a, "Review complete; no blocking findings.")
	f.sweep(t)
	f.expectNoNotice(t) // the plain reviewer reply is interim, it does not complete the round
	f.reply(t, reviewer, a, "handing the reviewed patch back")
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, fmt.Sprintf("#%d", a.No)) {
		t.Fatalf("notice lacks the assignment #%d: %q", a.No, message.Body)
	}
}

// A round that moved with a reassigned track keeps the assignment message's
// original author while its dispatcher is the new owner: the stall sweep must
// alert the new dispatcher, not stay quiet because the author differs.
func TestDispatcherStallAlertsAMovedRoundToItsNewDispatcher(t *testing.T) {
	f := newStallFixture(t)
	ctx := context.Background()
	taskRoom, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Stall track", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.s.CreateAgent(ctx, Agent{Slug: "stall-dispatcher-2", ProjectID: f.project.ID, RoleID: "role_stall_disp",
		Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test",
		KeyHash: "hash-stall-dispatcher-2", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=?`, f.dispatcher.ID, taskRoom.ID); err != nil {
		t.Fatal(err)
	}
	for _, worker := range f.workers[:2] {
		if _, err := f.s.db.Exec(`UPDATE agent SET home_room_id=?,assigner_agent_id=? WHERE id=?`, taskRoom.ID, f.dispatcher.ID, worker.ID); err != nil {
			t.Fatal(err)
		}
	}
	assignment := f.assignmentIn(t, taskRoom.ID, "@stall-w1 @stall-w2 review the patch", []string{f.workers[0].ID, f.workers[1].ID}, "")
	for _, worker := range f.workers[:2] {
		f.reply(t, worker, assignment, "review done")
	}
	if _, err := f.s.ReassignTaskRoom(ctx, taskRoom.ID, second.ID, f.lead.ID); err != nil {
		t.Fatal(err)
	}
	var roundDispatcher, authorID string
	if err := f.s.db.QueryRow(`SELECT dr.dispatcher_id,am.author_id FROM dispatcher_round dr JOIN message am ON am.id=dr.assignment_message_id WHERE dr.assignment_message_id=?`, assignment.ID).
		Scan(&roundDispatcher, &authorID); err != nil {
		t.Fatal(err)
	}
	if roundDispatcher != second.ID || authorID != f.dispatcher.ID {
		t.Fatalf("moved round dispatcher=%s author=%s; want dispatcher %s with the original author %s", roundDispatcher, authorID, second.ID, f.dispatcher.ID)
	}
	// The reassign wakes the new dispatcher in the moved room; that queued wake is a durable wait, so settle it the way
	// a handled wake would before judging the round.
	if _, err := f.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=? AND state IN ('queued','dispatched','in_turn','unknown')`, second.ID); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, second.ID) {
		t.Fatalf("moved-round notice must name the new dispatcher: %q", message.Body)
	}
	var eventDispatcher string
	if err := f.s.db.QueryRow(`SELECT json_extract(payload_json,'$.dispatcher_id') FROM event WHERE kind=?`, dispatcherStallEventKind).Scan(&eventDispatcher); err != nil {
		t.Fatal(err)
	}
	if eventDispatcher != second.ID {
		t.Fatalf("stall event names dispatcher %q; want the new owner %s", eventDispatcher, second.ID)
	}
}

func assertRoundCanceledCause(t *testing.T, f *stallFixture, assignment Message, cause, responderID string) {
	t.Helper()
	var canceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, assignment.ID).Scan(&canceled); err != nil {
		t.Fatalf("round lookup: %v", err)
	}
	if canceled == "" {
		t.Fatalf("round %s was not canceled", assignment.ID)
	}
	var events int
	var gotCause, gotResponder, gotRoom, gotAgent string
	if err := f.s.db.QueryRow(`SELECT COUNT(*),COALESCE(MAX(json_extract(payload_json,'$.cause')),''),
		COALESCE(MAX(json_extract(payload_json,'$.responder_id')),''),COALESCE(MAX(room_id),''),COALESCE(MAX(agent_id),'')
		FROM event WHERE kind=? AND json_extract(payload_json,'$.assignment_message_id')=?`,
		dispatcherRoundCanceledEvent, assignment.ID).Scan(&events, &gotCause, &gotResponder, &gotRoom, &gotAgent); err != nil {
		t.Fatalf("cancel event lookup: %v", err)
	}
	if events != 1 || gotCause != cause || gotResponder != responderID || gotRoom != assignment.RoomID || gotAgent != f.dispatcher.ID {
		t.Fatalf("cancel event = count %d cause %q responder %q room %q agent %q; want 1, %q, %q, %q, %q",
			events, gotCause, gotResponder, gotRoom, gotAgent, cause, responderID, assignment.RoomID, f.dispatcher.ID)
	}
}

func TestDispatcherStallSweepCancelsOldRoundsInSilentBoundedBatch(t *testing.T) {
	ctx := context.Background()
	f := newStallFixture(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	old := now.Add(-dispatcherRoundStaleAfter - time.Hour).Format(timestampLayout)
	const total = dispatcherStallSweepLimit + 50
	for i := 0; i < total; i++ {
		f.assignment(t, fmt.Sprintf("@stall-w1 old open round %d", i), []string{f.workers[0].ID}, "")
	}
	if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET created_at=?`, old); err != nil {
		t.Fatal(err)
	}
	count := func(query string) int {
		t.Helper()
		var n int
		if err := f.s.db.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	messagesBefore := count(`SELECT COUNT(*) FROM message`)
	notesBefore := count(`SELECT COUNT(*) FROM note`)
	stallEventsBefore := count(`SELECT COUNT(*) FROM event WHERE kind='` + dispatcherStallEventKind + `'`)
	f.settleDispatcher(t)
	if err := f.s.SweepDispatcherStalls(ctx, now); err != nil {
		t.Fatal(err)
	}
	canceled := count(`SELECT COUNT(*) FROM dispatcher_round WHERE canceled_at IS NOT NULL`)
	open := count(`SELECT COUNT(*) FROM dispatcher_round WHERE superseded_at IS NULL AND canceled_at IS NULL`)
	events := count(`SELECT COUNT(*) FROM event WHERE kind='` + dispatcherRoundCanceledEvent + `'`)
	distinct := count(`SELECT COUNT(DISTINCT json_extract(payload_json,'$.assignment_message_id')) FROM event WHERE kind='` + dispatcherRoundCanceledEvent + `'`)
	stallEvents := count(`SELECT COUNT(*) FROM event WHERE kind='` + dispatcherStallEventKind + `'`)
	messagesAfter := count(`SELECT COUNT(*) FROM message`)
	notesAfter := count(`SELECT COUNT(*) FROM note`)
	if canceled != dispatcherStallSweepLimit || open != total-dispatcherStallSweepLimit {
		t.Fatalf("canceled=%d open=%d; want %d and %d", canceled, open, dispatcherStallSweepLimit, total-dispatcherStallSweepLimit)
	}
	if events != dispatcherStallSweepLimit || distinct != dispatcherStallSweepLimit {
		t.Fatalf("cancel events=%d distinct=%d; want %d each", events, distinct, dispatcherStallSweepLimit)
	}
	if stallEvents != stallEventsBefore || messagesAfter != messagesBefore || notesAfter != notesBefore {
		t.Fatalf("first stale pass was not silent: stall events %d->%d messages %d->%d notes %d->%d",
			stallEventsBefore, stallEvents, messagesBefore, messagesAfter, notesBefore, notesAfter)
	}
	if got := count(`SELECT COUNT(*) FROM event WHERE kind='` + dispatcherRoundCanceledEvent + `'
		AND (json_extract(payload_json,'$.cause')<>'` + dispatcherRoundCauseAgedOut + `'
			OR json_extract(payload_json,'$.dispatcher_id')<>'` + f.dispatcher.ID + `'
			OR json_extract(payload_json,'$.room_id')<>room_id OR agent_id<>'` + f.dispatcher.ID + `'
			OR json_extract(payload_json,'$.responder_id') IS NOT NULL)`); got != 0 {
		t.Fatalf("cancel events with wrong payload = %d", got)
	}
}

func TestDispatcherStallSweepStaleCausePrecedence(t *testing.T) {
	ctx := context.Background()
	f := newStallFixture(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	old := now.Add(-dispatcherRoundStaleAfter - time.Hour).Format(timestampLayout)
	recent := now.Add(-time.Hour).Format(timestampLayout)
	alerted := now.Add(-time.Minute).Format(timestampLayout)
	closedRoom, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "closed stale", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	closedRound := f.assignmentIn(t, closedRoom.ID, "@stall-w1 closed", []string{f.workers[0].ID}, "")
	goneRound := f.assignment(t, "@stall-w1 gone and revoked", []string{f.workers[0].ID}, "")
	revokedRound := f.assignment(t, "@stall-w2 revoked", []string{f.workers[1].ID}, "")
	agedRound := f.assignment(t, "@stall-w3 aged", []string{f.workers[2].ID}, "")
	alertedAgedRound := f.assignment(t, "@stall-w4 alerted aged", []string{f.workers[3].ID}, "")
	malformedRound := f.assignment(t, "@stall-w2 malformed", []string{f.workers[1].ID}, "")
	for _, id := range []string{closedRound.ID, goneRound.ID, revokedRound.ID, agedRound.ID, alertedAgedRound.ID, malformedRound.ID} {
		if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET created_at=? WHERE assignment_message_id=?`, old, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, closedRoom.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET alerted_at=? WHERE assignment_message_id=?`, alerted, alertedAgedRound.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET expected_json='not-json' WHERE assignment_message_id=?`, malformedRound.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='agent' AND member_id=?`, timestamp(), f.room.ID, f.workers[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.workers[0].ID, f.workers[1].ID} {
		if _, err := f.s.db.Exec(`UPDATE agent SET revoked_at=? WHERE id=?`, timestamp(), id); err != nil {
			t.Fatal(err)
		}
	}
	alertedGoneRoom, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "alerted gone", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(ctx, alertedGoneRoom.ID, "agent", f.workers[0].ID); err != nil {
		t.Fatal(err)
	}
	alertedGoneRound := f.assignmentIn(t, alertedGoneRoom.ID, "@stall-w1 alerted gone recent", []string{f.workers[0].ID}, "")
	if _, err := f.s.db.Exec(`UPDATE dispatcher_round SET created_at=?,alerted_at=? WHERE assignment_message_id=?`, recent, alerted, alertedGoneRound.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='agent' AND member_id=?`, timestamp(), alertedGoneRoom.ID, f.workers[0].ID); err != nil {
		t.Fatal(err)
	}
	f.settleDispatcher(t)
	if err := f.s.SweepDispatcherStalls(ctx, now); err != nil {
		t.Fatal(err)
	}
	assertRoundCanceledCause(t, f, closedRound, dispatcherRoundCauseRoomClosed, "")
	assertRoundCanceledCause(t, f, goneRound, dispatcherRoundCauseGone, f.workers[0].ID)
	assertRoundCanceledCause(t, f, revokedRound, dispatcherRoundCauseRevoked, f.workers[1].ID)
	assertRoundCanceledCause(t, f, agedRound, dispatcherRoundCauseAgedOut, "")
	assertRoundCanceledCause(t, f, alertedAgedRound, dispatcherRoundCauseAgedOut, "")
	assertRoundCanceledCause(t, f, malformedRound, dispatcherRoundCauseAgedOut, "")
	assertRoundCanceledCause(t, f, alertedGoneRound, dispatcherRoundCauseGone, f.workers[0].ID)
}

func TestDispatcherRoundClosesWithClosedRoom(t *testing.T) {
	ctx := context.Background()
	f := newStallFixture(t)
	room, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "closing with a round", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignmentIn(t, room.ID, "@stall-w1 close with room", []string{f.workers[0].ID}, "")
	room, err = f.s.RoomByID(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.BeginRoomClose(ctx, room.ID, f.lead.ID, room.LifecycleRev, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance room close: err=%v failures=%v", err, failures)
	}
	assertRoundCanceledCause(t, f, a, dispatcherRoundCauseRoomClosed, "")
}

func TestDispatcherRoundAlertedCloseKeepsDeliveredNotice(t *testing.T) {
	ctx := context.Background()
	f := newStallFixture(t)
	room, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "alerted then closed", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignmentIn(t, room.ID, "@stall-w1 alerted close", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "done")
	f.settleDispatcher(t)
	if err := f.s.SweepDispatcherStalls(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	first, _ := f.expectNotice(t)
	var eventID, messageID, alertedAt string
	if err := f.s.db.QueryRow(`SELECT alerted_event_id,alerted_message_id,alerted_at FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).
		Scan(&eventID, &messageID, &alertedAt); err != nil {
		t.Fatal(err)
	}
	if eventID == "" || messageID == "" || alertedAt == "" {
		t.Fatalf("round was not alerted: event=%q message=%q at=%q", eventID, messageID, alertedAt)
	}
	room, err = f.s.RoomByID(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.BeginRoomClose(ctx, room.ID, f.lead.ID, room.LifecycleRev, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance room close: err=%v failures=%v", err, failures)
	}
	assertRoundCanceledCause(t, f, a, dispatcherRoundCauseRoomClosed, "")
	var gotEvent, gotMessage, gotAlerted string
	if err := f.s.db.QueryRow(`SELECT alerted_event_id,alerted_message_id,alerted_at FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).
		Scan(&gotEvent, &gotMessage, &gotAlerted); err != nil {
		t.Fatal(err)
	}
	if gotEvent != eventID || gotMessage != messageID || gotAlerted != alertedAt {
		t.Fatalf("closing changed alert fields: event %q->%q message %q->%q at %q->%q", eventID, gotEvent, messageID, gotMessage, alertedAt, gotAlerted)
	}
	if got := f.events(t); got != 1 {
		t.Fatalf("stall notices after close = %d, want 1", got)
	}
	var body string
	if err := f.s.db.QueryRow(`SELECT body FROM message WHERE id=?`, first.ID).Scan(&body); err != nil || body != first.Body {
		t.Fatalf("delivered notice message changed: %q err=%v", body, err)
	}
	if err := f.s.SweepDispatcherStalls(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t); got != 1 {
		t.Fatalf("stall notices after later sweep = %d, want 1", got)
	}
	assertRoundCanceledCause(t, f, a, dispatcherRoundCauseRoomClosed, "")
}

func TestDispatcherRoundCloseHookLeavesStoppedDispatcherRound(t *testing.T) {
	ctx := context.Background()
	f := newStallFixture(t)
	room, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "closing stopped dispatcher", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignmentIn(t, room.ID, "@stall-w1 stopped dispatcher", []string{f.workers[0].ID}, "")
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	room, err = f.s.RoomByID(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.BeginRoomClose(ctx, room.ID, f.lead.ID, room.LifecycleRev, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance room close: err=%v failures=%v", err, failures)
	}
	assertRoundCanceled(t, f, a, false, "stopped dispatcher round on room close")
}

func TestDispatcherRoundResponderLifecycleHooks(t *testing.T) {
	ctx := context.Background()

	t.Run("removed responder cancels only its rooms rounds", func(t *testing.T) {
		f := newStallFixture(t)
		a := f.assignment(t, "@stall-w1 removed", []string{f.workers[0].ID}, "")
		b := f.assignment(t, "@stall-w2 stays", []string{f.workers[1].ID}, "")
		if err := f.s.RemoveMember(ctx, f.room.ID, "agent", f.workers[0].ID); err != nil {
			t.Fatal(err)
		}
		assertRoundCanceledCause(t, f, a, dispatcherRoundCauseGone, f.workers[0].ID)
		assertRoundCanceled(t, f, b, false, "other responder round")
	})

	t.Run("stopped responder is not immediately canceled", func(t *testing.T) {
		f := newStallFixture(t)
		a := f.assignment(t, "@stall-w3 stopped", []string{f.workers[2].ID}, "")
		if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.workers[2].ID); err != nil {
			t.Fatal(err)
		}
		assertRoundCanceled(t, f, a, false, "stopped responder round")
	})

	t.Run("revoked responder cancels its rounds", func(t *testing.T) {
		f := newStallFixture(t)
		a := f.assignment(t, "@stall-w1 revoked", []string{f.workers[0].ID}, "")
		b := f.assignment(t, "@stall-w2 stays", []string{f.workers[1].ID}, "")
		if err := f.s.RevokeAgent(ctx, f.workers[0].ID); err != nil {
			t.Fatal(err)
		}
		assertRoundCanceledCause(t, f, a, dispatcherRoundCauseRevoked, f.workers[0].ID)
		assertRoundCanceled(t, f, b, false, "other responder round")
	})

	t.Run("revoked dispatcher keeps its own rounds for failover", func(t *testing.T) {
		f := newStallFixture(t)
		a := f.assignment(t, "@stall-w1 legacy self", []string{f.dispatcher.ID}, "")
		if err := f.s.RevokeAgent(ctx, f.dispatcher.ID); err != nil {
			t.Fatal(err)
		}
		assertRoundCanceled(t, f, a, false, "revoked dispatcher round")
	})
}
