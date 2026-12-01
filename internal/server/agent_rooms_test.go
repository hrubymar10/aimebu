package server

import (
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestLeadRoomToolsCreateListAndClose(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	_, workerKey := f.createToolAgentNamed(t, "role_worker_default", "worker")
	var homeID string
	allRooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range allRooms {
		if item.Kind == "home" {
			homeID = item.ID
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.AddMember(homeID, "agent", lead.ID)
	}); err != nil {
		t.Fatal(err)
	}
	create := map[string]string{"title": "New task"}
	resp := f.toolPost(t, "/api/agent/rooms", workerKey, "worker-create", create)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker created room: %d", resp.StatusCode)
	}
	resp = f.toolPost(t, "/api/agent/rooms", key, "create-1", create)
	var room store.Room
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || room.ParentID != homeID || room.CreatedBy != lead.ID || room.Kind != "task" {
		t.Fatalf("created status=%d room=%+v", resp.StatusCode, room)
	}
	resp = f.toolPost(t, "/api/agent/rooms", key, "create-1", create)
	var replay store.Room
	if err := json.NewDecoder(resp.Body).Decode(&replay); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || replay.ID != room.ID {
		t.Fatalf("create replay status=%d room=%+v", resp.StatusCode, replay)
	}
	resp = f.toolPost(t, "/api/agent/rooms", key, "create-1", map[string]string{"title": "Different"})
	resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("key conflict status=%d", resp.StatusCode)
	}
	rooms, err := f.db.RoomsForAgent(t.Context(), lead.ID, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	joined := false
	for _, item := range rooms {
		if item.ID == room.ID {
			joined = true
		}
	}
	if !joined {
		t.Fatalf("lead not joined to task: %+v", rooms)
	}
	notices, err := f.db.ListMessagesAfter(t.Context(), homeID, 0)
	if err != nil {
		t.Fatal(err)
	}
	created := 0
	for _, message := range notices {
		if strings.Contains(message.Body, "created task room #"+room.ID) {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("create notices=%d", created)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", workerKey, "worker-close", map[string]any{"lifecycle_rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker closed room: %d", resp.StatusCode)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", key, "close-1", map[string]any{"lifecycle_rev": 0})
	var closing struct {
		store.Room
		GraceSeconds *int   `json:"grace_seconds"`
		ClosesAt     string `json:"closes_at"`
		Controls     []any  `json:"controls"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&closing); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 202 || closing.Room.Lifecycle != "closing" || closing.Room.LifecycleRev != 1 {
		t.Fatalf("close status=%d room=%+v", resp.StatusCode, closing.Room)
	}
	if closing.Controls != nil {
		t.Fatalf("close answer carries controls: %+v", closing.Controls)
	}
	if closing.GraceSeconds == nil || *closing.GraceSeconds != 30 {
		t.Fatalf("close grace seconds=%v", closing.GraceSeconds)
	}
	deadline, err := time.Parse(time.RFC3339, closing.ClosesAt)
	if err != nil {
		t.Fatalf("close closes_at=%q err=%v", closing.ClosesAt, err)
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > 31*time.Second {
		t.Fatalf("close closes_at not within the grace period: %v", remaining)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", key, "close-1", map[string]any{"lifecycle_rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("close replay status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", key, "close-stale", map[string]any{"lifecycle_rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("stale close status=%d", resp.StatusCode)
	}
	notices, err = f.db.ListMessagesAfter(t.Context(), homeID, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := 0
	for _, message := range notices {
		if strings.Contains(message.Body, "archived task room #"+room.ID) {
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("close notices=%d", closed)
	}
	if _, failures, err := f.db.AdvanceRoomClosures(t.Context(), 0); err != nil || len(failures) != 0 {
		t.Fatalf("final advance failures=%+v err=%v", failures, err)
	}
	archived, err := f.db.RoomByID(t.Context(), room.ID)
	if err != nil || archived.Lifecycle != "closed" {
		t.Fatalf("archive result=%+v err=%v", archived, err)
	}
}

func TestLeadCreateSubroomRequiresParentMembership(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	other, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Other", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	// The lead joins every project room automatically; a room it has left is one it is not in.
	if err := f.db.RemoveMember(t.Context(), other.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/rooms", key, "outside", map[string]string{"title": "Child", "parent_id": other.ID})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("unjoined parent status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, "/api/agent/rooms", key, "inside", map[string]string{"title": "Child", "parent_id": f.room.ID})
	var child store.Room
	if err := json.NewDecoder(resp.Body).Decode(&child); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || child.ParentID != f.room.ID || child.CreatedBy != lead.ID {
		t.Fatalf("child status=%d room=%+v", resp.StatusCode, child)
	}
}

func TestCloseRoomToolRefusesAnActiveLeadHomeRoom(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The join rule no longer adopts a room for a lead: its home is set at
	// spawn (the project home room) or by direct repair, so the fixture seats
	// the lead in the task room it tries to close directly (the sibling
	// close tests do the same). The close would stop the lead itself, and a
	// stopped lead cannot be resumed.
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "selfclosinglead")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.room.ID, lead.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/rooms/"+f.room.ID+"/close", leadKey, "own-home-close", map[string]any{"lifecycle_rev": 0})
	var failure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure["error"] != "lead_home_room" || failure["message"] != "this room cannot be closed while it is selfclosinglead's home room (an active lead or dispatcher whose resume would be refused)" {
		t.Fatalf("lead home room close status=%d failure=%v", resp.StatusCode, failure)
	}
	room, err := f.db.RoomByID(t.Context(), f.room.ID)
	if err != nil || room.Lifecycle != "open" {
		t.Fatalf("refused close changed the room: %+v err=%v", room, err)
	}
	_ = lead
}

func TestCloseRoomToolReplaysAnOldFormatStoredRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "oldrowlead")
	_, _ = f.createToolAgentNamed(t, "role_worker_default", "oldrowworker")
	seatLeadInHome(t, f, lead.ID)
	resp := f.toolPost(t, "/api/agent/rooms/"+f.room.ID+"/close", leadKey, "old-row-close", map[string]any{"lifecycle_rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("close status=%d", resp.StatusCode)
	}
	// Replace the stored blob with the nested shape an older build wrote.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE request_key SET result_json=? WHERE actor_kind='agent' AND kind='room_close'`,
			`{"room":{"id":"`+f.room.ID+`","lifecycle":"closing","lifecycle_rev":1},"controls":[]}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+f.room.ID+"/close", leadKey, "old-row-close", map[string]any{"lifecycle_rev": 0})
	defer resp.Body.Close()
	var replay struct {
		store.Room
		GraceSeconds *int `json:"grace_seconds"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&replay); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 202 || replay.ID != f.room.ID || replay.Lifecycle != "closing" || replay.LifecycleRev != 1 {
		t.Fatalf("old-format replay status=%d room=%+v", resp.StatusCode, replay.Room)
	}
	if replay.GraceSeconds != nil {
		t.Fatalf("old-format replay carries grace: %v", *replay.GraceSeconds)
	}
}

func TestCloseRoomToolCascadeRefusesALeadHomeChild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "cascadelead")
	_, _ = f.createToolAgentNamed(t, "role_worker_default", "cascadeworker")
	seatLeadInHome(t, f, lead.ID)
	// A child task room is the home room of a second lead.
	child, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "child", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	lead2, _ := f.createToolAgentNamed(t, "role_leader_default", "childlead")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, child.ID, lead2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A cascade close refuses: the child's active lead would be stopped by
	// its own home room closing, and cannot be resumed.
	resp := f.toolPost(t, "/api/agent/rooms/"+f.room.ID+"/close", leadKey, "cascade-yes", map[string]any{"lifecycle_rev": 0, "cascade": true})
	var failure map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure["error"] != "lead_home_room" || failure["message"] != "this room cannot be closed while it is childlead's home room (an active lead or dispatcher whose resume would be refused)" {
		t.Fatalf("cascade close status=%d failure=%v", resp.StatusCode, failure)
	}
	room, err := f.db.RoomByID(t.Context(), f.room.ID)
	if err != nil || room.Lifecycle != "open" {
		t.Fatalf("refused cascade changed the room: %+v err=%v", room, err)
	}
	if childRoom, err := f.db.RoomByID(t.Context(), child.ID); err != nil || childRoom.Lifecycle != "open" {
		t.Fatalf("refused cascade changed the child: %+v err=%v", childRoom, err)
	}
}
