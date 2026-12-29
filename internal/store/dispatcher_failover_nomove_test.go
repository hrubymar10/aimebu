package store

import (
	"context"
	"strings"
	"testing"
)

// openItemHeldBy inserts one open recovery item held by the given dispatcher
// for the worker in the room, the way the race fixture does.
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

func rowOwner(t *testing.T, s *Store, table, id string) string {
	t.Helper()
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM `+table+` WHERE id=?`, id).Scan(&owner); err != nil {
		t.Fatalf("%s %s owner: %v", table, id, err)
	}
	return owner
}

func failoverEventCount(t *testing.T, s *Store, dispatcherID string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, dispatcherID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A stopped dispatcher keeps its task rooms and workers: only its open items
// move to the lead and its open rounds are superseded, once, and a repeat for
// the same stop moves nothing new and writes no second notice. The pair close
// that follows is what moves the still-live rows to the lead for good.
func TestDispatcherMultiStoppedDispatcherKeepsTrackAndMovesItemsOnce(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_stop_rec")
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispA).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "stopped", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.dispA {
		t.Fatalf("task room owner after stop = %q, want kept %q", owner, f.dispA)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.dispA {
		t.Fatalf("worker owner after stop = %q, want kept %q", owner, f.dispA)
	}
	if lead := itemLead(t, s, "inb_stop_rec"); lead != f.lead {
		t.Fatalf("open item lead after stop = %q, want moved to %q", lead, f.lead)
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after stop = %d, want 1", n)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.failoverDispatcherLocked(f.dispA, "stop", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after repeat = %d, want 1", n)
	}
	if lead := itemLead(t, s, "inb_stop_rec"); lead != f.lead {
		t.Fatalf("open item lead after repeat = %q, want kept on %q", lead, f.lead)
	}
	if err := s.CloseDispatcherPair(ctx, f.dispA, f.lead); err != nil {
		t.Fatalf("closing the pair of the stopped dispatcher: %v", err)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.lead {
		t.Fatalf("task room owner after pair close = %q, want moved to %q", owner, f.lead)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.lead {
		t.Fatalf("worker owner after pair close = %q, want moved to %q", owner, f.lead)
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after pair close = %d, want 1", n)
	}
}

// The sweep's predicate drains itself: a stopped dispatcher that owns only
// rooms and agents, with no open item and no open round, is left alone — its
// rooms and workers keep their owner and no failover event or notice fires.
func TestDispatcherMultiSweepLeavesStoppedDispatcherWithoutLiveWork(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.dispA {
		t.Fatalf("task room owner after sweep = %q, want kept %q", owner, f.dispA)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.dispA {
		t.Fatalf("worker owner after sweep = %q, want kept %q", owner, f.dispA)
	}
	if n := failoverEventCount(t, s, f.dispA); n != 0 {
		t.Fatalf("failover events after drained sweep = %d, want 0", n)
	}
}

// A revoked dispatcher's live rows move to the lead for good; a stopped worker
// and a closed room stay where they are.
func TestDispatcherMultiRevokeMovesLiveRowsOnly(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	closed, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "closed track room", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed',closed_at=? WHERE id=?`, timestamp(), closed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.workerAStop); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAgent(ctx, f.dispA); err != nil {
		t.Fatalf("revoking the live dispatcher: %v", err)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.lead {
		t.Fatalf("live room owner after revoke sweep = %q, want moved to %q", owner, f.lead)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.lead {
		t.Fatalf("live worker owner after revoke sweep = %q, want moved to %q", owner, f.lead)
	}
	if owner := rowOwner(t, s, "agent", f.workerAStop); owner != f.dispA {
		t.Fatalf("stopped worker owner after revoke sweep = %q, want kept %q", owner, f.dispA)
	}
	if owner := rowOwner(t, s, "room", closed.ID); owner != f.dispA {
		t.Fatalf("closed room owner after revoke sweep = %q, want kept %q", owner, f.dispA)
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after revoke sweep = %d, want 1", n)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after drained revoke sweep = %d, want 1", n)
	}
}

// Closing the track of a stopped dispatcher carries its rooms and workers to
// the target track: with the no-move failover they are still the stopped
// dispatcher's rows to hand over.
func TestDispatcherMultiTrackCloseCarriesStoppedTrackRooms(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_close_rec")
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispA).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "stopped", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	closed, err := s.CloseDispatcherTrack(ctx, "routing-a", "routing-b", f.lead, false)
	if err != nil {
		t.Fatalf("closing the stopped track: %v", err)
	}
	moved := map[string]bool{}
	for _, id := range closed.MovedRoomIDs {
		moved[id] = true
	}
	if !moved[f.roomA] {
		t.Fatalf("track close moved rooms = %v; want %s among them", closed.MovedRoomIDs, f.roomA)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.dispB {
		t.Fatalf("moved room owner = %q, want target %q", owner, f.dispB)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.dispB {
		t.Fatalf("moved worker owner = %q, want target %q", owner, f.dispB)
	}
	if lead := itemLead(t, s, "inb_close_rec"); lead != f.dispB {
		t.Fatalf("open item lead after track close = %q, want target %q", lead, f.dispB)
	}
}

// A dispatcher that was lost and then recovered finds its rooms and workers
// unchanged and can go on managing them: it still stops and resumes its own
// workers while the lead reached them during the loss.
func TestDispatcherMultiLostDispatcherRecoversAndCarriesOn(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_lost_rec")
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.workerAStop); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.dispA {
		t.Fatalf("task room owner after lost sweep = %q, want kept %q", owner, f.dispA)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.dispA {
		t.Fatalf("worker owner after lost sweep = %q, want kept %q", owner, f.dispA)
	}
	if lead := itemLead(t, s, "inb_lost_rec"); lead != f.lead {
		t.Fatalf("open item lead after lost sweep = %q, want moved to %q", lead, f.lead)
	}
	// The lead reaches the lost track's workers while the dispatcher is gone.
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AuthorizeAgentStopAsTool(f.workerA, f.lead) }); err != nil {
		t.Fatalf("lead stop of a lost track's worker: %v", err)
	}
	var stopRev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.workerAStop).Scan(&stopRev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesiredByAgent(f.workerAStop, f.lead, "active", stopRev)
		return err
	}); err != nil {
		t.Fatalf("lead resume of a lost track's stopped worker: %v", err)
	}
	// The dispatcher comes back and carries on with its unchanged track.
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle',recovery_block=0 WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AuthorizeAgentStopAsTool(f.workerA, f.dispA) }); err != nil {
		t.Fatalf("recovered dispatcher stopping its own worker: %v", err)
	}
	if _, _, err := s.AddExistingAgentToTaskRoom(ctx, f.dispA, f.roomA, f.workerAJoin); err != nil {
		t.Fatalf("recovered dispatcher managing its room: %v", err)
	}
}

// The notice counts only live things: a stopped worker, a revoked worker and a
// closed room add nothing, and the listed rooms are the open ones.
func TestDispatcherMultiFailoverNoticeCountsLiveRowsOnly(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id IN (?,?)`, f.workerAStop, f.workerAJoin); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAgent(ctx, f.workerB); err != nil {
		t.Fatal(err)
	}
	closed, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "closed counting room", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed',closed_at=? WHERE id=?`, timestamp(), closed.ID); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispA).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "stopped", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='dispatcher_failover'`, f.lead)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	bodies := []string{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 {
		t.Fatalf("failover notices = %d, want 1 (%q)", len(bodies), bodies)
	}
	body := bodies[0]
	// The fixture gives dispA one live worker (workerA; workerAStop is
	// stopped, workerB belongs to dispB) and one other open task room beyond
	// the closed one.
	for _, want := range []string{"(stopped)", "1 open task room(s)", "1 live agent(s)", f.roomA} {
		if !strings.Contains(body, want) {
			t.Fatalf("notice %q misses %q", body, want)
		}
	}
	for _, notWant := range []string{f.workerAStop, closed.ID, "2 open task room(s)", "2 live agent(s)"} {
		if strings.Contains(body, notWant) {
			t.Fatalf("notice %q must not count %q", body, notWant)
		}
	}
}
