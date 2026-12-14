package protocol

import (
	"reflect"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The providers of a delivery survive the wire in both directions, and a delivery without any adds no field (an older supervisor sees
// the frame it always saw).
func TestDeliveryProvidersCrossTheWire(t *testing.T) {
	t.Parallel()
	provider := adapter.CustomProvider{ID: "corp-llm", Name: "Corp", NPM: "@ai-sdk/openai-compatible", BaseURL: "https://llm.example.com/v1", KeyEnv: "CORP_KEY",
		ContextTokens: 128000, Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast"}}}
	frame := DeliverFrame(Delivery{AgentID: "agt_a", TurnID: "turn_a", Providers: []adapter.CustomProvider{provider}})
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	var back Frame
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Delivery().Providers; len(got) != 1 || !reflect.DeepEqual(got[0], provider) {
		t.Fatalf("providers after the wire: %+v", got)
	}
	plain, err := json.Marshal(DeliverFrame(Delivery{AgentID: "agt_a", TurnID: "turn_a"}))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(plain, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["providers"]; ok {
		t.Fatalf("a delivery without providers carries the field: %s", plain)
	}
}

// The provider-id capability crosses the hello wire, and an older hello that only says supports_providers does not claim it.
func TestHelloProviderIDsCrossTheWire(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(Frame{V: Version, Type: Hello, SupportsProviders: true, SupportsProviderIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	var back Frame
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !back.SupportsProviders || !back.SupportsProviderIDs {
		t.Fatalf("provider-id capability after the wire: %+v (%s)", back, data)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["supports_provider_ids"]) != "true" {
		t.Fatalf("supports_provider_ids missing from hello: %s", data)
	}
	old, err := json.Marshal(Frame{V: Version, Type: Hello, SupportsProviders: true})
	if err != nil {
		t.Fatal(err)
	}
	var oldBack Frame
	if err := json.Unmarshal(old, &oldBack); err != nil {
		t.Fatal(err)
	}
	if !oldBack.SupportsProviders || oldBack.SupportsProviderIDs {
		t.Fatalf("an old provider hello claims provider ids: %+v (%s)", oldBack, old)
	}
}
