package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

func TestReorientationListsOpenAttentionCardWithProposedAnswers(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	// A task room: the reorientation history quotes only home and routing rooms, so a card here can reach the snapshot only through the
	// unanswered-asks listing.
	task, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "card room", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, task.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Pick the storage backend","needs_attention":true,"proposed_answers":["postgres","sqlite"]}]}`, task.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	var state, kind string
	var no int64
	if err := s.db.QueryRow(`SELECT i.state,i.kind,m.no FROM inbox_item i JOIN message m ON m.id=i.message_id WHERE i.message_id=?`, receipt.MessageIDs[0]).Scan(&state, &kind, &no); err != nil {
		t.Fatal(err)
	}
	if state != "open" || kind != "question" {
		t.Fatalf("card item state=%q kind=%q", state, kind)
	}
	block, _, err := s.Reorientation(ctx, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("- #%d in %s, open ", no, task.ID)
	if !strings.Contains(block, want) || !strings.Contains(block, "Pick the storage backend") {
		t.Fatalf("reorientation lacks the open attention card line %q:\n%s", want, block)
	}
	var itemID string
	if err := s.db.QueryRow(`SELECT id FROM inbox_item WHERE message_id=?`, receipt.MessageIDs[0]).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(block, "\n") {
		if strings.Contains(line, "Pick the storage backend") && strings.Contains(line, itemID) {
			t.Fatalf("ask line still carries the inbox item id: %q", line)
		}
	}
	if err := s.WithdrawAgentAskByNo(ctx, no, f.agent.ID, "moot"); err != nil {
		t.Fatal(err)
	}
	block, _, err = s.Reorientation(ctx, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(block, "Pick the storage backend") {
		t.Fatalf("withdrawn card still listed:\n%s", block)
	}
}

func TestReorientationReadsCurrentRoomsMessagesJobsAndAsks(t *testing.T) {
	s, project, task, worker, lead := wakeFixture(t)
	ctx := context.Background()
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	homeID := home.ID
	if err := s.AddMember(ctx, homeID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, homeID, "agent", worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: homeID, AuthorKind: "system", AuthorID: "system", Body: "current home event"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: task.ID, AuthorKind: "system", AuthorID: "system", Body: "current route event"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,log_path,created_at)
		VALUES ('cmd_reorient',?,0,'mch_wake',?,?, 'test gate','true','/tmp/wake',60,'running','/tmp/log',?)`, worker.ID, project.ID, task.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	askMessage, err := s.InsertMessage(ctx, Message{RoomID: task.ID, AuthorKind: "agent", AuthorID: worker.ID, Body: "which deploy target?"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_reorient',?,?,?,?,'agent',?,'question',?)`, project.ID, task.ID, askMessage.ID, worker.ID, worker.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	block, reads, err := s.Reorientation(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{worker.ID, homeID, task.ID, "current home event", "current route event", "cmd_reorient", fmt.Sprintf("#%d in %s", askMessage.No, task.ID)} {
		if !strings.Contains(block, want) {
			t.Errorf("snapshot lacks %q: %s", want, block)
		}
	}
	if len(reads) != 2 || !slices.Contains(reads, homeID) || !slices.Contains(reads, task.ID) {
		t.Fatalf("reads=%v", reads)
	}
	if strings.Contains(block, "Handbook Current state") {
		t.Fatal("worker received lead handbook")
	}
	leadBlock, _, err := s.Reorientation(ctx, lead.ID)
	if err != nil || !strings.Contains(leadBlock, "Handbook Current state") || !strings.Contains(leadBlock, "Open backlog") {
		t.Fatalf("lead snapshot=%q err=%v", leadBlock, err)
	}
}

func TestObservedCompactionReorientsNextTurnOnce(t *testing.T) {
	s, _, room, worker, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='codex' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one start"}); err != nil {
		t.Fatal(err)
	}
	first, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("first ready=%t err=%v", ready, err)
	}
	frame := []byte(`{"type":"compaction","compaction":{}}`)
	if err := s.RecordTurnEvent(ctx, first.TurnID, worker.ID, "compact-reorientation", "compaction", "", frame); err != nil {
		t.Fatal(err)
	}
	settle := func(id string) {
		if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled' WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, worker.ID); err != nil {
			t.Fatal(err)
		}
	}
	settle(first.TurnID)
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one continue"}); err != nil {
		t.Fatal(err)
	}
	second, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("second ready=%t err=%v", ready, err)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(second.Context, &data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data["reorientation"]), worker.ID) || !strings.Contains(string(data["reorientation"]), room.ID) {
		t.Fatalf("second context=%s", second.Context)
	}
	settle(second.TurnID)
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@one again"}); err != nil {
		t.Fatal(err)
	}
	third, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("third ready=%t err=%v", ready, err)
	}
	data = nil
	if err := json.Unmarshal(third.Context, &data); err != nil {
		t.Fatal(err)
	}
	if _, ok := data["reorientation"]; ok {
		t.Fatalf("third context repeats block: %s", third.Context)
	}
}
