package opencode

import (
	"context"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// An effort preference is refused before anything is built or the process
// starts: OpenCode picks an effort with `run --variant <name>`, and no
// model-specific variant names are discovered yet.
func TestEffortPreferenceIsRefusedBeforeLaunch(t *testing.T) {
	effort := "high"
	_, err := (&Adapter{}).Start(context.Background(), adapter.TurnSpec{TurnID: "turn-effort",
		Agent:        adapter.AgentSpec{ID: "agt_effort", Tool: "opencode", Variant: "native", Model: "ollama-cloud/beam", Effort: &effort},
		CheckoutPath: t.TempDir(), Mode: adapter.ModeNormal})
	if err == nil || !strings.Contains(err.Error(), `opencode has no reasoning effort control; clear the agent's effort preference to launch it`) {
		t.Fatalf("refusal = %v", err)
	}
}
