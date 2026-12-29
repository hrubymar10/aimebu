package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDispatcherMultiRoutingRoomCreationAndLimit(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-alpha", CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	if room.TeamFlowRoomKey != "routing-alpha" || !room.Restricted || room.Purpose != RoomPurposeGeneral {
		t.Fatalf("routing room fields = %+v", room)
	}
	if _, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-alpha", CreatedBy: f.ownerUser}); !errors.Is(err, ErrRoutingRoomExists) {
		t.Fatalf("duplicate routing room err = %v, want ErrRoutingRoomExists", err)
	}
	// Two dispatchers exist in the fixture; six more reach the bound of eight.
	roleID := mustRoleID(t, s, "dispatcher")
	for i := 0; i < 6; i++ {
		slug := "extra" + string(rune('a'+i))
		if _, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: roleID, Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "hash_" + slug, CreatedBy: f.lead}); err != nil {
			t.Fatalf("extra dispatcher %d: %v", i, err)
		}
	}
	err = s.Tx(ctx, func(tx *Tx) error { return tx.dispatcherCreationAllowed(f.projectID) })
	var limit *DispatcherLimitError
	if !errors.As(err, &limit) || limit.Limit != DispatcherLimit || limit.Count != DispatcherLimit {
		t.Fatalf("ninth dispatcher err = %#v, want DispatcherLimitError count=%d", err, DispatcherLimit)
	}
}

func TestDispatcherMultiRoomScopedMentionAndIsolation(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	err := s.Tx(ctx, func(tx *Tx) error {
		mc, err := tx.mentionContextForRoom(f.routeA, f.projectID)
		if err != nil {
			return err
		}
		if mc.dispatcherCount != 2 || mc.roomKind != "routing" || mc.roomOwner != f.dispA {
			t.Fatalf("routing mention context = %+v", mc)
		}
		members := []roomRecipient{{id: f.dispA, kind: "agent", role: "dispatcher"}, {id: f.dispB, kind: "agent", role: "dispatcher"}}
		target, found, ambiguous := mc.dispatcherRoleTarget(members)
		if !found || target.id != f.dispA || len(ambiguous) != 0 {
			t.Fatalf("routing @dispatcher target = %q found=%t amb=%v; want owner %q", target.id, found, ambiguous, f.dispA)
		}
		general, err := tx.CreateRoom(Room{ProjectID: f.projectID, Kind: "task", Title: "general", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser})
		if err != nil {
			return err
		}
		gmc, err := tx.mentionContextForRoom(general.ID, f.projectID)
		if err != nil {
			return err
		}
		if gmc.dispatcherCount != 2 || gmc.roomKind == "" && gmc.roomOwner != "" {
			t.Fatalf("general mention context = %+v", gmc)
		}
		if target, found, ambiguous := gmc.dispatcherRoleTarget(members); found || target.id != "" || len(ambiguous) != 2 {
			t.Fatalf("general @dispatcher target = %q found=%t amb=%v; want ambiguous", target.id, found, ambiguous)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthorizeAgentOutputRead(ctx, f.dispB, f.workerA); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B reading A output = %v, want forbidden", err)
	}
	var member int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, f.routeA, f.dispB).Scan(&member); err != nil || member != 0 {
		t.Fatalf("dispatcher B member of A routing = %d, %v; want 0", member, err)
	}
}

func TestDispatcherMultiLastRefusalAndPairClose(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if blocked, err := s.DispatcherLastBlocked(ctx, f.dispB); err != nil || blocked {
		t.Fatalf("last blocked with two dispatchers = %t, %v; want false", blocked, err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.routeB, AuthorKind: "system", AuthorID: "system", Body: "kept routing history"}); err != nil {
		t.Fatal(err)
	}
	closed, err := s.CloseDispatcherPairForRoom(ctx, f.routeB, f.lead, roomRev(t, s, f.routeB))
	if err != nil {
		t.Fatal(err)
	}
	if closed.Room.Lifecycle != "closed" || closed.RoutingRoomID != f.routeB {
		t.Fatalf("pair close = %+v", closed)
	}
	// The routing room stays as a closed row with its history; the dispatcher
	// is stopped and cannot be resumed while its track is closed.
	var routeLifecycle string
	if err := s.db.QueryRow(`SELECT lifecycle FROM room WHERE id=?`, f.routeB).Scan(&routeLifecycle); err != nil || routeLifecycle != "closed" {
		t.Fatalf("closed routing room lifecycle=%q err=%v; want closed row kept", routeLifecycle, err)
	}
	if _, err := s.RoomByID(ctx, f.routeB); err != nil {
		t.Fatalf("closed routing room row missing: %v", err)
	}
	var history int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body='kept routing history'`, f.routeB).Scan(&history); err != nil || history != 1 {
		t.Fatalf("kept routing history = %d, %v; want 1", history, err)
	}
	var resumeRev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispB).Scan(&resumeRev); err != nil {
		t.Fatal(err)
	}
	err = s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispB, "user", f.ownerUser, "active", resumeRev, false, false)
		return err
	})
	if !errors.Is(err, ErrTrackClosed) {
		t.Fatalf("resuming a dispatcher with a closed track = %v, want ErrTrackClosed", err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomB).Scan(&owner); err != nil || owner != f.lead {
		t.Fatalf("closed track task room owner = %q, %v; want lead %q", owner, err, f.lead)
	}
	if _, err := s.RemoveAgent(ctx, f.dispB, f.lead); err != nil {
		t.Fatalf("removing the closed pair dispatcher: %v", err)
	}
	// The remaining dispatcher is the last one: its track close is refused.
	if _, err := s.CloseDispatcherPairForRoom(ctx, f.routeA, f.lead, roomRev(t, s, f.routeA)); !errors.Is(err, ErrLastDispatcher) {
		t.Fatalf("closing the last dispatcher track = %v, want ErrLastDispatcher", err)
	}
	if blocked, err := s.DispatcherLastBlocked(ctx, f.dispA); err != nil || !blocked {
		t.Fatalf("last blocked with one dispatcher = %t, %v; want true", blocked, err)
	}
}

// A stop fails a dispatcher over without moving its rooms and workers; the
// repeat and the already-stopped pair close stay deduped to one event.
func TestDispatcherMultiFailoverOnStopIsIdempotentAndDoesNotRetake(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_idem_rec")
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
	var roomOwner, agentOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispA {
		t.Fatalf("owned task room after stop = %q, %v; want kept %q", roomOwner, err, f.dispA)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, f.workerA).Scan(&agentOwner); err != nil || agentOwner != f.dispA {
		t.Fatalf("owned worker after stop = %q, %v; want kept %q", agentOwner, err, f.dispA)
	}
	if lead := itemLead(t, s, "inb_idem_rec"); lead != f.lead {
		t.Fatalf("open item lead after stop = %q, want %q", lead, f.lead)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("failover events = %d, %v; want 1", events, err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.failoverDispatcherLocked(f.dispA, "stop", "")
		if err != nil {
			return err
		}
		if err := tx.resumeDispatcherTrackOpen(f.dispA); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("failover events after repeat = %d, %v; want 1", events, err)
	}
	// Closing the pair of an already stopped dispatcher adds no second
	// failover event: the pair close shares the stop's failover marker, and it
	// is the pair close that moves the still-live rows to the lead for good.
	if err := s.CloseDispatcherPair(ctx, f.dispA, f.lead); err != nil {
		t.Fatalf("closing the pair of an already stopped dispatcher: %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("failover events after already-stopped pair close = %d, %v; want 1", events, err)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.lead {
		t.Fatalf("owned task room after pair close = %q, %v; want lead %q", roomOwner, err, f.lead)
	}
}

func TestDispatcherMultiSweepFailsOverWithoutStopHook(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.dispB); err != nil {
		t.Fatal(err)
	}
	openItemHeldBy(t, s, f.projectID, f.roomB, f.workerB, f.dispB, "inb_sweep_rec")
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	// The stopped dispatcher keeps its rooms and workers; the sweep moves its
	// open work to the lead.
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomB).Scan(&owner); err != nil || owner != f.dispB {
		t.Fatalf("sweep left owner = %q, %v; want kept %q", owner, err, f.dispB)
	}
	if lead := itemLead(t, s, "inb_sweep_rec"); lead != f.lead {
		t.Fatalf("sweep item lead = %q, want moved to %q", lead, f.lead)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispB).Scan(&events); err != nil || events != 1 {
		t.Fatalf("sweep events = %d, %v; want 1", events, err)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispB).Scan(&events); err != nil || events != 1 {
		t.Fatalf("sweep repeated events = %d, %v; want 1", events, err)
	}
}

func roomRev(t *testing.T, s *Store, roomID string) int64 {
	t.Helper()
	var rev int64
	if err := s.db.QueryRow(`SELECT lifecycle_rev FROM room WHERE id=?`, roomID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

func (s *Store) ownerOfRoomForTest(ctx context.Context, roomID string) (string, error) {
	var owner string
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		owner, err = ownerOfRoom(ctx, tx.tx, roomID)
		return err
	})
	return owner, err
}

// commitMultiAnswer applies one answer as a real turn of agentID in roomID,
// optionally consuming the notes of the given messages; it is the multi-room
// form of stallFixture.commitAnswerWithNotes.
func commitMultiAnswer(t *testing.T, s *Store, agentID, roomID, raw string, wokenBy []Message) (AnswerReceipt, Turn) {
	t.Helper()
	ctx := context.Background()
	var gen int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(generation),-1)+1 FROM session WHERE agent_id=?`, agentID).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	sessionID, err := newID("ses")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,?,'fresh_with_history',?)`, sessionID, agentID, gen, timestamp()); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(ctx, Turn{AgentID: agentID, SessionID: sessionID, Generation: gen, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	for _, woken := range wokenBy {
		note, err := s.NoteForAgentMessage(ctx, agentID, woken.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			t.Fatal(err)
		}
	}
	receipt, err := applyCandidate(t, s, turn, agentID, 0, raw)
	if err != nil {
		t.Fatalf("ApplyAnswer: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	return receipt, turn
}

func multiRaw(roomID, body string, expects []string) string {
	msg := map[string]any{"room": roomID, "body": body}
	if len(expects) > 0 {
		msg["expects_replies"] = expects
	}
	data, _ := json.Marshal(map[string]any{"messages": []map[string]any{msg}})
	return string(data)
}

func TestDispatcherMultiTrackScopedAutoJoinAndIsolation(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	general, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "general", TeamFlowRoomKey: "general", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{f.dispA, f.dispB, f.lead} {
		joined, err := s.AgentInRoom(ctx, agent, general.ID)
		if err != nil || !joined {
			t.Fatalf("agent %s in general=%t,%v; want true", agent, joined, err)
		}
	}
	// Creating a routing-<slug> room auto-joins its owner dispatcher and the
	// lead only; another dispatcher is not joined.
	created, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-dispa", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	if created.TeamFlowRoomKey != "routing-dispa" {
		t.Fatalf("created routing room key = %q", created.TeamFlowRoomKey)
	}
	if owner, err := s.ownerOfRoomForTest(ctx, created.ID); err != nil || owner != f.dispA {
		t.Fatalf("routing-dispa owner = %q err=%v; want %s", owner, err, f.dispA)
	}
	// A routing room has only its own dispatcher and the lead; no other
	// dispatcher or worker is auto-joined.
	for _, pair := range []struct {
		room, owner string
	}{
		{created.ID, f.dispA},
		{f.routeA, f.dispA},
		{f.routeB, f.dispB},
	} {
		rows, err := s.db.Query(`SELECT a.id FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role r ON r.id=a.role_id
			WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL ORDER BY a.id`, pair.room)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			got = append(got, id)
		}
		rows.Close()
		if len(got) != 2 || !(got[0] == f.lead && got[1] == pair.owner || got[0] == pair.owner && got[1] == f.lead) {
			t.Fatalf("routing room %s agent members = %v; want lead %s and owner %s", pair.room, got, f.lead, pair.owner)
		}
	}
	// Dispatcher B cannot read A's routing room or A's worker output.
	if _, err := s.AgentRoomHistory(ctx, f.dispB, f.projectID, f.routeA, 0, 10); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B reading A routing history = %v, want forbidden", err)
	}
	if _, err := s.AgentRoomHistory(ctx, f.dispA, f.projectID, f.routeA, 0, 10); err != nil {
		t.Fatalf("dispatcher A reading its routing history: %v", err)
	}
	if _, err := s.AuthorizeAgentOutputRead(ctx, f.dispB, f.workerA); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B reading A worker output = %v, want forbidden", err)
	}
}

func TestDispatcherMultiF5RoundScopeMentionWakeAndAmbiguity(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	setup := func(t *testing.T) (dispatcherTrackFixture, Message, Message) {
		t.Helper()
		f := newDispatcherTrackFixture(t, s)
		if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, f.roomB, "agent", f.dispB); err != nil {
			t.Fatal(err)
		}
		ra, _ := commitMultiAnswer(t, s, f.dispA, f.roomA, multiRaw(f.roomA, "@workera start A", []string{f.workerA}), nil)
		rb, _ := commitMultiAnswer(t, s, f.dispB, f.roomB, multiRaw(f.roomB, "@workerb start B", []string{f.workerB}), nil)
		if ra.Result != "committed" || len(ra.MessageIDs) != 1 || rb.Result != "committed" || len(rb.MessageIDs) != 1 {
			t.Fatalf("assignments receipts A=%+v B=%+v", ra, rb)
		}
		get := func(id string) Message {
			page, err := s.ListMessagesAfter(ctx, f.roomA, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range page {
				if m.ID == id {
					return m
				}
			}
			page, err = s.ListMessagesAfter(ctx, f.roomB, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range page {
				if m.ID == id {
					return m
				}
			}
			t.Fatalf("assignment %s not found", id)
			return Message{}
		}
		return f, get(ra.MessageIDs[0]), get(rb.MessageIDs[0])
	}
	repliesFor := func(f dispatcherTrackFixture, assignmentID, dispatcherID, roomID, responder string) map[string][]dispatcherReplyRef {
		t.Helper()
		var out map[string][]dispatcherReplyRef
		err := s.Tx(ctx, func(tx *Tx) error {
			round, ok, err := tx.loadDispatcherRound(assignmentID, dispatcherID, f.projectID)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("round not open")
			}
			out, err = tx.dispatcherRoundReplies(nil, round)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	notesOn := func(messageID string) []string {
		t.Helper()
		rows, err := s.db.Query(`SELECT agent_id FROM note WHERE message_id=? ORDER BY agent_id`, messageID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		return out
	}

	t.Run("role token names the room owner only", func(t *testing.T) {
		f, asgA, asgB := setup(t)
		ra, _ := commitMultiAnswer(t, s, f.workerA, f.roomA, multiRaw(f.roomA, "@dispatcher done", nil), []Message{asgA})
		if ra.Result != "committed" || len(ra.MessageIDs) != 1 {
			t.Fatalf("worker A @dispatcher reply receipt=%+v", ra)
		}
		if got := notesOn(ra.MessageIDs[0]); len(got) != 1 || got[0] != f.dispA {
			t.Fatalf("worker A @dispatcher woke %v; want only owner %s", got, f.dispA)
		}
		repliesA := repliesFor(f, asgA.ID, f.dispA, f.roomA, f.workerA)
		if len(repliesA[f.workerA]) != 1 {
			t.Fatalf("owner A round qualifying replies = %v; want 1", repliesA[f.workerA])
		}
		repliesB := repliesFor(f, asgB.ID, f.dispB, f.roomB, f.workerB)
		if len(repliesB[f.workerB]) != 0 {
			t.Fatalf("cross-track B round got replies %v from A's worker message", repliesB[f.workerB])
		}
		// The explicit owner slug also advances the owner's round.
		rb, _ := commitMultiAnswer(t, s, f.workerB, f.roomB, multiRaw(f.roomB, "@dispb done", nil), []Message{asgB})
		if rb.Result != "committed" || len(rb.MessageIDs) != 1 {
			t.Fatalf("worker B @dispb reply receipt=%+v", rb)
		}
		if got := notesOn(rb.MessageIDs[0]); len(got) != 1 || got[0] != f.dispB {
			t.Fatalf("worker B @dispb woke %v; want only owner %s", got, f.dispB)
		}
		repliesB = repliesFor(f, asgB.ID, f.dispB, f.roomB, f.workerB)
		if len(repliesB[f.workerB]) != 1 {
			t.Fatalf("owner B round qualifying replies after explicit @dispb = %v; want 1", repliesB[f.workerB])
		}
	})
	t.Run("general @dispatcher is ambiguous and held with both ids", func(t *testing.T) {
		f, _, _ := setup(t)
		general, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "general", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, general.ID, "agent", f.workerA); err != nil {
			t.Fatal(err)
		}
		receipt, _ := commitMultiAnswer(t, s, f.workerA, general.ID, multiRaw(general.ID, "@dispatcher status", nil), nil)
		if receipt.Result != "held" || !strings.Contains(receipt.Error, f.dispA) || !strings.Contains(receipt.Error, f.dispB) || !strings.Contains(receipt.Error, "@dispatcher is ambiguous") {
			t.Fatalf("general @dispatcher receipt=%+v; want held naming %s and %s", receipt, f.dispA, f.dispB)
		}
	})
	t.Run("expected responder in another dispatcher track is refused", func(t *testing.T) {
		f, _, _ := setup(t)
		general, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "general", Purpose: RoomPurposeGeneral, CreatedBy: f.ownerUser})
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{f.dispA, f.dispB, f.workerA, f.workerB} {
			if err := s.AddMember(ctx, general.ID, "agent", id); err != nil {
				t.Fatalf("add %s to general: %v", id, err)
			}
		}
		receipt, _ := commitMultiAnswer(t, s, f.dispA, general.ID, multiRaw(general.ID, "@workerb cross track", []string{f.workerB}), nil)
		if receipt.Result == "committed" || !strings.Contains(receipt.Error, "not in this dispatcher's track") {
			t.Fatalf("cross-track expects_replies receipt=%+v; want held naming track ownership", receipt)
		}
	})
}

func TestDispatcherMultiFailoverRaceWithSweepsAndDoubleStop(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	// Open recovery and ask items held by the dispatcher.
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_race_rec',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_race_ask',?,?,NULL,'user',?,'question','{}','open',?,?)`,
		f.projectID, f.roomA, f.workerA, f.workerA, f.dispA, timestamp(),
		f.projectID, f.roomA, f.ownerUser, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	// An open stall round that is ready for the stall sweep at the same time.
	if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	ra, _ := commitMultiAnswer(t, s, f.dispA, f.roomA, multiRaw(f.roomA, "@workera race round", []string{f.workerA}), nil)
	if ra.Result != "committed" || len(ra.MessageIDs) != 1 {
		t.Fatalf("race round assignment = %+v", ra)
	}
	assignment, err := s.MessageByID(ctx, ra.MessageIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	reply, _ := commitMultiAnswer(t, s, f.workerA, f.roomA, multiRaw(f.roomA, "@dispatcher done", nil), []Message{assignment})
	if reply.Result != "committed" || len(reply.MessageIDs) != 1 {
		t.Fatalf("race round reply = %+v", reply)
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
	// Race the periodic slips and a second stop against the stop failover.
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- fn()
		}()
	}
	run(func() error { return s.SweepDispatcherStalls(ctx, time.Now()) })
	run(func() error { return s.SweepIdleWorkers(ctx, time.Now()) })
	run(func() error { return s.SweepWorkerAsks(ctx) })
	run(func() error { return s.SweepWorkerRecoveries(ctx) })
	run(func() error { return s.SweepDispatcherFailovers(ctx) })
	run(func() error {
		return s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "stopped", rev, false, false)
			if errors.Is(err, ErrStaleRev) || errors.Is(err, ErrInvalidTransition) {
				return nil
			}
			return err
		})
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent stop/sweep: %v", err)
		}
	}
	var failovers, notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=?`, f.dispA).Scan(&failovers); err != nil || failovers != 1 {
		t.Fatalf("failover events after race = %d, %v; want 1", failovers, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='dispatcher_failover'`, f.lead).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("failover notes to lead = %d, %v; want 1", notes, err)
	}
	rows, err := s.db.Query(`SELECT id,state,COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id IN ('inb_race_rec','inb_race_ask') ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, state, lead string
		if err := rows.Scan(&id, &state, &lead); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if state != "open" || lead != f.lead {
			t.Fatalf("item %s after race state=%q lead=%q; want open on lead %s", id, state, lead, f.lead)
		}
	}
	rows.Close()
	var superseded string
	if err := s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE dispatcher_id=?`, f.dispA).Scan(&superseded); err != nil || superseded == "" {
		t.Fatalf("open round after race superseded=%q err=%v; want superseded", superseded, err)
	}
	// The raced stop keeps the track with the dispatcher: rooms and workers
	// do not move, only the items and the round above did.
	var roomOwner, agentOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispA {
		t.Fatalf("task room owner after race = %q, %v; want kept %q", roomOwner, err, f.dispA)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, f.workerA).Scan(&agentOwner); err != nil || agentOwner != f.dispA {
		t.Fatalf("worker owner after race = %q, %v; want kept %q", agentOwner, err, f.dispA)
	}
	var stallNotices int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE wake_reason='dispatcher_stall'`).Scan(&stallNotices); err != nil || stallNotices != 0 {
		t.Fatalf("stall notices after stop race = %d, %v; want 0", stallNotices, err)
	}
}

func TestDispatcherMultiHandoffToOwnerAndLeadHomeWhenOwnerUnavailable(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	handoffNotes := func(messageID string) []string {
		t.Helper()
		rows, err := s.db.Query(`SELECT agent_id FROM note WHERE message_id=? AND wake_reason='handoff' ORDER BY agent_id`, messageID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		return out
	}
	msg, err := s.InsertMessage(ctx, Message{RoomID: f.roomA, AuthorKind: "agent", AuthorID: f.workerA, Body: "done, owner handoff", Handoff: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := handoffNotes(msg.ID); len(got) != 1 || got[0] != f.dispA {
		t.Fatalf("handoff in a dispatcher-owned task room woke %v; want only owner %s", got, f.dispA)
	}
	// Stopping (or losing) the owner fails the room over to the lead without
	// adding the lead to the task room; the worker's handoff is then routed to
	// the lead's home room with a link, never broadcast to the room's members.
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
	msg2, err := s.InsertMessage(ctx, Message{RoomID: f.roomA, AuthorKind: "agent", AuthorID: f.workerA, Body: "done, lead handoff", Handoff: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := handoffNotes(msg2.ID); len(got) != 0 {
		t.Fatalf("handoff from a room whose owner is not a member woke %v; want no direct handoff wake", got)
	}
	var noticeID string
	if err := s.db.QueryRow(`SELECT id FROM message WHERE room_id=? AND summary_link=? ORDER BY no DESC LIMIT 1`, f.homeID, "/#"+f.roomA).Scan(&noticeID); err != nil {
		t.Fatalf("handoff notice in lead home room: %v", err)
	}
	if got := handoffNotes(noticeID); len(got) != 1 || got[0] != f.lead {
		t.Fatalf("lead-home handoff notice woke %v; want lead %s", got, f.lead)
	}
}

func TestDispatcherMultiPersonSpawnedAgentAskAndIdleStayWithPeople(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	worker, err := s.CreateAgent(ctx, Agent{
		Slug: "personmade", ProjectID: f.projectID, RoleID: mustRoleID(t, s, "worker"),
		Tool: "pi", Variant: "native", Model: "test", Provider: "test",
		MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "hash_personmade", CreatedBy: f.ownerUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	var owner sql.NullString
	if err := s.db.QueryRow(`SELECT assigner_agent_id FROM agent WHERE id=?`, worker.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner.Valid {
		t.Fatalf("person-spawned agent durable owner = %q, want NULL", owner.String)
	}
	if err := s.AddMember(ctx, f.roomA, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	var route managerRoute
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		route, err = tx.workerAskManager(f.projectID, f.roomA, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if route.ID != "" || route.Room != "" {
		t.Fatalf("person-spawned agent ask route = %+v, want people", route)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_person',?,0,'fresh_with_history',?)`, worker.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	settleIdleTurn(t, s, worker, "ses_person", f.roomA, 60)
	if err := s.SweepIdleWorkers(ctx, idleNow); err != nil {
		t.Fatal(err)
	}
	if got := idleNoticeCount(t, s, worker.ID); got != 0 {
		t.Fatalf("idle notices for person-spawned agent = %d, want 0", got)
	}
}

func TestDispatcherMultiStopReachFollowsOwnershipAfterFailover(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_reach_rec")
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.workerAStop); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, f.dispA); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepDispatcherFailovers(ctx); err != nil {
		t.Fatal(err)
	}
	// A lost dispatcher keeps its rooms and workers; only its open item moves.
	var agentOwner, roomOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, f.workerA).Scan(&agentOwner); err != nil || agentOwner != f.dispA {
		t.Fatalf("worker owner after failover = %q, %v; want kept %s", agentOwner, err, f.dispA)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispA {
		t.Fatalf("task room owner after failover = %q, %v; want kept %s", roomOwner, err, f.dispA)
	}
	if lead := itemLead(t, s, "inb_reach_rec"); lead != f.lead {
		t.Fatalf("open item lead after failover = %q, want %q", lead, f.lead)
	}
	// Another track's dispatcher still cannot reach the worker.
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AuthorizeAgentStopAsTool(f.workerA, f.dispB) }); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B stop of a lost track's worker err = %v, want ErrForbidden", err)
	}
	// The lead reaches the lost track's workers: stop and resume.
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AuthorizeAgentStopAsTool(f.workerA, f.lead) }); err != nil {
		t.Fatalf("lead stop of a lost track's worker: %v", err)
	}
	var resumeRev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.workerAStop).Scan(&resumeRev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesiredByAgent(f.workerAStop, f.lead, "active", resumeRev)
		return err
	}); err != nil {
		t.Fatalf("lead resume of a lost track's stopped worker: %v", err)
	}
}
