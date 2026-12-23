package protocol

import (
	"bytes"
	"testing"

	"github.com/goccy/go-json"
)

// The session's canonical working directory travels with a delivery: without
// the copy the field never crosses the wire, every resume sees an empty cwd
// and the lost-directory decision cannot fire at all.
func TestDeliveryCarriesTheNativeSessionCWD(t *testing.T) {
	raw, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt", TurnID: "turn", NativeSessionCWD: "/checkouts/room"}))
	if err != nil {
		t.Fatal(err)
	}
	var back Frame
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Delivery().NativeSessionCWD; got != "/checkouts/room" {
		t.Fatalf("cwd read back %q, want /checkouts/room (frame: %s)", got, raw)
	}
	plain, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt", TurnID: "turn"}))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(plain, []byte("native_session_cwd")) {
		t.Fatalf("an absent cwd must stay absent: %s", plain)
	}
}
