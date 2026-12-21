package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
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
	rooms, err := f.db.RoomsForAgent(t.Context(), lead.ID, f.project.ID, "")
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
	var stale struct {
		Error        string `json:"error"`
		LifecycleRev int64  `json:"lifecycle_rev"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stale); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || stale.Error != "stale_rev" || stale.LifecycleRev != 1 {
		t.Fatalf("stale close status=%d body=%+v", resp.StatusCode, stale)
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

// A caller that names a parent gets a room under the home room all the same, and the answer shows the home room as the parent: a lead through
// create_room (even a parent it is not a member of) and a person through the room route.
// A stale close_room 409 names the room's current lifecycle_rev, so the caller can retry without reading the whole list.
func TestCloseRoomToolStaleRevCarriesCurrentRev(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/rooms", key, "create-stale-rev", map[string]string{"title": "Stale rev room"})
	var room store.Room
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("create status=%d", resp.StatusCode)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", key, "close-stale-rev", map[string]any{"lifecycle_rev": 5})
	var stale struct {
		Error        string `json:"error"`
		LifecycleRev int64  `json:"lifecycle_rev"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stale); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || stale.Error != "stale_rev" || stale.LifecycleRev != 0 {
		t.Fatalf("stale tool close status=%d body=%+v", resp.StatusCode, stale)
	}
}

// list_rooms answers one room alone with a room_id filter (its lifecycle_rev without the whole list), and an empty list for an
// unknown id; the whole list comes back without the filter. A room whose caller is not a member answers empty at the store
// (TestRoomsForAgentReportsPurpose), since rooms auto-join the project's leads.
func TestListRoomsToolFiltersByRoomID(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/rooms", key, "filter-create", map[string]string{"title": "Filtered room"})
	var room store.Room
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("create status=%d", resp.StatusCode)
	}
	list := func(roomID string) []store.Room {
		t.Helper()
		path := "/api/agent/rooms"
		if roomID != "" {
			path += "?room_id=" + roomID
		}
		resp := f.toolRequest(t, path, key)
		var out struct {
			Rooms []store.Room `json:"rooms"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("list status=%d", resp.StatusCode)
		}
		return out.Rooms
	}
	all := list("")
	found := false
	for _, item := range all {
		if item.ID == room.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("created room missing from the full list: %+v", all)
	}
	one := list(room.ID)
	if len(one) != 1 || one[0].ID != room.ID || one[0].LifecycleRev != room.LifecycleRev {
		t.Fatalf("filtered list=%+v, want the one room at rev %d", one, room.LifecycleRev)
	}
	if got := list("room_unknown"); len(got) != 0 {
		t.Fatalf("unknown room_id list=%+v, want empty", got)
	}
}

func TestCreateRoomIgnoresTheNamedParent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	other, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Other", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemoveMember(t.Context(), other.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	homeID := homeRoomID(t, f)
	for name, parent := range map[string]string{"foreign": other.ID, "task": f.room.ID, "none": ""} {
		resp := f.toolPost(t, "/api/agent/rooms", key, "lead-"+name, map[string]string{"title": "Child " + name, "parent_id": parent})
		var child store.Room
		if err := json.NewDecoder(resp.Body).Decode(&child); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 201 || child.ParentID != homeID || child.Depth != 1 || child.CreatedBy != lead.ID {
			t.Fatalf("lead, parent %s: status=%d room=%+v want parent %s", name, resp.StatusCode, child, homeID)
		}
		resp = f.request("POST", "/api/projects/"+f.project.ID+"/rooms", map[string]string{"title": "Person " + name, "parent_id": parent}, true)
		var made store.Room
		if err := json.NewDecoder(resp.Body).Decode(&made); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 201 || made.ParentID != homeID || made.Depth != 1 {
			t.Fatalf("person, parent %s: status=%d room=%+v want parent %s", name, resp.StatusCode, made, homeID)
		}
	}
}

// homeRoomID is the project's home room.
func homeRoomID(t *testing.T, f *fixture) string {
	t.Helper()
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.Kind == "home" {
			return room.ID
		}
	}
	t.Fatal("no home room")
	return ""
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

// Task rooms never nest, so a cascade close of one is the same as a plain close: a task room made "under" another is its sibling, closing the
// first leaves it open, and the other room's lead keeps its home.
func TestCloseRoomToolCascadeDoesNotReachSiblingRooms(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "cascadelead")
	seatLeadInHome(t, f, lead.ID)
	sibling, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "sibling", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	lead2, _ := f.createToolAgentNamed(t, "role_leader_default", "siblinglead")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, sibling.ID, lead2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/rooms/"+f.room.ID+"/close", leadKey, "cascade-flat", map[string]any{"lifecycle_rev": 0, "cascade": true})
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("cascade close of a task room: %d", resp.StatusCode)
	}
	if siblingRoom, err := f.db.RoomByID(t.Context(), sibling.ID); err != nil || siblingRoom.Lifecycle != "open" || siblingRoom.ParentID != homeRoomID(t, f) {
		t.Fatalf("closing a room reached its sibling: %+v err=%v", siblingRoom, err)
	}
}

// The close_room answer carries the room as stored: its purpose and its
// member and message counts, not zero values dressed up by the marshaler's
// defaults.
func TestCloseRoomAnswerCarriesPurposeAndCounts(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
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
	resp := f.toolPost(t, "/api/agent/rooms", key, "create-research", map[string]string{"title": "Investigate", "purpose": "research"})
	var room store.Room
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || room.Purpose != "research" {
		t.Fatalf("created status=%d room=%+v", resp.StatusCode, room)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_owner", Body: "the question to investigate"}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", key, "close-research", map[string]any{"lifecycle_rev": 0})
	var closing struct {
		store.Room
		GraceSeconds *int   `json:"grace_seconds"`
		ClosesAt     string `json:"closes_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&closing); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("close status=%d body=%+v", resp.StatusCode, closing.Room)
	}
	if closing.Room.Purpose != "research" {
		t.Fatalf("close answer purpose=%q, want research", closing.Room.Purpose)
	}
	if closing.Room.MessageCount < 1 {
		t.Fatalf("close answer message_count=%d, want the room's messages", closing.Room.MessageCount)
	}
	if closing.Room.MemberCount < 1 {
		t.Fatalf("close answer member_count=%d, want the room's members", closing.Room.MemberCount)
	}
}

// The answer of the turn that closed the room itself commits into the closing
// room: the room_closing event records the closing turn and actor, so the
// closing note is not held as room_closed and no person gets a
// delivery-failed item. A later turn by the same agent and a person-initiated
// close keep the hold.
func TestCloseRoomToolLetsTheClosingTurnAnswerCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	ctx := t.Context()
	resp := f.toolPost(t, "/api/agent/rooms", key, "create-closing", map[string]string{"title": "Closing"})
	var room store.Room
	if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("created status=%d", resp.StatusCode)
	}
	answerTo := func(turn store.Turn, body string) store.AnswerReceipt {
		t.Helper()
		raw := `{"messages":[{"room":"` + room.ID + `","body":"` + body + `"}]}`
		parsed, err := answer.Parse([]byte(raw), false)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(raw))
		receipt, err := f.db.ApplyAnswer(ctx, store.AnswerInput{TurnID: turn.ID, AgentID: turn.AgentID, Generation: turn.Generation,
			Digest: hex.EncodeToString(digest[:]), Candidate: []byte(raw), Parsed: &parsed})
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	// Only one active turn per agent (the turn_one_active_per_agent index),
	// so each later turn leaves the previous one first.
	recordTurn := func(generation int) store.Turn {
		t.Helper()
		session := fmt.Sprintf("ses_closing-%d", generation)
		var turn store.Turn
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=? AND exec IN ('pending','running')`, lead.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,?,'fresh_with_history',?)`, session, lead.ID, generation, "2026-10-13T00:00:00.000000000Z"); err != nil {
				return err
			}
			var err error
			turn, err = tx.RecordTurn(store.Turn{AgentID: lead.ID, SessionID: session, Generation: generation, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return turn
	}
	turn := recordTurn(0)
	resp = f.toolPost(t, "/api/agent/rooms/"+room.ID+"/close", key, "close-closing", map[string]any{"lifecycle_rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("close status=%d", resp.StatusCode)
	}
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var closingTurn, closingActor string
	if err := reader.QueryRow(`SELECT COALESCE(json_extract(payload_json,'$.turn_id'),''),COALESCE(json_extract(payload_json,'$.actor_id'),'') FROM event WHERE room_id=? AND kind='room_closing' ORDER BY seq DESC LIMIT 1`, room.ID).Scan(&closingTurn, &closingActor); err != nil {
		t.Fatal(err)
	}
	if closingTurn != turn.ID || closingActor != lead.ID {
		t.Fatalf("room_closing must record the closing turn and actor: turn=%q actor=%q", closingTurn, closingActor)
	}
	receipt := answerTo(turn, "closing note")
	if receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("the closing turn's answer must commit into the closing room: receipt=%+v", receipt)
	}
	var failed int
	if err := reader.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='delivery_failed' AND state='open'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != 0 {
		t.Fatalf("a person got a delivery-failed item for the closing note")
	}
	messages, err := f.db.ListMessagesAfter(ctx, room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var posted bool
	for _, message := range messages {
		if message.AuthorKind == "agent" && message.AuthorID == lead.ID && strings.Contains(message.Body, "closing note") {
			posted = true
		}
	}
	if !posted {
		t.Fatalf("the closing note is not in the room: %+v", messages)
	}
	later := recordTurn(1)
	if receipt := answerTo(later, "too late"); receipt.Result != "held" || receipt.HeldReason != "room_closed" {
		t.Fatalf("a later turn must stay held: receipt=%+v", receipt)
	}
	// A person-initiated close records no turn, so the agent's answer stays held.
	resp2 := f.request(http.MethodPost, "/api/projects/"+f.project.ID+"/rooms", map[string]string{"title": "Person closed"}, true)
	var person store.Room
	if err := json.NewDecoder(resp2.Body).Decode(&person); err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 201 {
		t.Fatalf("person room status=%d", resp2.StatusCode)
	}
	resp2 = f.request(http.MethodPost, "/api/rooms/"+person.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	resp2.Body.Close()
	if resp2.StatusCode != 202 {
		t.Fatalf("person close status=%d", resp2.StatusCode)
	}
	personTurn := recordTurn(2)
	if receipt := answerTo(personTurn, "anyone there"); receipt.Result != "held" || receipt.HeldReason != "room_closed" {
		t.Fatalf("a person-closed room must keep the hold: receipt=%+v", receipt)
	}
}
