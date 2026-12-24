package store

import (
	"context"
	"testing"
)

func TestAgentOnMachine(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	on, err := s.AgentOnMachine(ctx, f.agent.ID, "mch_test")
	if err != nil || !on {
		t.Fatalf("the agent on its own machine: on=%t err=%v", on, err)
	}
	on, err = s.AgentOnMachine(ctx, f.agent.ID, "mch_other")
	if err != nil || on {
		t.Fatalf("the agent on another machine: on=%t err=%v", on, err)
	}
	on, err = s.AgentOnMachine(ctx, "agt_missing", "mch_test")
	if err != nil || on {
		t.Fatalf("a missing agent is not on the machine: on=%t err=%v", on, err)
	}
}
