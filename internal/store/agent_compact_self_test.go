package store

import (
	"context"
	"errors"
	"testing"
)

func selfCompactFixture(t *testing.T) (*Store, Project, Room, func(slug, role string) Agent) {
	t.Helper()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "selfcompact", Folder: "/tmp/selfcompact"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,'user','owner',?)`, room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_worker','worker','Worker','work','worker')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_dispatcher','dispatcher','Dispatcher','dispatch','dispatcher')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead) VALUES ('role_lead','lead','Lead','lead','lead',1)`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_selfcompact','host','hash',1,1)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_selfcompact',?,'mch_selfcompact','/tmp/selfcompact')`, project.ID); err != nil {
		t.Fatal(err)
	}
	makeAgent := func(slug, role string) Agent {
		agent, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: project.ID, RoleID: role, Tool: "claude", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_selfcompact", CheckoutID: "chk_selfcompact", KeyHash: "key", CreatedBy: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?, ?,0,'fresh_with_history',?)`, "ses_"+slug, agent.ID, timestamp()); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	return s, project, room, makeAgent
}

// TestSelfCompactAllowedForEveryActiveRole pins the self-target rule: any active agent may queue a compaction of its own
// session whatever its role, while the agent is in its turn, and the queued request rides the next turn's delivery.
func TestSelfCompactAllowedForEveryActiveRole(t *testing.T) {
	t.Parallel()
	s, _, room, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	worker := makeAgent("selfworker", "role_worker")
	dispatcher := makeAgent("selfdispatcher", "role_dispatcher")
	lead := makeAgent("selflead", "role_lead")
	for _, agent := range []Agent{worker, dispatcher, lead} {
		if _, err := s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		card, err := s.AgentCardByID(ctx, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.RequestAgentCompact(agent.ID, agent.ID, card.DesiredRev, true)
			return err
		}); err != nil {
			t.Fatalf("%s self compact: %v", agent.Slug, err)
		}
	}
	// An idle self target with a started native session is accepted through the ordinary session check too.
	idle := makeAgent("idleworker", "role_worker")
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, idle.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='self-compact-session',native_session_started_at=? WHERE agent_id=?`, timestamp(), idle.ID); err != nil {
		t.Fatal(err)
	}
	card, err := s.AgentCardByID(ctx, idle.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestAgentCompact(idle.ID, idle.ID, card.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatalf("idle self compact with a started session: %v", err)
	}
	// The queued request runs before the worker's next turn: the next delivery carries it.
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@" + idle.ID + " next part"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, idle.ID, "")
	if err != nil || !ready || delivery.CompactRequestID == "" {
		t.Fatalf("next turn: ready=%t compact=%q err=%v", ready, delivery.CompactRequestID, err)
	}
	if err := s.CancelPreparedDispatch(ctx, delivery.TurnID); err != nil {
		t.Fatal(err)
	}
}

// TestSelfCompactDoesNotOpenManagedTargets pins the refusal side: self-compact opens nothing else — another agent still
// cannot target a lead, an advisor or another agent's worker.
func TestSelfCompactDoesNotOpenManagedTargets(t *testing.T) {
	t.Parallel()
	s, _, _, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	worker := makeAgent("targetworker", "role_worker")
	lead := makeAgent("targetlead", "role_lead")
	other := makeAgent("otherworker", "role_worker")
	for _, actor := range []Agent{worker, other} {
		for _, target := range []Agent{lead, other, worker} {
			if target.ID == actor.ID {
				continue
			}
			card, err := s.AgentCardByID(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			err = s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.RequestAgentCompact(target.ID, actor.ID, card.DesiredRev, true)
				return err
			})
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s compacting %s: err=%v, want forbidden", actor.Slug, target.Slug, err)
			}
		}
	}
	var queued int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_context_compact`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued=%d err=%v", queued, err)
	}
}

func TestSelfCompactStaleRevAndDuplicateStillRefused(t *testing.T) {
	t.Parallel()
	s, _, _, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	worker := makeAgent("staleworker", "role_worker")
	if _, err := s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestAgentCompact(worker.ID, worker.ID, 12345, true)
		return err
	}); !errors.Is(err, ErrStaleRev) {
		t.Fatalf("stale rev: err=%v, want stale rev", err)
	}
	card, err := s.AgentCardByID(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestAgentCompact(worker.ID, worker.ID, card.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestAgentCompact(worker.ID, worker.ID, card.DesiredRev, true)
		return err
	}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("duplicate: err=%v, want invalid transition", err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_context_compact WHERE agent_id=?`, worker.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("queued=%d err=%v", count, err)
	}
}
