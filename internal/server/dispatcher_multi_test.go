package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestRoutingRoomPersonCloseClosesPairAndRefusesLast(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.createToolAgentNamed(t, "role_leader_default", "lead")
	f.createToolAgentNamed(t, "role_dispatcher_default", "dispa")
	if _, err := f.exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	var route store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		route, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "routing-dispa", Purpose: store.RoomPurposeGeneral, CreatedBy: "usr_test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if route.TeamFlowRoomKey != "routing-dispa" || route.Lifecycle != "open" {
		t.Fatalf("routing room = %+v; want routing-dispa open", route)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: route.ID, AuthorKind: "system", AuthorID: "system", Body: "kept routing history"}); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+route.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	var failure struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure.Error != "last_dispatcher" || !strings.Contains(failure.Message, "add another dispatcher or change the flow") {
		t.Fatalf("last dispatcher close = %d %+v; want 409 last_dispatcher with remedy", resp.StatusCode, failure)
	}
	if got, err := f.db.RoomByID(t.Context(), route.ID); err != nil || got.Lifecycle != "open" {
		t.Fatalf("refused close changed routing room = %+v err=%v", got, err)
	}
	f.createToolAgentNamed(t, "role_dispatcher_default", "dispb")
	resp = f.request(http.MethodPost, "/api/rooms/"+route.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	var closed store.Room
	if err := json.NewDecoder(resp.Body).Decode(&closed); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 202 || closed.Lifecycle != "closed" || closed.LifecycleRev != 2 {
		t.Fatalf("pair close route = %d %+v; want 202 closed", resp.StatusCode, closed)
	}
	if got, err := f.db.RoomByID(t.Context(), route.ID); err != nil || got.Lifecycle != "closed" {
		t.Fatalf("closed routing room row = %+v err=%v; want closed row kept", got, err)
	}
	messages, err := f.db.ListMessagesAfter(t.Context(), route.ID, 0)
	if err != nil || len(messages) != 1 || messages[0].Body != "kept routing history" {
		t.Fatalf("routing history = %+v err=%v; want kept", messages, err)
	}
	resp = f.request(http.MethodPost, "/api/rooms/"+route.ID+"/reopen", map[string]any{"lifecycle_rev": closed.LifecycleRev}, true)
	var reopen struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reopen); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || reopen.Error != "track_closed" {
		t.Fatalf("reopen closed routing room = %d %+v; want 409 track_closed", resp.StatusCode, reopen)
	}
}

func TestFlowRoomAndLeadHomePersonCloseRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, _ := f.createToolAgentNamed(t, "role_leader_default", "lead")
	var homeRoom store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		homeRoom, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "lead home task", Purpose: store.RoomPurposeTask, CreatedBy: "usr_test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE agent SET home_room_id=?,desired='active',observed='idle' WHERE id=?`, homeRoom.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+homeRoom.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	var failure struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure.Error != "lead_home_room" || !strings.Contains(failure.Message, "home room") {
		t.Fatalf("close lead home via person route = %d %+v; want 409 lead_home_room", resp.StatusCode, failure)
	}
	if got, err := f.db.RoomByID(t.Context(), homeRoom.ID); err != nil || got.Lifecycle != "open" {
		t.Fatalf("lead home room after refused close = %+v err=%v", got, err)
	}
	var flowRoom store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		flowRoom, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "flow general", Purpose: store.RoomPurposeGeneral, CreatedBy: "usr_test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE room SET team_flow_room_key='general' WHERE id=?`, flowRoom.ID); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodPost, "/api/rooms/"+flowRoom.ID+"/close", map[string]any{"lifecycle_rev": 0}, true)
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure.Error != "flow_room" {
		t.Fatalf("close flow room via person route = %d %+v; want 409 flow_room", resp.StatusCode, failure)
	}
	resp = f.request(http.MethodDelete, "/api/rooms/"+flowRoom.ID, nil, true)
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure.Error != "flow_room" {
		t.Fatalf("delete flow room = %d %+v; want 409 flow_room", resp.StatusCode, failure)
	}
}

func TestLastDispatcherDeleteRefusedAndPairClosesOnRemove(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.createToolAgentNamed(t, "role_leader_default", "lead")
	dispA, _ := f.createToolAgentNamed(t, "role_dispatcher_default", "dispa")
	if _, err := f.exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	var route store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		route, err = tx.CreateRoom(store.Room{ProjectID: f.project.ID, Kind: "task", Title: "routing-dispa", Purpose: store.RoomPurposeGeneral, CreatedBy: "usr_test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, dispA.ID); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodDelete, "/api/agents/"+dispA.ID, nil, true)
	var failure struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || failure.Error != "last_dispatcher" || !strings.Contains(failure.Message, "add another dispatcher or change the flow") {
		t.Fatalf("delete last dispatcher = %d %+v; want 409 last_dispatcher", resp.StatusCode, failure)
	}
	if info, err := f.db.AgentRemovalInfo(t.Context(), dispA.ID); err != nil || info.Slug != "dispa" {
		t.Fatalf("refused delete revoked dispatcher = %+v err=%v", info, err)
	}
	f.createToolAgentNamed(t, "role_dispatcher_default", "dispb")
	resp = f.request(http.MethodDelete, "/api/agents/"+dispA.ID, nil, true)
	var removed struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&removed); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || removed.AgentID != dispA.ID {
		t.Fatalf("delete dispatcher with another live = %d %+v; want 200", resp.StatusCode, removed)
	}
	if got, err := f.db.RoomByID(t.Context(), route.ID); err != nil || got.Lifecycle != "closed" {
		t.Fatalf("routing room after removing dispatched pair = %+v err=%v; want closed pair room kept", got, err)
	}
}
