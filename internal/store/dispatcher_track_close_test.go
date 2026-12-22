package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCloseDispatcherTrackMovesTrackAndWritesTargetNotice(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	// Keep the routing room history.
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.routeA, AuthorKind: "system", AuthorID: "system", Body: "routing a history"}); err != nil {
		t.Fatal(err)
	}
	child, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track a child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET parent_id=?, depth=(SELECT depth+1 FROM room WHERE id=?) WHERE id=?`, f.roomA, f.roomA, child.ID); err != nil {
		t.Fatal(err)
	}
	// A closing parent with an open child: the open child is a reassign root,
	// the closing parent is handed over in the leftover update.
	closingParent, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "closing parent", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=?,lifecycle='closing' WHERE id=?`, f.dispA, closingParent.ID); err != nil {
		t.Fatal(err)
	}
	openChild, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "open child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=?,parent_id=?,depth=(SELECT depth+1 FROM room WHERE id=?) WHERE id=?`, f.dispA, closingParent.ID, closingParent.ID, openChild.ID); err != nil {
		t.Fatal(err)
	}
	// A flow-keyed descendant stays out of the reassign subtree.
	keyed, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "flow child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET parent_id=?,depth=(SELECT depth+1 FROM room WHERE id=?),assigner_agent_id=?,team_flow_room_key='general' WHERE id=?`, f.roomA, f.roomA, f.dispA, keyed.ID); err != nil {
		t.Fatal(err)
	}
	roleWorker := mustRoleID(t, s, "worker")
	var checkoutPath string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&checkoutPath); err != nil {
		t.Fatal(err)
	}
	createWorker := func(slug, homeID string) string {
		t.Helper()
		card, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: roleWorker, Tool: "pi", Variant: "native",
			Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "hash_" + slug, CreatedBy: f.dispA})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=?,assigner_agent_id=? WHERE id=?`, homeID, f.dispA, card.ID); err != nil {
			t.Fatal(err)
		}
		return card.ID
	}
	// A worker homed in general (outside the moved room tree) but owned by D moves too.
	var generalID string
	if err := s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND kind='task' AND title='general' LIMIT 1`, f.projectID).Scan(&generalID); err != nil {
		generalID = f.homeID
	}
	outsideWorker := createWorker("outsideworker", generalID)
	openChildWorker := createWorker("openchildworker", openChild.ID)
	keyedWorker := createWorker("keyedworker", keyed.ID)
	_ = checkoutPath

	insertRound := func(roomID, label string) string {
		t.Helper()
		msg, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "agent", AuthorID: f.dispA, Body: "round " + label})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at) VALUES (?,?,?,?,?,?)`,
			msg.ID, f.projectID, roomID, f.dispA, "[]", timestamp()); err != nil {
			t.Fatal(err)
		}
		return msg.ID
	}
	taskRound := insertRound(f.roomA, "task")
	routeRound := insertRound(f.routeA, "route")
	// Item order: an item about D settles; a worker item held by D moves; a
	// question and a failed delivery in the routing room are withdrawn/settled.
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_close_about_d',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_close_worker',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_close_route_q',?,?,NULL,'user',?,'question','{}','open',?,?),
		       ('inb_close_route_failed',?,?,?,'agent',?,'delivery_failed','{}','open',?,?)`,
		f.projectID, f.roomA, f.dispA, f.dispA, f.dispA, timestamp(),
		f.projectID, f.roomA, f.workerA, f.workerA, f.dispA, timestamp(),
		f.projectID, f.routeA, f.ownerUser, f.dispA, timestamp(),
		f.projectID, f.routeA, f.workerA, f.workerA, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	var workerItemRev int
	if err := s.db.QueryRow(`SELECT rev FROM inbox_item WHERE id='inb_close_worker'`).Scan(&workerItemRev); err != nil {
		t.Fatal(err)
	}

	out, err := s.CloseDispatcherTrack(ctx, "routing-a", "routing-b", f.lead, false)
	if err != nil {
		t.Fatalf("close track: %v", err)
	}
	if out.DispatcherID != f.dispA || out.RoutingRoomID != f.routeA || out.TargetDispatcherID != f.dispB || out.TargetRoutingRoomID != f.routeB {
		t.Fatalf("close answer ids = %+v", out)
	}
	contains := func(list []string, id string) bool {
		for _, item := range list {
			if item == id {
				return true
			}
		}
		return false
	}
	for _, id := range []string{f.roomA, child.ID, closingParent.ID, openChild.ID} {
		if !contains(out.MovedRoomIDs, id) {
			t.Errorf("moved_room_ids %v missing %s", out.MovedRoomIDs, id)
		}
	}
	if contains(out.MovedRoomIDs, keyed.ID) || contains(out.MovedRoomIDs, f.routeA) {
		t.Errorf("moved_room_ids %v includes keyed or routing room", out.MovedRoomIDs)
	}
	for _, id := range []string{f.workerA, f.workerAJoin, f.workerAStop, outsideWorker, openChildWorker} {
		if !contains(out.MovedAgentIDs, id) {
			t.Errorf("moved_agent_ids %v missing %s", out.MovedAgentIDs, id)
		}
	}
	if len(out.MovedItemIDs) != 1 || out.MovedItemIDs[0] != "inb_close_worker" {
		t.Fatalf("moved_item_ids = %v; want [inb_close_worker]", out.MovedItemIDs)
	}
	if !contains(out.MovedRoundIDs, taskRound) {
		t.Errorf("moved_round_ids %v missing task round %s", out.MovedRoundIDs, taskRound)
	}
	if !contains(out.SupersededRoundIDs, routeRound) {
		t.Errorf("superseded_round_ids %v missing routing round %s", out.SupersededRoundIDs, routeRound)
	}
	if contains(out.MovedRoundIDs, routeRound) {
		t.Errorf("moved_round_ids %v includes routing room round", out.MovedRoundIDs)
	}

	// Room and worker ownership: ordinary moved rooms and owned workers move;
	// the keyed descendant room stays, while its worker (owned by D) moves.
	roomOwner := func(id string) string {
		t.Helper()
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	agentOwner := func(id string) string {
		t.Helper()
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	if got := roomOwner(keyed.ID); got != f.dispB {
		t.Errorf("keyed descendant room owner = %q; want %s", got, f.dispB)
	}
	for _, id := range []string{f.roomA, child.ID, closingParent.ID, openChild.ID} {
		if got := roomOwner(id); got != f.dispB {
			t.Errorf("room %s owner = %q; want %s", id, got, f.dispB)
		}
	}
	for _, id := range []string{f.workerA, f.workerAJoin, f.workerAStop, outsideWorker, openChildWorker, keyedWorker} {
		if got := agentOwner(id); got != f.dispB {
			t.Errorf("agent %s owner = %q; want %s", id, got, f.dispB)
		}
	}
	if got := roomOwner(f.routeA); got != "" {
		t.Errorf("closed routing room owner = %q; want cleared", got)
	}

	// Items: D's own item settled, worker item stays open under T with a bumped revision,
	// routing-room question withdrawn, routing-room failed delivery dismissed.
	itemState := func(id string) (state, lead string, rev int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT state,COALESCE(recovery_lead_id,''),rev FROM inbox_item WHERE id=?`, id).Scan(&state, &lead, &rev); err != nil {
			t.Fatal(err)
		}
		return
	}
	if state, _, _ := itemState("inb_close_about_d"); state != "resolved" {
		t.Errorf("item about dispatcher state = %q; want resolved", state)
	}
	if state, lead, rev := itemState("inb_close_worker"); state != "open" || lead != f.dispB || rev <= workerItemRev {
		t.Errorf("worker item = %q/%q/rev%d; want open/%s/rev>%d", state, lead, rev, f.dispB, workerItemRev)
	}
	if state, _, _ := itemState("inb_close_route_q"); state != "withdrawn" {
		t.Errorf("routing room question state = %q; want withdrawn", state)
	}
	if state, _, _ := itemState("inb_close_route_failed"); state != "resolved" {
		t.Errorf("routing room delivery_failed state = %q; want resolved", state)
	}
	// Rounds: task round moved to T, routing-room round superseded.
	var roundOwner, superseded string
	if err := s.db.QueryRow(`SELECT dispatcher_id,COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, taskRound).Scan(&roundOwner, &superseded); err != nil {
		t.Fatal(err)
	}
	if roundOwner != f.dispB {
		t.Errorf("task round owner = %q; want %s", roundOwner, f.dispB)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, routeRound).Scan(&superseded); err != nil || superseded == "" {
		t.Errorf("routing round superseded=%q err=%v; want superseded", superseded, err)
	}
	// The dispatcher is stopped, its routing room closed with history kept, and
	// the stop control is in the result.
	var desired, lifecycle string
	if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.dispA).Scan(&desired); err != nil || desired != "stopped" {
		t.Fatalf("dispatcher desired = %q err=%v; want stopped", desired, err)
	}
	if err := s.db.QueryRow(`SELECT lifecycle FROM room WHERE id=?`, f.routeA).Scan(&lifecycle); err != nil || lifecycle != "closed" {
		t.Fatalf("routing room lifecycle = %q err=%v; want closed", lifecycle, err)
	}
	messages, err := s.ListMessagesAfter(ctx, f.routeA, 0)
	if err != nil || len(messages) == 0 {
		t.Fatalf("routing room history = %+v err=%v; want kept", messages, err)
	}
	stopControl := false
	for _, control := range out.Controls {
		if control.ID == f.dispA && control.Desired == "stopped" {
			stopControl = true
		}
	}
	if !stopControl {
		t.Errorf("controls = %+v; missing stop card of %s", out.Controls, f.dispA)
	}
	// No productive lead failover and no lead failover note; exactly one
	// dispatcher_pair_closed event names the target and trigger, and the notice
	// names the target track.
	var productiveFailovers, leadNotes, pairEvents, leadPairNotes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND COALESCE(json_extract(payload_json,'$.empty'),'')<>'1'`).Scan(&productiveFailovers); err != nil || productiveFailovers != 0 {
		t.Fatalf("productive dispatcher_failover events = %d, %v; want 0", productiveFailovers, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='dispatcher_failover'`, f.lead).Scan(&leadNotes); err != nil || leadNotes != 0 {
		t.Fatalf("lead dispatcher_failover notes = %d, %v; want 0", leadNotes, err)
	}
	var pairPayload string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='dispatcher_pair_closed' AND agent_id=? ORDER BY id DESC LIMIT 1`, f.dispA).Scan(&pairPayload); err != nil {
		t.Fatalf("dispatcher_pair_closed event: %v", err)
	}
	for _, want := range []string{`"target_dispatcher_id":"` + f.dispB + `"`, `"target_routing_room_id":"` + f.routeB + `"`, `"trigger":"track_close"`} {
		if !strings.Contains(pairPayload, want) {
			t.Errorf("dispatcher_pair_closed payload %s missing %s", pairPayload, want)
		}
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_pair_closed' AND agent_id=?`, f.dispA).Scan(&pairEvents); err != nil || pairEvents != 1 {
		t.Fatalf("dispatcher_pair_closed events = %d, %v; want 1", pairEvents, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='dispatcher_pair_closed'`, f.lead).Scan(&leadPairNotes); err != nil || leadPairNotes != 0 {
		t.Fatalf("lead dispatcher_pair_closed notes = %d, %v; want 0", leadPairNotes, err)
	}
	var noticeBody string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE id=(SELECT json_extract(payload_json,'$.notice_message_id') FROM event WHERE kind='dispatcher_pair_closed' AND agent_id=? ORDER BY id DESC LIMIT 1)`, f.dispA).Scan(&noticeBody); err != nil {
		t.Fatalf("pair closed notice: %v", err)
	}
	if strings.Contains(noticeBody, "failed over to the lead") || !strings.Contains(noticeBody, f.dispB) || !strings.Contains(noticeBody, f.routeB) {
		t.Errorf("track close notice = %q; want target %s and track %s without lead failover", noticeBody, f.dispB, f.routeB)
	}
	var targetNotes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='track_reassigned'`, f.dispB).Scan(&targetNotes); err != nil || targetNotes == 0 {
		t.Errorf("target track_reassigned notes = %d, %v; want at least 1", targetNotes, err)
	}
}

func TestCloseDispatcherTrackRoutingRoomRoundOnlyHasNoFailoverNotice(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	msg, err := s.InsertMessage(ctx, Message{RoomID: f.routeA, AuthorKind: "agent", AuthorID: f.dispA, Body: "route round"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at) VALUES (?,?,?,?,?,?)`,
		msg.ID, f.projectID, f.routeA, f.dispA, "[]", timestamp()); err != nil {
		t.Fatal(err)
	}
	out, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
	if err != nil {
		t.Fatalf("close track: %v", err)
	}
	if len(out.SupersededRoundIDs) != 1 || out.SupersededRoundIDs[0] != msg.ID {
		t.Fatalf("superseded rounds = %v; want [%s]", out.SupersededRoundIDs, msg.ID)
	}
	var productive, leadNotes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND COALESCE(json_extract(payload_json,'$.empty'),'')<>'1'`).Scan(&productive); err != nil || productive != 0 {
		t.Fatalf("productive failover events = %d, %v; want 0", productive, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='dispatcher_failover'`, f.lead).Scan(&leadNotes); err != nil || leadNotes != 0 {
		t.Fatalf("lead failover notes = %d, %v; want 0", leadNotes, err)
	}
	var noticeBody string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE id=(SELECT json_extract(payload_json,'$.notice_message_id') FROM event WHERE kind='dispatcher_pair_closed' AND agent_id=? ORDER BY id DESC LIMIT 1)`, f.dispA).Scan(&noticeBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(noticeBody, "failed over to the lead") || !strings.Contains(noticeBody, f.dispB) || !strings.Contains(noticeBody, "0 stall round(s)") {
		t.Errorf("routing-round-only close notice = %q; want target %s and no lead failover", noticeBody, f.dispB)
	}
}

func TestCloseDispatcherTrackRefusalsAndQuota(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("last_dispatcher precedence and stopped owner counts", func(t *testing.T) {
		t.Parallel()
		s, _ := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		var rev int64
		if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispB).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.setAgentDesired(f.dispB, "user", f.ownerUser, "stopped", rev, false, false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		// B is stopped but still owns open routing-b: A into B is an unhealthy
		// target (team_flow_rule), not last_dispatcher.
		_, err := s.CloseDispatcherTrack(ctx, "routing-a", "routing-b", f.lead, false)
		var flowRule *TeamFlowRuleError
		if !errors.As(err, &flowRule) || !strings.Contains(err.Error(), "not active and healthy") {
			t.Fatalf("stopped target close err = %v; want team_flow_rule", err)
		}
		// Closing B's track drops its seat: A is then the last dispatcher.
		if _, err := s.CloseDispatcherPairForRoom(ctx, f.routeB, f.lead, roomRev(t, s, f.routeB)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CloseDispatcherTrack(ctx, "routing-a", "routing-b", f.lead, false); !errors.Is(err, ErrLastDispatcher) {
			t.Fatalf("last dispatcher track close err = %v; want ErrLastDispatcher", err)
		}
	})

	t.Run("several tracks and owner unclear", func(t *testing.T) {
		t.Parallel()
		s, _ := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		extra, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-extra", Purpose: RoomPurposeGeneral, CreatedBy: f.dispA, AssignerAgentID: f.dispA})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
		var conflict *TrackConflictError
		if !errors.As(err, &conflict) || len(conflict.Rooms) != 1 || conflict.Rooms[0] != extra.ID {
			t.Fatalf("track conflict err = %#v; want rooms [%s]", err, extra.ID)
		}
		// An unowned routing room with no member and with two members answers track_unowned.
		unowned, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-unowned", Purpose: RoomPurposeGeneral, CreatedBy: f.dispA})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=NULL WHERE id=?`, unowned.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CloseDispatcherTrack(ctx, "routing-unowned", f.routeB, f.lead, false); !errors.Is(err, ErrTrackUnowned) {
			t.Fatalf("unowned routing close err = %v; want ErrTrackUnowned", err)
		}
		for _, id := range []string{f.dispA, f.dispB} {
			if _, err := s.db.Exec(`INSERT OR IGNORE INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,'agent',?,?)`, unowned.ID, id, timestamp()); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.CloseDispatcherTrack(ctx, "routing-unowned", f.routeB, f.lead, false); !errors.Is(err, ErrTrackUnowned) {
			t.Fatalf("two-member routing close err = %v; want ErrTrackUnowned", err)
		}
		if _, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeA, f.lead, false); !errors.Is(err, ErrSameTrack) {
			t.Fatalf("same track close err = %v; want ErrSameTrack", err)
		}
	})

	t.Run("commands guard and quota rollback", func(t *testing.T) {
		t.Parallel()
		s, _ := testStore(t, Options{})
		f := newDispatcherTrackFixture(t, s)
		if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,log_path,created_at)
			VALUES ('cmd_close_guard',?,0,'mch_d',?,?,?,'go test ./...','.',3600,'running','/tmp/close.log',?)`,
			f.dispA, f.projectID, f.roomA, "guard", timestamp()); err != nil {
			t.Fatal(err)
		}
		_, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
		var open *AgentCommandsOpenError
		if !errors.As(err, &open) || len(open.Jobs) != 1 {
			t.Fatalf("close with open commands err = %#v; want AgentCommandsOpenError", err)
		}
		if _, err := s.db.Exec(`UPDATE command_job SET state='done' WHERE id='cmd_close_guard'`); err != nil {
			t.Fatal(err)
		}
		// B has 2 live workers (workerB, workerBJoin); A has 2 live workers + 1 stopped.
		if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=3 WHERE project_id=?`, f.projectID); err != nil {
			t.Fatal(err)
		}
		_, err = s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
		var limit *SpawnLimitError
		if !errors.As(err, &limit) || limit.WouldExceed != true || limit.Kind != "dispatcher_quota" {
			t.Fatalf("over-quota close err = %#v; want SpawnLimitError would_exceed", err)
		}
		var desired, roomOwner, lifecycle string
		if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.dispA).Scan(&desired); err != nil || desired != "active" {
			t.Fatalf("over-quota close changed dispatcher desired=%q err=%v", desired, err)
		}
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,''),lifecycle FROM room WHERE id=?`, f.roomA).Scan(&roomOwner, &lifecycle); err != nil || roomOwner != f.dispA || lifecycle != "open" {
			t.Fatalf("over-quota close changed roomA owner=%q lifecycle=%q err=%v", roomOwner, lifecycle, err)
		}
		if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=4 WHERE project_id=?`, f.projectID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false); err != nil {
			t.Fatalf("at-quota close: %v", err)
		}
	})
}

func TestCloseDispatcherTrackReportsWorkerItemsItMoved(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_homed_lead',?,?,?,'agent',?,'question','{}','open',?,?)`,
		f.projectID, f.roomA, f.workerA, f.workerA, f.lead, timestamp()); err != nil {
		t.Fatal(err)
	}
	out, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
	if err != nil {
		t.Fatalf("close track: %v", err)
	}
	if len(out.MovedItemIDs) != 1 || out.MovedItemIDs[0] != "inb_homed_lead" {
		t.Fatalf("moved_item_ids = %v; want [inb_homed_lead]", out.MovedItemIDs)
	}
	var lead string
	if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id='inb_homed_lead'`).Scan(&lead); err != nil {
		t.Fatal(err)
	}
	if lead != f.dispB {
		t.Fatalf("inb_homed_lead recovery lead = %q; want %s", lead, f.dispB)
	}
}

func TestCloseDispatcherTrackMovesEveryWorkersItemsAlike(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	roleWorker := mustRoleID(t, s, "worker")
	card, err := s.CreateAgent(ctx, Agent{Slug: "closeoutside", ProjectID: f.projectID, RoleID: roleWorker, Tool: "pi", Variant: "native",
		Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "hash_closeoutside", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=?,assigner_agent_id=? WHERE id=?`, f.homeID, f.dispA, card.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_homed_lead',?,?,?,'agent',?,'question','{}','open',?,?),
		       ('inb_outside_lead',?,?,?,'agent',?,'question','{}','open',?,?),
		       ('inb_homed_people',?,?,?,'agent',?,'question','{}','open',NULL,?)`,
		f.projectID, f.roomA, f.workerA, f.workerA, f.lead, timestamp(),
		f.projectID, f.roomA, card.ID, card.ID, f.lead, timestamp(),
		f.projectID, f.roomA, f.workerA, f.workerA, timestamp()); err != nil {
		t.Fatal(err)
	}
	out, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
	if err != nil {
		t.Fatalf("close track: %v", err)
	}
	leadOf := func(id string) string {
		t.Helper()
		var lead string
		if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id=?`, id).Scan(&lead); err != nil {
			t.Fatal(err)
		}
		return lead
	}
	if got := leadOf("inb_homed_lead"); got != f.dispB {
		t.Errorf("homed worker item lead = %q; want %s", got, f.dispB)
	}
	if got := leadOf("inb_outside_lead"); got != f.dispB {
		t.Errorf("owned outside worker item lead = %q; want %s", got, f.dispB)
	}
	if got := leadOf("inb_homed_people"); got != "" {
		t.Errorf("people item lead = %q; want empty", got)
	}
	moved := map[string]bool{}
	for _, id := range out.MovedItemIDs {
		moved[id] = true
	}
	if len(out.MovedItemIDs) != 2 || !moved["inb_homed_lead"] || !moved["inb_outside_lead"] {
		t.Fatalf("moved_item_ids = %v; want homed and outside worker items", out.MovedItemIDs)
	}
}

func TestCloseDispatcherTrackAcceptsBareTrackNames(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.CloseDispatcherTrack(ctx, "missing", "b", f.lead, false); !errors.Is(err, ErrTrackNotFound) {
		t.Fatalf("bare missing track close error = %v; want ErrTrackNotFound", err)
	}
	out, err := s.CloseDispatcherTrack(ctx, "a", "b", f.lead, false)
	if err != nil {
		t.Fatalf("close bare track names: %v", err)
	}
	if out.DispatcherID != f.dispA || out.RoutingRoomID != f.routeA || out.TargetDispatcherID != f.dispB || out.TargetRoutingRoomID != f.routeB {
		t.Fatalf("close answer ids = %+v; want %s -> %s / %s -> %s", out, f.dispA, f.dispB, f.routeA, f.routeB)
	}
}

func TestCloseDispatcherTrackHandoffListsContextAndNotesOldDispatcher(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	msg, err := s.InsertMessage(ctx, Message{RoomID: f.roomA, AuthorKind: "agent", AuthorID: f.workerA, Body: "reviewer blocked the change", OnlyTargets: []string{f.dispA}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_close_handoff',?,?,?,'agent',?,'recovery','{}','open',?,?)`,
		f.projectID, f.roomA, f.workerA, f.dispA, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseDispatcherTrack(ctx, "routing-a", "routing-b", f.lead, false); err != nil {
		t.Fatal(err)
	}
	var targetBody string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='track_reassigned' AND n.room_id=? ORDER BY n.id DESC LIMIT 1`, f.dispB, f.roomA).Scan(&targetBody); err != nil {
		t.Fatalf("target handoff note: %v", err)
	}
	for _, want := range []string{msg.ID, "inb_close_handoff"} {
		if !strings.Contains(targetBody, want) {
			t.Errorf("target handoff body missing %s:\n%s", want, targetBody)
		}
	}
	var oldBody string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='track_reassigned' ORDER BY n.id DESC LIMIT 1`, f.dispA).Scan(&oldBody); err != nil {
		t.Fatalf("old dispatcher left-track note: %v", err)
	}
	if !strings.Contains(oldBody, f.roomA) || !strings.Contains(oldBody, "left") || !strings.Contains(oldBody, "track") {
		t.Errorf("old dispatcher note = %q; want it to say task room %s left its track", oldBody, f.roomA)
	}
}

func TestCloseDispatcherTrackSeatsTargetInClosedRooms(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	newLeftover := func(title, purpose, lifecycle string) string {
		t.Helper()
		room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: title, Purpose: purpose, CreatedBy: f.dispA})
		if err != nil {
			t.Fatalf("create leftover %s: %v", title, err)
		}
		if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=?,lifecycle=?,closed_at=CASE WHEN ?='closed' THEN ? ELSE closed_at END WHERE id=?`,
			f.dispA, lifecycle, lifecycle, timestamp(), room.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", f.dispA); err != nil {
			t.Fatal(err)
		}
		return room.ID
	}
	// A closed research room actually closed before the track close proves the
	// research purpose path too; ownership is set explicitly because research
	// rooms are not owner-inferred.
	researchID, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "closed research", Purpose: RoomPurposeResearch, CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=?`, f.dispA, researchID.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, researchID.ID, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		_, _, err = tx.CloseTaskRoomAsTool(researchID.ID, f.dispA, researchID.LifecycleRev, false, "")
		return err
	}); err != nil {
		t.Fatalf("close research room: %v", err)
	}
	if _, failures, err := s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("advance research closure: failures=%v err=%v", failures, err)
	}
	var researchLifecycle string
	if err := s.db.QueryRow(`SELECT lifecycle FROM room WHERE id=?`, researchID.ID).Scan(&researchLifecycle); err != nil || researchLifecycle != "closed" {
		t.Fatalf("research lifecycle = %q, %v; want closed", researchLifecycle, err)
	}
	closedID := newLeftover("closed leftover", RoomPurposeTask, "closed")
	closingID := newLeftover("closing leftover", RoomPurposeTask, "closing")

	out, err := s.CloseDispatcherTrack(ctx, f.routeA, f.routeB, f.lead, false)
	if err != nil {
		t.Fatalf("close track: %v", err)
	}
	if out.TargetDispatcherID != f.dispB {
		t.Fatalf("target dispatcher = %q; want %s", out.TargetDispatcherID, f.dispB)
	}
	for _, roomID := range []string{closedID, closingID, researchID.ID} {
		listed, err := s.RoomsForAgent(ctx, f.dispB, f.projectID, roomID)
		if err != nil {
			t.Fatalf("target list room %s: %v", roomID, err)
		}
		if len(listed) != 1 {
			t.Errorf("target RoomsForAgent(%s) length = %d, want 1", roomID, len(listed))
		}
		old, err := s.RoomsForAgent(ctx, f.dispA, f.projectID, roomID)
		if err != nil {
			t.Fatalf("old owner list room %s: %v", roomID, err)
		}
		if len(old) != 0 {
			t.Errorf("old owner RoomsForAgent(%s) length = %d, want 0", roomID, len(old))
		}
		var auto int
		if err := s.db.QueryRow(`SELECT auto FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, f.dispB).Scan(&auto); err != nil || auto != 1 {
			t.Errorf("target seat in %s auto = %d, err = %v; want quiet auto=1", roomID, auto, err)
		}
	}
	if _, err := s.AgentRoomHistory(ctx, f.dispB, f.projectID, closedID, 0, 10); err != nil {
		t.Errorf("target room history of closed room: %v", err)
	}
	all, err := s.RoomsForAgent(ctx, f.dispB, f.projectID, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, room := range all {
		seen[room.ID] = true
	}
	for _, roomID := range []string{closedID, closingID, researchID.ID} {
		if !seen[roomID] {
			t.Errorf("target full room list missing handed-over room %s", roomID)
		}
	}
}
