package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The migration gives every existing room a purpose: general for the flow's coordination rooms and a task room named general,
// research for a task room whose only agents besides leads are researchers, and task for everything else.
func TestRoomPurposeMigrationBackfills(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "purpose.sqlite"), 125)
	defer db.Close()
	db.SetMaxOpenConns(1)
	statements := []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/one','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
	}
	for i, role := range []string{"role_leader_default", "role_researcher_default", "role_worker_default"} {
		id := []string{"lead", "res", "work"}[i]
		statements = append(statements,
			`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c_`+id+`','p1','m1','/tmp/one/`+id+`')`,
			`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
			 VALUES ('`+id+`','`+id+`','p1','`+role+`','fake','test','test','fake','m1','c_`+id+`','hash','owner','2026-01-01T00:00:00Z')`)
	}
	rooms := []struct{ id, kind, title, key string }{
		{"home", "home", "one", ""}, {"plain", "task", "build it", ""}, {"named", "task", "general", ""}, {"routing", "task", "routing", "routing"},
		{"advice", "task", "advice", "advice"}, {"lobby", "lobby", "lobby", ""}, {"research", "task", "compare", ""}, {"mixed", "task", "mixed", ""},
		{"leadonly", "task", "leadonly", ""}, {"gone", "task", "gone", ""},
	}
	for _, room := range rooms {
		statements = append(statements, `INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at,team_flow_room_key) VALUES ('`+room.id+`','p1',0,'`+room.kind+`','`+room.title+`','owner','2026-01-01T00:00:00Z','`+room.key+`')`)
	}
	member := func(room, agent, left string) string {
		leftAt := "NULL"
		if left != "" {
			leftAt = "'" + left + "'"
		}
		return `INSERT INTO room_member(room_id,member_kind,member_id,joined_at,left_at) VALUES ('` + room + `','agent','` + agent + `','now',` + leftAt + `)`
	}
	statements = append(statements,
		member("research", "lead", ""), member("research", "res", ""),
		member("mixed", "res", ""), member("mixed", "work", ""),
		member("leadonly", "lead", ""),
		member("gone", "res", ""), member("gone", "work", "2026-01-02T00:00:00Z"))
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"home": "task", "plain": "task", "named": "general", "routing": "general", "advice": "general", "lobby": "task",
		"research": "research", "mixed": "task", "leadonly": "task", "gone": "research"}
	for id, purpose := range want {
		var got string
		if err := db.QueryRowContext(ctx, `SELECT purpose FROM room WHERE id=?`, id).Scan(&got); err != nil || got != purpose {
			t.Errorf("room %s purpose = %q, %v; want %q", id, got, err, purpose)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE room SET purpose='bogus' WHERE id='plain'`); err == nil {
		t.Error("a purpose outside task, research and general was accepted")
	}
}

func TestCreateRoomKeepsPurposeAndRefusesUnknown(t *testing.T) {
	s, _ := testStore(t, Options{})
	project, home, _ := fixture(t, s)
	ctx := context.Background()
	make := func(kind, purpose string) (Room, error) {
		return s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: home.ID, Kind: kind, Title: kind + purpose, CreatedBy: "usr_test", Purpose: purpose})
	}
	for want, ask := range map[string]string{"task": "", "research": "research", "general": "general"} {
		room, err := make("task", ask)
		if err != nil || room.Purpose != want {
			t.Fatalf("task room asked %q: %+v, %v; want purpose %q", ask, room, err, want)
		}
		stored, err := s.RoomByID(ctx, room.ID)
		if err != nil || stored.Purpose != want {
			t.Fatalf("stored purpose for %q = %q, %v", ask, stored.Purpose, err)
		}
	}
	if room, err := make("home", "research"); err != nil || room.Purpose != "task" {
		t.Fatalf("a room that is not a task room keeps the default purpose: %+v, %v", room, err)
	}
	if _, err := make("task", "urgent"); err == nil {
		t.Fatal("an unknown purpose was accepted")
	}
}

// The created-room notice names the room by its stored purpose; only an unknown purpose falls back to a plain "room".
// The empty ask never reaches the helper for a stored room: CreateRoom normalizes it to the default, task.
func TestRoomNoticeNounFallsBackToRoom(t *testing.T) {
	for purpose, want := range map[string]string{"urgent": "room", RoomPurposeTask: "task room", RoomPurposeResearch: "research room", RoomPurposeGeneral: "general room"} {
		if got := roomNoticeNoun(purpose); got != want {
			t.Fatalf("roomNoticeNoun(%q) = %q, want %q", purpose, got, want)
		}
	}
}

// The person's room list says whether an agent is working in the room, and how many unread agent messages name the person or reply to them.
func TestRoomListReportsWorkingAndAddressedUnread(t *testing.T) {
	s, room, ctx := notifyFixture(t)
	view := notifyView(t, s, ctx, room, "one")
	if view.Working || view.UnreadAddressed != 0 {
		t.Fatalf("a quiet room: %+v", view)
	}
	own, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "one", Body: "my question"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ body, reply string }{{"chatter", ""}, {"more chatter", ""}, {"@one look", ""}, {"an answer", own.ID}} {
		if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "agt_two", Body: item.body, ReplyTo: item.reply}); err != nil {
			t.Fatal(err)
		}
	}
	if view = notifyView(t, s, ctx, room, "one"); view.UnreadCount != 4 || view.UnreadAddressed != 2 {
		t.Fatalf("unread=%d addressed=%d, want 4 and 2", view.UnreadCount, view.UnreadAddressed)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "two", Body: "@one a person's mention"}); err != nil {
		t.Fatal(err)
	}
	if view = notifyView(t, s, ctx, room, "one"); view.UnreadCount != 4 || view.UnreadAddressed != 3 {
		t.Fatalf("after a person's mention: unread=%d addressed=%d, want 4 and 3", view.UnreadCount, view.UnreadAddressed)
	}
	if other := notifyView(t, s, ctx, room, "two"); other.UnreadAddressed != 0 {
		t.Fatalf("someone else's addressed count = %d", other.UnreadAddressed)
	}
	state, err := s.MarkRoomRead(ctx, "one", room.ID, 0)
	if err != nil || state.UnreadAddressed != 0 || state.UnreadCount != 0 {
		t.Fatalf("after reading: %+v, %v", state, err)
	}
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1',?,'m1','/tmp/test')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('a1','a1',?,'role_worker_default','fake','test','test','fake','m1','c1','hash','owner','now')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('s1','a1',0,'fresh_with_history','now')`,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle) VALUES ('t_done','a1','s1',0,'` + room.ID + `',1,'normal','exited','completed','settled')`,
	} {
		args := []any{}
		if len(statement) > 30 && (statement[:21] == "INSERT INTO checkout(" || statement[:18] == "INSERT INTO agent(") {
			args = append(args, room.ProjectID)
		}
		if _, err := s.db.Exec(statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if view = notifyView(t, s, ctx, room, "one"); view.Working {
		t.Fatal("a finished turn counts as working")
	}
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('t_run','a1','s1',0,?,2,'normal','running')`, room.ID); err != nil {
		t.Fatal(err)
	}
	if view = notifyView(t, s, ctx, room, "one"); !view.Working || view.WorkingAgents != 1 {
		t.Fatalf("a running turn is not reported as working: %+v", view)
	}
}

// The room list counts the agents that are in a turn in each room: two in one room and one in another make three across the project.
func TestRoomListCountsWorkingAgentsPerRoom(t *testing.T) {
	s, room, ctx := notifyFixture(t)
	other, err := s.CreateRoom(ctx, Room{ProjectID: room.ProjectID, ParentID: room.ParentID, Kind: "task", Title: "second", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1',?,'m1','/tmp/test')`}
	for _, id := range []string{"a1", "a2", "a3"} {
		statements = append(statements,
			`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,observed) VALUES ('`+id+`','`+id+`',?,'role_worker_default','fake','test','test','fake','m1','c1','hash','owner','now','in_turn')`,
			`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('s_`+id+`','`+id+`',0,'fresh_with_history','now')`)
	}
	// a1 also has a finished turn in the same room: only an active turn counts, and an agent has at most one active turn (a unique index on turn.agent_id), so DISTINCT is a guard.
	statements = append(statements,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle) VALUES ('t_a1_done','a1','s_a1',0,'`+room.ID+`',2,'normal','exited','completed','settled')`)
	for id, place := range map[string]string{"a1": room.ID, "a2": room.ID, "a3": other.ID} {
		statements = append(statements, `INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('t_`+id+`','`+id+`','s_`+id+`',0,'`+place+`',1,'normal','running')`)
	}
	for _, statement := range statements {
		args := []any{}
		if strings.HasPrefix(statement, "INSERT INTO checkout(") || strings.HasPrefix(statement, "INSERT INTO agent(") {
			args = append(args, room.ProjectID)
		}
		if _, err := s.db.Exec(statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	quiet, err := s.CreateRoom(ctx, Room{ProjectID: room.ProjectID, ParentID: room.ParentID, Kind: "task", Title: "quiet", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := s.RoomsForUserProject(ctx, room.ProjectID, "one")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Room{}
	for _, view := range listed {
		byID[view.ID] = view
	}
	first, second, quietView := byID[room.ID], byID[other.ID], byID[quiet.ID]
	if first.WorkingAgents != 2 || second.WorkingAgents != 1 || !first.Working || !second.Working {
		t.Fatalf("working agents: first=%d second=%d, want 2 (a1's finished turn does not count) and 1", first.WorkingAgents, second.WorkingAgents)
	}
	if first.WorkingAgents+second.WorkingAgents != 3 {
		t.Fatalf("the project's two rooms sum to %d, want 3", first.WorkingAgents+second.WorkingAgents)
	}
	// A room whose agents work elsewhere has none, and working is working_agents > 0 for every room.
	for _, view := range []Room{first, second, quietView} {
		if view.Working != (view.WorkingAgents > 0) {
			t.Fatalf("room %s: working=%v with working_agents=%d", view.Title, view.Working, view.WorkingAgents)
		}
	}
	if quietView.WorkingAgents != 0 {
		t.Fatalf("a room whose agents work elsewhere reports %d working agents", quietView.WorkingAgents)
	}
}

// A running long command (run_command) counts as work: the room's working_agents counts the agent with a running command in it even when the agent
// has no turn, a command that is queued or finished does not count, and an agent working by turn and command in one room is still one agent.
func TestRoomListCountsRunningCommandsAsWorking(t *testing.T) {
	s, room, ctx := notifyFixture(t)
	statements := []string{`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1',?,'m1','/tmp/test')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,observed) VALUES ('a1','a1',?,'role_worker_default','fake','test','test','fake','m1','c1','hash','owner','now','idle')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('s_a1','a1',0,'fresh_with_history','now')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at) VALUES ('j_run','a1',0,'m1',?,?,'go test ./...','.',3600,'running','now')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at) VALUES ('j_queued','a1',0,'m1',?,?,'go vet ./...','.',3600,'queued','now')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,exit_code,created_at) VALUES ('j_done','a1',0,'m1',?,?,'make test','.',3600,'done',0,'now')`}
	for _, statement := range statements {
		args := []any{}
		if strings.HasPrefix(statement, "INSERT INTO checkout(") || strings.HasPrefix(statement, "INSERT INTO agent(") {
			args = append(args, room.ProjectID)
		}
		if strings.HasPrefix(statement, "INSERT INTO command_job(") {
			args = append(args, room.ProjectID, room.ID)
		}
		if _, err := s.db.Exec(statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if view := notifyView(t, s, ctx, room, "one"); !view.Working || view.WorkingAgents != 1 {
		t.Fatalf("a running command does not count as work: working=%v working_agents=%d", view.Working, view.WorkingAgents)
	}
	// The agent starts a turn too: turn and command are one agent's work, so the count stays one.
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('t_a1','a1','s_a1',0,?,1,'normal','running')`, room.ID); err != nil {
		t.Fatal(err)
	}
	if view := notifyView(t, s, ctx, room, "one"); view.WorkingAgents != 1 {
		t.Fatalf("turn and command of one agent count %d, want 1", view.WorkingAgents)
	}
	// The command ends: the running turn keeps the room working.
	if _, err := s.db.Exec(`UPDATE command_job SET state='done',exit_code=0 WHERE id='j_run'`); err != nil {
		t.Fatal(err)
	}
	if view := notifyView(t, s, ctx, room, "one"); !view.Working || view.WorkingAgents != 1 {
		t.Fatalf("a finished command must not keep the room working: working=%v working_agents=%d", view.Working, view.WorkingAgents)
	}
	// The turn ends too: with nothing pending or running the room is idle again.
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited' WHERE id='t_a1'`); err != nil {
		t.Fatal(err)
	}
	if view := notifyView(t, s, ctx, room, "one"); view.Working {
		t.Fatal("a room whose agent has neither a turn nor a running command is idle")
	}
}

// An agent's room list carries each room's purpose too, not the column default.
func TestRoomsForAgentReportsPurpose(t *testing.T) {
	s, _ := testStore(t, Options{})
	project, home, _ := fixture(t, s)
	ctx := context.Background()
	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: home.ID, Kind: "task", Title: "overview", CreatedBy: "usr_test", Purpose: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", "agent_example"); err != nil {
		t.Fatal(err)
	}
	rooms, err := s.RoomsForAgent(ctx, "agent_example", project.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rooms {
		if r.ID == room.ID {
			if r.Purpose != "general" {
				t.Fatalf("agent room list purpose = %q, want general", r.Purpose)
			}
			// The room_id filter answers the one room, with its lifecycle_rev, and a room the agent is not a member of answers empty.
			other, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: home.ID, Kind: "task", Title: "not joined", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			one, err := s.RoomsForAgent(ctx, "agent_example", project.ID, room.ID)
			if err != nil || len(one) != 1 || one[0].ID != room.ID || one[0].Purpose != "general" {
				t.Fatalf("filtered rooms=%+v err=%v", one, err)
			}
			if none, err := s.RoomsForAgent(ctx, "agent_example", project.ID, other.ID); err != nil || len(none) != 0 {
				t.Fatalf("unjoined room filter=%+v err=%v", none, err)
			}
			if none, err := s.RoomsForAgent(ctx, "agent_example", project.ID, "room_unknown"); err != nil || len(none) != 0 {
				t.Fatalf("unknown filter rooms=%+v err=%v", none, err)
			}
			return
		}
	}
	t.Fatalf("room %s missing from %+v", room.ID, rooms)
}
