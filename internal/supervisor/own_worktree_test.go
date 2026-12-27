package supervisor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The deliver's agent_checkout_is_own_worktree reaches the turn spec, and a run_command job's guard environment names the
// same fact: the frame's field wins, the agent's last admitted delivery is the fallback, and an absent field — an older
// server's delivery, or an agent with no delivery here — leaves the variable unset (the hook's permissive fallback).
func TestOwnWorktreeFactReachesTheSpecAndTheCommandGuardEnv(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	f := newSymlinkFixture(t)
	peer := newMachinePeer(t, activeAck("agt_own"))
	j, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	rec := newSpecRecordingFake()
	rec.ScriptDefault(adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0}})
	c := NewClient("machine", "key", peer.server.URL, j, rec)
	c.OnError = func(error) {}
	if err := c.setAgentKey("agt_own", "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	delivery := testDelivery("agt_own", "turn_own", "fake", "test", f.aliasCheckout)
	one := true
	delivery.AgentOwnWorktree = &one
	process := runOneDelivery(t, c, peer, delivery.Delivery(), "turn_own")
	if process.TurnID != "turn_own" || process.Exit == nil || process.Exit.ExitCode != 0 {
		t.Fatalf("the delivery did not run cleanly: %+v", process)
	}
	rec.mu.Lock()
	spec, ok := rec.specs["turn_own"]
	rec.mu.Unlock()
	if !ok {
		t.Fatal("the turn's spec was not recorded")
	}
	if spec.AgentOwnWorktree == nil || !*spec.AgentOwnWorktree {
		t.Fatal("the own-worktree fact did not reach the turn spec")
	}
}

// A delivery from an older server carries no agent_checkout_is_own_worktree at all: the turn spec keeps the fact unset (nil),
// which the guard environment turns into no variable rather than a 0 — a shared checkout is never mistaken for a delivery
// that could not say.
func TestOwnWorktreeFactIsAbsentWhenTheDeliveryNamesNoField(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	f := newSymlinkFixture(t)
	peer := newMachinePeer(t, activeAck("agt_old"))
	j, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	rec := newSpecRecordingFake()
	rec.ScriptDefault(adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0}})
	c := NewClient("machine", "key", peer.server.URL, j, rec)
	c.OnError = func(error) {}
	if err := c.setAgentKey("agt_old", "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	delivery := testDelivery("agt_old", "turn_old", "fake", "test", f.aliasCheckout)
	process := runOneDelivery(t, c, peer, delivery.Delivery(), "turn_old")
	if process.TurnID != "turn_old" || process.Exit == nil || process.Exit.ExitCode != 0 {
		t.Fatalf("the delivery did not run cleanly: %+v", process)
	}
	rec.mu.Lock()
	spec, ok := rec.specs["turn_old"]
	rec.mu.Unlock()
	if !ok {
		t.Fatal("the turn's spec was not recorded")
	}
	if spec.AgentOwnWorktree != nil {
		t.Fatalf("an older server's delivery must leave the fact unset, not %+v", *spec.AgentOwnWorktree)
	}
}
