package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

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
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_reorient',?,?,?,'agent',?,'question',?)`, project.ID, task.ID, worker.ID, worker.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	block, reads, err := s.Reorientation(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{worker.ID, homeID, task.ID, "current home event", "current route event", "cmd_reorient", "inb_reorient"} {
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
