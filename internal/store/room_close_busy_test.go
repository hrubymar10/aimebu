package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

type busyCloseFixture struct {
	s       *Store
	project Project
	closing Room
	dest    Room
	other   Room
	worker  Agent
	lead    Agent
}

func newBusyCloseFixture(t *testing.T) busyCloseFixture {
	t.Helper()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	f := seedExecution(t, s)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_busy','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(f.project.ID, "usr_busy") }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM turn_note WHERE turn_id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM turn WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM note WHERE agent_id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	closing, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "closing busy", CreatedBy: "usr_busy"})
	if err != nil {
		t.Fatal(err)
	}
	dest, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "destination", CreatedBy: "usr_busy"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "other", CreatedBy: "usr_busy"})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := s.CreateAgent(ctx, Agent{Slug: "busycloselead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "busy_lead_hash", CreatedBy: "usr_busy"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	for _, room := range []string{closing.ID, dest.ID, other.ID} {
		if err := s.AddMember(ctx, room, "agent", f.agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=?,desired='active',observed='idle' WHERE id=?`, closing.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	return busyCloseFixture{s: s, project: f.project, closing: closing, dest: dest, other: other, worker: f.agent, lead: lead}
}

func (f busyCloseFixture) addTaskRoom(t *testing.T, title string) Room {
	t.Helper()
	ctx := context.Background()
	room, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: title, CreatedBy: "usr_busy"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(ctx, room.ID, "agent", f.worker.ID); err != nil {
		t.Fatal(err)
	}
	return room
}

func (f busyCloseFixture) startRunningTurnAt(t *testing.T, roomID, at string) Turn {
	t.Helper()
	turn, err := f.s.RecordTurn(context.Background(), Turn{AgentID: f.worker.ID, SessionID: "ses_test", Generation: 0,
		RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, at, turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, f.worker.ID); err != nil {
		t.Fatal(err)
	}
	return turn
}

func (f busyCloseFixture) startQueuedTurnAt(t *testing.T, roomID, at string) Turn {
	t.Helper()
	turn, err := f.s.RecordTurn(context.Background(), Turn{AgentID: f.worker.ID, SessionID: "ses_test", Generation: 0,
		RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, at, turn.ID); err != nil {
		t.Fatal(err)
	}
	return turn
}

func (f busyCloseFixture) startCommandAt(t *testing.T, id, roomID, state, at string) {
	t.Helper()
	if _, err := f.s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
		VALUES (?,?,0,'mch_test',?,?,'sleep 1','.',60,?,?)`, id, f.worker.ID, f.project.ID, roomID, state, at); err != nil {
		t.Fatal(err)
	}
}

func (f busyCloseFixture) queueNoteAt(t *testing.T, roomID, at string) Note {
	t.Helper()
	ctx := context.Background()
	message, err := f.s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "user", AuthorID: "usr_busy", Body: "please work here"})
	if err != nil {
		t.Fatal(err)
	}
	note, err := f.s.NoteForAgentMessage(ctx, f.worker.ID, message.ID)
	if errors.Is(err, sql.ErrNoRows) {
		note, err = f.s.InsertNote(ctx, Note{AgentID: f.worker.ID, MessageID: message.ID, RoomID: roomID, WakeReason: "human_message"})
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE note SET created_at=? WHERE id=?`, at, note.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE message SET created_at=? WHERE id=?`, at, message.ID); err != nil {
		t.Fatal(err)
	}
	return note
}

func (f busyCloseFixture) closeTool(t *testing.T, actor string, cascade bool) error {
	t.Helper()
	return f.s.Tx(context.Background(), func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(f.closing.ID, actor, 0, cascade, "")
		return err
	})
}

func (f busyCloseFixture) close(t *testing.T, actor string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := f.s.BeginRoomClose(ctx, f.closing.ID, actor, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, failures, err := f.s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance close: err=%v failures=%v", err, failures)
	}
	room, err := f.s.RoomByID(ctx, f.closing.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("closing room=%+v err=%v", room, err)
	}
}

func (f busyCloseFixture) workerState(t *testing.T) (desired, observed, home string) {
	t.Helper()
	if err := f.s.db.QueryRow(`SELECT desired,observed,COALESCE(home_room_id,'') FROM agent WHERE id=?`, f.worker.ID).Scan(&desired, &observed, &home); err != nil {
		t.Fatal(err)
	}
	return desired, observed, home
}

func (f busyCloseFixture) requireRoomUnchanged(t *testing.T) {
	t.Helper()
	room, err := f.s.RoomByID(context.Background(), f.closing.ID)
	if err != nil {
		t.Fatal(err)
	}
	if room.Lifecycle != "open" || room.LifecycleRev != 0 {
		t.Fatalf("room lifecycle=%q rev=%d, want open at rev 0", room.Lifecycle, room.LifecycleRev)
	}
	var closingEvents int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE room_id=? AND kind IN ('room_closing','room_close_agent_paused')`, f.closing.ID).Scan(&closingEvents); err != nil {
		t.Fatal(err)
	}
	if closingEvents != 0 {
		t.Fatalf("refused close wrote %d closing events", closingEvents)
	}
}

func TestRoomCloseToolRefusesWorkerWithTurnInAnotherOpenRoom(t *testing.T) {
	for _, running := range []bool{true, false} {
		name := "pending turn"
		if running {
			name = "running turn"
		}
		t.Run(name, func(t *testing.T) {
			f := newBusyCloseFixture(t)
			var turn Turn
			if running {
				turn = f.startRunningTurnAt(t, f.dest.ID, timestamp())
			} else {
				turn = f.startQueuedTurnAt(t, f.dest.ID, timestamp())
			}
			err := f.closeTool(t, f.lead.ID, false)
			if err == nil {
				t.Fatal("close_room succeeded with a worker busy in another open room")
			}
			text := err.Error()
			for _, want := range []string{f.worker.ID, f.dest.ID, "turn"} {
				if !strings.Contains(text, want) {
					t.Fatalf("refusal %q does not name %q", text, want)
				}
			}
			if !strings.Contains(text, "force: true") || !strings.Contains(text, "wait") {
				t.Fatalf("refusal does not say to wait or use force: true: %q", text)
			}
			f.requireRoomUnchanged(t)
			desired, _, home := f.workerState(t)
			if desired != "active" || home != f.closing.ID {
				t.Fatalf("worker desired=%q home=%q, want unchanged active in %s", desired, home, f.closing.ID)
			}
			var exec, roomID string
			if err := f.s.db.QueryRow(`SELECT exec,room_id FROM turn WHERE id=?`, turn.ID).Scan(&exec, &roomID); err != nil {
				t.Fatal(err)
			}
			wantExec := "pending"
			if running {
				wantExec = "running"
			}
			if exec != wantExec || roomID != f.dest.ID {
				t.Fatalf("turn exec=%q room=%q, want %q in %s", exec, roomID, wantExec, f.dest.ID)
			}
		})
	}
}

func TestRoomCloseToolRefusesWorkerWithOpenCommandInAnotherOpenRoom(t *testing.T) {
	for _, state := range []string{"queued", "running"} {
		t.Run(state+" command", func(t *testing.T) {
			f := newBusyCloseFixture(t)
			f.startCommandAt(t, "job_busy", f.dest.ID, state, timestamp())
			err := f.closeTool(t, f.lead.ID, false)
			if err == nil {
				t.Fatal("close_room succeeded with a worker's command open in another open room")
			}
			text := err.Error()
			for _, want := range []string{f.worker.ID, f.dest.ID, "command"} {
				if !strings.Contains(text, want) {
					t.Fatalf("refusal %q does not name %q", text, want)
				}
			}
			f.requireRoomUnchanged(t)
			desired, _, home := f.workerState(t)
			if desired != "active" || home != f.closing.ID {
				t.Fatalf("worker desired=%q home=%q, want unchanged active in %s", desired, home, f.closing.ID)
			}
			var got string
			if err := f.s.db.QueryRow(`SELECT state FROM command_job WHERE id='job_busy'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != state {
				t.Fatalf("command state=%q, want %q", got, state)
			}
		})
	}
}

func TestRoomCloseToolListsTurnAndCommandBusyElsewhere(t *testing.T) {
	f := newBusyCloseFixture(t)
	f.startRunningTurnAt(t, f.dest.ID, timestamp())
	f.startCommandAt(t, "job_busy", f.other.ID, "running", timestamp())
	err := f.closeTool(t, f.lead.ID, false)
	if err == nil {
		t.Fatal("close_room succeeded with a worker busy in two other open rooms")
	}
	text := err.Error()
	for _, want := range []string{f.dest.ID, "turn", f.other.ID, "command"} {
		if !strings.Contains(text, want) {
			t.Fatalf("refusal %q does not name %q", text, want)
		}
	}
	f.requireRoomUnchanged(t)
}

func TestRoomCloseToolAllowsWorkerBusyOnlyInClosingRoom(t *testing.T) {
	f := newBusyCloseFixture(t)
	f.startRunningTurnAt(t, f.closing.ID, timestamp())
	if err := f.closeTool(t, f.lead.ID, false); err != nil {
		t.Fatalf("close_room refused a worker busy only in the room being closed: %v", err)
	}
	room, err := f.s.RoomByID(context.Background(), f.closing.ID)
	if err != nil || room.Lifecycle != "closing" {
		t.Fatalf("room=%+v err=%v, want closing", room, err)
	}
	desired, _, _ := f.workerState(t)
	if desired != "not_accepting" {
		t.Fatalf("worker desired=%q, want not_accepting", desired)
	}
}

func TestRoomCloseToolAllowsWorkerWithOnlyQueuedNoteElsewhere(t *testing.T) {
	f := newBusyCloseFixture(t)
	note := f.queueNoteAt(t, f.dest.ID, timestamp())
	if err := f.closeTool(t, f.lead.ID, false); err != nil {
		t.Fatalf("close_room refused a worker whose only other work is a queued note: %v", err)
	}
	room, err := f.s.RoomByID(context.Background(), f.closing.ID)
	if err != nil || room.Lifecycle != "closing" {
		t.Fatalf("room=%+v err=%v, want closing", room, err)
	}
	var state string
	if err := f.s.db.QueryRow(`SELECT state FROM note WHERE id=?`, note.ID).Scan(&state); err != nil || state != "queued" {
		t.Fatalf("note state=%q err=%v, want queued", state, err)
	}
}

func TestRoomCloseToolCascadeDoesNotCountRoomsClosingInSameCall(t *testing.T) {
	f := newBusyCloseFixture(t)
	child := f.addTaskRoom(t, "child closing with parent")
	nestRoomForTest(t, f.s, child.ID, f.closing.ID)
	f.startRunningTurnAt(t, child.ID, timestamp())
	if err := f.closeTool(t, f.lead.ID, true); err != nil {
		t.Fatalf("close_room cascade refused a worker busy in a room closing in the same call: %v", err)
	}
	for _, id := range []string{f.closing.ID, child.ID} {
		room, err := f.s.RoomByID(context.Background(), id)
		if err != nil || room.Lifecycle != "closing" {
			t.Fatalf("room %s=%+v err=%v, want closing", id, room, err)
		}
	}
}

func TestPersonRoomCloseStillClosesWithWorkerBusyElsewhere(t *testing.T) {
	f := newBusyCloseFixture(t)
	f.startRunningTurnAt(t, f.dest.ID, timestamp())
	if _, _, err := f.s.BeginRoomClose(context.Background(), f.closing.ID, "usr_busy", 0, false); err != nil {
		t.Fatalf("person close refused: %v", err)
	}
	room, err := f.s.RoomByID(context.Background(), f.closing.ID)
	if err != nil || room.Lifecycle != "closing" {
		t.Fatalf("room=%+v err=%v, want closing", room, err)
	}
	desired, _, _ := f.workerState(t)
	if desired != "not_accepting" {
		t.Fatalf("worker desired=%q, want not_accepting", desired)
	}
}

func TestRoomCloseStopsWorkerWithNoWorkElsewhere(t *testing.T) {
	f := newBusyCloseFixture(t)
	f.close(t, "usr_busy")
	desired, observed, home := f.workerState(t)
	if desired != "stopped" || observed != "stopped" || home != f.closing.ID {
		t.Fatalf("worker desired=%q observed=%q home=%q, want stopped in the closed home", desired, observed, home)
	}
	messages, err := f.s.ListMessagesAfter(context.Background(), f.closing.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		if strings.Contains(message.Body, "stopped because the room closed; resume with `resume_agent`") {
			found = true
		}
	}
	if !found {
		t.Fatal("closing the room did not post the worker stop notice")
	}
}

func TestRoomCloseToolForceStopsWorkerBusyElsewhere(t *testing.T) {
	f := newBusyCloseFixture(t)
	f.startRunningTurnAt(t, f.dest.ID, timestamp())
	if err := f.s.Tx(context.Background(), func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsToolWithForce(f.closing.ID, f.lead.ID, 0, false, true, "")
		return err
	}); err != nil {
		t.Fatalf("forced close refused: %v", err)
	}
	room, err := f.s.RoomByID(context.Background(), f.closing.ID)
	if err != nil || room.Lifecycle != "closing" {
		t.Fatalf("forced close room=%+v err=%v, want closing", room, err)
	}
	desired, _, _ := f.workerState(t)
	if desired != "not_accepting" {
		t.Fatalf("worker desired=%q, want not_accepting after forced close", desired)
	}
	if _, failures, err := f.s.AdvanceRoomClosures(context.Background(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance forced close: err=%v failures=%v", err, failures)
	}
	room, err = f.s.RoomByID(context.Background(), f.closing.ID)
	if err != nil || room.Lifecycle != "closed" {
		t.Fatalf("forced close room=%+v err=%v, want closed", room, err)
	}
	desired, observed, _ := f.workerState(t)
	if desired != "stopped" || observed != "interrupting" {
		t.Fatalf("worker desired=%q observed=%q, want stopping after forced close advances", desired, observed)
	}
}
