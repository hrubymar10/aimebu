package store

import (
	"context"
	"strconv"
	"testing"
)

// idleDispatcher adds a dispatcher to the wake fixture's room, healthy and
// able to spawn, so it can take a worker's idle notice.
func idleDispatcher(t *testing.T, s *Store, project Project, room Room, slug string) Agent {
	t.Helper()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_idle_disp','idle-dispatcher','Dispatcher','body','dispatcher',0,1)`); err != nil {
		t.Fatal(err)
	}
	dispatcher, err := s.CreateAgent(context.Background(), Agent{Slug: slug, ProjectID: project.ID, RoleID: "role_idle_disp", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: "mch_wake", CheckoutID: "chk_wake", KeyHash: "key-" + slug, CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(context.Background(), room.ID, "agent", dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, "ses_"+slug, dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	return dispatcher
}

// consumeIdleAssignment records the worker's settled turn that consumed every
// note addressed to it, so the sweep can read the assignment's author from the
// turn. The notes end done the way a settling turn ends its in_turn notes, so
// the sweep's queued-note guard (a wakeup still coming) does not hold the
// notice back.
func consumeIdleAssignment(t *testing.T, s *Store, worker Agent, sessionID, roomID string, minutesAgo int) Turn {
	t.Helper()
	turn := settleIdleTurn(t, s, worker, sessionID, roomID, minutesAgo)
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO turn_note(turn_id,note_id) SELECT ?,id FROM note WHERE agent_id=?`, turn.ID, worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=? AND state IN ('queued','dispatched','in_turn')`, worker.ID); err != nil {
		t.Fatal(err)
	}
	return turn
}

// A dispatcher assigned the lead-spawned worker its work; the idle notice
// names the dispatcher as the manager, not the lead the worker is owned by.
func TestIdleNoticeGoesToAssigningDispatcher(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	dispatcher := idleDispatcher(t, s, project, room, "idle-dispatcher")
	idleSpawner(t, s, one, lead)
	message, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: dispatcher.ID, Body: "@" + one.Slug + " build the report"})
	if err != nil {
		t.Fatal(err)
	}
	consumeIdleAssignment(t, s, one, "ses_one", room.ID, 20)
	// The suffix names the worker's own last message in the room; this worker
	// has not spoken, so the notice carries no suffix.
	noticeRoom := expectIdleNotice(t, s, one, dispatcher, "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:35Z with no handoff")
	if noticeRoom != room.ID {
		t.Fatalf("notice room = %q, want the assignment room %q", noticeRoom, room.ID)
	}
	if _, err := s.NoteForAgentMessage(context.Background(), lead.ID, message.ID); err == nil {
		t.Fatal("the lead took an idle notice for work a dispatcher assigned")
	}
}

// The worker's interim reply linked to the assignment shows the assigner
// already holds the progress report: no false no-handoff notice reaches the
// lead, and the notice the stretch owes names the assigner.
func TestInterimReplyKeepsFalseNoticeFromTheLead(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	dispatcher := idleDispatcher(t, s, project, room, "idle-dispatcher")
	idleSpawner(t, s, one, lead)
	assignment, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: dispatcher.ID, Body: "@" + one.Slug + " build the report"})
	if err != nil {
		t.Fatal(err)
	}
	consumeIdleAssignment(t, s, one, "ses_one", room.ID, 20)
	reply, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "halfway there", ReplyTo: assignment.ID})
	if err != nil {
		t.Fatal(err)
	}
	expectIdleNotice(t, s, one, dispatcher, "worker @"+one.ID+" managed by @"+dispatcher.ID+" idle since 10:35Z with no handoff, last message #"+strconv.Itoa(int(reply.No)))
	if _, err := s.NoteForAgentMessage(context.Background(), lead.ID, assignment.ID); err == nil {
		t.Fatal("the lead was woken with the assigner's notice")
	}
}

// After the worker moved to another dispatcher, the stale assignment's author
// is not woken: the notice follows the worker's current owner.
func TestIdleNoticeAfterReassignmentFollowsNewOwner(t *testing.T) {
	t.Parallel()
	s, project, room, one, lead := wakeFixture(t)
	dispatcher := idleDispatcher(t, s, project, room, "idle-dispatcher")
	other := idleDispatcher(t, s, project, room, "idle-dispatcher-2")
	idleSpawner(t, s, one, lead)
	assignment, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: dispatcher.ID, Body: "@" + one.Slug + " build the report"})
	if err != nil {
		t.Fatal(err)
	}
	consumeIdleAssignment(t, s, one, "ses_one", room.ID, 20)
	if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=?,assigner_changed_seq=(SELECT MAX(seq)+1 FROM message) WHERE id=?`, other.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	// The suffix names the worker's own last message in the room; this worker
	// has not spoken, so the notice carries no suffix even though the stale
	// assignment is the room's newest message.
	expectIdleNotice(t, s, one, other, "worker @"+one.ID+" managed by @"+other.ID+" idle since 10:35Z with no handoff")
	if _, err := s.NoteForAgentMessage(context.Background(), dispatcher.ID, assignment.ID); err == nil {
		t.Fatal("the old assigner took the notice after the worker moved")
	}
}
