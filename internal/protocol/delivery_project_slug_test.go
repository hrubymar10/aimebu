package protocol

import (
	"reflect"
	"testing"

	"github.com/goccy/go-json"
)

// setField finds the named field through reflection so the test compiles
// against a tree that does not have the field yet (it must fail there at
// run time, not at build time).
func setField(t *testing.T, value any, name, text string) {
	t.Helper()
	field := reflect.ValueOf(value).Elem().FieldByName(name)
	if !field.IsValid() {
		t.Fatalf("%s has no %s field", reflect.TypeOf(value).Elem(), name)
	}
	field.SetString(text)
}

func getField(t *testing.T, value any, name string) string {
	t.Helper()
	field := reflect.ValueOf(value).Elem().FieldByName(name)
	if !field.IsValid() {
		t.Fatalf("%s has no %s field", reflect.TypeOf(value).Elem(), name)
	}
	return field.String()
}

func TestDeliveryProjectSlugCrossesTheWire(t *testing.T) {
	t.Parallel()
	delivery := Delivery{AgentID: "agt_a", TurnID: "turn_a"}
	setField(t, &delivery, "ProjectSlug", "smoke")
	data, err := json.Marshal(DeliverFrame(delivery))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["project_slug"]) != `"smoke"` {
		t.Fatalf("project_slug missing or wrong on the frame: %s", data)
	}
	var frame Frame
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatal(err)
	}
	if got := getField(t, &frame, "ProjectSlug"); got != "smoke" {
		t.Fatalf("project slug on the frame: %q", got)
	}
	got := frame.Delivery()
	if gotSlug := getField(t, &got, "ProjectSlug"); gotSlug != "smoke" {
		t.Fatalf("project slug after the wire: %q", gotSlug)
	}
	// A delivery without the slug (an older server) stays off the wire and empty.
	data, err = json.Marshal(DeliverFrame(Delivery{AgentID: "agt_a", TurnID: "turn_b"}))
	if err != nil {
		t.Fatal(err)
	}
	fields = map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["project_slug"]; ok {
		t.Fatalf("empty slug serialized: %s", data)
	}
	var bare Frame
	if err := json.Unmarshal(data, &bare); err != nil {
		t.Fatal(err)
	}
	if got := getField(t, &bare, "ProjectSlug"); got != "" {
		t.Fatalf("bare frame grew a slug: %q", got)
	}
}
