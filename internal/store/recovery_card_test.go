package store

import (
	"context"
	"testing"
	"time"
)

type recoveryCardFixture struct {
	s      *Store
	exec   executionFixture
	owner  string
	lead   Agent
	room   string
	worker string
}

func newRecoveryCardFixture(t *testing.T) recoveryCardFixture {
	t.Helper()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_cards','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_cards','owner')`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	lead, err := s.CreateAgent(ctx, Agent{Slug: "lead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "card-lead-key", CreatedBy: "usr_cards"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	return recoveryCardFixture{s: s, exec: f, owner: "usr_cards", lead: lead, room: f.room.ID, worker: f.agent.ID}
}

func (f recoveryCardFixture) item(t *testing.T, id, kind, createdAt, managerID string, people bool) {
	t.Helper()
	var due any
	var lead any
	if !people {
		due = "2099-01-01T00:00:00.000000000Z"
		lead = managerID
	}
	_, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,lead_due_at,recovery_lead_id,created_at)
		VALUES (?,?,?,?,'agent',?,?,?,?,?)`, id, f.exec.project.ID, f.room, f.worker, f.worker, kind, due, lead, createdAt)
	if err != nil {
		t.Fatal(err)
	}
}

func (f recoveryCardFixture) closeItem(t *testing.T, id, state string) {
	t.Helper()
	if _, err := f.s.db.Exec(`UPDATE inbox_item SET state=? WHERE id=?`, state, id); err != nil {
		t.Fatal(err)
	}
}

func (f recoveryCardFixture) card(t *testing.T, ctx context.Context) AgentCard {
	t.Helper()
	card, err := f.s.AgentCardByID(ctx, f.worker)
	if err != nil {
		t.Fatal(err)
	}
	return card
}

func (f recoveryCardFixture) checkCard(t *testing.T, ctx context.Context, state, inboxID, managerID, managerSlug string) {
	t.Helper()
	check := func(label string, card AgentCard) {
		t.Helper()
		if card.RecoveryState != state || card.RecoveryInboxID != inboxID || card.RecoveryManagerID != managerID || card.RecoveryManagerSlug != managerSlug {
			t.Fatalf("%s recovery=(%q,%q,%q,%q), want (%q,%q,%q,%q)", label, card.RecoveryState, card.RecoveryInboxID, card.RecoveryManagerID, card.RecoveryManagerSlug, state, inboxID, managerID, managerSlug)
		}
	}
	check("AgentCardByID", f.card(t, ctx))
	cards, err := f.s.AgentCardsForRoom(ctx, f.room)
	if err != nil {
		t.Fatal(err)
	}
	for _, card := range cards {
		if card.ID == f.worker {
			check("AgentCardsForRoom", card)
		}
	}
	states, err := f.s.AgentRoomStates(ctx, f.room, f.owner, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID == f.worker {
			check("AgentRoomStates", state.Card)
		}
	}
}

func healthFlag(flags []HealthFlag, code string) HealthFlag {
	for _, flag := range flags {
		if flag.Code == code {
			return flag
		}
	}
	return HealthFlag{}
}

func (f recoveryCardFixture) checkHealth(t *testing.T, ctx context.Context, code, owner, inboxID, managerID, managerSlug string) {
	t.Helper()
	check := func(label string, flags []HealthFlag) {
		t.Helper()
		flag := healthFlag(flags, code)
		if flag.Owner != owner || flag.InboxID != inboxID || flag.ManagerID != managerID || flag.ManagerSlug != managerSlug {
			t.Fatalf("%s %s=%+v, want owner=%q inbox=%q manager=%q/%q", label, code, flag, owner, inboxID, managerID, managerSlug)
		}
		if code == "recovery_orphaned" {
			if len(flags) != 1 {
				t.Fatalf("%s orphan health=%+v, want only recovery_orphaned", label, flags)
			}
		} else if flag.Code == "" {
			t.Fatalf("%s has no %s flag: %+v", label, code, flags)
		}
	}
	flags, err := f.s.AgentHealth(ctx, f.worker, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	check("AgentHealth", flags)
	all, err := f.s.HealthForUser(ctx, f.owner, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range all {
		if agent.ID == f.worker {
			check("HealthForUser", agent.Flags)
		}
	}
}

func TestRecoveryOwnershipTransitionsAndExactFocus(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	f.item(t, "inb_manager", "recovery", "2026-01-01T00:00:00.000000000Z", f.lead.ID, false)
	f.checkCard(t, ctx, "manager", "", f.lead.ID, "lead")
	f.checkHealth(t, ctx, "recovery_waiting", "manager", "", f.lead.ID, "lead")

	f.item(t, "inb_people_later", "recovery", "2026-01-03T00:00:00.000000000Z", "", true)
	f.checkCard(t, ctx, "people", "inb_people_later", "", "")
	f.checkHealth(t, ctx, "recovery_waiting", "people", "inb_people_later", "", "")

	f.item(t, "inb_people_earlier", "recovery", "2026-01-02T00:00:00.000000000Z", "", true)
	f.checkCard(t, ctx, "people", "inb_people_earlier", "", "")
	f.checkHealth(t, ctx, "recovery_waiting", "people", "inb_people_earlier", "", "")

	f.closeItem(t, "inb_people_earlier", "resolved")
	f.checkCard(t, ctx, "people", "inb_people_later", "", "")
	f.closeItem(t, "inb_people_later", "withdrawn")
	f.checkCard(t, ctx, "manager", "", f.lead.ID, "lead")

	if _, err := f.s.db.Exec(`UPDATE inbox_item SET lead_due_at=NULL WHERE id='inb_manager'`); err != nil {
		t.Fatal(err)
	}
	f.checkCard(t, ctx, "people", "inb_manager", "", "")
	f.checkHealth(t, ctx, "recovery_waiting", "people", "inb_manager", "", "")
}

func TestRecoveryOrphanStaysVisibleUntilRepaired(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	f.item(t, "inb_one", "recovery", "2026-01-01T00:00:00.000000000Z", f.lead.ID, false)
	f.closeItem(t, "inb_one", "resolved")
	f.checkCard(t, ctx, "orphaned", "", "", "")
	f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")

	if _, err := f.s.db.Exec(`UPDATE agent SET recovery_block=0 WHERE id=?`, f.worker); err != nil {
		t.Fatal(err)
	}
	card := f.card(t, ctx)
	if card.RecoveryState != "" || card.RecoveryInboxID != "" || card.RecoveryManagerID != "" || card.RecoveryManagerSlug != "" {
		t.Fatalf("repaired card still carries recovery=%+v", card)
	}
	flags, err := f.s.AgentHealth(ctx, f.worker, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(flags) != 0 {
		t.Fatalf("repaired health=%+v", flags)
	}
}

func TestHeldAnswerUsesSameOwnershipMetadata(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	f.item(t, "inb_held_manager", "delivery_failed", "2026-01-01T00:00:00.000000000Z", f.lead.ID, false)
	f.checkHealth(t, ctx, "held_answer", "manager", "", f.lead.ID, "lead")
	if _, err := f.s.db.Exec(`UPDATE inbox_item SET lead_due_at=NULL WHERE id='inb_held_manager'`); err != nil {
		t.Fatal(err)
	}
	f.checkHealth(t, ctx, "held_answer", "people", "inb_held_manager", "", "")
}
