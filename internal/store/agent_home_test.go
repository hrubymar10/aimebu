package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// A lead's home room is the project home room and a flow dispatcher's is its
// routing room; both are set when the agent is spawned. No later join adopts a
// room for them, and a worker keeps the first-non-DM-join rule.

func homeRoomOfAgent(t *testing.T, s *Store, agentID string) string {
	t.Helper()
	var home string
	if err := s.db.QueryRow(`SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, agentID).Scan(&home); err != nil {
		t.Fatal(err)
	}
	return home
}

func ownerSpawner(t *testing.T, s *Store, projectID string) string {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_home','homeowner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_home','owner')`, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=50,spawn_rate_per_min=50 WHERE project_id=?`, projectID); err != nil {
		t.Fatal(err)
	}
	return "usr_home"
}

func spawnAsOwner(s *Store, roomID, actorID, roleKey, key string) (AgentCard, error) {
	var card AgentCard
	err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		card, err = tx.SpawnAgent(SpawnInput{RoomID: roomID, ActorKind: "user", ActorID: actorID, MachineID: "mch_wake",
			Path: "/tmp/wake", RoleKey: roleKey, Tool: "fake", Variant: "test", Model: "test", Provider: "test", KeyHash: key})
		return err
	})
	return card, err
}

func insertDispatcherRole(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_disp','dispatcher','Dispatcher','dispatch','dispatcher')`); err != nil {
		t.Fatal(err)
	}
}

func insertRoutingRoom(t *testing.T, s *Store, projectID string) string {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at,team_flow_room_key)
		VALUES ('room_routing',?,0,'task','routing','owner','2026-01-01T00:00:00Z','routing')`, projectID); err != nil {
		t.Fatal(err)
	}
	return "room_routing"
}

func TestSpawnHomesDispatcherByKeyNotTitle(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	insertDispatcherRole(t, s)
	routing := insertRoutingRoom(t, s, project.ID)
	// The routing room is renamed, and a decoy task room takes the title the
	// flow room used to carry: the home resolves through the flow's stored
	// structural room key, never through the title.
	if _, err := s.db.Exec(`UPDATE room SET title='dispatch desk' WHERE id=?`, routing); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at)
		VALUES ('room_decoy',?,0,'task','routing','owner','2026-01-01T00:00:00Z')`, project.ID); err != nil {
		t.Fatal(err)
	}
	actor := ownerSpawner(t, s, project.ID)
	disp, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-disp")
	if err != nil {
		t.Fatalf("spawn dispatcher into a task room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, disp.ID); got != routing {
		t.Fatalf("dispatcher homed in %q, want the renamed keyed routing room %q", got, routing)
	}
}

func TestSpawnHomesLeadToProjectHomeRoomAndLeavesWorkersAlone(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	home, err := s.CreateRoom(context.Background(), Room{ProjectID: project.ID, Kind: "home", Title: "home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	actor := ownerSpawner(t, s, project.ID)
	lead, err := spawnAsOwner(s, task.ID, actor, "lead", "k-lead")
	if err != nil {
		t.Fatalf("spawn lead into a task room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, lead.ID); got != home.ID {
		t.Fatalf("lead homed in %q, want the project home room %q", got, home.ID)
	}
	worker, err := spawnAsOwner(s, task.ID, actor, "worker", "k-worker")
	if err != nil {
		t.Fatalf("spawn worker into a task room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("worker homed in %q, want its task room %q", got, task.ID)
	}
}

func TestSpawnHomesDispatcherToRoutingRoom(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	insertDispatcherRole(t, s)
	routing := insertRoutingRoom(t, s, project.ID)
	actor := ownerSpawner(t, s, project.ID)
	disp, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-disp")
	if err != nil {
		t.Fatalf("spawn dispatcher into a task room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, disp.ID); got != routing {
		t.Fatalf("dispatcher homed in %q, want the routing room %q", got, routing)
	}
	// A routing room holds only its own dispatcher: a second dispatcher cannot
	// be seated in the first one's room, and a spawn without a free routing
	// room leaves the home empty rather than sharing.
	if _, err := spawnAsOwner(s, routing, actor, "dispatcher", "k-disp2"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("spawn second dispatcher into occupied routing = %v, want forbidden", err)
	}
	disp2, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-disp2")
	if err != nil {
		t.Fatalf("spawn dispatcher into task without free routing: %v", err)
	}
	if got := homeRoomOfAgent(t, s, disp2.ID); got != "" {
		t.Fatalf("second dispatcher homed in %q, want no shared routing room", got)
	}
	var member int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, routing, disp2.ID).Scan(&member); err != nil {
		t.Fatal(err)
	}
	if member != 0 {
		t.Fatalf("second dispatcher is a member of the first dispatcher's routing room")
	}
}

func TestSpawnLeavesCoordinatorHomeEmptyWithoutTargetRoom(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	insertDispatcherRole(t, s)
	actor := ownerSpawner(t, s, project.ID)
	lead, err := spawnAsOwner(s, task.ID, actor, "lead", "k-lead")
	if err != nil {
		t.Fatalf("spawn lead: %v", err)
	}
	disp, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-disp")
	if err != nil {
		t.Fatalf("spawn dispatcher: %v", err)
	}
	// The project has no home room and no routing room, so neither agent gets a
	// home; in particular the task room they were spawned into is not one.
	if got := homeRoomOfAgent(t, s, lead.ID); got != "" {
		t.Fatalf("lead homed in %q without a home room, want no home", got)
	}
	if got := homeRoomOfAgent(t, s, disp.ID); got != "" {
		t.Fatalf("dispatcher homed in %q without a routing room, want no home", got)
	}
}

// A role change only replaces the role: the promoted dispatcher keeps its task-room home until it is seated in the flow's routing room
// (by a flow apply or an explicit seat through AddMember), and the seat then moves the home. Without a seat the lead_home_room guard in
// close_room keeps the task-room home from being closed under the coordinator.
func TestRoleChangeKeepsHomeUntilSeated(t *testing.T) {
	t.Parallel()
	s, project, task, worker, lead := wakeFixture(t)
	insertDispatcherRole(t, s)
	var rev int64
	readRev := func() {
		t.Helper()
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, worker.ID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
	}
	role := func(roleKey string) error {
		return s.Tx(context.Background(), func(tx *Tx) error {
			_, err := tx.SetAgentRoleAsTool(worker.ID, lead.ID, roleKey, rev)
			return err
		})
	}
	readRev()
	// No routing room yet: the promotion succeeds and leaves the task-room home as it is.
	if err := role("dispatcher"); err != nil {
		t.Fatalf("role change to dispatcher without a routing room: %v", err)
	}
	var roleID string
	if err := s.db.QueryRow(`SELECT role_id FROM agent WHERE id=?`, worker.ID).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	if roleID != "role_disp" {
		t.Fatalf("promotion left role %q, want role_disp", roleID)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("promoted dispatcher homed in %q, want the task room %q it keeps until seated", got, task.ID)
	}
	// Demote back: the worker keeps the task-room home.
	readRev()
	if err := role("worker"); err != nil {
		t.Fatalf("demote to worker: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("demoted worker homed in %q, want the task room %q", got, task.ID)
	}
	// With the flow's keyed routing room present, a promotion still moves nothing on its own.
	routing := insertRoutingRoom(t, s, project.ID)
	if _, err := s.db.Exec(`UPDATE agent SET role_id='role_worker',desired_rev=desired_rev+1 WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	readRev()
	if err := role("dispatcher"); err != nil {
		t.Fatalf("role change to dispatcher with a routing room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("promoted dispatcher homed in %q before any seat, want the task room %q", got, task.ID)
	}
	// The seat moves the home and makes the dispatcher controllable (home AND membership).
	if err := s.AddMember(context.Background(), routing, "agent", worker.ID); err != nil {
		t.Fatalf("seat the dispatcher in the routing room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != routing {
		t.Fatalf("seated dispatcher homed in %q, want the keyed routing room %q", got, routing)
	}
	var seated int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, routing, worker.ID).Scan(&seated); err != nil {
		t.Fatal(err)
	}
	if seated != 1 {
		t.Fatalf("seated dispatcher membership count in the routing room = %d, want 1", seated)
	}
	var controllable int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent a WHERE a.id=? AND a.home_room_id=?
		AND EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=? AND m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL)`, worker.ID, routing, routing).Scan(&controllable); err != nil {
		t.Fatal(err)
	}
	if controllable != 1 {
		t.Fatalf("room bulk control would select the seated dispatcher %d times, want 1", controllable)
	}
}

// A stopped worker promoted to dispatcher and demoted back keeps its task-room home the whole way, so resume_agent still finds it: the
// role change never clears the home or the seat.
func TestStoppedWorkerPromoteDemoteResumable(t *testing.T) {
	t.Parallel()
	s, project, task, worker, lead := wakeFixture(t)
	insertDispatcherRole(t, s)
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	var rev int64
	readRev := func() {
		t.Helper()
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, worker.ID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
	}
	role := func(roleKey string) error {
		return s.Tx(context.Background(), func(tx *Tx) error {
			_, err := tx.SetAgentRoleAsTool(worker.ID, lead.ID, roleKey, rev)
			return err
		})
	}
	readRev()
	if err := role("dispatcher"); err != nil {
		t.Fatalf("promote the stopped worker to dispatcher: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("promoted dispatcher homed in %q, want the task room %q", got, task.ID)
	}
	readRev()
	if err := role("worker"); err != nil {
		t.Fatalf("demote back to worker: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("demoted worker homed in %q, want the task room %q", got, task.ID)
	}
	var roleID string
	if err := s.db.QueryRow(`SELECT role_id FROM agent WHERE id=?`, worker.ID).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	if roleID != "role_worker" {
		t.Fatalf("demotion left role %q, want role_worker", roleID)
	}
	var seated int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, task.ID, worker.ID).Scan(&seated); err != nil {
		t.Fatal(err)
	}
	if seated != 1 {
		t.Fatalf("worker membership count in its task room = %d, want 1", seated)
	}
	// The worker can still be resumed: its home room is intact and it is a member of it.
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		_, _, err := tx.ResumeAgentAsTool(worker.ID, lead.ID, "round trip")
		return err
	}); err != nil {
		t.Fatalf("resume the promoted and demoted worker: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("resumed worker homed in %q, want the task room %q", got, task.ID)
	}
	_ = project
}

// A dispatcher promoted and then demoted keeps whatever home it has; the seat, once made, moves the home to the routing room and the
// demotion does not undo it.
func TestRoleChangeDemoteKeepsAHome(t *testing.T) {
	t.Parallel()
	s, project, task, worker, lead := wakeFixture(t)
	insertDispatcherRole(t, s)
	routing := insertRoutingRoom(t, s, project.ID)
	var rev int64
	readRev := func() {
		t.Helper()
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, worker.ID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
	}
	role := func(roleKey string) error {
		return s.Tx(context.Background(), func(tx *Tx) error {
			_, err := tx.SetAgentRoleAsTool(worker.ID, lead.ID, roleKey, rev)
			return err
		})
	}
	readRev()
	if err := role("dispatcher"); err != nil {
		t.Fatalf("promote to dispatcher: %v", err)
	}
	// The promotion only changes the role: the home stays the task room until the seat.
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("promoted dispatcher homed in %q before any seat, want the task room %q", got, task.ID)
	}
	// The seat moves the home to the routing room (the seat rule).
	if err := s.AddMember(context.Background(), routing, "agent", worker.ID); err != nil {
		t.Fatalf("seat the dispatcher in the routing room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != routing {
		t.Fatalf("seated dispatcher homed in %q, want the keyed routing room %q", got, routing)
	}
	readRev()
	if err := role("worker"); err != nil {
		t.Fatalf("demote to worker: %v", err)
	}
	if got := homeRoomOfAgent(t, s, worker.ID); got != routing {
		t.Fatalf("demoted worker homed in %q, want the routing room %q it was homed in as dispatcher", got, routing)
	}
	var seated int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, routing, worker.ID).Scan(&seated); err != nil {
		t.Fatal(err)
	}
	if seated != 1 {
		t.Fatalf("demoted worker membership count in the routing room = %d, want 1", seated)
	}
}

// A flow apply can key an EXISTING ordinary room as the flow's routing room. A dispatcher already seated there keeps that seat, and the
// apply applies the seat rule for it: the keyed room becomes the dispatcher's home (the task-room home is overridden), so routing-room
// bulk control selects it.
func TestFlowApplyKeysExistingRoutingRoomAndHomesSeatedDispatcher(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "applyflow", Folder: "/tmp/applyflow"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "applyflow", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES
		('role_worker','worker','Worker','work','worker'),
		('role_disp','dispatcher','Dispatcher','dispatch','dispatcher')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_apply','host','hash',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_apply',?,'mch_apply','/tmp/applyflow')`, project.ID); err != nil {
		t.Fatal(err)
	}
	var disp Agent
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		disp, err = tx.CreateAgent(Agent{Slug: "applyone", ProjectID: project.ID, RoleID: "role_disp", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: "mch_apply", CheckoutID: "chk_apply", KeyHash: "hash", CreatedBy: "owner"})
		if err != nil {
			return err
		}
		return tx.AddMember(task.ID, "agent", disp.ID)
	}); err != nil {
		t.Fatal(err)
	}
	// The dispatcher is seated in the ordinary task room titled "routing" while it has no key.
	if err := s.Tx(ctx, func(tx *Tx) error {
		return tx.AddMember(task.ID, "agent", disp.ID)
	}); err != nil {
		t.Fatal(err)
	}
	var keylessHome string
	if err := s.db.QueryRow(`SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, disp.ID).Scan(&keylessHome); err != nil {
		t.Fatal(err)
	}
	if keylessHome != "" {
		t.Fatalf("dispatcher homed in %q while the room has no key, want no home", keylessHome)
	}
	// The flow apply keys the existing room as the routing room.
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	// The apply applies the seat rule to the existing active seat: the dispatcher's home becomes the keyed room.
	if err := s.Tx(ctx, func(tx *Tx) error {
		return tx.reseatExistingFlowRoomSeats(task.ID, project.ID)
	}); err != nil {
		t.Fatalf("reseat existing flow-room seats: %v", err)
	}
	if got := homeRoomOfAgent(t, s, disp.ID); got != task.ID {
		t.Fatalf("dispatcher homed in %q after the apply keyed the room, want the keyed routing room %q", got, task.ID)
	}
	var controllable int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent a WHERE a.id=? AND a.home_room_id=?
		AND EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=? AND m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL)`, disp.ID, task.ID, task.ID).Scan(&controllable); err != nil {
		t.Fatal(err)
	}
	if controllable != 1 {
		t.Fatalf("routing-room bulk control would select the dispatcher %d times, want 1", controllable)
	}
	_ = home
}

// A worker promoted to dispatcher that already holds an active seat in the keyed routing room applies the seat rule through the role
// change itself: the routing room becomes its home (never overriding another flow room).
func TestRoleChangeAppliesSeatRuleToExistingRoutingSeat(t *testing.T) {
	t.Parallel()
	s, project, task, worker, lead := wakeFixture(t)
	insertDispatcherRole(t, s)
	routing := insertRoutingRoom(t, s, project.ID)
	var rev int64
	readRev := func() {
		t.Helper()
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, worker.ID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
	}
	role := func(roleKey string) error {
		return s.Tx(context.Background(), func(tx *Tx) error {
			_, err := tx.SetAgentRoleAsTool(worker.ID, lead.ID, roleKey, rev)
			return err
		})
	}
	readRev()
	// The worker already holds a legacy seat in the keyed routing room (a
	// direct AddMember is refused to non-dispatchers under track ownership).
	if _, err := s.db.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,?,?,?)`, routing, "agent", worker.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	// A worker's first non-DM join adopts the task room as home; the seat itself does not (it is not yet a dispatcher).
	if got := homeRoomOfAgent(t, s, worker.ID); got != task.ID {
		t.Fatalf("worker homed in %q, want the task room %q", got, task.ID)
	}
	if err := role("dispatcher"); err != nil {
		t.Fatalf("promote to dispatcher: %v", err)
	}
	// The promotion applies the seat rule to the existing routing seat: the home moves off the task room.
	if got := homeRoomOfAgent(t, s, worker.ID); got != routing {
		t.Fatalf("promoted dispatcher with a routing seat homed in %q, want the keyed routing room %q", got, routing)
	}
}

// A STOPPED dispatcher is not re-homed by the seat rule, whichever path runs it: a flow apply's auto-join can reach a stopped agent
// (joinLeadsToRoom selects non-revoked agents including stopped ones), and re-homing it into the open routing room would hold its name
// again and give it a home that cannot be closed. A live dispatcher in the same position is re-homed.
// A STOPPED dispatcher is not re-homed by the seat rule, whichever path runs it: a flow apply's auto-join can reach a stopped agent
// (joinLeadsToRoom selects non-revoked agents, stopped ones included), and re-homing it into the open routing room would hold its name
// again and give it a home that cannot be closed. The eligibility lives inside Tx.setFlowRoomHome, so every path gets it. A live
// dispatcher in the same position is re-homed.
func TestSeatRuleSkipsStoppedDispatcher(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "seatstop", Folder: "/tmp/seatstop"})
	if err != nil {
		t.Fatal(err)
	}
	closedTask, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "closed task", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed',closed_at=? WHERE id=?`, timestamp(), closedTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES
		('role_worker','worker','Worker','work','worker'),
		('role_disp','dispatcher','Dispatcher','dispatch','dispatcher')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_seat','host','hash',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_seat',?,'mch_seat','/tmp/seatstop')`, project.ID); err != nil {
		t.Fatal(err)
	}
	makeDispatcher := func(slug string) (Agent, error) {
		var agent Agent
		err := s.Tx(ctx, func(tx *Tx) error {
			var err error
			agent, err = tx.CreateAgent(Agent{Slug: slug, ProjectID: project.ID, RoleID: "role_disp", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: "mch_seat", CheckoutID: "chk_seat", KeyHash: "hash", CreatedBy: "owner"})
			if err != nil {
				return err
			}
			return tx.AddMember(closedTask.ID, "agent", agent.ID)
		})
		return agent, err
	}
	stopped, err := makeDispatcher("seatstop")
	if err != nil {
		t.Fatal(err)
	}
	live, err := makeDispatcher("seatlive")
	if err != nil {
		t.Fatal(err)
	}
	// The pre-upgrade state both dispatchers are in: homed in the task room they were spawned into (now closed).
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id IN (?,?)`, closedTask.ID, stopped.ID, live.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, stopped.ID); err != nil {
		t.Fatal(err)
	}
	// The routing room exists and is open; a flow apply keys it and its auto-join seats both dispatchers in it.
	routing, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "routing", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing' WHERE id=?`, routing.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,?,?,?),(?,?,?,?)`,
		routing.ID, "agent", stopped.ID, timestamp(), routing.ID, "agent", live.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		return tx.reseatExistingFlowRoomSeats(routing.ID, project.ID)
	}); err != nil {
		t.Fatal(err)
	}
	// The live dispatcher is re-homed into the keyed routing room by the seat rule.
	if got := homeRoomOfAgent(t, s, live.ID); got != routing.ID {
		t.Fatalf("live dispatcher homed in %q, want the keyed routing room %q", got, routing.ID)
	}
	// The stopped dispatcher keeps its closed-task-room home: the seat rule skips stopped agents.
	if got := homeRoomOfAgent(t, s, stopped.ID); got != closedTask.ID {
		t.Fatalf("stopped dispatcher homed in %q, want the closed task room %q it held when stopped", got, closedTask.ID)
	}
}
func TestJoinPathsDoNotHomeCoordinatorToTaskRoom(t *testing.T) {
	t.Parallel()
	s, project, task, _, lead := wakeFixture(t)
	ctx := context.Background()
	// The fixture lead joined its task room: a task room is not the lead's flow room, so the seat rule leaves the lead without a home
	// (the project has no home room here).
	if got := homeRoomOfAgent(t, s, lead.ID); got != "" {
		t.Fatalf("fixture lead homed in %q, want no home", got)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.CreateTaskRoomAsTool(lead.ID, project.ID, task.ID, "made by the lead", "")
		return err
	}); err != nil {
		t.Fatalf("create task room as the lead: %v", err)
	}
	if got := homeRoomOfAgent(t, s, lead.ID); got != "" {
		t.Fatalf("the lead adopted the room it created as home: %q", got)
	}
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	// Creating the home room seats the lead in it (the automatic lead join), and the seat rule makes it the lead's home.
	if got := homeRoomOfAgent(t, s, lead.ID); got != home.ID {
		t.Fatalf("lead homed in %q after the home-room seat, want %q", got, home.ID)
	}
	child, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: home.ID, Kind: "task", Title: "shared", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		joined, err := tx.sharedTaskRoomAccess(project.ID, child.ID, lead.ID, true)
		if err != nil {
			return err
		}
		if !joined {
			return fmt.Errorf("sharedTaskRoomAccess refused the lead")
		}
		return nil
	}); err != nil {
		t.Fatalf("shared task room access: %v", err)
	}
	// A task room is never the lead's flow room: the seat in the shared child does not move the home off the home room.
	if got := homeRoomOfAgent(t, s, lead.ID); got != home.ID {
		t.Fatalf("the lead's home moved to %q, want the home room %q", got, home.ID)
	}
}

// The promoted dispatcher is seated in the routing room together with its home: room bulk control selects by home AND active
// membership, so a home without the seat would leave the dispatcher uncontrollable until it joined by hand.
func TestSpawnSeatsDispatcherInTheRoutingRoom(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	insertDispatcherRole(t, s)
	routing := insertRoutingRoom(t, s, project.ID)
	// The routing room restricts the dispatcher out: no auto-join happens anywhere in the spawn path.
	if _, err := s.db.Exec(`UPDATE room SET restricted=1 WHERE id=?`, routing); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='custom' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	actor := ownerSpawner(t, s, project.ID)
	disp, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-disp-seat")
	if err != nil {
		t.Fatalf("spawn dispatcher into a task room: %v", err)
	}
	if got := homeRoomOfAgent(t, s, disp.ID); got != routing {
		t.Fatalf("dispatcher homed in %q, want the keyed routing room %q", got, routing)
	}
	var seated int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, routing, disp.ID).Scan(&seated); err != nil {
		t.Fatal(err)
	}
	if seated != 1 {
		t.Fatalf("spawned dispatcher membership count in the routing room = %d, want 1", seated)
	}
	// Room close selects the dispatcher: the home+membership rule (roomHomeAgents).
	var closable int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent a WHERE a.home_room_id=? AND a.revoked_at IS NULL AND a.desired<>'stopped'
		AND EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=? AND m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL)`, routing, routing).Scan(&closable); err != nil {
		t.Fatal(err)
	}
	if closable != 1 {
		t.Fatalf("room close would select the spawned dispatcher %d times, want 1", closable)
	}
}

// Migration 160 applies the seat rule to existing seats: a live coordinator actively seated in its role's flow room takes that room as
// its home (overriding a task-room home or none, never another flow room); stopped and revoked coordinators are skipped, a seat a person
// removed (left_at set) is not restored, a worker's home never moves, and a rerun changes nothing.
func TestMigrationHomesExistingFlowRoomSeats(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "home-seats.sqlite"), 159)
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p_seats','seats','/tmp/seats','2026-01-01T00:00:00Z')`,
		`INSERT INTO settings_project(project_id) VALUES ('p_seats')`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('m_seats','host','hash',1,1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c_seats','p_seats','m_seats','/tmp/seats')`,
		`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES
			('r_seats_home','p_seats',0,'home','seats','owner','2026-01-01T00:00:00Z'),
			('r_seats_task','p_seats',1,'task','task','owner','2026-01-01T00:00:00Z'),
			('r_seats_routing','p_seats',1,'task','routing','owner','2026-01-01T00:00:00Z')`,
		`UPDATE room SET team_flow_room_key='routing' WHERE id='r_seats_routing'`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired,revoked_at) VALUES
			('a_lead_seated','seatedlead','p_seats','role_leader_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active',NULL),
			('a_lead_null','nulllead','p_seats','role_leader_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z',NULL,'active',NULL),
			('a_lead_noseat','noseatlead','p_seats','role_leader_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active',NULL),
			('a_lead_flowhome','flowhomelead','p_seats','role_leader_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_home','active',NULL),
			('a_disp_seated','seateddisp','p_seats','role_dispatcher_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active',NULL),
			('a_disp_homeroom','homedisp','p_seats','role_dispatcher_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_home','active',NULL),
			('a_disp_unseated','unseateddisp','p_seats','role_dispatcher_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active',NULL),
			('a_disp_removed','removedseat','p_seats','role_dispatcher_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active',NULL),
			('a_stopped_lead','stoppedlead','p_seats','role_leader_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','stopped',NULL),
			('a_revoked_lead','revokedlead','p_seats','role_leader_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active','2026-01-02T00:00:00Z'),
			('a_worker','oneworker','p_seats','role_worker_default','fake','test','test','fake','m_seats','c_seats','hash','owner','2026-01-01T00:00:00Z','r_seats_task','active',NULL)`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES
			('r_seats_home','agent','a_lead_seated','2026-01-01T00:00:00Z'),
			('r_seats_home','agent','a_lead_null','2026-01-01T00:00:00Z'),
			('r_seats_home','agent','a_lead_flowhome','2026-01-01T00:00:00Z'),
			('r_seats_home','agent','a_stopped_lead','2026-01-01T00:00:00Z'),
			('r_seats_home','agent','a_revoked_lead','2026-01-01T00:00:00Z'),
			('r_seats_routing','agent','a_disp_seated','2026-01-01T00:00:00Z'),
			('r_seats_routing','agent','a_disp_homeroom','2026-01-01T00:00:00Z'),
			('r_seats_task','agent','a_worker','2026-01-01T00:00:00Z')`,
		// A seat a person removed (left_at set) is not a seat the migration may restore.
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at,left_at) VALUES
			('r_seats_routing','agent','a_disp_removed','2026-01-01T00:00:00Z','2026-01-03T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"a_lead_seated":   "r_seats_home",
		"a_lead_null":     "r_seats_home",
		"a_lead_noseat":   "r_seats_task",
		"a_lead_flowhome": "r_seats_home",
		"a_disp_seated":   "r_seats_routing",
		"a_disp_homeroom": "r_seats_home",
		"a_disp_unseated": "r_seats_task",
		"a_disp_removed":  "r_seats_task",
		"a_stopped_lead":  "r_seats_task",
		"a_revoked_lead":  "r_seats_task",
		"a_worker":        "r_seats_task",
	}
	assertHomes := func(stage string) {
		t.Helper()
		for agent, home := range want {
			var got string
			if err := db.QueryRow(`SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, agent).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != home {
				t.Fatalf("%s: %s homed in %q, want %q", stage, agent, got, home)
			}
		}
	}
	assertHomes("after the migration")
	// Running the same statements again changes nothing.
	for _, migration := range migrations {
		if migration.version == 160 {
			if _, err := db.Exec(migration.sql); err != nil {
				t.Fatalf("migration 160 again: %v", err)
			}
		}
	}
	assertHomes("after a second run")
}

// Migration 160 applies the seat rule to existing seats. The seat-rule fixture
// (TestMigrationHomesExistingFlowRoomSeats) covers the rule itself: this test
// covers the leader-side spawn shape of an upgrade, where a lead and a
// dispatcher ended up homed in the task room they were spawned into and a
// second dispatcher's home came from the spawn-time routing seat (its title
// renamed, with a decoy task room titled "routing" that must never resolve).
// Migration 160 applies the seat rule to existing seats. The seat-rule fixture
// (TestMigrationHomesExistingFlowRoomSeats) covers the rule itself: this test
// covers the upgrade shape of an earlier release, where a lead and a dispatcher
// were homed in the task room they were spawned into, and asserts only what the
// seat rule may change there: a seated coordinator moves, a worker never does,
// and a second dispatcher's home already on the keyed routing room (title
// renamed, decoy task room titled "routing") stays and is never picked by
// title.
func TestMigrationMovesCoordinatorHomesOutOfTaskRooms(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "home.sqlite"), 159)
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p_flow','flow','/tmp/flow','2026-01-01T00:00:00Z'),
			('p_bare','bare','/tmp/bare','2026-01-01T00:00:00Z')`,
		`INSERT INTO settings_project(project_id) VALUES ('p_flow'),('p_bare')`,
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('m_home','host','hash',1,1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c_flow','p_flow','m_home','/tmp/flow'),
			('c_bare','p_bare','m_home','/tmp/bare')`,
		`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES
			('r_flow_home','p_flow',0,'home','flow','owner','2026-01-01T00:00:00Z'),
			('r_flow_task','p_flow',1,'task','task','owner','2026-01-01T00:00:00Z'),
			('r_flow_routing','p_flow',1,'task','dispatch desk','owner','2026-01-01T00:00:00Z'),
			('r_decoy','p_flow',1,'task','routing','owner','2026-01-01T00:00:00Z'),
			('r_bare_task','p_bare',0,'task','task','owner','2026-01-01T00:00:00Z')`,
		`UPDATE room SET team_flow_room_key='routing' WHERE id='r_flow_routing'`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id) VALUES
			('a_lead','lead','p_flow','role_leader_default','fake','test','test','fake','m_home','c_flow','hash','owner','2026-01-01T00:00:00Z','r_flow_task'),
			('a_lead_nohome','lead2','p_flow','role_leader_default','fake','test','test','fake','m_home','c_flow','hash','owner','2026-01-01T00:00:00Z',NULL),
			('a_disp','dispatch','p_flow','role_dispatcher_default','fake','test','test','fake','m_home','c_flow','hash','owner','2026-01-01T00:00:00Z','r_flow_task'),
			('a_worker','one','p_flow','role_worker_default','fake','test','test','fake','m_home','c_flow','hash','owner','2026-01-01T00:00:00Z','r_flow_task'),
			('a_bare_lead','barelead','p_bare','role_leader_default','fake','test','test','fake','m_home','c_bare','hash','owner','2026-01-01T00:00:00Z','r_bare_task')`,
		// The lead is seated in the home room, the dispatcher in the keyed routing room (renamed, with the decoy present).
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES
			('r_flow_home','agent','a_lead','2026-01-01T00:00:00Z'),
			('r_flow_routing','agent','a_disp','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	assertHomes := func(stage string, want map[string]string) {
		t.Helper()
		for agent, home := range want {
			var got string
			if err := db.QueryRow(`SELECT COALESCE(home_room_id,'') FROM agent WHERE id=?`, agent).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != home {
				t.Fatalf("%s: %s homed in %q, want %q", stage, agent, got, home)
			}
		}
	}
	// a_lead sits in the home room: the seat rule homes it there. a_disp sits
	// in the keyed routing room: the seat rule homes it there. a_lead_nohome
	// has no seat, so its NULL home stays NULL (a NULL home is no longer filled
	// by the migration; the rule homes a coordinator when it is seated).
	assertHomes("after the migration", map[string]string{
		"a_lead":        "r_flow_home",
		"a_lead_nohome": "",
		"a_disp":        "r_flow_routing",
		"a_worker":      "r_flow_task",
		"a_bare_lead":   "r_bare_task",
	})
	// Running the same statements again changes nothing.
	for _, migration := range migrations {
		if migration.version == 160 {
			if _, err := db.Exec(migration.sql); err != nil {
				t.Fatalf("migration 160 again: %v", err)
			}
		}
	}
	assertHomes("after a second run", map[string]string{
		"a_lead":        "r_flow_home",
		"a_lead_nohome": "",
		"a_disp":        "r_flow_routing",
		"a_worker":      "r_flow_task",
		"a_bare_lead":   "r_bare_task",
	})
}
