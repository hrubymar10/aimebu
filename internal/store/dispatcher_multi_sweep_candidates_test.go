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
		WHERE r.role_key='dispatcher' AND (a.desired='stopped' OR a.observed='lost' OR a.revoked_at IS NOT NULL)
		AND (EXISTS(SELECT 1 FROM room ro WHERE ro.assigner_agent_id=a.id AND NOT ` + routingRoomKeySQL("ro.team_flow_room_key") + `)
			OR EXISTS(SELECT 1 FROM agent ag WHERE ag.assigner_agent_id=a.id)
			OR EXISTS(SELECT 1 FROM inbox_item i WHERE i.state='open' AND i.recovery_lead_id=a.id)
			OR EXISTS(SELECT 1 FROM dispatcher_round dr WHERE dr.dispatcher_id=a.id AND dr.superseded_at IS NULL AND dr.canceled_at IS NULL))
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

// openItemHeldBy inserts one open recovery item held by the given dispatcher
// for the worker in the room.
func openItemHeldBy(t *testing.T, s *Store, projectID, roomID, workerID, dispatcherID, id string) {
	t.Helper()
	_, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES (?,?,?,?,'agent',?,'recovery','{}','open',?,?)`,
		id, projectID, roomID, workerID, workerID, dispatcherID, timestamp())
	if err != nil {
		t.Fatalf("open item %s: %v", id, err)
	}
}

func itemLead(t *testing.T, s *Store, id string) string {
	t.Helper()
	var lead string
	if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id=?`, id).Scan(&lead); err != nil {
		t.Fatalf("item %s: %v", id, err)
	}
	return lead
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

	// A stopped dispatcher with an open recovery item is swept.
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

	// A revoked dispatcher owning a room and a live worker is swept; with
	// nothing owned it is not.
	dispC, err := s.CreateAgent(ctx, Agent{Slug: "sweepc", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "dispatcher"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
		KeyHash: "hash_sweepc", CreatedBy: f.lead})
	if err != nil {
		t.Fatalf("dispatcher c: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, dispC.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track c", CreatedBy: dispC.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(ctx, Agent{Slug: "sweepwc", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "worker"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
		KeyHash: "hash_sweepwc", CreatedBy: dispC.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',revoked_at=? WHERE id=?`, timestamp(), dispC.ID); err != nil {
		t.Fatal(err)
	}
	c.compare("revoked dispatcher with a room and a live worker")

	// Each revoked-ownership arm is isolated, so removing one arm from the
	// query fails its own case: a revoked dispatcher owning only a live task
	// room, and one owning only a live worker.
	dispJ, err := s.CreateAgent(ctx, Agent{Slug: "sweepj", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "dispatcher"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
		KeyHash: "hash_sweepj", CreatedBy: f.lead})
	if err != nil {
		t.Fatalf("dispatcher j: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, dispJ.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track j", CreatedBy: dispJ.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',revoked_at=? WHERE id=?`, timestamp(), dispJ.ID); err != nil {
		t.Fatal(err)
	}
	c.compare("revoked dispatcher with only a live task room")

	dispK, err := s.CreateAgent(ctx, Agent{Slug: "sweepk", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "dispatcher"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
		KeyHash: "hash_sweepk", CreatedBy: f.lead})
	if err != nil {
		t.Fatalf("dispatcher k: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, dispK.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(ctx, Agent{Slug: "sweepwk", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "worker"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
		KeyHash: "hash_sweepwk", CreatedBy: dispK.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',revoked_at=? WHERE id=?`, timestamp(), dispK.ID); err != nil {
		t.Fatal(err)
	}
	c.compare("revoked dispatcher with only a live worker")

	// An available dispatcher holding every kind of work the query knows is
	// never swept: availability comes first, and the split keeps it that way.
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, f.dispB); err != nil {
		t.Fatal(err)
	}
	openItemHeldBy(t, s, f.projectID, f.roomB, f.workerB, f.dispB, "inb_split_avail")
	c.liveRound(f.dispB, f.roomB)
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=?`, f.dispB, f.leadRoom); err != nil {
		t.Fatal(err)
	}
	c.compare("available dispatcher holding work is not swept")

	// A non-dispatcher owning rooms and workers never becomes a candidate,
	// however stopped it is.
	workerH, err := s.CreateAgent(ctx, Agent{Slug: "sweepwh", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "worker"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID,
		KeyHash: "hash_sweepwh", CreatedBy: f.lead})
	if err != nil {
		t.Fatalf("worker h: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, workerH.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track wh", CreatedBy: workerH.ID}); err != nil {
		t.Fatal(err)
	}
	c.compare("stopped worker owning a room is not a candidate")

	// The sweep itself still moves exactly the candidates' owned work, and a
	// second sweep adds nothing (the idempotence the split must keep).
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("sweep events for the stopped dispatcher = %d, %v; want 1", events, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, dispC.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("sweep events for the revoked dispatcher = %d, %v; want 1", events, err)
	}
	for _, id := range []string{dispJ.ID, dispK.ID} {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, id).Scan(&events); err != nil || events != 1 {
			t.Fatalf("sweep events for a revoked dispatcher with one owned arm = %d, %v; want 1", events, err)
		}
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispB).Scan(&events); err != nil || events != 0 {
		t.Fatalf("sweep events for the available dispatcher = %d, %v; want 0", events, err)
	}
	if lead := itemLead(t, s, "inb_split_avail"); lead != f.dispB {
		t.Fatalf("item held by the available dispatcher moved to %q, want kept %q", lead, f.dispB)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("repeat sweep events for the stopped dispatcher = %d, %v; want 1", events, err)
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
		dispatcherFailoverOwnedRoomsSQL,
		dispatcherFailoverOwnedAgentsSQL,
		dispatcherFailoverOpenItemsSQL,
		dispatcherFailoverLiveRoundsSQL,
	} {
		if plan := explain(query); strings.Contains(plan, "SUBQUERY") {
			t.Fatalf("the sweep statement compiles a subquery; plan = %q", plan)
		}
	}
	if plan := explain(dispatcherFailoverLegacyCandidatesSQL); !strings.Contains(plan, "CORRELATED SCALAR SUBQUERY") {
		t.Fatalf("the earlier per-row query no longer shows its per-row ownership subqueries; the clean-plan assertions above prove nothing; plan = %q", plan)
	}
}
