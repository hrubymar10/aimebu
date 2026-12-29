package store

import (
	"context"
	"strings"
	"testing"
)

// dispatcherFailoverLegacyCandidatesSQL is the candidate query the sweep ran
// before the availability pass and the flat ownership checks replaced it: the
// availability predicate and the ownership EXISTS arms in one statement whose
// outer loop is every agent. The tests pin the split's candidate set and plan
// shape against it, so a change to either side that changes the swept set or
// reintroduces a per-row ownership subquery fails there.
var dispatcherFailoverLegacyCandidatesSQL = `SELECT DISTINCT a.id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE r.role_key='dispatcher' AND ` + dispatcherUnavailableSQL + `
		AND (EXISTS(SELECT 1 FROM inbox_item i WHERE i.state='open' AND i.recovery_lead_id=a.id)
			OR EXISTS(SELECT 1 FROM dispatcher_round dr WHERE dr.dispatcher_id=a.id AND dr.superseded_at IS NULL AND dr.canceled_at IS NULL)
			OR (a.revoked_at IS NOT NULL AND (
				EXISTS(SELECT 1 FROM room ro WHERE ro.assigner_agent_id=a.id AND ro.kind='task'
					AND NOT ` + routingRoomKeySQL("ro.team_flow_room_key") + ` AND ro.lifecycle IN ('open','closing'))
				OR EXISTS(SELECT 1 FROM agent ag WHERE ag.assigner_agent_id=a.id AND ag.id<>a.id
					AND ag.revoked_at IS NULL AND ag.desired<>'stopped'))))
		ORDER BY a.id`

// sweepCandidateCheck runs both the legacy per-row candidate query and the
// split's availability pass plus flat ownership checks, and requires the same
// ids in the same order.
type sweepCandidateCheck struct {
	t         *testing.T
	s         *Store
	projectID string
	stages    int
}

func (c *sweepCandidateCheck) compare(stage string) {
	c.t.Helper()
	legacy, err := queryIDs(c.t, c.s, dispatcherFailoverLegacyCandidatesSQL)
	if err != nil {
		c.t.Fatalf("%s: legacy candidates: %v", stage, err)
	}
	split, err := c.s.dispatcherFailoverCandidates(context.Background())
	if err != nil {
		c.t.Fatalf("%s: split candidates: %v", stage, err)
	}
	if strings.Join(legacy, ",") != strings.Join(split, ",") {
		c.t.Fatalf("%s: split candidates %v != legacy candidates %v", stage, split, legacy)
	}
	c.stages++
}

func queryIDs(t *testing.T, s *Store, query string) ([]string, error) {
	t.Helper()
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// liveRound inserts one open dispatcher round for the dispatcher on a fresh
// assignment message in the room, the way a dispatch does.
func (c *sweepCandidateCheck) liveRound(dispatcherID, roomID string) {
	c.t.Helper()
	m, err := c.s.InsertMessage(context.Background(), Message{RoomID: roomID, AuthorKind: "agent", AuthorID: dispatcherID, Body: "round"})
	if err != nil {
		c.t.Fatalf("round message: %v", err)
	}
	if _, err := c.s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at)
		VALUES (?,?,?,?,?,?)`, m.ID, c.projectID, roomID, dispatcherID, "[]", timestamp()); err != nil {
		c.t.Fatalf("round row: %v", err)
	}
}

func TestDispatcherFailoverSweepCandidatesMatchThePerRowQuery(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	c := &sweepCandidateCheck{t: t, s: s, projectID: f.projectID}
	c.compare("baseline healthy")

	// An unavailable dispatcher with an open recovery item is swept.
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_split_rec")
	c.compare("stopped dispatcher with an open item")

	// A lost dispatcher with a live round is swept; superseding the round
	// drains it, and resolving the item drains the stopped one.
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, f.dispB); err != nil {
		t.Fatal(err)
	}
	c.liveRound(f.dispB, f.roomB)
	c.compare("lost dispatcher with a live round")
	if _, err := s.db.Exec(`UPDATE dispatcher_round SET superseded_at=? WHERE dispatcher_id=?`, timestamp(), f.dispB); err != nil {
		t.Fatal(err)
	}
	c.compare("superseded round no longer holds the lost dispatcher")
	if _, err := s.db.Exec(`UPDATE inbox_item SET state='resolved' WHERE id='inb_split_rec'`); err != nil {
		t.Fatal(err)
	}
	c.compare("resolved item no longer holds the stopped dispatcher")

	// A recovery-blocked dispatcher with a live round is swept; clearing the
	// block drains it.
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=1 WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	c.liveRound(f.dispA, f.roomA)
	c.compare("recovery-blocked dispatcher with a live round")
	if _, err := s.db.Exec(`UPDATE agent SET recovery_block=0 WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	c.compare("cleared recovery block drains the dispatcher")

	// A revoked dispatcher that still owns a task room and a live worker is
	// swept. Revoked dispatchers that own nothing, only a routing room, only
	// a non-task or closed room, or only stopped or revoked workers are not.
	revoke := func(t *testing.T, s *Store, id string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',revoked_at=? WHERE id=?`, timestamp(), id); err != nil {
			t.Fatal(err)
		}
	}
	createDispatcher := func(slug string) string {
		t.Helper()
		card, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: mustRoleID(t, s, "dispatcher"),
			Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
			KeyHash: "hash_" + slug, CreatedBy: f.lead})
		if err != nil {
			t.Fatalf("dispatcher %s: %v", slug, err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, card.ID); err != nil {
			t.Fatal(err)
		}
		return card.ID
	}
	createWorker := func(slug, ownerID, homeID string) string {
		t.Helper()
		card, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: mustRoleID(t, s, "worker"),
			Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
			KeyHash: "hash_" + slug, CreatedBy: ownerID})
		if err != nil {
			t.Fatalf("worker %s: %v", slug, err)
		}
		if homeID != "" {
			if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=? WHERE id=?`, homeID, card.ID); err != nil {
				t.Fatal(err)
			}
		}
		return card.ID
	}
	dispC := createDispatcher("sweepc")
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track c", Purpose: RoomPurposeTask, CreatedBy: dispC}); err != nil {
		t.Fatal(err)
	}
	createWorker("sweepwc", dispC, "")
	revoke(t, s, dispC)
	c.compare("revoked dispatcher with a task room and a live worker")

	// Each revoked-ownership arm is isolated, so removing one arm from the
	// query fails its own case: a revoked dispatcher owning only a live task
	// room, and one owning only a live worker.
	dispJ := createDispatcher("sweepj")
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track j", Purpose: RoomPurposeTask, CreatedBy: dispJ}); err != nil {
		t.Fatal(err)
	}
	revoke(t, s, dispJ)
	c.compare("revoked dispatcher with only a live task room")

	dispK := createDispatcher("sweepk")
	createWorker("sweepwk", dispK, "")
	revoke(t, s, dispK)
	c.compare("revoked dispatcher with only a live worker")

	// An available dispatcher holding every kind of work the query knows is
	// never swept: availability comes first, and the split keeps it that way.
	dispBRev := int64(0)
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispB).Scan(&dispBRev); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=0,revoked_at=NULL WHERE id=?`, f.dispB); err != nil {
		t.Fatal(err)
	}
	openItemHeldBy(t, s, f.projectID, f.roomB, f.workerB, f.dispB, "inb_split_avail")
	c.liveRound(f.dispB, f.roomB)
	c.compare("available dispatcher holding work is not swept")
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispB); err != nil {
		t.Fatal(err)
	}
	c.compare("stopped dispatcher holding work is swept again")

	// A revoked dispatcher owning only a routing room is not swept.
	dispD := createDispatcher("sweepd")
	routeD, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-d", Purpose: RoomPurposeGeneral, CreatedBy: dispD})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing-d',restricted=1,purpose='general',assigner_agent_id=? WHERE id=?`, dispD, routeD.ID); err != nil {
		t.Fatal(err)
	}
	revoke(t, s, dispD)
	c.compare("revoked dispatcher with only a routing room")

	// A revoked dispatcher owning only a non-task room or a closed task room
	// is not swept.
	dispE := createDispatcher("sweepe")
	homeE, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "home", Title: "home-e", CreatedBy: dispE})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=?`, dispE, homeE.ID); err != nil {
		t.Fatal(err)
	}
	closedE, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "closed-e", Purpose: RoomPurposeTask, CreatedBy: dispE})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, closedE.ID); err != nil {
		t.Fatal(err)
	}
	revoke(t, s, dispE)
	c.compare("revoked dispatcher with only a home room and a closed task room")

	// A revoked dispatcher whose only workers are stopped or revoked is not
	// swept; the worker ownership arm takes live workers only.
	dispF := createDispatcher("sweepf")
	workerF := createWorker("sweepwf", dispF, "")
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, workerF); err != nil {
		t.Fatal(err)
	}
	revoke(t, s, dispF)
	c.compare("revoked dispatcher with only a stopped worker")

	dispG := createDispatcher("sweepg")
	workerG := createWorker("sweepwg", dispG, "")
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at=? WHERE id=?`, timestamp(), workerG); err != nil {
		t.Fatal(err)
	}
	revoke(t, s, dispG)
	c.compare("revoked dispatcher with only a revoked worker")

	// A non-dispatcher owning rooms and workers never becomes a candidate,
	// however unavailable it is.
	workerH := createWorker("sweepwh", f.lead, "")
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track wh", Purpose: RoomPurposeTask, CreatedBy: workerH}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at=? WHERE id=?`, timestamp(), workerH); err != nil {
		t.Fatal(err)
	}
	c.compare("revoked worker owning a room is not a candidate")

	// A stopped-then-revoked dispatcher holding an open item is still swept:
	// the revoke is a new decision, the item is open work the lead needs.
	dispI := createDispatcher("sweepi")
	roomI, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track i", Purpose: RoomPurposeTask, CreatedBy: dispI})
	if err != nil {
		t.Fatal(err)
	}
	workerI := createWorker("sweepwi", dispI, "")
	openItemHeldBy(t, s, f.projectID, roomI.ID, workerI, dispI, "inb_split_revoke")
	revoke(t, s, dispI)
	c.compare("revoked dispatcher with an open item")

	// The sweep itself still moves exactly the candidates' open work, and a
	// second sweep adds nothing (the drain property the split must keep).
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	// The sweep fails over the stopped dispatcher holding an open item and a
	// live round (dispB), the revoked ones holding a task room and a live
	// worker (dispC), only a live task room (dispJ), only a live worker
	// (dispK), and an open item (dispI): one event each. The available
	// holders, the drained ones and the revoked ones with nothing the sweep
	// knows are left alone.
	if events != 5 {
		t.Fatalf("sweep failover events = %d, want 5", events)
	}
	if lead := itemLead(t, s, "inb_split_avail"); lead != f.lead {
		t.Fatalf("available-held item lead after sweep = %q, want %q", lead, f.lead)
	}
	if lead := itemLead(t, s, "inb_split_revoke"); lead != f.lead {
		t.Fatalf("revoked-held item lead after sweep = %q, want %q", lead, f.lead)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 5 {
		t.Fatalf("repeat sweep failover events = %d, want 5", events)
	}
	c.compare("after the sweeps")
	if c.stages == 0 {
		t.Fatal("no stages compared")
	}
}

// TestDispatcherFailoverSweepPlanHasNoPerAgentOwnershipSubqueries pins the
// split's plan shape: the availability statement touches agent and role only,
// and each ownership statement is one flat scan of its source table. None of
// them may compile a correlated scalar subquery, because SQLite evaluates one
// of those for every row of the outer loop, and the outer loop of a query
// that starts from the agent table is every agent. The control half asserts
// the detector still sees the per-row shape in the earlier single-statement
// query, so the clean-plan assertions cannot pass vacuously.
func TestDispatcherFailoverSweepPlanHasNoPerAgentOwnershipSubqueries(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	explain := func(query string) string {
		t.Helper()
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN ` + query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(details, " | ")
	}
	for _, query := range []string{
		dispatcherFailoverAvailabilitySQL,
		dispatcherFailoverOpenItemsSQL,
		dispatcherFailoverLiveRoundsSQL,
		dispatcherFailoverRevokedRoomsSQL,
		dispatcherFailoverRevokedWorkersSQL,
	} {
		if plan := explain(query); strings.Contains(plan, "SUBQUERY") {
			t.Fatalf("the sweep statement compiles a subquery; plan = %q", plan)
		}
	}
	if plan := explain(dispatcherFailoverLegacyCandidatesSQL); !strings.Contains(plan, "CORRELATED SCALAR SUBQUERY") {
		t.Fatalf("the earlier per-row query no longer shows its per-row ownership subqueries; the clean-plan assertions above prove nothing; plan = %q", plan)
	}
}
