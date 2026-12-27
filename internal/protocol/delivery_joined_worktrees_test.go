package protocol

import (
	"reflect"
	"testing"

	"github.com/goccy/go-json"
)

func setDeliveryWorktreeFields(d *Delivery, joined []string, mainCheckout string) {
	value := reflect.ValueOf(d).Elem()
	if field := value.FieldByName("JoinedRoomWorktrees"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(joined))
	}
	if field := value.FieldByName("MainCheckoutPath"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(mainCheckout))
	}
}

func stringSliceField(value any, name string) []string {
	field := reflect.ValueOf(value).FieldByName(name)
	if !field.IsValid() || field.Type() != reflect.TypeOf([]string(nil)) || field.IsNil() {
		return nil
	}
	return field.Interface().([]string)
}

func stringField(value any, name string) string {
	field := reflect.ValueOf(value).FieldByName(name)
	if !field.IsValid() || field.Kind() != reflect.String {
		return ""
	}
	return field.String()
}

func TestDeliverFrameCarriesJoinedRoomWorktrees(t *testing.T) {
	joined := []string{"/checkouts/room-one", "/checkouts/room-two"}
	delivery := Delivery{AgentID: "agt_a", TurnID: "turn_a"}
	setDeliveryWorktreeFields(&delivery, joined, "/checkouts/main")
	raw, err := json.Marshal(DeliverFrame(delivery))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["joined_room_worktrees"]; !ok {
		t.Fatalf("deliver frame has no joined_room_worktrees: %s", raw)
	}
	if got := wire["main_checkout_path"]; got != "/checkouts/main" {
		t.Fatalf("deliver frame main_checkout_path = %v, want /checkouts/main: %s", got, raw)
	}
	var frame Frame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	back := frame.Delivery()
	if got := stringSliceField(back, "JoinedRoomWorktrees"); !reflect.DeepEqual(got, joined) {
		t.Fatalf("Frame.Delivery JoinedRoomWorktrees = %q, want %q", got, joined)
	}
	if got := stringField(back, "MainCheckoutPath"); got != "/checkouts/main" {
		t.Fatalf("Frame.Delivery MainCheckoutPath = %q, want /checkouts/main", got)
	}
	plain, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt_a", TurnID: "turn_b"}))
	if err != nil {
		t.Fatal(err)
	}
	var plainWire map[string]any
	if err := json.Unmarshal(plain, &plainWire); err != nil {
		t.Fatal(err)
	}
	if _, ok := plainWire["joined_room_worktrees"]; ok {
		t.Fatalf("empty joined worktrees should be omitted: %s", plain)
	}
	if _, ok := plainWire["main_checkout_path"]; ok {
		t.Fatalf("empty main checkout path should be omitted: %s", plain)
	}
}
