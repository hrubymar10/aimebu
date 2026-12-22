package store

import (
	"context"
	"reflect"
	"testing"
)

func TestAgentRuntimeByIDNamesTheProject(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()

	agent, err := s.AgentRuntimeByID(ctx, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if agent.ProjectID != f.project.ID {
		t.Fatalf("project id=%q want %q", agent.ProjectID, f.project.ID)
	}
	// The slug field is read through reflection so the test compiles against
	// a tree that does not have it yet (it must fail there at run time, not
	// at build time).
	field := reflect.ValueOf(agent).FieldByName("ProjectSlug")
	if !field.IsValid() {
		t.Fatalf("AgentRuntime has no ProjectSlug field")
	}
	if got := field.String(); got != f.project.Name {
		t.Fatalf("project slug=%q want %q", got, f.project.Name)
	}
}
