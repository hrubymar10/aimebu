package store

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func deliveryRoomWorktrees(delivery protocol.Delivery) []string {
	field := reflect.ValueOf(delivery).FieldByName("JoinedRoomWorktrees")
	if !field.IsValid() || field.Type() != reflect.TypeOf([]string(nil)) || field.IsNil() {
		return nil
	}
	return field.Interface().([]string)
}

func deliveryMainCheckout(delivery protocol.Delivery) string {
	field := reflect.ValueOf(delivery).FieldByName("MainCheckoutPath")
	if !field.IsValid() || field.Kind() != reflect.String {
		return ""
	}
	return field.String()
}

func insertRoomWorktreeFixture(t *testing.T, s *Store, roomID, machineID, path, state string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
		VALUES (?,'main','branch','relative',?,'t','t')
		ON CONFLICT(room_id) DO UPDATE SET state=excluded.state,updated_at=excluded.updated_at`, roomID, state); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
		VALUES (?,?,?,?,'t')
		ON CONFLICT(room_id,machine_id) DO UPDATE SET canonical_path=excluded.canonical_path,state=excluded.state,updated_at=excluded.updated_at`,
		roomID, machineID, path, state); err != nil {
		t.Fatal(err)
	}
}

func queueRoomWorktreeNote(t *testing.T, s *Store, room Room, agent Agent, body string) {
	t.Helper()
	message, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at)
		VALUES (?,?,?,?,'queued','mention',?)`, "note_wt_"+message.ID, agent.ID, message.ID, room.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// The prepared normal turn's joined-room worktree list follows the agent's active memberships and worktree rows on its machine: it
// includes each joined ready worktree, excludes another machine's, a non-member room's, a non-ready worktree and a non-lead's main
// checkout; after leaving the room the path disappears, and a moved worktree or checkout should reach the next delivery.
func TestPrepareDispatchJoinedRoomWorktreesFollowMembershipAndPaths(t *testing.T) {
	s, project, task, worker, _ := wakeFixture(t)
	ctx := context.Background()
	const (
		mainCheckout      = "/projects/main"
		agentCheckout     = "/projects/agent"
		taskWorktree      = "/projects/rooms/task"
		joinedWorktree    = "/projects/rooms/joined"
		notJoinedWorktree = "/projects/rooms/not-joined"
		removedWorktree   = "/projects/rooms/removed"
	)
	for _, statement := range []string{
		`UPDATE project SET folder='` + mainCheckout + `' WHERE id='` + project.ID + `'`,
		`UPDATE checkout SET canonical_path='` + agentCheckout + `' WHERE id='chk_wake'`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_other','other','hash',1)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	insertRoomWorktreeFixture(t, s, task.ID, "mch_wake", taskWorktree, "ready")

	joined, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "joined", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, joined.ID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	insertRoomWorktreeFixture(t, s, joined.ID, "mch_wake", joinedWorktree, "ready")
	insertRoomWorktreeFixture(t, s, joined.ID, "mch_other", "/remote/joined", "ready")

	notJoined, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "not joined", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	insertRoomWorktreeFixture(t, s, notJoined.ID, "mch_wake", notJoinedWorktree, "ready")

	removed, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "removed", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, removed.ID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	insertRoomWorktreeFixture(t, s, removed.ID, "mch_wake", removedWorktree, "removed")

	mainRoom, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "main checkout", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, mainRoom.ID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	insertRoomWorktreeFixture(t, s, mainRoom.ID, "mch_wake", mainCheckout, "ready")

	queueRoomWorktreeNote(t, s, task, worker, "first turn")
	first, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("first dispatch ready=%t err=%v", ready, err)
	}
	wantJoined := sortedStrings([]string{taskWorktree, joinedWorktree})
	if got := sortedStrings(deliveryRoomWorktrees(first)); !reflect.DeepEqual(got, wantJoined) {
		t.Fatalf("first JoinedRoomWorktrees = %q, want %q", got, wantJoined)
	}
	if got := deliveryMainCheckout(first); got != mainCheckout {
		t.Fatalf("first MainCheckoutPath = %q, want %q", got, mainCheckout)
	}
	if first.CheckoutPath != agentCheckout {
		t.Fatalf("first CheckoutPath = %q, want %q", first.CheckoutPath, agentCheckout)
	}
	if err := s.CancelPreparedDispatch(ctx, first.TurnID); err != nil {
		t.Fatal(err)
	}

	if err := s.RemoveMember(ctx, joined.ID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	queueRoomWorktreeNote(t, s, task, worker, "after leaving")
	second, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("second dispatch ready=%t err=%v", ready, err)
	}
	if got := deliveryRoomWorktrees(second); len(got) != 1 || got[0] != taskWorktree {
		t.Fatalf("after leaving JoinedRoomWorktrees = %q, want [%q]", got, taskWorktree)
	}
	if err := s.CancelPreparedDispatch(ctx, second.TurnID); err != nil {
		t.Fatal(err)
	}

	if err := s.AddMember(ctx, joined.ID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	movedWorktree := "/projects/rooms/joined-moved"
	if _, err := s.db.Exec(`UPDATE room_worktree_instance SET canonical_path=? WHERE room_id=? AND machine_id='mch_wake'`, movedWorktree, joined.ID); err != nil {
		t.Fatal(err)
	}
	queueRoomWorktreeNote(t, s, task, worker, "after moved worktree")
	third, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("third dispatch ready=%t err=%v", ready, err)
	}
	wantMoved := sortedStrings([]string{taskWorktree, movedWorktree})
	if got := sortedStrings(deliveryRoomWorktrees(third)); !reflect.DeepEqual(got, wantMoved) {
		t.Fatalf("after moved worktree JoinedRoomWorktrees = %q, want %q", got, wantMoved)
	}
	if err := s.CancelPreparedDispatch(ctx, third.TurnID); err != nil {
		t.Fatal(err)
	}

	movedCheckout := "/projects/agent-moved"
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_wake'`, movedCheckout); err != nil {
		t.Fatal(err)
	}
	queueRoomWorktreeNote(t, s, task, worker, "after moved checkout")
	fourth, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("fourth dispatch ready=%t err=%v", ready, err)
	}
	if fourth.CheckoutPath != movedCheckout {
		t.Fatalf("after moved checkout CheckoutPath = %q, want %q", fourth.CheckoutPath, movedCheckout)
	}
	if got := sortedStrings(deliveryRoomWorktrees(fourth)); !reflect.DeepEqual(got, wantMoved) {
		t.Fatalf("after moved checkout JoinedRoomWorktrees = %q, want %q", got, wantMoved)
	}
	if got := deliveryMainCheckout(fourth); got != mainCheckout {
		t.Fatalf("after moved checkout MainCheckoutPath = %q, want %q", got, mainCheckout)
	}
}

// A special (diagnostic) turn delivery carries the same joined-room worktree list and main checkout path.
func TestPrepareDispatchSpecialTurnCarriesJoinedRoomWorktrees(t *testing.T) {
	s, project, task, worker, _ := wakeFixture(t)
	ctx := context.Background()
	const (
		mainCheckout = "/projects/special-main"
		roomWorktree = "/projects/special-room"
	)
	if _, err := s.db.Exec(`UPDATE project SET folder=? WHERE id=?`, mainCheckout, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path='/projects/special-agent' WHERE id='chk_wake'`); err != nil {
		t.Fatal(err)
	}
	joined, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "special joined", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, joined.ID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	insertRoomWorktreeFixture(t, s, joined.ID, "mch_wake", roomWorktree, "ready")
	if _, err := s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec)
		VALUES ('trn_wt_special',?,'ses_one',0,?,1,'diagnostic','pending')`, worker.ID, task.ID); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("special dispatch ready=%t err=%v", ready, err)
	}
	if delivery.Mode != "diagnostic" {
		t.Fatalf("special dispatch mode = %q, want diagnostic", delivery.Mode)
	}
	if got := deliveryRoomWorktrees(delivery); len(got) != 1 || got[0] != filepath.Clean(roomWorktree) {
		t.Fatalf("special JoinedRoomWorktrees = %q, want [%q]", got, roomWorktree)
	}
	if got := deliveryMainCheckout(delivery); got != mainCheckout {
		t.Fatalf("special MainCheckoutPath = %q, want %q", got, mainCheckout)
	}
}

// A lead keeps the project's main checkout in its joined-room worktree list; only a non-lead drops it.
func TestPrepareDispatchLeadKeepsMainCheckoutInJoinedRoomWorktrees(t *testing.T) {
	s, project, task, _, lead := wakeFixture(t)
	ctx := context.Background()
	const mainCheckout = "/projects/lead-main"
	if _, err := s.db.Exec(`UPDATE project SET folder=? WHERE id=?`, mainCheckout, project.ID); err != nil {
		t.Fatal(err)
	}
	joined, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "lead main", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, joined.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	insertRoomWorktreeFixture(t, s, joined.ID, "mch_wake", mainCheckout, "ready")
	queueRoomWorktreeNote(t, s, task, lead, "lead turn")
	delivery, ready, err := s.PrepareDispatch(ctx, lead.ID, "")
	if err != nil || !ready {
		t.Fatalf("lead dispatch ready=%t err=%v", ready, err)
	}
	if got := deliveryRoomWorktrees(delivery); len(got) != 1 || got[0] != mainCheckout {
		t.Fatalf("lead JoinedRoomWorktrees = %q, want [%q]", got, mainCheckout)
	}
	if got := deliveryMainCheckout(delivery); got != mainCheckout {
		t.Fatalf("lead MainCheckoutPath = %q, want %q", got, mainCheckout)
	}
}
