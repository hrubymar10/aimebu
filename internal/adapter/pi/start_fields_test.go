package pi

import (
	"context"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A start refused for a missing field names that field, so the server fault behind it can be told apart.
func TestStartNamesTheEmptySpecFields(t *testing.T) {
	t.Parallel()
	full := adapter.TurnSpec{TurnID: "turn", Agent: adapter.AgentSpec{ID: "agt", Model: "m/x"}, CheckoutPath: "/w", NativeSessionHandle: "h"}
	for _, tc := range []struct {
		name   string
		mutate func(*adapter.TurnSpec)
		want   string
	}{
		{"turn", func(s *adapter.TurnSpec) { s.TurnID = "" }, "empty turn ID"},
		{"agent", func(s *adapter.TurnSpec) { s.Agent.ID = "" }, "empty agent ID"},
		{"checkout", func(s *adapter.TurnSpec) { s.CheckoutPath = "" }, "empty checkout path"},
		{"model", func(s *adapter.TurnSpec) { s.Agent.Model = "" }, "empty model"},
		{"two", func(s *adapter.TurnSpec) { s.TurnID, s.Agent.Model = "", "" }, "empty turn ID, empty model"},
		{"session", func(s *adapter.TurnSpec) { s.NativeSessionHandle = "" }, "empty server session ID"},
	} {
		spec := full
		tc.mutate(&spec)
		a := &Adapter{AllowNative: true}
		_, err := a.Start(context.Background(), spec)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: error = %v, want %q", tc.name, err, tc.want)
		}
	}
}
