package store

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
)

// assignerFixture holds a project whose task room is owned by the lead (a
// person created it), a worker the lead spawned, and a dispatcher that
// assigned the worker its current work.
type assignerFixture struct {
	s          *Store
	project    Project
	room       Room
	worker     Agent
	lead       Agent
	dispatcher Agent
}

func newAssignerFixture(t *testing.T) *assignerFixture {
	t.Helper()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "assigner", Folder: "/tmp/assigner"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_asg_worker','worker','Worker','work','worker')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_asg_lead','lead','Lead','lead','lead',1)`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_asg_disp','dispatcher','Dispatcher','dispatch','dispatcher',0,1)`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_asg','host','hash',1,1,'` + timestamp() + `')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_asg',?,'mch_asg',?)`, project.ID, filepath.Join(project.Folder, "checkout")); err != nil {
		t.Fatal(err)
	}
	f := &assignerFixture{s: s, project: project, room: room}
	mk := func(slug, roleID string) Agent {
		t.Helper()
		agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: project.ID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: "mch_asg", CheckoutID: "chk_asg", KeyHash: "key-" + slug, CreatedBy: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, "ses_"+slug, agent.ID, timestamp()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	f.worker = mk("asg-worker", "role_asg_worker")
	f.lead = mk("asg-lead", "role_asg_lead")
	f.dispatcher = mk("asg-dispatcher", "role_asg_disp")
	// The lead spawned the worker, so the worker's durable owner is the lead
	// while the room itself is lead-owned too: only the dispatcher's
	// assignment says who the work answers to. The room must be forced
	// lead-owned explicitly: inferTaskRoomOwner hands a person-created open
	// task room in a single-dispatcher project to that dispatcher when the
	// dispatcher is created (adoptUnownedTrack), which would make the
	// dispatcher the room's durable owner and hide the fallback these tests
	// pin.
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=NULL WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET created_by=?,assigner_agent_id=? WHERE id=?`, f.lead.ID, f.lead.ID, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

// assign posts the dispatcher's assignment in a room and returns it; the
// mention it carries is the assignment note the worker consumes.
func (f *assignerFixture) assign(t *testing.T, roomID, body string) Message {
	t.Helper()
	message, err := f.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: f.dispatcher.ID, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// consumeAndHandoff records the worker's settled turn that consumed the
// assignment note, its committed outbox row, and the handoff message it
// produced, and returns the handoff message.
func (f *assignerFixture) consumeAndHandoff(t *testing.T, assignment Message, roomID, body string, replyTo string) Message {
	t.Helper()
	ctx := context.Background()
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.worker.ID, SessionID: "ses_asg-worker", Generation: 0, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT OR IGNORE INTO turn_note(turn_id,note_id) SELECT ?,id FROM note WHERE agent_id=?`, turn.ID, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	outID := "out_asg_" + strconv.Itoa(int(assignment.No))
	if _, err := f.s.db.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,digest,state,dedupe_key)
		VALUES (?,?,0,0,?,?,?,'digest','committed',?)`, outID, turn.ID, f.worker.ID, roomID, body, outID); err != nil {
		t.Fatal(err)
	}
	message, err := f.s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "agent", AuthorID: f.worker.ID, Body: body, Handoff: true, ReplyTo: replyTo, SourceOutID: outID})
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// woken reports whether the agent holds a note for the message, the probe the
// wake tests use.
func (f *assignerFixture) woken(t *testing.T, agentID string, message Message) bool {
	t.Helper()
	_, err := f.s.NoteForAgentMessage(context.Background(), agentID, message.ID)
	return err == nil
}

// A dispatcher assigned the worker its work in the room; the worker's handoff
// answers the dispatcher, not the lead the room and the worker are owned by.
func TestHandoffWakesAssigningDispatcherNotLead(t *testing.T) {
	t.Parallel()
	f := newAssignerFixture(t)
	assignment := f.assign(t, f.room.ID, "@"+f.worker.Slug+" build the report")
	message := f.consumeAndHandoff(t, assignment, f.room.ID, "report done", "")
	if !f.woken(t, f.dispatcher.ID, message) {
		t.Fatal("the assigning dispatcher was not woken by the handoff")
	}
	if f.woken(t, f.lead.ID, message) {
		t.Fatal("the lead was woken by a handoff whose work a dispatcher assigned")
	}
}

// The assignment may sit in another room than the handoff: the turn's consumed
// assignment note still names the assigner.
func TestHandoffAcrossRoomsWakesAssigningDispatcherNotLead(t *testing.T) {
	t.Parallel()
	f := newAssignerFixture(t)
	ctx := context.Background()
	other, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "other", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []Agent{f.worker, f.dispatcher, f.lead} {
		if err := f.s.AddMember(ctx, other.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Seating the dispatcher anywhere re-adopts every still-unowned open task
	// room of the project (AddMember calls adoptUnownedTrack), which would
	// hand the lead-owned handoff room back to the dispatcher and hide the
	// note-author fallback this test pins; force it lead-owned again.
	if _, err := f.s.db.Exec(`UPDATE room SET assigner_agent_id=NULL WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	assignment := f.assign(t, other.ID, "@"+f.worker.Slug+" build the report")
	message := f.consumeAndHandoff(t, assignment, f.room.ID, "report done", "")
	if !f.woken(t, f.dispatcher.ID, message) {
		t.Fatal("the assigning dispatcher was not woken by the cross-room handoff")
	}
	if f.woken(t, f.lead.ID, message) {
		t.Fatal("the lead was woken by a cross-room handoff whose work a dispatcher assigned")
	}
}

// A handoff that replies to the assignment answers its author directly: the
// reply's author is the assigner, and the handoff wake is never stopped by the
// reply hop guard.
func TestHandoffReplyingToAssignmentWakesItsAuthor(t *testing.T) {
	t.Parallel()
	f := newAssignerFixture(t)
	assignment := f.assign(t, f.room.ID, "@"+f.worker.Slug+" build the report")
	message := f.consumeAndHandoff(t, assignment, f.room.ID, "report done", assignment.ID)
	if !f.woken(t, f.dispatcher.ID, message) {
		t.Fatal("the replied-to assigner was not woken by the handoff")
	}
	if f.woken(t, f.lead.ID, message) {
		t.Fatal("the lead was woken by a handoff that replies to its assigner")
	}
}

// Two agents addressed the worker in the turn, so no single assigner is known:
// the handoff falls back to the room's durable owner, the lead here.
func TestAmbiguousAssignmentKeepsDurableOwner(t *testing.T) {
	t.Parallel()
	f := newAssignerFixture(t)
	peer, err := f.s.CreateAgent(context.Background(), Agent{Slug: "asg-peer", ProjectID: f.project.ID, RoleID: "role_asg_worker", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: "mch_asg", CheckoutID: "chk_asg", KeyHash: "key-peer", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(context.Background(), f.room.ID, "agent", peer.ID); err != nil {
		t.Fatal(err)
	}
	assignment := f.assign(t, f.room.ID, "@"+f.worker.Slug+" build the report")
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: peer.ID, Body: "and @" + f.worker.Slug + " check the numbers"}); err != nil {
		t.Fatal(err)
	}
	message := f.consumeAndHandoff(t, assignment, f.room.ID, "report done", "")
	if !f.woken(t, f.lead.ID, message) {
		t.Fatal("the durable owner was not woken when the assigner was ambiguous")
	}
}

// An assigner that is no longer a healthy manager cannot take the handoff:
// the durable owner's healthy-lead fallback stands.
func TestUnavailableAssignerFallsToDurableOwner(t *testing.T) {
	t.Parallel()
	f := newAssignerFixture(t)
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	assignment := f.assign(t, f.room.ID, "@"+f.worker.Slug+" build the report")
	message := f.consumeAndHandoff(t, assignment, f.room.ID, "report done", "")
	if !f.woken(t, f.lead.ID, message) {
		t.Fatal("the healthy lead was not woken when the assigner was unavailable")
	}
}

// In a chat between agents the handoff wakes the other agent and nobody else,
// whatever ownership says.
func TestAgentChatHandoffWakesPeerOnly(t *testing.T) {
	t.Parallel()
	f := newAssignerFixture(t)
	ctx := context.Background()
	chat, err := f.s.CreateRoom(ctx, Room{ProjectID: AgentDMProjectID, Kind: "dm", Title: "worker & dispatcher", CreatedBy: "system"})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []Agent{f.worker, f.dispatcher} {
		if err := f.s.AddMember(ctx, chat.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	assignment := f.assign(t, chat.ID, "@"+f.worker.Slug+" build the report")
	message := f.consumeAndHandoff(t, assignment, chat.ID, "report done", "")
	if !f.woken(t, f.dispatcher.ID, message) {
		t.Fatal("the chat peer was not woken by the handoff")
	}
	if f.woken(t, f.lead.ID, message) {
		t.Fatal("the lead was woken by a handoff in an agent chat")
	}
}
