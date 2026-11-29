package vibe

import (
	"context"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// An effort preference is refused before anything is built or the process
// starts: Vibe has per-model thinking configuration and VIBE_* overrides but
// no launch flag for it.
func TestEffortPreferenceIsRefusedBeforeLaunch(t *testing.T) {
	effort := "high"
	_, err := (&Adapter{}).Start(context.Background(), adapter.TurnSpec{TurnID: "turn-effort",
		Agent:        adapter.AgentSpec{ID: "agt_effort", Tool: "vibe", Variant: "native", Model: "mist-large", Effort: &effort},
		CheckoutPath: t.TempDir(), Mode: adapter.ModeNormal})
	if err == nil || !strings.Contains(err.Error(), `vibe has no reasoning effort control; clear the agent's effort preference to launch it`) {
		t.Fatalf("refusal = %v", err)
	}
}
