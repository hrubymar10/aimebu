package supervisor

import (
	"errors"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func TestResourceExhaustionUsesOnlyHarnessExitEvidence(t *testing.T) {
	for _, detail := range []string{
		"fork: Resource temporarily unavailable", "exec failed: EAGAIN", "ENOMEM",
		"cannot allocate memory", "pthread_create failed: EAGAIN", "Failed to start HTTP Client thread: EAGAIN",
	} {
		if !resourceExhaustion(adapter.ExitInfo{ExitCode: 255, ErrorEvent: detail}) {
			t.Errorf("missed %q", detail)
		}
	}
	for _, exit := range []adapter.ExitInfo{
		{ExitCode: 255, ErrorEvent: "invalid credentials"},
		{ExitCode: 0, ErrorEvent: "EAGAIN"},
		{ExitCode: 255, TerminalEvent: true, ErrorEvent: "EAGAIN"},
		{ExitCode: 255, CancelIntent: true, ErrorEvent: "EAGAIN"},
		{ExitCode: 255, LimitStall: true, ErrorEvent: "EAGAIN"},
	} {
		if resourceExhaustion(exit) {
			t.Errorf("false positive: %+v", exit)
		}
	}
}

func TestResourceWordInToolActivityDoesNotClassifyExit(t *testing.T) {
	journal := runScripted(t,
		adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventActivity, SourceEventID: "tool", Summary: "tool output: EAGAIN"}},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 42, ErrorEvent: "provider refused request"}})
	exit := pendingExit(t, journal)
	if exit.ResourceExhausted || exit.ResourceNeverStarted {
		t.Fatalf("tool output classified as process failure: %+v", exit)
	}
}

func TestResourceExitBeforeAndAfterSessionOutput(t *testing.T) {
	for _, tc := range []struct {
		name         string
		steps        []adapter.Step
		neverStarted bool
	}{
		{"started without events", []adapter.Step{{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 255, StderrTail: "fork: Resource temporarily unavailable"}}}, false},
		{"after", []adapter.Step{
			{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventActivity, SourceEventID: "work"}},
			{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 255, ErrorEvent: "Failed to start HTTP Client thread: EAGAIN"}},
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit := pendingExit(t, runScripted(t, tc.steps...))
			if !exit.ResourceExhausted || exit.ResourceNeverStarted != tc.neverStarted {
				t.Fatalf("exit=%+v", exit)
			}
		})
	}
}

func TestResourceLaunchFailureIsTheOnlyNeverStartedCase(t *testing.T) {
	exit := startFailureExit(errors.New("exec: resource temporarily unavailable"), true)
	if !exit.ResourceExhausted || !exit.ResourceNeverStarted {
		t.Fatalf("launch failure=%+v", exit)
	}
	if preflight := startFailureExit(errors.New("copy failed: EAGAIN"), false); preflight.ResourceExhausted || preflight.ResourceNeverStarted {
		t.Fatalf("preflight classified as launch failure: %+v", preflight)
	}
	if preflight := startFailureExit(errors.New("model probe failed: EAGAIN"), true); preflight.ResourceExhausted || preflight.ResourceNeverStarted {
		t.Fatalf("non-exec start error classified as launch failure: %+v", preflight)
	}
}
