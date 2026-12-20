package store

import (
	"context"
	"testing"
	"time"
)

// "Finished, not yet seen" is derived from the person's read cursor: an agent that is not in a turn has written a message for them after
// it, on the room list (the room) and in the agent list (the agent). A message for somebody else, such as a worker's completion for its
// coordinator, does not set it, and neither does a turn still running.
func TestFinishedUnseenFollowsThePersonsReadCursor(t *testing.T) {
	s, room, ctx := notifyFixture(t)
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','` + room.ProjectID + `','m1','/tmp/test')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('a1','a1','` + room.ProjectID + `','role_worker_default','fake','test','test','fake','m1','c1','hash','owner','now')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('s1','a1',0,'fresh_with_history','now')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := s.AddMember(ctx, room.ID, "agent", "a1"); err != nil {
		t.Fatal(err)
	}
	unseen := func(user string) (bool, bool) {
		t.Helper()
		states, err := s.AgentRoomStates(ctx, room.ID, user, time.Now(), time.Hour)
		if err != nil || len(states.Agents) != 1 {
			t.Fatalf("agent states for %s: %+v, %v", user, states, err)
		}
		return notifyView(t, s, ctx, room, user).FinishedUnseen, states.Agents[0].Card.FinishedUnseen
	}
	check := func(user string, room, card bool, why string) {
		t.Helper()
		if r, c := unseen(user); r != room || c != card {
			t.Fatalf("%s: room=%v card=%v for %s, want %v and %v", why, r, c, user, room, card)
		}
	}
	check("one", false, false, "a quiet room")

	// A worker's completion goes to its coordinator, not to the person.
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "a1", Body: "done", OnlyTargets: []string{"someone-else"}}); err != nil {
		t.Fatal(err)
	}
	check("one", false, false, "a message for the coordinator")

	// A message for the person, while the turn is still running, is not a finished turn.
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "a1", Body: "@one the result"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('t_run','a1','s1',0,?,1,'normal','running')`, room.ID); err != nil {
		t.Fatal(err)
	}
	check("one", false, false, "a running turn")
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id='t_run'`); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "the turn ended with a message for the person")
	check("two", false, false, "another person in the room, whom it did not address")

	// Only a read moves the cursor: looking again (a reconnect re-reads the lists) changes nothing, a read of the room clears it, and a
	// cursor that stops short of the message does not.
	check("one", true, true, "a second look")
	var messageSeq int64
	if err := s.db.QueryRow(`SELECT seq FROM message WHERE body='@one the result'`).Scan(&messageSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "two", Body: "later chatter"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, messageSeq-1); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "a cursor short of the agent's message")
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, messageSeq); err != nil {
		t.Fatal(err)
	}
	check("one", false, false, "the person read the message")

	// Mark unread brings it back; a message that asks for attention counts for every person, naming them or not.
	if _, err := s.MarkRoomUnread(ctx, "one", room.ID, messageSeq); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "marked unread")
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "a1", Body: "a question", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "a message that asks for attention")
	check("two", true, true, "the same message for the other person")
}

// A running long command is work, so an agent with one is not finished: the room list and the agent card keep finished_unseen down
// while its command runs, whatever the read cursor says, and the card carries the command.
func TestFinishedUnseenYieldsToARunningCommand(t *testing.T) {
	s, room, ctx := notifyFixture(t)
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','` + room.ProjectID + `','m1','/tmp/test')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('a1','a1','` + room.ProjectID + `','role_worker_default','fake','test','test','fake','m1','c1','hash','owner','now')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('s1','a1',0,'fresh_with_history','now')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,started_at,created_at) VALUES ('j1','a1',0,'m1','` + room.ProjectID + `','` + room.ID + `','go test ./...','.',3600,'running','2026-01-01T10:00:00Z','now')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := s.AddMember(ctx, room.ID, "agent", "a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "a1", Body: "@one the result"}); err != nil {
		t.Fatal(err)
	}
	states, err := s.AgentRoomStates(ctx, room.ID, "one", time.Now(), time.Hour)
	if err != nil || len(states.Agents) != 1 {
		t.Fatalf("agent states: %+v, %v", states, err)
	}
	card := states.Agents[0].Card
	if card.FinishedUnseen {
		t.Fatal("an agent with a running command is not finished, whatever the cursor says")
	}
	if len(card.RunningCommands) != 1 || card.RunningCommands[0].ID != "j1" || card.RunningCommands[0].Cmd != "go test ./..." {
		t.Fatalf("the card does not carry the running command: %+v", card.RunningCommands)
	}
	if card.RunningCommands[0].AgentID != "" {
		t.Fatalf("a card's running command names no agent, got %q", card.RunningCommands[0].AgentID)
	}
	if view := notifyView(t, s, ctx, room, "one"); view.FinishedUnseen {
		t.Fatal("the room list keeps finished down while a command runs")
	}
	if view := notifyView(t, s, ctx, room, "one"); len(view.RunningCommands) != 1 {
		t.Fatalf("the room list carries %d running commands, want 1", len(view.RunningCommands))
	}
	// The command ends: the finished message shows again.
	if _, err := s.db.Exec(`UPDATE command_job SET state='done',exit_code=0 WHERE id='j1'`); err != nil {
		t.Fatal(err)
	}
	states, err = s.AgentRoomStates(ctx, room.ID, "one", time.Now(), time.Hour)
	if err != nil || len(states.Agents) != 1 {
		t.Fatalf("agent states after the end: %+v, %v", states, err)
	}
	if card := states.Agents[0].Card; !card.FinishedUnseen || len(card.RunningCommands) != 0 {
		t.Fatalf("after the command ends: finished=%v commands=%+v", card.FinishedUnseen, card.RunningCommands)
	}
	if view := notifyView(t, s, ctx, room, "one"); !view.FinishedUnseen || len(view.RunningCommands) != 0 {
		t.Fatalf("after the command ends: room finished=%v commands=%+v", view.FinishedUnseen, view.RunningCommands)
	}
}

// managerFixture seats a lead and a worker that lead spawned in the fixture room, so the worker has a manager.
func managerFixture(t *testing.T, s *Store, room Room, ctx context.Context) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','` + room.ProjectID + `','m1','/tmp/test')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('lead','lead','` + room.ProjectID + `','role_leader_default','fake','test','test','fake','m1','c1','hash','owner','now')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,assigner_agent_id) VALUES ('worker','worker','` + room.ProjectID + `','role_worker_default','fake','test','test','fake','m1','c1','hash','lead','now','lead')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, agent := range []string{"lead", "worker"} {
		if err := s.AddMember(ctx, room.ID, "agent", agent); err != nil {
			t.Fatal(err)
		}
	}
}

// A managed agent speaks to its manager: its attention card without an ask belongs to the coordinator that spawned it, so it never
// marks the room for the person (the completion handoff of docs/api.md, "A worker's completion hands off to its coordinator"). The
// same flag from an agent with no manager, from a lead, or from a worker whose manager cannot take the card (stopped here) still reaches
// the person, and a message that names the person keeps the state whoever writes it.
func TestFinishedUnseenIgnoresAManagedAgentsAttentionCard(t *testing.T) {
	s, room, ctx := notifyFixture(t)
	managerFixture(t, s, room, ctx)
	card := func(slug string) bool {
		t.Helper()
		states, err := s.AgentRoomStates(ctx, room.ID, "one", time.Now(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		for _, state := range states.Agents {
			if state.Card.Slug == slug {
				return state.Card.FinishedUnseen
			}
		}
		t.Fatalf("agent %s is not in the room's list: %+v", slug, states.Agents)
		return false
	}
	check := func(user string, seen, agentSeen bool, slug, why string) {
		t.Helper()
		if got := notifyView(t, s, ctx, room, user).FinishedUnseen; got != seen {
			t.Fatalf("%s: room says finished=%v for %s, want %v", why, got, user, seen)
		}
		if got := card(slug); got != agentSeen {
			t.Fatalf("%s: the %s card says finished=%v, want %v", why, slug, got, agentSeen)
		}
	}
	check("one", false, false, "worker", "a quiet room")

	// The worker's card asks for attention and names nobody: it is for its lead, not for the person.
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "worker", Body: "the pin is ready", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	check("one", false, false, "worker", "a managed agent's attention card")
	check("two", false, false, "worker", "the same card for the other person")

	// A message that names the person keeps the state, and so does the same flag from an agent with no manager.
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "worker", Body: "@one the pin is ready"}); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "worker", "a managed agent's message to the person")
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "lead", Body: "which branch?", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "lead", "an agent with no manager asking for attention")

	// A lead's own card stays with the people even when another lead spawned it: ask routing hands over only a non-lead's cards.
	if _, err := s.db.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('deputy','deputy','` + room.ProjectID + `','role_leader_default','fake','test','test','fake','m1','c1','hash','lead','now')`); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", "deputy"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "deputy", Body: "which branch next?", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "deputy", "a lead spawned by a lead asking for attention")

	// A manager that cannot take the card (stopped) leaves it with the people, the way ask routing hands the card to nobody.
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id='lead'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "worker", Body: "no live manager", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "worker", "a managed agent's card while its manager is not active")
	if _, err := s.db.Exec(`UPDATE agent SET desired='active' WHERE id='lead'`); err != nil {
		t.Fatal(err)
	}

	// With routing off there is no manager to take an agent's cards: they stay with the people.
	if _, err := s.MarkRoomRead(ctx, "one", room.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE settings_project SET worker_recovery_to_lead=0 WHERE project_id=?`, room.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: "worker", Body: "no manager to ask", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	check("one", true, true, "worker", "a managed agent's card with routing off")
}
