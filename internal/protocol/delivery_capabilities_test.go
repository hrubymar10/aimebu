package protocol

import (
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func TestDeliveryCapabilitiesCrossTheWire(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, field    string
		lead, reviewer bool
	}{
		{name: "leader", field: "agent_is_lead", lead: true},
		{name: "reviewer", field: "agent_is_reviewer", reviewer: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt_a", TurnID: "turn_a", AgentIsLead: test.lead, AgentIsReviewer: test.reviewer}))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields[test.field]; !ok {
				t.Fatalf("%s missing from delivery frame: %s", test.field, data)
			}
			var frame Frame
			if err := json.Unmarshal(data, &frame); err != nil {
				t.Fatal(err)
			}
			got := frame.Delivery()
			if got.AgentIsLead != test.lead || got.AgentIsReviewer != test.reviewer {
				t.Fatalf("delivery capabilities after wire: lead=%t reviewer=%t", got.AgentIsLead, got.AgentIsReviewer)
			}
		})
	}
}

func TestCompactionSettingCrossesDeliveryFrame(t *testing.T) {
	want := &adapter.CompactionSetting{Tokens: 180000, CapTokens: 730000, Source: "agent"}
	raw, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt_a", TurnID: "turn_a", Compaction: want}))
	if err != nil {
		t.Fatal(err)
	}
	var frame Frame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	got := frame.Delivery().Compaction
	if got == nil || got.Tokens != want.Tokens || got.CapTokens != want.CapTokens || got.Source != want.Source {
		t.Fatalf("wire=%+v", got)
	}
}
