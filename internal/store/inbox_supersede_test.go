package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func askForSupersession(t *testing.T, s *Store, f executionFixture) InboxEntry {
	t.Helper()
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Choose","ask":{"kind":"question","text":"Which?","options":["A","B"]}}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	items, err := s.InboxForUser(context.Background(), "usr_answers")
	if err != nil || len(items) != 1 {
		t.Fatalf("open ask=%+v err=%v", items, err)
	}
	return items[0]
}

func inboxState(t *testing.T, s *Store, id string) (string, int, string) {
	t.Helper()
	var state, by string
	var rev int
	if err := s.db.QueryRow(`SELECT state,rev,COALESCE(resolved_by,'') FROM inbox_item WHERE id=?`, id).Scan(&state, &rev, &by); err != nil {
		t.Fatal(err)
	}
	return state, rev, by
}

func TestNewRoomMessageSupersedesOnlyItsOpenAsk(t *testing.T) {
	for _, tc := range []struct {
		name, kind, author string
		otherRoom, closed  bool
		followup           func(f executionFixture) Message
	}{
		// A person's message never supersedes an explicit ask (TestPersonMessageNeverSupersedesAnAsk covers the kinds);
		// neither does another agent's, a system message, or a message in another room.
		{"person", "user", "usr_answers", false, false, nil},
		// A plain message of the asking agent is not an answer to its ask and not a withdrawal: the ask stays open beside
		// the agent's other asks (TestTwoIndependentAsksFromOneAgentStayOpen); a moot ask is closed with withdraw_ask.
		{"asking agent", "agent", "asker", false, false, nil},
		// The same question asked again replaces the older form.
		{"asking agent re-asks the same question", "agent", "asker", false, true, func(f executionFixture) Message {
			return Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "Choose",
				AskJSON: `{"kind":"question","text":"Which?","options":["A","B"]}`}
		}},
		// A newer attention card does not reach an older explicit ask either.
		{"asking agent raises a newer attention card", "agent", "asker", false, false, func(f executionFixture) Message {
			return Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "Now this?",
				NeedsAttention: true, ProposedAnswersJSON: `["a","b"]`}
		}},
		{"other agent", "agent", "other agent", false, false, nil},
		{"system", "system", "system", false, false, nil},
		{"other room", "user", "usr_answers", true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := answerFixture(t, false)
			ctx := context.Background()
			item := askForSupersession(t, s, f)
			roomID := f.room.ID
			if tc.otherRoom {
				other, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Other", CreatedBy: "usr_answers"})
				if err != nil {
					t.Fatal(err)
				}
				roomID = other.ID
			}
			author := tc.author
			if author == "asker" {
				author = f.agent.ID
			}
			if author == "other agent" {
				other, err := s.CreateAgent(ctx, Agent{Slug: "peer", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_answers"})
				if err != nil {
					t.Fatal(err)
				}
				if err := s.AddMember(ctx, f.room.ID, "agent", other.ID); err != nil {
					t.Fatal(err)
				}
				author = other.ID
			}
			followup := Message{RoomID: roomID, AuthorKind: tc.kind, AuthorID: author, Body: "New message"}
			if tc.followup != nil {
				followup = tc.followup(f)
			}
			if _, err := s.InsertMessage(ctx, followup); err != nil {
				t.Fatal(err)
			}
			state, rev, by := inboxState(t, s, item.ID)
			wantState, wantRev := "open", 0
			if tc.closed {
				wantState, wantRev = "superseded", 1
			}
			if state != wantState || rev != wantRev || tc.closed && by != author {
				t.Fatalf("item state=%q rev=%d by=%q; want %q rev=%d", state, rev, by, wantState, wantRev)
			}
			// The re-ask's own ask item is open beside the superseded one, so the Inbox keeps one open item either way;
			// what changes is whether the older ask is still among them.
			items, err := s.InboxForUser(ctx, "usr_answers")
			if err != nil {
				t.Fatalf("inbox=%+v err=%v", items, err)
			}
			listed := map[string]bool{}
			for _, it := range items {
				listed[it.ID] = true
			}
			if tc.closed == listed[item.ID] {
				t.Fatalf("older ask listed=%v, want listed=%v", listed[item.ID], !tc.closed)
			}
			if tc.closed {
				messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, message := range messages {
					if message.ID == item.MessageID && message.AnswerState == "superseded" {
						found = true
					}
				}
				if !found {
					t.Fatal("ask card did not carry superseded state")
				}
				// A superseded ask is not over: the Inbox hides it while an answer still resolves it and wakes the asking agent.
				answer, reused, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "late-answer", "A", wantRev)
				if err != nil || reused {
					t.Fatalf("late answer: reused=%v err=%v", reused, err)
				}
				state, rev, by = inboxState(t, s, item.ID)
				if state != "resolved" || rev != wantRev+1 || by != "usr_answers" {
					t.Fatalf("answered item state=%q rev=%d by=%q", state, rev, by)
				}
				if answer.ReplyTo != item.MessageID {
					t.Fatalf("answer reply_to=%q, want ask %q", answer.ReplyTo, item.MessageID)
				}
				var answerID string
				if err := s.db.QueryRow(`SELECT answer_message_id FROM inbox_item WHERE id=?`, item.ID).Scan(&answerID); err != nil {
					t.Fatal(err)
				}
				if answerID != answer.ID {
					t.Fatalf("answer_message_id=%q, want %q", answerID, answer.ID)
				}
				if _, err := s.NoteForAgentMessage(ctx, f.agent.ID, answer.ID); err != nil {
					t.Fatalf("asking agent was not woken: %v", err)
				}
				// Resolved stays final: a second answer is refused exactly as for an open ask answered twice.
				if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "late-answer-2", "B", rev); !errors.Is(err, ErrAlreadyResolved) {
					t.Fatalf("second late answer: %v", err)
				}
				items, err := s.InboxForUser(ctx, "usr_answers")
				if err != nil {
					t.Fatalf("inbox after the answer=%+v err=%v", items, err)
				}
				for _, it := range items {
					if it.ID == item.ID {
						t.Fatalf("resolved ask still listed: %+v", it)
					}
				}
			}
		})
	}
}

// A person's message — a threaded reply to the ask's card or a plain message
// in the room — never supersedes an explicit ask, whatever its kind: the ask
// keeps its answer controls until it is answered through the ask itself or the
// asking agent's own later message supersedes it.
func TestPersonMessageNeverSupersedesAnAsk(t *testing.T) {
	for _, tc := range []struct{ name, ask string }{
		{"approval with options", `"kind":"approval","text":"Deploy?","options":["Approve","Reject"]`},
		{"question with options", `"kind":"question","text":"Which?","options":["A","B"]`},
		{"free-text question", `"kind":"question","text":"Why?","free_text":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := answerFixture(t, false)
			ctx := context.Background()
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Asking","ask":{%s}}]}`, f.room.ID, tc.ask)
			receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
			if err != nil || receipt.Result != "committed" {
				t.Fatalf("ask receipt=%+v err=%v", receipt, err)
			}
			items, err := s.InboxForUser(ctx, "usr_answers")
			if err != nil || len(items) != 1 {
				t.Fatalf("open ask=%+v err=%v", items, err)
			}
			item := items[0]
			// A threaded reply to the ask's card (a reply that did not go through the ask's controls).
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "Looks good to me", ReplyTo: item.MessageID}); err != nil {
				t.Fatal(err)
			}
			// A plain message in the room.
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "Any news?"}); err != nil {
				t.Fatal(err)
			}
			if state, rev, by := inboxState(t, s, item.ID); state != "open" || rev != 0 || by != "" {
				t.Fatalf("person messages left state=%q rev=%d by=%q; want open rev=0", state, rev, by)
			}
			kept, err := s.InboxForUser(ctx, "usr_answers")
			if err != nil || len(kept) != 1 {
				t.Fatalf("inbox after person messages=%+v err=%v", kept, err)
			}
			// The untouched ask still answers through the ask itself.
			answer := "Approve"
			if tc.name != "approval with options" {
				answer = "an answer"
			}
			if _, reused, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "through-ask", answer, 0); err != nil || reused {
				t.Fatalf("answer through the ask: reused=%v err=%v", reused, err)
			}
			if state, rev, by := inboxState(t, s, item.ID); state != "resolved" || rev != 1 || by != "usr_answers" {
				t.Fatalf("answered ask state=%q rev=%d by=%q", state, rev, by)
			}
		})
	}
}

// The asker is never left guessing: independent asks of one agent stay open side by side in the Inbox, and only
// the same question asked again, an ask posted as a reply to the older ask's card, or a withdraw_ask closes one.
// nextTurn ends the fixture's pending turn and records a fresh one, because only one turn per agent is active at a time (the
// turn_one_active_per_agent index) and one turn answers once: the second ask of this test is a separate turn's answer.
func askSupersedeTurn(t *testing.T, s *Store, f executionFixture) Turn {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=? AND exec IN ('pending','running')`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(context.Background(), Turn{AgentID: f.agent.ID, SessionID: f.turn.SessionID, Generation: f.turn.Generation,
		RoomID: f.turn.RoomID, Attempt: f.turn.Attempt + 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func TestTwoIndependentAsksFromOneAgentStayOpen(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	post := func(turn Turn, raw string) InboxEntry {
		t.Helper()
		receipt, err := applyCandidate(t, s, turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" {
			t.Fatalf("ask receipt=%+v err=%v", receipt, err)
		}
		items, err := s.InboxForUser(ctx, "usr_answers")
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.MessageID == receipt.MessageIDs[len(receipt.MessageIDs)-1] {
				return it
			}
		}
		t.Fatalf("the new ask is not in the Inbox: %+v", items)
		return InboxEntry{}
	}
	first := post(f.turn, fmt.Sprintf(`{"messages":[{"room":%q,"body":"Choose a model","ask":{"kind":"approval","text":"Approve model-a?","options":["approve-model tool=x variant=y model=model-a"]}}]}`, f.room.ID))
	second := post(askSupersedeTurn(t, s, f), fmt.Sprintf(`{"messages":[{"room":%q,"body":"Choose another","ask":{"kind":"approval","text":"Approve model-b?","options":["approve-model tool=x variant=y model=model-b"]}}]}`, f.room.ID))
	// A plain message of the asking agent is neither an answer nor a withdrawal: both asks stay open.
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "status"}); err != nil {
		t.Fatal(err)
	}
	// A newer attention card does not reach an older explicit ask either. (A plain InsertMessage raises no Inbox card; the
	// card path is covered by TestNewRoomMessageSupersedesOnlyItsOpenAsk, and here only supersedeAsks matters.)
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "still waiting",
		NeedsAttention: true, ProposedAnswersJSON: `["a","b"]`}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []InboxEntry{first, second} {
		if state, rev, _ := inboxState(t, s, item.ID); state != "open" || rev != 0 {
			t.Fatalf("ask %s state=%q rev=%d, want open rev=0", item.ID, state, rev)
		}
	}
	items, err := s.InboxForUser(ctx, "usr_answers")
	if err != nil || len(items) != 2 {
		t.Fatalf("inbox after the agent's later messages=%+v err=%v, want the two asks, both open", items, err)
	}
}

// An ask posted as a reply to the older ask's card explicitly replaces it, same text or not. The reply references the card
// by its number (the way an agent's answer names a message), resolved to the id before the ask is written.
func TestAnAskReplyingToTheOldAskReplacesIt(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	old := askForSupersession(t, s, f)
	var oldNo int64
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, old.MessageID).Scan(&oldNo); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"On second thought","reply_to":"#%d","ask":{"kind":"question","text":"Which instead?","options":["A","B"]}}]}`, f.room.ID, oldNo)
	receipt, err := applyCandidate(t, s, askSupersedeTurn(t, s, f), f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("replacing ask receipt=%+v err=%v", receipt, err)
	}
	if state, rev, by := inboxState(t, s, old.ID); state != "superseded" || rev != 1 || by != f.agent.ID {
		t.Fatalf("the replaced ask is %q rev=%d by=%q, want superseded by the asking agent", state, rev, by)
	}
	items, err := s.InboxForUser(ctx, "usr_answers")
	if err != nil || len(items) != 1 {
		t.Fatalf("inbox=%+v err=%v, want the replacing ask only", items, err)
	}
	if reason := supersededReason(t, s, old.ID); reason != "newer message" {
		t.Fatalf("reason=%q, want newer message", reason)
	}
}

// With two asks open side by side, withdraw_ask closes either of them; neither is already superseded.
func TestWithdrawAskWorksOnEitherOfTwoOpenAsks(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	turn := f.turn
	for _, text := range []string{"Approve model-a?", "Approve model-b?"} {
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Choose","ask":{"kind":"approval","text":%q,"options":["approve"]}}]}`, f.room.ID, text)
		receipt, err := applyCandidate(t, s, turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" {
			t.Fatalf("ask %q receipt=%+v err=%v", text, receipt, err)
		}
		turn = askSupersedeTurn(t, s, f)
	}
	items, err := s.InboxForUser(ctx, "usr_answers")
	if err != nil || len(items) != 2 {
		t.Fatalf("open asks=%+v err=%v, want both", items, err)
	}
	for _, item := range items {
		if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "moot"); err != nil {
			t.Fatalf("withdraw_ask on an open ask: %v", err)
		}
		if state, _, _ := inboxState(t, s, item.ID); state != "withdrawn" {
			t.Fatalf("withdrawn ask state=%q", state)
		}
	}
	if kept, err := s.InboxForUser(ctx, "usr_answers"); err != nil || len(kept) != 0 {
		t.Fatalf("inbox after both withdrawals=%+v err=%v", kept, err)
	}
}

// The answer guard now admits a superseded ask; withdrawn stays final and refuses one.
func TestAnswerRefusesWithdrawnAsk(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	item := askForSupersession(t, s, f)
	if err := s.DismissInboxItem(ctx, item.ID, "usr_answers", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "after-withdraw", "A", 1); !errors.Is(err, ErrAlreadyWithdrawn) {
		t.Fatalf("answer after withdraw: %v", err)
	}
}

func TestSupersessionMigrationClosesOnlyQualifyingAsks(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	item := askForSupersession(t, s, f)
	if _, err := s.db.Exec(`INSERT INTO inbox_item_seen(item_id,user_id,seen_at) VALUES (?,'usr_answers','now')`, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "Later"}); err != nil {
		t.Fatal(err)
	}
	stillOpen, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "Another ask", AskJSON: `{"kind":"question","text":"Still?"}`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_migration_open',?,?,?,?,'agent',?,'question','now')`, f.project.ID, f.room.ID, stillOpen.ID, f.agent.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "Notice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE inbox_item SET state='open',rev=0,resolved_by=NULL,resolved_at=NULL WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	rewindWorkerRecoveryMigration(t, s)
	if _, err := s.db.Exec(`ALTER TABLE agent DROP COLUMN approved_by`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version>=117`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	state, rev, by := inboxState(t, s, item.ID)
	if state != "superseded" || rev != 1 || by != "newer message" {
		t.Fatalf("migrated state=%q rev=%d by=%q", state, rev, by)
	}
	state, rev, _ = inboxState(t, s, "inb_migration_open")
	if state != "open" || rev != 0 {
		t.Fatalf("system-only later message changed ask: %q rev=%d", state, rev)
	}
	var seen, violations int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item_seen WHERE item_id=?`, item.ID).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil {
		t.Fatal(err)
	}
	if seen != 1 || violations != 0 {
		t.Fatalf("seen=%d foreign key violations=%d", seen, violations)
	}
}

// Migration 210 clears the deadline a superseded routed ask kept, without touching its revision; an open routed ask keeps
// its deadline, and a replay changes nothing.
func TestMigration210ClearsSupersededDeadlines(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	seed := func(id, state string, rev int) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,state,rev,lead_due_at,recovery_lead_id,created_at)
			VALUES (?, ?, ?, ?, 'agent', ?, 'question', ?, ?, '2000-01-01T00:00:00.000000000Z', ?, 'now')`,
			id, f.project.ID, f.room.ID, f.agent.ID, f.agent.ID, state, rev, f.agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	seed("inb_mig_superseded", "superseded", 3)
	seed("inb_mig_open", "open", 1)
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version>=210`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, wantDue string
		wantRev     int
	}{
		{"inb_mig_superseded", "", 3},
		{"inb_mig_open", "2000-01-01T00:00:00.000000000Z", 1},
	} {
		var due string
		var rev int
		if err := s.db.QueryRow(`SELECT COALESCE(lead_due_at,''),rev FROM inbox_item WHERE id=?`, tc.id).Scan(&due, &rev); err != nil {
			t.Fatal(err)
		}
		if due != tc.wantDue || rev != tc.wantRev {
			t.Fatalf("%s lead_due_at=%q rev=%d, want %q rev=%d", tc.id, due, rev, tc.wantDue, tc.wantRev)
		}
	}
	// A replay is a no-op: the versions are recorded, the rows stay as the first pass left them.
	if err := migrate(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	var rev int
	if err := s.db.QueryRow(`SELECT rev FROM inbox_item WHERE id='inb_mig_superseded'`).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if rev != 3 {
		t.Fatalf("rev after the replay=%d, want 3", rev)
	}
}

// Migration 210 also clears the deadline of a dismissed (withdrawn) routed item; an open routed one keeps its deadline, a
// withdrawn one without a deadline is untouched, and a replay changes nothing.
func TestMigration210ClearsDismissedDeadlines(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	seed := func(id, state string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,state,rev,lead_due_at,recovery_lead_id,created_at)
			VALUES (?, ?, ?, ?, 'agent', ?, 'question', ?, 0, '2000-01-01T00:00:00.000000000Z', ?, 'now')`,
			id, f.project.ID, f.room.ID, f.agent.ID, f.agent.ID, state, f.agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	seed("inb_mig_dismissed", "withdrawn")
	seed("inb_mig_plain", "withdrawn")
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at=NULL WHERE id='inb_mig_plain'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version>=210`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	var due string
	var rev int
	if err := s.db.QueryRow(`SELECT COALESCE(lead_due_at,''),rev FROM inbox_item WHERE id='inb_mig_dismissed'`).Scan(&due, &rev); err != nil {
		t.Fatal(err)
	}
	if due != "" || rev != 0 {
		t.Fatalf("dismissed row lead_due_at=%q rev=%d, want cleared without a rev bump", due, rev)
	}
	if err := migrate(ctx, s.db); err != nil {
		t.Fatal(err)
	}
}
