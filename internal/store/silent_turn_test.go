package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// silentFixture is an answer fixture with a second agent, boss, in the worker's room: the one that addresses the worker.
type silentFixture struct {
	s    *Store
	f    executionFixture
	boss Agent
}

func newSilentFixture(t *testing.T) silentFixture {
	t.Helper()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	boss, err := s.CreateAgent(ctx, Agent{Slug: "boss", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash_boss", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", boss.ID); err != nil {
		t.Fatal(err)
	}
	return silentFixture{s, f, boss}
}

// turnWith records a new normal turn for the worker carrying one note: a message by authorKind/authorID that reached the worker for reason.
func (sf silentFixture) turnWith(t *testing.T, authorKind, authorID, reason string) Turn {
	t.Helper()
	return sf.turnIn(t, sf.f.room.ID, authorKind, authorID, reason)
}

// turnIn is turnWith for a note in any room of the fixture's project.
func (sf silentFixture) turnIn(t *testing.T, roomID, authorKind, authorID, reason string) Turn {
	t.Helper()
	ctx := context.Background()
	if _, err := sf.s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	// OnlyTargets empty: the message wakes nobody by itself, so the note below is the only one and carries the reason under test.
	message, err := sf.s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: authorKind, AuthorID: authorID, Body: "@worker please do it", OnlyTargets: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	note, err := sf.s.InsertNote(ctx, Note{AgentID: sf.f.agent.ID, MessageID: message.ID, RoomID: roomID, WakeReason: reason})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := sf.s.RecordTurn(ctx, Turn{AgentID: sf.f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	return turn
}

func (sf silentFixture) answer(t *testing.T, turn Turn, raw string) {
	t.Helper()
	receipt, err := applyCandidate(t, sf.s, turn, sf.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
}

// notices counts the room's silent-turn lines and the boss's silent_turn notes.
func (sf silentFixture) notices(t *testing.T) (lines, wakes int) {
	t.Helper()
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body=?`, sf.f.room.ID, "@"+sf.f.agent.ID+" ended its turn without a message").Scan(&lines); err != nil {
		t.Fatal(err)
	}
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='silent_turn'`, sf.boss.ID).Scan(&wakes); err != nil {
		t.Fatal(err)
	}
	return lines, wakes
}

// wakesFor counts the silent_turn notes an agent was given.
func (sf silentFixture) wakesFor(t *testing.T, agentID string) int {
	t.Helper()
	var wakes int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='silent_turn'`, agentID).Scan(&wakes); err != nil {
		t.Fatal(err)
	}
	return wakes
}

// roomLines counts the silent-turn lines in the fixture's room.
func (sf silentFixture) roomLines(t *testing.T) int {
	t.Helper()
	var lines int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body=?`, sf.f.room.ID, "@"+sf.f.agent.ID+" ended its turn without a message").Scan(&lines); err != nil {
		t.Fatal(err)
	}
	return lines
}

// otherAgent adds another agent of the worker's role to the fixture's room and to every room given, and returns it: a second requester.
func (sf silentFixture) otherAgent(t *testing.T, slug string, rooms ...Room) Agent {
	t.Helper()
	ctx := context.Background()
	peer, err := sf.s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: sf.f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash_" + slug, CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.s.AddMember(ctx, sf.f.room.ID, "agent", peer.ID); err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if err := sf.s.AddMember(ctx, room.ID, "agent", peer.ID); err != nil {
			t.Fatal(err)
		}
	}
	return peer
}

// secondRoom opens another open task room of the project with the worker as a member.
func (sf silentFixture) secondRoom(t *testing.T) Room {
	t.Helper()
	ctx := context.Background()
	room, err := sf.s.CreateRoom(ctx, Room{ProjectID: sf.f.project.ID, Kind: "task", Title: "elsewhere", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.s.AddMember(ctx, room.ID, "agent", sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	return room
}

// turnWithTwo records a new normal turn for the worker carrying two notes, one addressed by each author, in the fixture's room.
func (sf silentFixture) turnWithTwo(t *testing.T, author1, author2 string) Turn {
	t.Helper()
	ctx := context.Background()
	if _, err := sf.s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := sf.s.RecordTurn(ctx, Turn{AgentID: sf.f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: sf.f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	for _, author := range []string{author1, author2} {
		message, err := sf.s.InsertMessage(ctx, Message{RoomID: sf.f.room.ID, AuthorKind: "agent", AuthorID: author, Body: "@worker please do it", OnlyTargets: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		note, err := sf.s.InsertNote(ctx, Note{AgentID: sf.f.agent.ID, MessageID: message.ID, RoomID: sf.f.room.ID, WakeReason: "mention"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sf.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			t.Fatal(err)
		}
	}
	return turn
}

const emptyAnswer = `{"messages":[]}`

// A worker addressed by another agent that ends its turn with no message gets one system line in the room, and the agent that addressed it
// is woken (reason silent_turn) to check on it.
func TestSilentTurnNoticeWakesTheAuthor(t *testing.T) {
	sf := newSilentFixture(t)
	turn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.answer(t, turn, emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
	var events int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='silent_turn' AND agent_id=? AND turn_id=?`, sf.f.agent.ID, turn.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("silent_turn events=%d err=%v", events, err)
	}
	// The line itself wakes nobody else: the worker gets no note for it.
	var workerNotes int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE '%ended its turn without a message'`, sf.f.agent.ID).Scan(&workerNotes); err != nil || workerNotes != 0 {
		t.Fatalf("worker notes for its own notice=%d err=%v", workerNotes, err)
	}
	// Why the author was woken reads as such in its turn.
	if why := noteWhy("silent_turn", nil); !strings.Contains(why, "ended its turn without a message") {
		t.Fatalf("why=%q", why)
	}
}

// A person's note gives the line (the person reads it) but there is no agent to wake.
func TestSilentTurnNoticeForAPersonPostsTheLineOnly(t *testing.T) {
	sf := newSilentFixture(t)
	sf.answer(t, sf.turnWith(t, "user", "usr_answers", "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 0 {
		t.Fatalf("lines=%d wakes=%d, want 1 and 0", lines, wakes)
	}
}

// No notice for a broadcast (fyi), a group tag, a system note (a scheduled ping, a command's end), a lead, a turn that posted a message, or a
// second silent turn before the agent posts again.
func TestSilentTurnNoticeNotGiven(t *testing.T) {
	cases := map[string]func(t *testing.T, sf silentFixture) Turn{
		"fyi broadcast": func(t *testing.T, sf silentFixture) Turn { return sf.turnWith(t, "agent", sf.boss.ID, "broadcast") },
		"group tag":     func(t *testing.T, sf silentFixture) Turn { return sf.turnWith(t, "agent", sf.boss.ID, "group") },
		"scheduled ping": func(t *testing.T, sf silentFixture) Turn {
			return sf.turnWith(t, "system", "system", "inbox_answer")
		},
		"command finished": func(t *testing.T, sf silentFixture) Turn {
			return sf.turnWith(t, "system", "system", "command_finished")
		},
		"lead": func(t *testing.T, sf silentFixture) Turn {
			if _, err := sf.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_lead_t','leader','Leader','body','leader',1)`); err != nil {
				t.Fatal(err)
			}
			if _, err := sf.s.db.Exec(`UPDATE agent SET role_id='role_lead_t' WHERE id=?`, sf.f.agent.ID); err != nil {
				t.Fatal(err)
			}
			return sf.turnWith(t, "agent", sf.boss.ID, "mention")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			sf := newSilentFixture(t)
			sf.answer(t, setup(t, sf), emptyAnswer)
			if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
				t.Fatalf("lines=%d wakes=%d, want none", lines, wakes)
			}
		})
	}
	t.Run("posted a message", func(t *testing.T) {
		sf := newSilentFixture(t)
		sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), fmt.Sprintf(`{"messages":[{"room":%q,"body":"done, @boss"}]}`, sf.f.room.ID))
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("lines=%d wakes=%d, want none", lines, wakes)
		}
	})
}

// The notice is said once per requester until the agent posts in that room: a second silent turn for the same requester gives none, and after
// the agent posts a message in the room the next silent turn is announced again.
func TestSilentTurnNoticeDebouncedUntilTheAgentPosts(t *testing.T) {
	sf := newSilentFixture(t)
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "reply"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("after a second silent turn: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), fmt.Sprintf(`{"messages":[{"room":%q,"body":"on it, @boss"}]}`, sf.f.room.ID))
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "handoff"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 2 || wakes != 2 {
		t.Fatalf("after posting and going silent again: lines=%d wakes=%d, want 2 and 2", lines, wakes)
	}
}

// A worker that still owes work — addressed since its last handoff, or since it was spawned when it never handed off — gets the notice even
// when the turn that went silent was woken only by system notes: a command's end or a scheduled note must not let an assigned worker sit idle
// unnoticed. The notice goes to whoever addressed it last, in the room it was addressed in; a turn that carried any note from an agent or a
// person (a broadcast or a group tag included) stays excluded, and so does a lead.
func TestSilentTurnNoticeForASystemTurnOfAWorkerThatOwesWork(t *testing.T) {
	// deliver marks the worker's notes delivered, as the real dispatch and answer flow leaves them: a note still queued means something
	// is waiting to wake the worker, which is its own exclusion.
	deliver := func(t *testing.T, sf silentFixture) {
		t.Helper()
		if _, err := sf.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	assignment := func(t *testing.T, sf silentFixture) {
		t.Helper()
		sf.turnWith(t, "agent", sf.boss.ID, "mention")
		deliver(t, sf)
	}
	systemTurn := func(t *testing.T, sf silentFixture) Turn {
		return sf.turnWith(t, "system", "system", "command_finished")
	}
	t.Run("the incident", func(t *testing.T) {
		sf := newSilentFixture(t)
		assignment(t, sf)
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
			t.Fatalf("lines=%d wakes=%d, want 1 and 1", lines, wakes)
		}
		var events int
		if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='silent_turn' AND agent_id=?`, sf.f.agent.ID).Scan(&events); err != nil || events != 1 {
			t.Fatalf("silent_turn events=%d err=%v", events, err)
		}
	})
	t.Run("its own running command wakes it", func(t *testing.T) {
		sf := newSilentFixture(t)
		assignment(t, sf)
		if _, err := sf.s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,created_at)
			VALUES ('cmd_test',?,0,'mch_test',?,?, 'go test ./...','.',600,'running',?)`,
			sf.f.agent.ID, sf.f.project.ID, sf.f.room.ID, timestamp()); err != nil {
			t.Fatal(err)
		}
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("a worker with a running command was announced: lines=%d wakes=%d", lines, wakes)
		}
	})
	t.Run("a queued note wakes it", func(t *testing.T) {
		sf := newSilentFixture(t)
		assignment(t, sf)
		message, err := sf.s.InsertMessage(context.Background(), Message{RoomID: sf.f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "queued ping", OnlyTargets: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sf.s.InsertNote(context.Background(), Note{AgentID: sf.f.agent.ID, MessageID: message.ID, RoomID: sf.f.room.ID, WakeReason: "inbox_answer"}); err != nil {
			t.Fatal(err)
		}
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("a worker with a queued note was announced: lines=%d wakes=%d", lines, wakes)
		}
	})
	t.Run("after a handoff", func(t *testing.T) {
		sf := newSilentFixture(t)
		if _, err := sf.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_lead_t','leader','Leader','body','leader',1)`); err != nil {
			t.Fatal(err)
		}
		if _, err := sf.s.db.Exec(`UPDATE agent SET role_id='role_lead_t' WHERE id=?`, sf.boss.ID); err != nil {
			t.Fatal(err)
		}
		sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), fmt.Sprintf(`{"messages":[{"room":%q,"body":"done","handoff":true}]}`, sf.f.room.ID))
		deliver(t, sf)
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("a worker that handed off after it was addressed was announced: lines=%d wakes=%d", lines, wakes)
		}
	})
	t.Run("after an outcome handoff with no handoff wake note", func(t *testing.T) {
		sf := newSilentFixture(t)
		assignment(t, sf)
		other := sf.secondRoom(t)
		handoffTurn := sf.turnIn(t, other.ID, "system", "system", "command_finished")
		sf.answer(t, handoffTurn, fmt.Sprintf(`{"messages":[{"room":%q,"body":"done","handoff":true,"outcome":"done"}]}`, other.ID))
		var handoffNotes int
		if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason='handoff'`).Scan(&handoffNotes); err != nil || handoffNotes != 0 {
			t.Fatalf("fixture is not the no-handoff-note case: notes=%d err=%v", handoffNotes, err)
		}
		deliver(t, sf)
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("a worker that committed an outcome handoff without a handoff wake note was announced: lines=%d wakes=%d", lines, wakes)
		}
	})
	t.Run("debounced until it posts", func(t *testing.T) {
		sf := newSilentFixture(t)
		assignment(t, sf)
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		sf.answer(t, sf.turnWith(t, "system", "system", "inbox_answer"), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
			t.Fatalf("after a second silent system turn: lines=%d wakes=%d, want 1 and 1", lines, wakes)
		}
	})
	t.Run("the lead", func(t *testing.T) {
		sf := newSilentFixture(t)
		if _, err := sf.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_lead_t','leader','Leader','body','leader',1)`); err != nil {
			t.Fatal(err)
		}
		if _, err := sf.s.db.Exec(`UPDATE agent SET role_id='role_lead_t' WHERE id=?`, sf.f.agent.ID); err != nil {
			t.Fatal(err)
		}
		assignment(t, sf)
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("a lead was announced: lines=%d wakes=%d", lines, wakes)
		}
	})
	t.Run("a broadcast turn stays excluded", func(t *testing.T) {
		sf := newSilentFixture(t)
		assignment(t, sf)
		sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "broadcast"), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
			t.Fatalf("a broadcast turn was announced: lines=%d wakes=%d", lines, wakes)
		}
	})
	t.Run("a person addressed it last", func(t *testing.T) {
		sf := newSilentFixture(t)
		sf.turnWith(t, "user", "usr_answers", "mention")
		deliver(t, sf)
		sf.answer(t, systemTurn(t, sf), emptyAnswer)
		if lines, wakes := sf.notices(t); lines != 1 || wakes != 0 {
			t.Fatalf("lines=%d wakes=%d, want 1 and 0", lines, wakes)
		}
	})
}

// A worker's outcome handoff in an agent chat produces no handoff wake note,
// yet it ends the work all the same: after it, a later system-only empty turn
// raises no stale silent_turn notice for the earlier address.
func TestSilentTurnNoticeAfterAnAgentChatOutcomeHandoff(t *testing.T) {
	sf := newSilentFixture(t)
	ctx := context.Background()
	chat, err := sf.s.CreateRoom(ctx, Room{ProjectID: AgentDMProjectID, Kind: "dm", Title: "worker & boss", CreatedBy: "system"})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []Agent{sf.f.agent, sf.boss} {
		if err := sf.s.AddMember(ctx, chat.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	sf.turnIn(t, chat.ID, "agent", sf.boss.ID, "agent_dm")
	if _, err := sf.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	handoffTurn := sf.turnIn(t, chat.ID, "system", "system", "command_finished")
	sf.answer(t, handoffTurn, fmt.Sprintf(`{"messages":[{"room":%q,"body":"done","handoff":true,"outcome":"done"}]}`, chat.ID))
	var handoffNotes int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason='handoff'`).Scan(&handoffNotes); err != nil || handoffNotes != 0 {
		t.Fatalf("an agent chat outcome handoff drew a handoff wake note: notes=%d err=%v", handoffNotes, err)
	}
	if _, err := sf.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("a system turn after an agent chat outcome handoff was announced: lines=%d wakes=%d", lines, wakes)
	}
	var events int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='silent_turn' AND agent_id=?`, sf.f.agent.ID).Scan(&events); err != nil || events != 0 {
		t.Fatalf("silent_turn events=%d err=%v; want 0", events, err)
	}
}

// A worker that answered its author with an ordinary message — not a handoff — owes nothing when a later turn woken only by system notes ends
// empty: the answer clears the address, so the author gets no silent-turn line and no wake. The dispatcher incident: its reply to the lead is
// not a handoff, so a system turn of the dispatcher used to announce it and wake the lead on every empty worker-notice turn.
func TestSilentTurnNoticeForASystemTurnAfterTheWorkerAnsweredItsAuthor(t *testing.T) {
	replies := map[string]func(t *testing.T, sf silentFixture, leadTurn Turn) string{
		"a reply to the address": func(t *testing.T, sf silentFixture, leadTurn Turn) string {
			return fmt.Sprintf(`{"messages":[{"room":%q,"body":"on it","reply_to":%q}]}`, sf.f.room.ID, sf.noteMessage(t, leadTurn))
		},
		"a mention of the author": func(t *testing.T, sf silentFixture, leadTurn Turn) string {
			return fmt.Sprintf(`{"messages":[{"room":%q,"body":"on it, @boss"}]}`, sf.f.room.ID)
		},
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			sf := newSilentFixture(t)
			leadTurn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
			sf.answer(t, leadTurn, reply(t, sf, leadTurn))
			// The answer flow leaves the note done; the fixture inserted it directly, so mark it delivered or the queued-note exclusion
			// would hide the owes-work path under test.
			if _, err := sf.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
				t.Fatal(err)
			}
			sf.answer(t, sf.turnWith(t, "system", "system", "silent_turn"), emptyAnswer)
			if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
				t.Fatalf("a system turn after the worker answered its author: lines=%d wakes=%d, want none", lines, wakes)
			}
		})
	}
}

// An answer after the newest address from an author in a room is after every older address from that author there, so an older one cannot be
// owed once the newest is answered. The owes-work notice therefore asks once per author and room, not once per address: a dispatcher whose
// list reaches back to its spawn does not run a query per note on every silent turn.
func TestSilentTurnOwedNoticeAsksOncePerAuthorAndRoom(t *testing.T) {
	sf := newSilentFixture(t)
	const addresses = 12
	for i := 0; i < addresses; i++ {
		sf.turnWith(t, "agent", sf.boss.ID, "mention")
	}
	// One reply after every address answers the author in this room, so none is owed.
	sf.workerPosts(t, "report, @"+sf.boss.ID, []string{sf.boss.ID}, "")
	if _, err := sf.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	sf.s.answeredAfterQueries.Store(0)
	sf.answer(t, sf.turnWith(t, "system", "system", "silent_turn"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("an answered dispatcher was announced: lines=%d wakes=%d, want none", lines, wakes)
	}
	if got := sf.s.answeredAfterQueries.Load(); got != 1 {
		t.Fatalf("answeredAfter queries = %d for %d addresses from one author, want 1", got, addresses)
	}
}

// A reaction is the acknowledgement the prompt asks for: a turn that reacted during the turn is not silent, one with neither a reaction nor a
// message is. A reaction from before the turn does not count.
func TestSilentTurnNoticeSkipsATurnThatReacted(t *testing.T) {
	sf := newSilentFixture(t)
	ctx := context.Background()
	react := func(turn Turn) {
		t.Helper()
		var messageID string
		if err := sf.s.db.QueryRow(`SELECT n.message_id FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?`, turn.ID).Scan(&messageID); err != nil {
			t.Fatal(err)
		}
		if err := sf.s.Tx(ctx, func(tx *Tx) error { return tx.SetReaction(messageID, "agent", sf.f.agent.ID, "\U0001F44D", true) }); err != nil {
			t.Fatal(err)
		}
	}
	reacted := sf.turnWith(t, "agent", sf.boss.ID, "mention")
	react(reacted)
	sf.answer(t, reacted, emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("a turn that reacted was announced: lines=%d wakes=%d", lines, wakes)
	}
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("a turn with neither a reaction nor a message: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
}

// workerPosts writes a message by the worker itself into the room, addressing wake (its targets), and returns it: the worker answering out
// of band of the silent turn under test. replyTo, when set, is the message it replies to.
func (sf silentFixture) workerPosts(t *testing.T, body string, wake []string, replyTo string) Message {
	t.Helper()
	return sf.workerPostsIn(t, sf.f.room.ID, body, wake, replyTo)
}

// workerPostsIn is workerPosts for any room of the fixture's project.
func (sf silentFixture) workerPostsIn(t *testing.T, roomID, body string, wake []string, replyTo string) Message {
	t.Helper()
	message, err := sf.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: sf.f.agent.ID, Body: body, OnlyTargets: wake, ReplyTo: replyTo})
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// The notice's note message of a turn: the message the turn's first note carries.
func (sf silentFixture) noteMessage(t *testing.T, turn Turn) string {
	t.Helper()
	var messageID string
	if err := sf.s.db.QueryRow(`SELECT n.message_id FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?`, turn.ID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	return messageID
}

// A silent turn whose waker the worker already answered after the note that woke it does not wake that waker again: the worker posted a
// message in the room, after the note, that mentions the waker or replies to its message. The note is judged answered before the requester
// dedup, so it gives no line and no wake: the worker answered, and the notice is for an unanswered requester.
func TestSilentTurnNoticeSkipsTheWakeWhenTheWakerWasAnsweredAfterTheNote(t *testing.T) {
	cases := map[string]func(t *testing.T, sf silentFixture, turn Turn){
		"a mention of the waker": func(t *testing.T, sf silentFixture, turn Turn) {
			sf.workerPosts(t, "report, @"+sf.boss.ID, []string{sf.boss.ID}, "")
		},
		"a reply to the waker's message": func(t *testing.T, sf silentFixture, turn Turn) {
			sf.workerPosts(t, "report", nil, sf.noteMessage(t, turn))
		},
	}
	for name, post := range cases {
		t.Run(name, func(t *testing.T) {
			sf := newSilentFixture(t)
			turn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
			post(t, sf, turn)
			sf.answer(t, turn, emptyAnswer)
			if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
				t.Fatalf("lines=%d wakes=%d, want 0 and 0", lines, wakes)
			}
		})
	}
}

// The waker is still woken when the answer does not count: the worker posted before the note that woke it, posted something that neither
// mentions nor replies to the waker, or the answer sits in no room the silent turn was addressed in.
func TestSilentTurnNoticeKeepsTheWakeWhenTheWakerWasNotAnsweredAfterTheNote(t *testing.T) {
	cases := map[string]func(t *testing.T, sf silentFixture) Turn{
		"posted before the note": func(t *testing.T, sf silentFixture) Turn {
			sf.workerPosts(t, "report, @"+sf.boss.ID, []string{sf.boss.ID}, "")
			return sf.turnWith(t, "agent", sf.boss.ID, "mention")
		},
		"posted without mentioning or replying": func(t *testing.T, sf silentFixture) Turn {
			turn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
			sf.workerPosts(t, "report to nobody in particular", nil, "")
			return turn
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			sf := newSilentFixture(t)
			turn := setup(t, sf)
			sf.answer(t, turn, emptyAnswer)
			if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
				t.Fatalf("lines=%d wakes=%d, want 1 and 1", lines, wakes)
			}
		})
	}
}

// bossMessage writes a message by the boss into the worker's room, addressing nobody by itself, and returns it: a message a note can wake
// the worker for later.
func (sf silentFixture) bossMessage(t *testing.T) Message {
	t.Helper()
	message, err := sf.s.InsertMessage(context.Background(), Message{RoomID: sf.f.room.ID, AuthorKind: "agent", AuthorID: sf.boss.ID, Body: "@worker please do it", OnlyTargets: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// noteTurn gives the worker a note for messageID (wake reason reason) and records the normal turn that carries it, as turnWith does for a
// fresh message.
func (sf silentFixture) noteTurn(t *testing.T, messageID, reason string) Turn {
	t.Helper()
	ctx := context.Background()
	if _, err := sf.s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	note, err := sf.s.InsertNote(ctx, Note{AgentID: sf.f.agent.ID, MessageID: messageID, RoomID: sf.f.room.ID, WakeReason: reason})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := sf.s.RecordTurn(ctx, Turn{AgentID: sf.f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: sf.f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	return turn
}

// react sets the worker's reaction on messageID.
func (sf silentFixture) react(t *testing.T, messageID string) {
	t.Helper()
	if err := sf.s.Tx(context.Background(), func(tx *Tx) error { return tx.SetReaction(messageID, "agent", sf.f.agent.ID, "\U0001F44D", true) }); err != nil {
		t.Fatal(err)
	}
}

// A silent turn whose waking message the worker reacted to does not wake its author again. The reaction comes before the note, as it does
// when the worker acknowledged the message in an earlier turn and a later note for it wakes a silent turn: the in-turn reaction check does
// not see it, so only this rule does. The note is judged reacted before the requester dedup, so it gives no line and no wake.
func TestSilentTurnNoticeSkipsTheWakeWhenTheWakingMessageWasReacted(t *testing.T) {
	sf := newSilentFixture(t)
	message := sf.bossMessage(t)
	sf.react(t, message.ID)
	turn := sf.noteTurn(t, message.ID, "mention")
	sf.answer(t, turn, emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("lines=%d wakes=%d, want 0 and 0", lines, wakes)
	}
}

// dispatcherFixture turns the fixture's worker into a dispatcher (a role that can spawn) and its boss into the lead, the shape of a
// leader-dispatcher flow.
func (sf silentFixture) dispatcherFixture(t *testing.T) {
	t.Helper()
	if _, err := sf.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_lead_t','leader','Leader','body','leader',1,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`UPDATE agent SET role_id='role_lead_t' WHERE id=?`, sf.boss.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_disp_t','dispatcher','Dispatcher','body','dispatcher',0,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`UPDATE agent SET role_id='role_disp_t' WHERE id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
}

// deliver marks the agent's notes delivered, as the real dispatch and answer flow leaves them: a note still queued means something is waiting
// to wake the agent, which is its own exclusion.
func (sf silentFixture) deliver(t *testing.T) {
	t.Helper()
	if _, err := sf.s.db.Exec(`UPDATE note SET state='done' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
}

// A dispatcher addressed by the lead that answered the address with a reaction owes nothing: a later silent turn woken only by a note about a
// worker (system-authored, so it is no address of its own) must not wake the lead. The owed path used to run for every role that is not a
// lead and counted no reaction, so the lead's last address stayed owed for good and every such turn woke the lead again.
func TestSilentTurnNoticeForASystemTurnOfADispatcherThatReacted(t *testing.T) {
	sf := newSilentFixture(t)
	sf.dispatcherFixture(t)
	leadTurn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.react(t, sf.noteMessage(t, leadTurn))
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "worker_idle"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("a dispatcher that reacted to the lead's address was announced: lines=%d wakes=%d", lines, wakes)
	}
}

// A worker addressed by the lead that answered only with a reaction owes nothing either: the reaction is the acknowledgement the prompt asks
// for, so a later silent turn woken only by system notes must not wake the lead for the address the reaction already answered.
func TestSilentTurnNoticeForASystemTurnOfAWorkerThatReacted(t *testing.T) {
	sf := newSilentFixture(t)
	leadTurn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.react(t, sf.noteMessage(t, leadTurn))
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("a worker that reacted to the address was announced: lines=%d wakes=%d", lines, wakes)
	}
}

// A dispatcher whose role can spawn or manage is never owed work: it answers its lead in its own turns and never hands off, so its window
// reaches back to its spawn and the lead's newest address would look owed forever. A silent turn woken only by system notes gives it no
// notice even when its last address went unanswered by message.
func TestSilentTurnNoticeForASystemTurnOfADispatcherThatNeverOwes(t *testing.T) {
	sf := newSilentFixture(t)
	sf.dispatcherFixture(t)
	leadTurn := sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.answer(t, leadTurn, fmt.Sprintf(`{"messages":[{"room":%q,"body":"picked up"}]}`, sf.f.room.ID))
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "worker_idle"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("a dispatcher was announced for an address its role cannot owe: lines=%d wakes=%d", lines, wakes)
	}
}

// The note's own exclusions are judged before the requester dedup: a turn addressed twice by the same author — an older note the worker's
// post between the two addresses answered, a newer one nothing answered — still warns that author for the newer note, and the answered
// older note announces nothing, so a later silent turn is not deduplicated away either.
func TestSilentTurnNoticeWarnsTheSameAuthorForAnUnansweredNoteAmongAnsweredOnes(t *testing.T) {
	sf := newSilentFixture(t)
	older := sf.bossMessage(t)
	// The worker's post sits between the two addresses: it answers the older note (it mentions the author and follows it) and not the newer.
	sf.workerPosts(t, "progress, @"+sf.boss.ID, []string{sf.boss.ID}, "")
	newer := sf.bossMessage(t)
	sf.deliver(t)
	turn := sf.noteTurnTwo(t, older.ID, newer.ID, "mention")
	sf.answer(t, turn, emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("the same author with an answered and an unanswered note: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
}

// noteTurnTwo gives the worker two notes, older and newer, and records the normal turn that carries both.
func (sf silentFixture) noteTurnTwo(t *testing.T, olderID, newerID, reason string) Turn {
	t.Helper()
	ctx := context.Background()
	if _, err := sf.s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := sf.s.RecordTurn(ctx, Turn{AgentID: sf.f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: sf.f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	for _, messageID := range []string{olderID, newerID} {
		note, err := sf.s.InsertNote(ctx, Note{AgentID: sf.f.agent.ID, MessageID: messageID, RoomID: sf.f.room.ID, WakeReason: reason})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sf.s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			t.Fatal(err)
		}
	}
	return turn
}

// The owed notice is said once per address: an unrelated message of the worker elsewhere resets the per-message debounce, but the same
// unanswered address is not announced again.
func TestSilentTurnOwedNoticeSaidOncePerAddress(t *testing.T) {
	sf := newSilentFixture(t)
	sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	sf.deliver(t)
	sf.workerPosts(t, "unrelated chatter elsewhere", nil, "")
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("the same address was noticed again after an unrelated post: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
}

// A reaction to another agent's message is not an answer to the lead's address: the owed path counts only a reaction to the address or to a
// later message of the author that addressed it, so the lead's unanswered address still raises the notice.
func TestSilentTurnOwedNoticeKeepsTheWakeForAReactionToAnotherAgent(t *testing.T) {
	sf := newSilentFixture(t)
	ctx := context.Background()
	peer, err := sf.s.CreateAgent(ctx, Agent{Slug: "peer", ProjectID: sf.f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash_peer", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.s.AddMember(ctx, sf.f.room.ID, "agent", peer.ID); err != nil {
		t.Fatal(err)
	}
	sf.turnWith(t, "agent", sf.boss.ID, "mention")
	peerMessage, err := sf.s.InsertMessage(ctx, Message{RoomID: sf.f.room.ID, AuthorKind: "agent", AuthorID: peer.ID, Body: "a peer's note", OnlyTargets: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	sf.react(t, peerMessage.ID)
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("a reaction to another agent's message hid the lead's address: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
}

// A person's address answered with a reaction is answered: the reaction rule reads the author's kind, so a worker that reacted to the
// person's message owes nothing when a later silent turn is woken only by system notes.
func TestSilentTurnOwedNoticeSkipsWhenThePersonsAddressWasReacted(t *testing.T) {
	sf := newSilentFixture(t)
	userTurn := sf.turnWith(t, "user", "usr_answers", "mention")
	sf.react(t, sf.noteMessage(t, userTurn))
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("a person's address answered with a reaction was announced: lines=%d wakes=%d, want none", lines, wakes)
	}
}

// An advisor is a core role of its flow (like a lead or a dispatcher): it never hands off, so it is never judged as owing work, even though
// its role can neither spawn nor manage.
func TestSilentTurnNoticeForASystemTurnOfAnAdvisorThatNeverOwes(t *testing.T) {
	sf := newSilentFixture(t)
	if _, err := sf.s.db.Exec(`UPDATE project SET team_flow_key='leader-advisor' WHERE id=?`, sf.f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cardinality,cap_is_lead,cap_can_spawn) VALUES ('role_adv_t','advisor','Advisor','body','advisor','singleton',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.s.db.Exec(`UPDATE agent SET role_id='role_adv_t' WHERE id=?`, sf.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 0 || wakes != 0 {
		t.Fatalf("an advisor was announced for an address its role cannot owe: lines=%d wakes=%d", lines, wakes)
	}
}

// A reaction to a different message than the one that woke the silent turn does not skip the wake.
func TestSilentTurnNoticeKeepsTheWakeForAReactionToAnotherMessage(t *testing.T) {
	sf := newSilentFixture(t)
	sf.react(t, sf.bossMessage(t).ID)
	turn := sf.noteTurn(t, sf.bossMessage(t).ID, "mention")
	sf.answer(t, turn, emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
}

// The incident after #99063 and #99205: a silent turn serving one requester's handoff warns that requester, and a later silent turn serving a
// different requester's direct mention in the same room — before the silent agent has posted there — still warns the new requester. The
// notice is one per silent agent, room and requester, not one per agent, so the first requester's event must not consume the second's
// warning: on the parent the second requester was never woken and its mention was consumed.
func TestSilentTurnNoticePerRequesterInTheSameRoom(t *testing.T) {
	sf := newSilentFixture(t)
	second := sf.otherAgent(t, "second")
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "handoff"), emptyAnswer)
	if lines := sf.roomLines(t); lines != 1 {
		t.Fatalf("after the first silent turn: lines=%d, want 1", lines)
	}
	if wakes := sf.wakesFor(t, sf.boss.ID); wakes != 1 {
		t.Fatalf("the first requester was woken %d times, want 1", wakes)
	}
	sf.answer(t, sf.turnWith(t, "agent", second.ID, "mention"), emptyAnswer)
	if lines := sf.roomLines(t); lines != 2 {
		t.Fatalf("after the second requester's silent turn: lines=%d, want 2", lines)
	}
	if wakes := sf.wakesFor(t, second.ID); wakes != 1 {
		t.Fatalf("the second requester was woken %d times, want 1", wakes)
	}
}

// A person requester's notice does not consume an agent requester's warning either: the person reads the room line, the agent author of the
// next address is still woken.
func TestSilentTurnNoticeForAPersonDoesNotConsumeAnAgentRequester(t *testing.T) {
	sf := newSilentFixture(t)
	sf.answer(t, sf.turnWith(t, "user", "usr_answers", "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 0 {
		t.Fatalf("after the person's silent turn: lines=%d wakes=%d, want 1 and 0", lines, wakes)
	}
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 2 || wakes != 1 {
		t.Fatalf("after the agent's silent turn: lines=%d wakes=%d, want 2 and 1", lines, wakes)
	}
}

// One turn addressed by two requesters wakes both of them, with one system line for the room.
func TestSilentTurnNoticeWakesEachRequesterOfTheTurn(t *testing.T) {
	sf := newSilentFixture(t)
	second := sf.otherAgent(t, "second")
	sf.answer(t, sf.turnWithTwo(t, sf.boss.ID, second.ID), emptyAnswer)
	if lines := sf.roomLines(t); lines != 1 {
		t.Fatalf("lines=%d, want 1", lines)
	}
	if wakes := sf.wakesFor(t, sf.boss.ID); wakes != 1 {
		t.Fatalf("the first requester was woken %d times, want 1", wakes)
	}
	if wakes := sf.wakesFor(t, second.ID); wakes != 1 {
		t.Fatalf("the second requester was woken %d times, want 1", wakes)
	}
}

// A post by the silent agent in the room re-arms a requester's notice; a post in another room does not: the debounce is per room, and an
// unrelated post elsewhere must not silence the warning an outstanding address still owes.
func TestSilentTurnNoticeReArmsOnAPostInTheRoomOnly(t *testing.T) {
	sf := newSilentFixture(t)
	other := sf.secondRoom(t)
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("after the first silent turn: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
	sf.workerPostsIn(t, other.ID, "chatter in another room", nil, "")
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("a post in another room re-armed the room: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
	sf.workerPosts(t, "report, @"+sf.boss.ID, []string{sf.boss.ID}, "")
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 2 || wakes != 2 {
		t.Fatalf("a post in the room did not re-arm the requester: lines=%d wakes=%d, want 2 and 2", lines, wakes)
	}
}

// A requester warned in one room is still warned in another: the rooms are debounced separately, so an event from the first room cannot
// suppress the second room's requester.
func TestSilentTurnNoticePerRequesterAcrossRooms(t *testing.T) {
	sf := newSilentFixture(t)
	other := sf.secondRoom(t)
	peer := sf.otherAgent(t, "peer", other)
	sf.answer(t, sf.turnWith(t, "agent", sf.boss.ID, "mention"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("after the first room's silent turn: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
	sf.answer(t, sf.turnIn(t, other.ID, "agent", peer.ID, "mention"), emptyAnswer)
	var otherLines int
	if err := sf.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body=?`, other.ID, "@"+sf.f.agent.ID+" ended its turn without a message").Scan(&otherLines); err != nil {
		t.Fatal(err)
	}
	if otherLines != 1 {
		t.Fatalf("the other room's lines=%d, want 1", otherLines)
	}
	if wakes := sf.wakesFor(t, peer.ID); wakes != 1 {
		t.Fatalf("the other room's requester was woken %d times, want 1", wakes)
	}
}

// An address the owed path has announced is not announced again, and the owed path's event does not consume a different requester's direct
// warning in the same room.
func TestSilentTurnOwedNoticeKeepsTheDirectRequester(t *testing.T) {
	sf := newSilentFixture(t)
	second := sf.otherAgent(t, "second")
	sf.turnWith(t, "agent", sf.boss.ID, "mention")
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 1 || wakes != 1 {
		t.Fatalf("after the owed notice: lines=%d wakes=%d, want 1 and 1", lines, wakes)
	}
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "agent", second.ID, "mention"), emptyAnswer)
	if lines := sf.roomLines(t); lines != 2 {
		t.Fatalf("after the direct requester's silent turn: lines=%d, want 2", lines)
	}
	if wakes := sf.wakesFor(t, second.ID); wakes != 1 {
		t.Fatalf("the direct requester was woken %d times, want 1", wakes)
	}
	sf.deliver(t)
	sf.answer(t, sf.turnWith(t, "system", "system", "command_finished"), emptyAnswer)
	if lines, wakes := sf.notices(t); lines != 2 || wakes != 1 {
		t.Fatalf("the owed address was announced again: lines=%d wakes=%d, want 2 and 1", lines, wakes)
	}
}

// The notice's event still names every woken requester for NoticeSourcesAfter when a turn woke two of them.
func TestNoticeSourcesAfterListsBothRequesters(t *testing.T) {
	sf := newSilentFixture(t)
	second := sf.otherAgent(t, "second")
	ctx := context.Background()
	_, start, err := sf.s.NoticeSourcesAfter(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	turn := sf.turnWithTwo(t, sf.boss.ID, second.ID)
	sf.answer(t, turn, emptyAnswer)
	notices, _, err := sf.s.NoticeSourcesAfter(ctx, start)
	if err != nil || len(notices) != 2 {
		t.Fatalf("notices=%+v err=%v", notices, err)
	}
	slices.SortFunc(notices, func(a, b NoticeSource) int { return strings.Compare(a.RecipientID, b.RecipientID) })
	if notices[0] != (NoticeSource{AgentID: sf.f.agent.ID, TurnID: turn.ID, RecipientID: sf.boss.ID}) || notices[1] != (NoticeSource{AgentID: sf.f.agent.ID, TurnID: turn.ID, RecipientID: second.ID}) {
		t.Fatalf("notices=%+v", notices)
	}
}
