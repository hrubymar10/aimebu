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
	// The seed turn is pending only to satisfy the turn row; a pending normal root turn is now a recovery hold, so mark it exited for
	// tests that start from a true orphan.
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, f.turn.ID); err != nil {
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

func (f recoveryCardFixture) activeTurn(t *testing.T, id, mode, exec string) {
	t.Helper()
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, f.exec.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,parent_turn_id,attempt,mode,exec)
		VALUES (?,?,'ses_test',0,?,?,2,?,?)`, id, f.worker, f.room, f.exec.turn.ID, mode, exec); err != nil {
		t.Fatal(err)
	}
}

func (f recoveryCardFixture) rootTurn(t *testing.T, id, mode, exec string) {
	t.Helper()
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, f.exec.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec)
		VALUES (?,?,'ses_test',0,?,2,?,?)`, id, f.worker, f.room, mode, exec); err != nil {
		t.Fatal(err)
	}
}

func (f recoveryCardFixture) checkNoHealthFlag(t *testing.T, ctx context.Context, code string) {
	t.Helper()
	check := func(label string, flags []HealthFlag) {
		t.Helper()
		if flag := healthFlag(flags, code); flag.Code != "" {
			t.Fatalf("%s carries %s: %+v", label, code, flags)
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
	states, err := f.s.AgentRoomStates(ctx, f.room, f.owner, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID == f.worker {
			check("AgentRoomStates", state.Flags)
		}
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

func (f recoveryCardFixture) checkCardMatchesOracle(t *testing.T, ctx context.Context, state, inboxID, managerID, managerSlug string) {
	t.Helper()
	oracle := AgentCard{ID: f.worker, RecoveryBlock: true}
	ref, found, held, err := scanRecoveryCardState(f.s.readDB.QueryRowContext(ctx, recoveryCardStateQuery(), f.worker).Scan)
	if err != nil {
		t.Fatal(err)
	}
	applyRecoveryRef(&oracle, ref, found, held)
	if oracle.RecoveryState != state || oracle.RecoveryInboxID != inboxID || oracle.RecoveryManagerID != managerID || oracle.RecoveryManagerSlug != managerSlug {
		t.Fatalf("recovery oracle=(%q,%q,%q,%q), want (%q,%q,%q,%q)", oracle.RecoveryState, oracle.RecoveryInboxID, oracle.RecoveryManagerID, oracle.RecoveryManagerSlug, state, inboxID, managerID, managerSlug)
	}
	check := func(label string, card AgentCard) {
		t.Helper()
		if card.RecoveryState != oracle.RecoveryState || card.RecoveryInboxID != oracle.RecoveryInboxID || card.RecoveryManagerID != oracle.RecoveryManagerID || card.RecoveryManagerSlug != oracle.RecoveryManagerSlug {
			t.Fatalf("%s recovery=(%q,%q,%q,%q), oracle=(%q,%q,%q,%q)", label, card.RecoveryState, card.RecoveryInboxID, card.RecoveryManagerID, card.RecoveryManagerSlug, oracle.RecoveryState, oracle.RecoveryInboxID, oracle.RecoveryManagerID, oracle.RecoveryManagerSlug)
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
	states, err := f.s.AgentRoomStates(ctx, f.room, f.owner, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID == f.worker {
			check("AgentRoomStates", state.Flags)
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

func TestRecoveryBlockWithDeliveryFailedItemKeepsOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		manager   bool
		state     string
		inboxID   string
		owner     string
		wantOwner string
		managerID string
	}{
		{name: "people", state: "people", inboxID: "inb_held_people", owner: "people"},
		{name: "manager", manager: true, state: "manager", owner: "manager", managerID: "lead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecoveryCardFixture(t)
			ctx := context.Background()
			id := "inb_held_" + tc.name
			managerID, managerSlug := "", ""
			people := !tc.manager
			if tc.manager {
				managerID, managerSlug = f.lead.ID, "lead"
			}
			f.item(t, id, "delivery_failed", "2026-01-01T00:00:00.000000000Z", managerID, people)
			f.checkCard(t, ctx, tc.state, func() string {
				if people {
					return id
				}
				return ""
			}(), managerID, managerSlug)
			f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
			f.checkHealth(t, ctx, "held_answer", tc.owner, func() string {
				if people {
					return id
				}
				return ""
			}(), managerID, managerSlug)

			f.closeItem(t, id, "resolved")
			f.checkCard(t, ctx, "orphaned", "", "", "")
			f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")
		})
	}
}

func TestRecoveryBlockWithLiveDiagnosticOrContinuationIsHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mode string
		exec string
		root bool
	}{
		{name: "pending diagnostic", mode: "diagnostic", exec: "pending"},
		{name: "running diagnostic", mode: "diagnostic", exec: "running"},
		{name: "pending continuation", mode: "normal", exec: "pending"},
		{name: "running continuation", mode: "normal", exec: "running"},
		{name: "pending root normal", mode: "normal", exec: "pending", root: true},
		{name: "running root normal", mode: "normal", exec: "running", root: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecoveryCardFixture(t)
			ctx := context.Background()
			if tc.root {
				f.rootTurn(t, "trn_hold", tc.mode, tc.exec)
			} else {
				f.activeTurn(t, "trn_hold", tc.mode, tc.exec)
			}
			f.checkCard(t, ctx, "", "", "", "")
			f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
		})
	}
}

func TestRecoveryBlockTransitionsFromHoldToRecoveryItem(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	f.activeTurn(t, "trn_hold_diag", "diagnostic", "pending")
	f.checkCard(t, ctx, "", "", "", "")
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")

	f.item(t, "inb_recovery_people", "recovery", "2026-01-02T00:00:00.000000000Z", "", true)
	f.checkCard(t, ctx, "people", "inb_recovery_people", "", "")
	f.checkHealth(t, ctx, "recovery_waiting", "people", "inb_recovery_people", "", "")

	f.closeItem(t, "inb_recovery_people", "resolved")
	f.checkCard(t, ctx, "", "", "", "")
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")

	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited' WHERE id='trn_hold_diag'`); err != nil {
		t.Fatal(err)
	}
	f.checkCard(t, ctx, "orphaned", "", "", "")
	f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")
}

func TestRecoveryProviderLimitHoldIsNotOrphaned(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	insertProviderLimitHold(t, f.s, f.exec.turn.ID, f.worker)
	f.checkCard(t, ctx, "", "", "", "")
	f.checkHealth(t, ctx, "out_of_quota", "", "", "", "")
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
}

func TestRecoveryOwnershipDerivesFromRecoveryAndDeliveryFailedItems(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	f.item(t, "inb_recovery_manager", "recovery", "2026-01-01T00:00:00.000000000Z", f.lead.ID, false)
	f.checkCard(t, ctx, "manager", "", f.lead.ID, "lead")
	f.checkHealth(t, ctx, "recovery_waiting", "manager", "", f.lead.ID, "lead")

	f.item(t, "inb_held_people_later", "delivery_failed", "2026-01-03T00:00:00.000000000Z", "", true)
	f.checkCard(t, ctx, "people", "inb_held_people_later", "", "")
	f.checkHealth(t, ctx, "held_answer", "people", "inb_held_people_later", "", "")

	f.item(t, "inb_recovery_people_earlier", "recovery", "2026-01-02T00:00:00.000000000Z", "", true)
	f.checkCard(t, ctx, "people", "inb_recovery_people_earlier", "", "")

	f.item(t, "inb_held_manager_earlier", "delivery_failed", "2026-01-01T06:00:00.000000000Z", f.lead.ID, false)
	f.closeItem(t, "inb_held_people_later", "resolved")
	f.closeItem(t, "inb_recovery_people_earlier", "resolved")
	f.checkCard(t, ctx, "manager", "", f.lead.ID, "lead")

	f.item(t, "inb_held_manager_earliest", "delivery_failed", "2026-01-01T03:00:00.000000000Z", f.lead.ID, false)
	f.checkCard(t, ctx, "manager", "", f.lead.ID, "lead")
	f.closeItem(t, "inb_recovery_manager", "resolved")
	f.closeItem(t, "inb_held_manager_earlier", "resolved")

	all, err := f.s.HealthForUser(ctx, f.owner, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range all {
		if agent.ID == f.worker {
			held := healthFlag(agent.Flags, "held_answer")
			if held.Owner != "manager" || held.ManagerID != f.lead.ID {
				t.Fatalf("remaining held_answer=%+v, want manager %s", held, f.lead.ID)
			}
			if flag := healthFlag(agent.Flags, "recovery_waiting"); flag.Code != "" {
				t.Fatalf("closed recovery still reported: %+v", agent.Flags)
			}
		}
	}
	f.checkCard(t, ctx, "manager", "", f.lead.ID, "lead")
}

func TestRecoveryRoomMatchesSingleCardOracle(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	other, err := f.s.CreateAgent(ctx, Agent{Slug: "other-lead", ProjectID: f.exec.project.ID, RoleID: "role_leader_default", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "card-other-lead-key", CreatedBy: f.owner})
	if err != nil {
		t.Fatal(err)
	}
	type itemSpec struct {
		id, kind, createdAt, managerID, closeState string
		people                                     bool
	}
	cases := []struct {
		name                                   string
		items                                  []itemSpec
		state, inboxID, managerID, managerSlug string
	}{
		{name: "neither kind", state: "orphaned"},
		{
			name:  "delivery failed alone",
			items: []itemSpec{{id: "inb_held_alone", kind: "delivery_failed", createdAt: "2026-01-02T00:00:00.000000000Z", people: true}},
			state: "people", inboxID: "inb_held_alone",
		},
		{
			name:  "recovery alone",
			items: []itemSpec{{id: "inb_recovery_alone", kind: "recovery", createdAt: "2026-01-02T00:00:00.000000000Z", managerID: f.lead.ID}},
			state: "manager", managerID: f.lead.ID, managerSlug: "lead",
		},
		{
			name: "multiple candidates per kind",
			items: []itemSpec{
				{id: "inb_rec_late", kind: "recovery", createdAt: "2026-01-05T00:00:00.000000000Z", people: true},
				{id: "inb_df_late", kind: "delivery_failed", createdAt: "2026-01-06T00:00:00.000000000Z", people: true},
				{id: "inb_df_early", kind: "delivery_failed", createdAt: "2026-01-02T00:00:00.000000000Z", people: true},
				{id: "inb_rec_early", kind: "recovery", createdAt: "2026-01-01T00:00:00.000000000Z", people: true},
			},
			state: "people", inboxID: "inb_rec_early",
		},
		{
			name: "older manager delivery failed versus people recovery",
			items: []itemSpec{
				{id: "inb_older_manager_df", kind: "delivery_failed", createdAt: "2026-01-01T00:00:00.000000000Z", managerID: f.lead.ID},
				{id: "inb_newer_people_recovery", kind: "recovery", createdAt: "2026-01-05T00:00:00.000000000Z", people: true},
			},
			state: "people", inboxID: "inb_newer_people_recovery",
		},
		{
			name: "older manager recovery versus people delivery failed",
			items: []itemSpec{
				{id: "inb_older_manager_recovery", kind: "recovery", createdAt: "2026-01-01T00:00:00.000000000Z", managerID: f.lead.ID},
				{id: "inb_newer_people_df", kind: "delivery_failed", createdAt: "2026-01-05T00:00:00.000000000Z", people: true},
			},
			state: "people", inboxID: "inb_newer_people_df",
		},
		{
			name: "both manager owned",
			items: []itemSpec{
				{id: "inb_manager_recovery_late", kind: "recovery", createdAt: "2026-01-03T00:00:00.000000000Z", managerID: other.ID},
				{id: "inb_manager_delivery_failed_early", kind: "delivery_failed", createdAt: "2026-01-02T00:00:00.000000000Z", managerID: f.lead.ID},
			},
			state: "manager", managerID: f.lead.ID, managerSlug: "lead",
		},
		{
			name: "equal timestamps reversed ID order",
			items: []itemSpec{
				{id: "inb_tie_z", kind: "delivery_failed", createdAt: "2026-01-01T00:00:00.000000000Z", people: true},
				{id: "inb_tie_a", kind: "recovery", createdAt: "2026-01-01T00:00:00.000000000Z", people: true},
			},
			state: "people", inboxID: "inb_tie_a",
		},
		{
			name: "resolved and withdrawn distractors",
			items: []itemSpec{
				{id: "inb_open_manager", kind: "recovery", createdAt: "2026-01-03T00:00:00.000000000Z", managerID: f.lead.ID},
				{id: "inb_resolved_people", kind: "recovery", createdAt: "2026-01-01T00:00:00.000000000Z", people: true, closeState: "resolved"},
				{id: "inb_withdrawn_people", kind: "delivery_failed", createdAt: "2026-01-02T00:00:00.000000000Z", people: true, closeState: "withdrawn"},
			},
			state: "manager", managerID: f.lead.ID, managerSlug: "lead",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.s.db.Exec(`UPDATE inbox_item SET state='resolved' WHERE agent_id=?`, f.worker); err != nil {
				t.Fatal(err)
			}
			for _, item := range tc.items {
				f.item(t, item.id, item.kind, item.createdAt, item.managerID, item.people)
				if item.closeState != "" {
					f.closeItem(t, item.id, item.closeState)
				}
			}
			f.checkCardMatchesOracle(t, ctx, tc.state, tc.inboxID, tc.managerID, tc.managerSlug)
		})
	}
}

func TestRecoveryHoldTransitionsMatchSingleCard(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	f.checkCardMatchesOracle(t, ctx, "orphaned", "", "", "")
	f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")

	// A pending normal root turn with no parent is a hold too, not just diagnostic and continuation turns.
	f.rootTurn(t, "trn_hold_root_cycle", "normal", "pending")
	f.checkCardMatchesOracle(t, ctx, "", "", "", "")
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited' WHERE id='trn_hold_root_cycle'`); err != nil {
		t.Fatal(err)
	}
	f.checkCardMatchesOracle(t, ctx, "orphaned", "", "", "")
	f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")

	f.activeTurn(t, "trn_hold_item_cycle", "diagnostic", "pending")
	f.checkCardMatchesOracle(t, ctx, "", "", "", "")
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")

	f.item(t, "inb_hold_cycle", "recovery", "2026-01-02T00:00:00.000000000Z", "", true)
	f.checkCardMatchesOracle(t, ctx, "people", "inb_hold_cycle", "", "")
	f.checkHealth(t, ctx, "recovery_waiting", "people", "inb_hold_cycle", "", "")

	f.closeItem(t, "inb_hold_cycle", "resolved")
	f.checkCardMatchesOracle(t, ctx, "", "", "", "")
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")

	if _, err := f.s.db.Exec(`UPDATE turn SET exec='exited' WHERE id='trn_hold_item_cycle'`); err != nil {
		t.Fatal(err)
	}
	f.checkCardMatchesOracle(t, ctx, "orphaned", "", "", "")
	f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")
}

func TestRecoveryBlockWithLostTurnIsHeldUntilResolutionEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		event string
		held  bool
	}{
		{name: "unresolved", held: true},
		{name: "recovery_override", event: "recovery_override"},
		{name: "recovery_quiescent", event: "recovery_quiescent"},
		{name: "recovery_overlap_override", event: "recovery_overlap_override"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecoveryCardFixture(t)
			ctx := context.Background()
			if _, err := f.s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle)
				VALUES ('trn_lost_hold',?,'ses_test',0,?,2,'normal','lost','unknown','pending')`, f.worker, f.room); err != nil {
				t.Fatal(err)
			}
			if tc.event != "" {
				if err := f.s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.AppendEvent(Event{Kind: tc.event, ProjectID: f.exec.project.ID, RoomID: f.room, AgentID: f.worker, TurnID: "trn_lost_hold"})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.held {
				f.checkCardMatchesOracle(t, ctx, "", "", "", "")
				f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
			} else {
				f.checkCardMatchesOracle(t, ctx, "orphaned", "", "", "")
				f.checkHealth(t, ctx, "recovery_orphaned", "", "", "", "")
			}
		})
	}
}
