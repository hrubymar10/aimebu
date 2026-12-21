package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func TestTurnLimitRecoveryNoticeNamesTheDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
	}{
		{"max", "turn exceeded the 2h0m0s turn limit"},
		{"idle", "turn produced no output for 30m0s (AIMEBU_TURN_IDLE)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _, lead := workerRecoveryFixture(t)
			ctx := context.Background()
			exit := adapter.ExitInfo{ExitCode: 124, ErrorEvent: tc.reason, LimitStall: true}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, exit); err != nil {
				t.Fatal(err)
			}
			var childID string
			if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordProcessInfo(ctx, childID, f.agent.ID, 0, exit); err != nil {
				t.Fatal(err)
			}
			var body string
			if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_recovery'`, lead.ID).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body, "Evidence: ") || !strings.Contains(body, "error event: "+tc.reason) {
				t.Fatalf("lead notice = %q", body)
			}
			if tc.name == "max" && strings.Contains(body, "stalled") {
				t.Fatalf("limit described as a stall: %q", body)
			}
		})
	}
}

// A recovery handover names the worker and the room with the stored tokens
// (@agt_<id>, #room_<id>), so the entities table covers them and only the
// human view translates; the stored notice is not prose with bare ids.
func TestRecoveryNoticeStoresTokensAndNamesThemForTheLead(t *testing.T) {
	s, f, _, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	var body, noticeRoom string
	if err := s.db.QueryRow(`SELECT m.body,m.room_id FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_recovery'`, lead.ID).Scan(&body, &noticeRoom); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "agent @"+f.agent.ID+" in room #"+f.room.ID+":") {
		t.Fatalf("lead notice keeps bare ids: %q", body)
	}
	entities, err := mentionEntities(ctx, s.db, lead.ID, f.project.ID, noticeRoom, body)
	if err != nil {
		t.Fatal(err)
	}
	var agent, room *MentionEntity
	for i := range entities {
		switch {
		case entities[i].Kind == "agent" && entities[i].ID == f.agent.ID:
			agent = &entities[i]
		case entities[i].Kind == "room" && entities[i].ID == f.room.ID:
			room = &entities[i]
		}
	}
	if agent == nil || agent.Name != f.agent.Slug {
		t.Fatalf("agent entity = %+v, want %s named %s", agent, f.agent.ID, f.agent.Slug)
	}
	var title string
	if err := s.db.QueryRow(`SELECT title FROM room WHERE id=?`, f.room.ID).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if room == nil || room.Name != title {
		t.Fatalf("room entity = %+v, want %s named %s", room, f.room.ID, title)
	}
}

func workerRecoveryFixture(t *testing.T) (*Store, executionFixture, string, Agent) {
	t.Helper()
	s, f, owner := recoveryFixture(t, false)
	lead, err := s.CreateAgent(context.Background(), Agent{Slug: "recoverylead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "recovery-lead-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	joined, err := s.AgentInRoom(context.Background(), lead.ID, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !joined {
		if err := s.AddMember(context.Background(), f.room.ID, "agent", lead.ID); err != nil {
			t.Fatal(err)
		}
	}
	return s, f, owner, lead
}

func TestWorkerRecoveryGoesToLeadAndLeadResolves(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	var noteCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='worker_recovery'`, lead.ID).Scan(&noteCount); err != nil || noteCount != 1 {
		t.Fatalf("lead notes=%d err=%v", noteCount, err)
	}
	var noticeCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE 'Recovery handed to the lead%'`, f.room.ID).Scan(&noticeCount); err != nil || noticeCount != 1 {
		t.Fatalf("worker room notices=%d err=%v", noticeCount, err)
	}
	decision, reused, err := s.DecideRecoveryAsAgent(ctx, recoveries[0].ID, lead.ID, "lead-resume", "resume", "checked evidence", recoveries[0].Rev)
	if err != nil || reused || decision.TurnID == "" {
		t.Fatalf("decision=%+v reused=%v err=%v", decision, reused, err)
	}
	again, reused, err := s.DecideRecoveryAsAgent(ctx, recoveries[0].ID, lead.ID, "lead-resume", "resume", "checked evidence", recoveries[0].Rev+1)
	if err != nil || !reused || again.TurnID != decision.TurnID {
		t.Fatalf("replay=%+v reused=%v err=%v", again, reused, err)
	}
	var blocked bool
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil || blocked {
		t.Fatalf("worker blocked=%v err=%v", blocked, err)
	}
}

func TestWorkerRecoveryEscalatesWhenDueOrLeadBlocked(t *testing.T) {
	for _, blockedLead := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "blocked"}[blockedLead], func(t *testing.T) {
			s, f, owner, lead := workerRecoveryFixture(t)
			ctx := context.Background()
			if blockedLead {
				if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, lead.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
				t.Fatal(err)
			}
			if !blockedLead {
				if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE agent_id=? AND kind='recovery'`, f.agent.ID); err != nil {
					t.Fatal(err)
				}
				if err := s.SweepWorkerRecoveries(ctx); err != nil {
					t.Fatal(err)
				}
			}
			items, err := s.InboxForUser(ctx, owner)
			if err != nil || len(items) != 1 {
				t.Fatalf("human inbox=%+v err=%v", items, err)
			}
		})
	}
}

func TestLeadOwnRecoveryGoesToHuman(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET role_id='role_leader_default' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("lead recovery inbox=%+v err=%v", items, err)
	}
}

// An open item the sweep never handed to a manager — because routing to the manager is off, or because a lead's own failed turn goes
// straight to people — is not any manager's to take back: the take-back exists only for an item the sweep handed to the people's Inbox.
func TestManagerCannotTakeBackARecoveryThatWasNeverRouted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, s *Store, f executionFixture)
	}{
		{"routing off", func(t *testing.T, s *Store, f executionFixture) {
			if _, err := s.db.Exec(`UPDATE settings_project SET worker_recovery_to_lead=0 WHERE project_id=?`, f.project.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"lead's own recovery", func(t *testing.T, s *Store, f executionFixture) {
			if _, err := s.db.Exec(`UPDATE agent SET role_id='role_leader_default' WHERE id=?`, f.agent.ID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, owner, lead := workerRecoveryFixture(t)
			ctx := context.Background()
			tc.prepare(t, s, f)
			if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
				t.Fatal(err)
			}
			items, err := s.InboxForUser(ctx, owner)
			if err != nil || len(items) != 1 {
				t.Fatalf("human inbox=%+v err=%v", items, err)
			}
			item := items[0]
			var leadID, leadDue *string
			if err := s.db.QueryRow(`SELECT recovery_lead_id,lead_due_at FROM inbox_item WHERE id=?`, item.ID).Scan(&leadID, &leadDue); err != nil {
				t.Fatal(err)
			}
			if leadID != nil || leadDue != nil {
				t.Fatalf("the item was routed to a manager: lead_id=%v lead_due_at=%v", leadID, leadDue)
			}
			var handed *HandedToPeopleError
			if _, _, err := s.DecideRecoveryAsAgent(ctx, item.ID, lead.ID, "manager-takeback", "retry", "", int(item.Rev)); !errors.As(err, &handed) {
				t.Fatalf("a never-routed recovery stays with the people: %v", err)
			}
			var state string
			if err := s.db.QueryRow(`SELECT state FROM inbox_item WHERE id=?`, item.ID).Scan(&state); err != nil || state != "open" {
				t.Fatalf("state=%q err=%v", state, err)
			}
			var turns int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=?`, f.turn.ID).Scan(&turns); err != nil || turns != 0 {
				t.Fatalf("the refused take-back started %d continuation turns: %v", turns, err)
			}
			if after, err := s.InboxForUser(ctx, owner); err != nil || len(after) != 1 {
				t.Fatalf("the card stays in the people's Inbox: %+v %v", after, err)
			}
		})
	}
}

func TestWorkerRecoveryWithoutLeadGoesToHuman(t *testing.T) {
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
}

// A lead outside the worker's room, in a project with no home room to tell it in, leaves the decision to the person: the turn's exit is
// still recorded, instead of failing for want of a room.
func TestWorkerRecoveryWithLeadOutsideRoomAndNoHomeRoomGoesToHuman(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='agent' AND member_id=?`, timestamp(), f.room.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE project_id=? AND kind='home'`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatalf("the exit must be recorded: %v", err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 0 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
}

// insertTestEvent appends one event row directly, with the counter bumped the way AppendEvent does, so a later AppendEvent cannot collide
// with its sequence. The sweep tests use it to stand for the manager's own failures, whose production paths resource_retry_test.go covers.
func insertTestEvent(t *testing.T, s *Store, event Event) {
	t.Helper()
	var seq int64
	if err := s.db.QueryRow(`UPDATE seq_counter SET value=value+1 WHERE id=1 RETURNING value`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if event.PayloadJSON == "" {
		event.PayloadJSON = "{}"
	}
	if _, err := s.db.Exec(`INSERT INTO event(id,seq,kind,project_id,room_id,agent_id,turn_id,payload_json,created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		"evt_test_"+event.Kind+"_"+fmt.Sprint(seq), seq, event.Kind, nullable(event.ProjectID), nullable(event.RoomID), nullable(event.AgentID), nullable(event.TurnID), event.PayloadJSON, timestamp()); err != nil {
		t.Fatal(err)
	}
}

// While the manager's own turns keep failing on missing resources — a turn that never started, a resource retry or continuation, a
// start failure the harness reported — the sweep stretches the item's deadline by the configured interval instead of handing it to
// the people's Inbox, one stretch per failure it has not credited yet and at most a bounded number of stretches per item; once the
// failures stop or the bound is reached, the next sweep hands the item to the people as before.
func TestSweepStretchesARecoveryWhileItsManagerKeepsFailingOnResources(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	// One resource failure per stretch: the deadline passes, the sweep sees a failure it has not credited yet and stretches once.
	for i := 0; i < 4; i++ {
		insertTestEvent(t, s, Event{ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: lead.ID, TurnID: "trn_leadfail", Kind: "turn_resource_retry"})
		if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.SweepWorkerRecoveries(ctx); err != nil {
			t.Fatal(err)
		}
		items, err := s.InboxForUser(ctx, owner)
		if err != nil || len(items) != 0 {
			t.Fatalf("stretch %d: the item reached the people anyway: inbox=%+v err=%v", i, items, err)
		}
		var due, now string
		if err := s.db.QueryRow(`SELECT lead_due_at,? FROM inbox_item WHERE id=?`, timestamp(), item.ID).Scan(&due, &now); err != nil {
			t.Fatal(err)
		}
		if due <= now {
			t.Fatalf("stretch %d: lead_due_at=%s is not in the future", i, due)
		}
	}
	var stretches int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='recovery_escalation_stretched' AND json_extract(payload_json,'$.inbox_item_id')=?`, item.ID).Scan(&stretches); err != nil || stretches != 4 {
		t.Fatalf("stretched events=%d err=%v", stretches, err)
	}
	// The bound: a fifth fresh failure does not stretch any more, and the sweep hands the item to the people's Inbox.
	insertTestEvent(t, s, Event{ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: lead.ID, TurnID: "trn_leadfail", Kind: "turn_resource_retry"})
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerRecoveries(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("after the bound the item must reach the people: inbox=%+v err=%v", items, err)
	}
	if stretches := countStretches(t, s, item.ID); stretches != 4 {
		t.Fatalf("stretched events after the bound=%d", stretches)
	}
}

// A failure the sweep has already credited does not stretch the item twice: with no new failure, the next sweep escalates.
func TestSweepEscalatesWhenTheManagersFailureIsAlreadyCredited(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	insertTestEvent(t, s, Event{ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: lead.ID, TurnID: "trn_leadfail", Kind: "turn_resource_continuation"})
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerRecoveries(ctx); err != nil {
		t.Fatal(err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("the first sweep must stretch: inbox=%+v err=%v", items, err)
	}
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerRecoveries(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("the same failure must not stretch again: inbox=%+v err=%v", items, err)
	}
}

// A manager that cannot act — blocked, stopped or revoked — never holds the item: the sweep hands it to the people even with a fresh
// resource failure, and with routing off no stretch happens either.
func TestSweepDoesNotStretchForAManagerThatCannotAct(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block string
	}{
		{"blocked", `UPDATE agent SET recovery_block=1 WHERE id='`},
		{"stopped", `UPDATE agent SET desired='stopped' WHERE id='`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, owner, lead := workerRecoveryFixture(t)
			ctx := context.Background()
			if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
				t.Fatal(err)
			}
			recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
			if err != nil || len(recoveries) != 1 {
				t.Fatalf("lead items=%+v err=%v", recoveries, err)
			}
			// The manager goes down after it took the item over; the sweep must still hand the item to the people.
			if _, err := s.db.Exec(tc.block + lead.ID + "'"); err != nil {
				t.Fatal(err)
			}
			insertTestEvent(t, s, Event{ProjectID: f.project.ID, RoomID: f.room.ID, AgentID: lead.ID, TurnID: "trn_leadfail", Kind: "turn_never_started"})
			if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, recoveries[0].ID); err != nil {
				t.Fatal(err)
			}
			if err := s.SweepWorkerRecoveries(ctx); err != nil {
				t.Fatal(err)
			}
			items, err := s.InboxForUser(ctx, owner)
			if err != nil || len(items) != 1 {
				t.Fatalf("%s manager: the item must reach the people: inbox=%+v err=%v", tc.name, items, err)
			}
			if stretches := countStretches(t, s, recoveries[0].ID); stretches != 0 {
				t.Fatalf("%s manager: stretched events=%d", tc.name, stretches)
			}
		})
	}
}

func countStretches(t *testing.T, s *Store, itemID string) int {
	t.Helper()
	var stretches int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='recovery_escalation_stretched' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&stretches); err != nil {
		t.Fatal(err)
	}
	return stretches
}

// After the sweep hands an open recovery to the people's Inbox, the manager it was assigned to — or any other active manager of the
// project — may take it back and decide it, as long as no person has resolved it yet; the resolution names who took it. A caller
// without the role still gets the plain refusal.
func TestAManagerTakesASweptRecoveryBack(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	// The deadline passes and the sweep hands the item to the people's Inbox; the manager's list keeps showing it, marked as handed.
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2026-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerRecoveries(ctx); err != nil {
		t.Fatal(err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 1 {
		t.Fatalf("handed inbox=%+v err=%v", items, err)
	}
	listed, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("the manager's list must keep the handed item: %+v err=%v", listed, err)
	}
	rev, err := s.RecoveryItemRevision(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The assigned manager takes it back: the decision runs, the item leaves the people's Inbox and the notice names who took it.
	decision, reused, err := s.DecideRecoveryAsAgent(ctx, item.ID, lead.ID, "manager-takeback", "retry", "checked the evidence", rev)
	if err != nil || reused || decision.TurnID == "" {
		t.Fatalf("the assigned manager takes a handed item back: decision=%+v reused=%v err=%v", decision, reused, err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("after the take-back the people's Inbox must be empty: inbox=%+v err=%v", items, err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE body LIKE 'Recovery resolved by @%' ORDER BY no DESC LIMIT 1`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "@"+lead.ID) || !strings.Contains(body, "retry") {
		t.Fatalf("the take-back notice must name the manager with its token: %q", body)
	}
}

// Any active manager of the project may take an open handed item back, not only the one it was assigned to; an agent without the
// role still gets the plain refusal.
func TestAnyManagerMayTakeASweptRecoveryBackAndOthersCannot(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	other, err := s.CreateAgent(context.Background(), Agent{Slug: "othermanager", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "other-manager-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	workerRole, err := s.CreateAgent(context.Background(), Agent{Slug: "plainworker", ProjectID: f.project.ID, RoleID: "role_test", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "plain-worker-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2026-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerRecoveries(ctx); err != nil {
		t.Fatal(err)
	}
	rev, err := s.RecoveryItemRevision(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideRecoveryAsAgent(ctx, item.ID, workerRole.ID, "worker-no-role", "retry", "", rev); err != ErrForbidden {
		t.Fatalf("an agent without the role on an item held by people: %v", err)
	}
	decision, reused, err := s.DecideRecoveryAsAgent(ctx, item.ID, other.ID, "other-takeback", "retry", "", rev)
	if err != nil || reused || decision.TurnID == "" {
		t.Fatalf("another manager takes a handed item back: decision=%+v reused=%v err=%v", decision, reused, err)
	}
}

// A manager taking a handed item back races a person deciding it in the people's Inbox: exactly one of them wins, the loser reads
// that the item is gone (never a claim that it is still with the people), and the retry runs once — one continuation turn, one
// resolution event. On the base the manager is refused before it can race at all, so this test fails there.
func TestManagerAndPersonRaceOnASweptRecovery(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerRecoveries(ctx); err != nil {
		t.Fatal(err)
	}
	rev, err := s.RecoveryItemRevision(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var managerErr, personErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, _, managerErr = s.DecideRecoveryAsAgent(ctx, item.ID, lead.ID, "lead-race", "retry", "", rev)
	}()
	go func() {
		defer wg.Done()
		<-start
		_, _, personErr = s.DecideRecovery(ctx, item.ID, owner, "person-race", "retry", int(rev))
	}()
	close(start)
	wg.Wait()
	if (managerErr == nil) == (personErr == nil) {
		t.Fatalf("exactly one of the two must win: manager=%v person=%v", managerErr, personErr)
	}
	var handed *HandedToPeopleError
	if errors.As(managerErr, &handed) {
		t.Fatalf("the loser must not be told the item is still with the people: %v", managerErr)
	}
	if !(managerErr == nil && (errors.Is(personErr, ErrAlreadyResolved) || errors.Is(personErr, ErrStaleInboxRev)) ||
		personErr == nil && (errors.Is(managerErr, ErrStaleInboxRev) || errors.Is(managerErr, ErrAlreadyResolved))) {
		t.Fatalf("the loser must read that the item moved on: manager=%v person=%v", managerErr, personErr)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM inbox_item WHERE id=?`, item.ID).Scan(&state); err != nil || state != "resolved" {
		t.Fatalf("state=%q err=%v", state, err)
	}
	var children, resolutions int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&children); err != nil || children != 1 {
		t.Fatalf("continuation turns=%d err=%v", children, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_resolved' AND json_extract(payload_json,'$.inbox_item_id')=?`, item.ID).Scan(&resolutions); err != nil || resolutions != 1 {
		t.Fatalf("resolution events=%d err=%v", resolutions, err)
	}
}

// An open item still within its lead deadline waits for the manager it is assigned to: another manager's refusal names that manager, so the
// caller knows whom to ask, instead of a bare "project lead required".
func TestRecoveryWithinItsDeadlineNamesTheManagerItIsAssignedTo(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	other, err := s.CreateAgent(context.Background(), Agent{Slug: "deadlinemanager", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "deadline-manager-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	_, _, err = s.DecideRecoveryAsAgent(ctx, item.ID, other.ID, "other-within-deadline", "retry", "", item.Rev)
	var assigned *AssignedToManagerError
	if !errors.As(err, &assigned) || assigned.ManagerID != lead.ID {
		t.Fatalf("another manager within the deadline: %v", err)
	}
	if _, _, err := s.DecideRecoveryAsAgent(ctx, item.ID, lead.ID, "assigned-within-deadline", "resume", "", item.Rev); err != nil {
		t.Fatalf("the assigned manager still decides it: %v", err)
	}
}

// A lead retrying a decision on an item the sweep gave to people and someone then resolved reads who resolved it and how, not a bare
// refusal that sounds like it lacks the lead role.
func TestLateLeadDecisionOnAResolvedRecoverySaysWhoResolvedIt(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	// The sweep hands the item to people and a person resolves it; the lead's late decision then reads who resolved it and how.
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at=NULL WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideRecovery(ctx, item.ID, owner, "person-retry", "retry", int(item.Rev)); err != nil {
		t.Fatalf("person decision: %v", err)
	}
	rev, err := s.RecoveryItemRevision(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.DecideRecoveryAsAgent(ctx, item.ID, lead.ID, "lead-late", "retry", "", rev)
	var settled *AlreadySettledError
	if !errors.As(err, &settled) || !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("late lead decision: %v", err)
	}
	if settled.By != owner || settled.How != "retry" || settled.Error() != "already resolved by "+owner+" (choice retry)" {
		t.Fatalf("settled=%+v text=%q", settled, settled.Error())
	}
}

// A lead the item was not assigned to learns nothing about how a settled item ended: it gets the plain refusal, as for any item it never held.
func TestOtherLeadGetsNoSettledMetadata(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	other, err := s.CreateAgent(ctx, Agent{Slug: "otherlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "other-lead-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead items=%+v err=%v", recoveries, err)
	}
	item := recoveries[0]
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at=NULL WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideRecovery(ctx, item.ID, owner, "person-retry", "retry", int(item.Rev)); err != nil {
		t.Fatal(err)
	}
	rev, err := s.RecoveryItemRevision(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideRecoveryAsAgent(ctx, item.ID, other.ID, "other-late", "retry", "", rev); err != ErrForbidden {
		t.Fatalf("an unassigned lead on a settled item: %v", err)
	}
}

func TestStopDuringTurnCancelsWithoutRecovery(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	// The fixture's turn is admitted and acknowledged, so it is running with its notes in turn when the stop lands.
	if err := s.Tx(ctx, func(tx *Tx) error { _, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 143, false, true); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 0 {
		t.Fatalf("lead recoveries=%+v err=%v", recoveries, err)
	}
	var notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason='worker_recovery'`).Scan(&notes); err != nil || notes != 0 {
		t.Fatalf("worker_recovery notes=%d err=%v", notes, err)
	}
	var outcome, settle string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil || outcome != "cancelled" || settle != "settled" {
		t.Fatalf("stopped turn outcome=%q settle=%q err=%v", outcome, settle, err)
	}
	var noteState string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil || noteState != "aborted" {
		t.Fatalf("stopped turn note=%q err=%v", noteState, err)
	}
	var blocked bool
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil || blocked {
		t.Fatalf("recovery_block=%v err=%v", blocked, err)
	}
	var cancelReason string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.cancel_reason') FROM event WHERE turn_id=? AND kind='turn_process_exit'`, f.turn.ID).Scan(&cancelReason); err != nil || cancelReason != "agent stopped" {
		t.Fatalf("exit cancel_reason=%q err=%v", cancelReason, err)
	}
}

func TestStopDropsQueuedNotesWithoutStartingTurn(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	// The seeded turn ends by the deliberate stop itself: cancelled, nothing recovered.
	if err := s.Tx(ctx, func(tx *Tx) error { _, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 143, false, true); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmAgentProcessExit(ctx, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	// The agent starts again and a new message queues a note for it, which waits while it is stopped once more.
	if err := s.Tx(ctx, func(tx *Tx) error { _, err := tx.SetAgentDesired(f.agent.ID, owner, "active", 1); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: owner, Body: "one more thing"}); err != nil {
		t.Fatal(err)
	}
	var queued string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE agent_id=? AND message_id=(SELECT id FROM message WHERE body='one more thing')`, f.agent.ID).Scan(&queued); err != nil || queued != "queued" {
		t.Fatalf("queued note=%q err=%v", queued, err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { _, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 2); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE agent_id=? AND message_id=(SELECT id FROM message WHERE body='one more thing')`, f.agent.ID).Scan(&queued); err != nil || queued != "dropped" {
		t.Fatalf("stopped agent's queued note=%q err=%v", queued, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.count') FROM event WHERE kind='notes_dropped' AND agent_id=? AND json_extract(payload_json,'$.reason')='agent stopped'`, f.agent.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("notes_dropped event count=%d err=%v", count, err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || ready || delivery.TurnID != "" {
		t.Fatalf("dispatch after stop=%+v ready=%t err=%v", delivery, ready, err)
	}
	var turns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE agent_id=? AND id<>?`, f.agent.ID, f.turn.ID).Scan(&turns); err != nil || turns != 0 {
		t.Fatalf("turns started after stop=%d err=%v", turns, err)
	}
}

func TestCrashAfterStopStillRaisesRecovery(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error { _, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0); return err }); err != nil {
		t.Fatal(err)
	}
	// A genuine crash (no cancel intent) keeps the ordinary recovery path exactly as before.
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 137, false, false); err != nil {
		t.Fatal(err)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead recoveries=%+v err=%v", recoveries, err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) > 0 {
		t.Fatalf("crash recovery reached the human inbox=%+v", items)
	}
}

// A lost recovery handoff names the dropped connection and unknown outcome without printing empty exit-code or evidence clauses.
func TestLostRecoveryHandoffHasNoEmptyFields(t *testing.T) {
	s, f, _, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_recovery' ORDER BY m.seq DESC LIMIT 1`, lead.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "supervisor connection dropped") || !strings.Contains(body, "process outcome is unknown") {
		t.Fatalf("lost handoff does not explain the lost connection: %q", body)
	}
	for _, bad := range []string{"exit code .", "Evidence: .", "(exit code )"} {
		if strings.Contains(body, bad) {
			t.Fatalf("lost handoff has an empty clause %q: %q", bad, body)
		}
	}
}

// An automatic continuation settles the open recovery item it supersedes, records why, tells the room once and wakes the manager.
func TestAutoContinuationResolvesOpenRecoveryItem(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	before, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(before) != 1 || before[0].ID == "" {
		t.Fatalf("manager recoveries before continuation=%+v %v", before, err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("routed recovery listed for people=%+v %v", items, err)
	}
	itemID := before[0].ID
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, interruptedExit); err != nil {
		t.Fatal(err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("resolved recovery still listed=%+v %v", items, err)
	}
	if after, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID); err != nil || len(after) != 0 {
		t.Fatalf("manager recoveries after continuation=%+v %v", after, err)
	}
	var state, resolvedBy string
	if err := s.db.QueryRow(`SELECT state,resolved_by FROM inbox_item WHERE id=?`, itemID).Scan(&state, &resolvedBy); err != nil || state != "resolved" || resolvedBy != "system (automatic continuation)" {
		t.Fatalf("item=%q by=%q err=%v", state, resolvedBy, err)
	}
	var source, reason string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.source'),json_extract(payload_json,'$.reason') FROM event WHERE kind='inbox_item_resolved' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&source, &reason); err != nil || source != "auto_continuation" || reason == "" {
		t.Fatalf("resolution event source=%q reason=%q err=%v", source, reason, err)
	}
	var notices int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE '%settled automatically%'`, f.room.ID).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("room settlement notices=%d err=%v", notices, err)
	}
	var leadNotes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='worker_recovery'`, lead.ID).Scan(&leadNotes); err != nil || leadNotes != 2 {
		t.Fatalf("manager recovery notes=%d err=%v", leadNotes, err)
	}
}
