package protocol

import (
	"testing"

	"github.com/goccy/go-json"
)

// The compaction fields travel with a delivery: the queued manual request id and the compact_session marker must both survive
// the deliver frame, or the supervisor never compacts and a manual request stays queued forever.
func TestDeliveryCarriesTheCompactionFields(t *testing.T) {
	raw, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt", TurnID: "turn", CompactSession: true, CompactRequestID: "cmp_1"}))
	if err != nil {
		t.Fatal(err)
	}
	var back Frame
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	got := back.Delivery()
	if !got.CompactSession || got.CompactRequestID != "cmp_1" {
		t.Fatalf("compaction fields lost on the wire: session=%t request=%q (%s)", got.CompactSession, got.CompactRequestID, raw)
	}
	plain := DeliverFrame(Delivery{AgentID: "agt", TurnID: "turn"})
	rawPlain, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var backPlain Frame
	if err := json.Unmarshal(rawPlain, &backPlain); err != nil {
		t.Fatal(err)
	}
	if gotPlain := backPlain.Delivery(); gotPlain.CompactSession || gotPlain.CompactRequestID != "" {
		t.Fatalf("absent fields must stay absent: session=%t request=%q (%s)", gotPlain.CompactSession, gotPlain.CompactRequestID, rawPlain)
	}
}
