package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// F007: a recovery raised in a bug-report chat belongs to the instance owner, not to an agent. The chat is the owner's (chat_people.go gives no
// project membership a footing in it), so the server refuses the agent path for an item whose room is a bug chat and admits the instance owner
// on the user path regardless of role: nobody else can even read the chat, so an operator of the reporter's project deciding it would act on
// evidence it cannot see. The item never reaches the agent path in production either: workerRecoveryLead looks for a manager in the item's
// project and handRecoveryToLead marks it only when it finds one, so lead_due_at stays NULL and the item stays with the people.
func TestBugChatRecoveryBelongsToTheOwner(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner fallback"
		if configured {
			name = "configured target"
		}
		t.Run(name, func(t *testing.T) {
			f := newDMFixture(t)
			ctx := context.Background()
			target := ""
			if configured {
				target = f.lead2.ID
			}
			var result BugReportResult
			if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
				result, err = tx.ReportBug(f.lead1.ID, target, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e", Tool: "t", Code: "c"})
				return err
			}); err != nil || result.DeliveredTo == "" {
				t.Fatalf("report: %+v %v", result, err)
			}
			var room string
			if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
				t.Fatal(err)
			}
			var session string
			if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, f.lead1.ID).Scan(&session); err != nil {
				t.Fatal(err)
			}
			turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.lead1.ID, SessionID: session, Generation: 0, RoomID: room, Attempt: 1, Mode: "normal", Exec: "lost"})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn.ID, "lost") }); err != nil {
				t.Fatal(err)
			}
			var itemID string
			if err := f.s.db.QueryRow(`SELECT id FROM inbox_item WHERE turn_id=? AND kind='recovery'`, turn.ID).Scan(&itemID); err != nil {
				t.Fatal(err)
			}
			// The item never went to a manager: a bug chat gives workerRecoveryLead no footing to wake anyone in, so the item stays with the people.
			var leadDue string
			if err := f.s.db.QueryRow(`SELECT COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&leadDue); err != nil {
				t.Fatal(err)
			}
			if leadDue != "" {
				t.Fatalf("the item was handed to a manager (lead_due_at=%s); the owner must decide it", leadDue)
			}
			rev, err := f.s.RecoveryItemRevision(ctx, itemID)
			if err != nil {
				t.Fatal(err)
			}
			// The reporter's project lead (a manager of the worker) is refused.
			if _, _, err := f.s.DecideRecoveryAsAgent(ctx, itemID, f.lead1.ID, "lead-bug-chat", "abandon", "", rev); !errors.Is(err, ErrForbidden) {
				t.Fatalf("the reporter's lead decided a bug-chat recovery: err=%v", err)
			}
			// An operator of the reporter's project is refused on the user path.
			if _, _, err := f.s.DecideRecovery(ctx, itemID, f.alice, "alice-bug-chat", "abandon", rev); !errors.Is(err, ErrForbidden) {
				t.Fatalf("the reporter's project owner decided a bug-chat recovery: err=%v", err)
			}
			// The instance owner decides it.
			decision, _, err := f.s.DecideRecovery(ctx, itemID, f.owner, "owner-bug-chat", "abandon", rev)
			if err != nil {
				t.Fatalf("the instance owner could not decide the bug-chat recovery: %v", err)
			}
			if decision.ItemID != itemID || decision.Choice != "abandon" {
				t.Fatalf("decision=%+v", decision)
			}
			var state string
			if err := f.s.db.QueryRow(`SELECT state FROM inbox_item WHERE id=?`, itemID).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != "resolved" {
				t.Fatalf("item state=%q", state)
			}
		})
	}
}

// The agent path is refused for a bug-chat item even when the item somehow carries a manager assignment: the room, not the routing, decides who
// owns the decision.
func TestBugChatRecoveryRefusesTheAgentPathEvenWhenAssigned(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, f.lead1.ID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.lead1.ID, SessionID: session, Generation: 0, RoomID: room, Attempt: 1, Mode: "normal", Exec: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn.ID, "lost") }); err != nil {
		t.Fatal(err)
	}
	var itemID string
	if err := f.s.db.QueryRow(`SELECT id FROM inbox_item WHERE turn_id=? AND kind='recovery'`, turn.ID).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE inbox_item SET recovery_lead_id=?,lead_due_at=? WHERE id=?`, f.lead1.ID, timestamp(), itemID); err != nil {
		t.Fatal(err)
	}
	rev, err := f.s.RecoveryItemRevision(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.DecideRecoveryAsAgent(ctx, itemID, f.lead1.ID, "assigned-bug-chat", "abandon", "", rev); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an assigned manager decided a bug-chat recovery: err=%v", err)
	}
	if _, _, err := f.s.DecideRecovery(ctx, itemID, f.owner, "owner-assigned-bug-chat", "abandon", rev); err != nil {
		t.Fatalf("the owner could not decide an assigned bug-chat recovery: %v", err)
	}
}

// The Inbox shows a bug-chat recovery to the instance owner and to nobody else: the chat-people rule (agentChatPeopleSQL, chatItems) admits only
// the owner to items of a bug chat, and the JOIN membership in inboxFromSQL must not drop the item before that rule runs — the item's project is
// the reporter's, which the owner need not belong to.
func TestBugChatRecoveryInboxVisibility(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, f.lead1.ID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.lead1.ID, SessionID: session, Generation: 0, RoomID: room, Attempt: 1, Mode: "normal", Exec: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn.ID, "lost") }); err != nil {
		t.Fatal(err)
	}
	var itemID string
	if err := f.s.db.QueryRow(`SELECT id FROM inbox_item WHERE turn_id=? AND kind='recovery'`, turn.ID).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	// A project member with a membership row in the reporter's project, at each role the Inbox grants elsewhere: alice (owner of the
	// reporter's project) and vera and carol stand for the members a bug chat must stay invisible to; none of them sees the item.
	for _, person := range []struct{ name, id string }{{"instance owner", f.owner}, {"owner of the reporter's project", f.alice}, {"operator of the target's project", f.bob}, {"viewer of the target's project", f.vera}, {"a stranger", f.carol}} {
		items, err := f.s.InboxForUser(ctx, person.id)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, item := range items {
			found = found || item.ID == itemID
		}
		want := person.id == f.owner
		if found != want {
			t.Errorf("%s sees the bug-chat recovery=%v, want %v", person.name, found, want)
		}
	}
	// The owner decides the bug-chat recovery (decideRecoveryActor admits the instance owner alone), so its card must say so: the web
	// renders a card without can_decide read-only and asks for a project owner or operator.
	items, err := f.s.InboxForUser(ctx, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == itemID && !item.CanDecide {
			t.Errorf("the bug-chat recovery reaches the instance owner with can_decide=false, want true")
		}
	}
	// The owner's own membership row in the reporter's project — a viewer's, the role that decides least — must not drop the item: the
	// unjoined-owner branch is the bug chat's, and the owner reads the chat whatever memberships it holds. Carol, a viewer of the same
	// project who is not the owner, must still see nothing.
	if _, err := f.s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?, 'viewer'),(?,?, 'viewer')`, f.p1.ID, f.owner, f.p1.ID, f.carol); err != nil {
		t.Fatal(err)
	}
	var result2 BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result2, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "s2", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result2.DeliveredTo == "" {
		t.Fatalf("second report: %+v %v", result2, err)
	}
	var room2 string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result2.MessageID).Scan(&room2); err != nil {
		t.Fatal(err)
	}
	turn2, err := f.s.RecordTurn(ctx, Turn{AgentID: f.lead1.ID, SessionID: session, Generation: 0, RoomID: room2, Attempt: 2, Mode: "normal", Exec: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn2.ID, "lost") }); err != nil {
		t.Fatal(err)
	}
	var item2 string
	if err := f.s.db.QueryRow(`SELECT id FROM inbox_item WHERE turn_id=? AND kind='recovery'`, turn2.ID).Scan(&item2); err != nil {
		t.Fatal(err)
	}
	items, err = f.s.InboxForUser(ctx, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	found2, decided := false, false
	for _, item := range items {
		if item.ID == item2 {
			found2, decided = true, item.CanDecide
		}
	}
	if !found2 || !decided {
		t.Errorf("the owner with a viewer membership in the reporter's project: sees the bug-chat recovery=%v can_decide=%v, want true true", found2, decided)
	}
	for _, person := range []struct{ name, id string }{{"a p1 viewer who is not the owner", f.carol}, {"owner of the reporter's project", f.alice}} {
		items, err := f.s.InboxForUser(ctx, person.id)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID == item2 {
				t.Errorf("%s sees the bug-chat recovery, want nothing", person.name)
			}
		}
	}
}

// A NON-lead worker whose failed turn lands in a bug chat is routed to nobody: workerRecoveryLead must not hand the item to a manager of the
// reporter's project (the bug report's evidence would reach the reporter's own lead, and the owner's Inbox would wait out the escalation
// interval), so lead_due_at stays empty, recovery_lead_id stays empty and no worker_recovery note exists anywhere.
func TestBugChatWorkerRecoveryIsNotRoutedToAManager(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.worker1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, f.worker1.ID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.worker1.ID, SessionID: session, Generation: 0, RoomID: room, Attempt: 1, Mode: "normal", Exec: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn.ID, "lost") }); err != nil {
		t.Fatal(err)
	}
	var itemID, leadDue, recoveryLead string
	if err := f.s.db.QueryRow(`SELECT id,COALESCE(lead_due_at,''),COALESCE(recovery_lead_id,'') FROM inbox_item WHERE turn_id=? AND kind='recovery'`, turn.ID).
		Scan(&itemID, &leadDue, &recoveryLead); err != nil {
		t.Fatal(err)
	}
	if leadDue != "" {
		t.Errorf("lead_due_at=%q, want empty", leadDue)
	}
	if recoveryLead != "" {
		t.Errorf("recovery_lead_id=%q, want empty", recoveryLead)
	}
	var notes int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason='worker_recovery'`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 0 {
		t.Errorf("%d worker_recovery notes exist, want 0", notes)
	}
	var handed int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='recovery_handed_to_lead' AND turn_id=?`, turn.ID).Scan(&handed); err != nil {
		t.Fatal(err)
	}
	if handed != 0 {
		t.Errorf("%d recovery_handed_to_lead events exist, want 0", handed)
	}
	rev, err := f.s.RecoveryItemRevision(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.DecideRecovery(ctx, itemID, f.owner, "owner-worker-bug-chat", "abandon", rev); err != nil {
		t.Fatalf("the owner could not decide the worker's bug-chat recovery: %v", err)
	}
}

// The unjoined-owner branch of the Inbox visibility is a bug-chat exception only: a non-bug question and a non-bug recovery in a project the
// first account belongs to no role of are NOT visible to it and NOT counted in its unread counts (the LEFT JOIN must not widen the Inbox).
func TestBugChatExceptionDoesNotWidenTheInbox(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	ask, err := json.Marshal(inboxAsk{Text: "non-bug question", Options: []string{"A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_nb_q',?,?,?,?,?,'question',?,?)`, f.p1.ID, f.task1.ID, f.lead1.ID, "agent", f.lead1.ID, string(ask), timestamp()); err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(inboxAsk{Text: "non-bug recovery", Options: []string{"Resume", "Abandon"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_nb_r',?,?,?,?,?,'recovery',?,?)`, f.p1.ID, f.task1.ID, f.lead1.ID, "agent", f.lead1.ID, string(rec), timestamp()); err != nil {
		t.Fatal(err)
	}
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, f.lead1.ID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.lead1.ID, SessionID: session, Generation: 0, RoomID: room, Attempt: 1, Mode: "normal", Exec: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn.ID, "lost") }); err != nil {
		t.Fatal(err)
	}
	var bugItem string
	if err := f.s.db.QueryRow(`SELECT id FROM inbox_item WHERE turn_id=? AND kind='recovery'`, turn.ID).Scan(&bugItem); err != nil {
		t.Fatal(err)
	}
	items, err := f.s.InboxForUser(ctx, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.ID] = true
	}
	if !seen[bugItem] {
		t.Error("the owner does not see the bug-chat recovery")
	}
	for _, id := range []string{"inb_nb_q", "inb_nb_r"} {
		if seen[id] {
			t.Errorf("the owner sees the non-bug item %s", id)
		}
	}
	counts, err := f.s.attentionByRoom(ctx, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	if counts[f.task1.ID] != 0 {
		t.Errorf("the owner's attention count for the non-bug room = %d, want 0", counts[f.task1.ID])
	}
	if counts[room] != 1 {
		t.Errorf("the owner's attention count for the bug chat = %d, want 1", counts[room])
	}
}
