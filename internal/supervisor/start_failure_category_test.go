package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// The category set is closed: every declared constant is valid, an arbitrary string is not, and a category is set
// only from a typed error kind, the exit's ResourceNeverStarted evidence or the existing disk-full detector. Message
// text alone never selects a category; fs.ErrNotExist stays unknown while only a typed exec.ErrNotFound is the
// missing harness binary.
func TestStartFailureCategoryIsClosedAndTyped(t *testing.T) {
	all := []StartFailureCategory{
		StartFailureDockerUnavailable, StartFailureDockerContainerTimeout, StartFailureDockerHarnessNotStarted,
		StartFailureDockerWorktreeNotMounted, StartFailureHarnessImageOutdated, StartFailureLauncherKilled,
		StartFailureResourceExhausted, StartFailureDiskFull, StartFailureWarmProcessUnconfirmed,
		StartFailureKeepaliveScopeUnconfirmed, StartFailureLegacySessionCopyRejected, StartFailureLauncherDeadline,
		StartFailureContextOverflowCompactionFailed, StartFailureInvalidTurnSpec, StartFailureHarnessBinaryMissing,
		StartFailureUnknown,
	}
	for _, category := range all {
		if !category.Valid() {
			t.Errorf("declared category %q is not valid", category)
		}
	}
	if StartFailureCategory("made_up").Valid() {
		t.Fatal("an arbitrary category string must not be valid")
	}

	legacy := adapter.ClassifyError(errors.New("v1 session copy requires a native resumed turn"), errLegacySessionCopyRejected)
	overflow := adapter.ClassifyError(errors.New("stored native session exceeds context"), adapter.ErrContextOverflowCompactionFailed)
	resourceErr := errors.New("exec /usr/local/bin/pi-session: resource temporarily unavailable")
	diskErr := errors.New("open /Users/alice/worktree/.aimebu/x: no space left on device")
	resourceExit := startFailureExit(resourceErr, true)
	preflightResourceExit := startFailureExit(resourceErr, false)
	cases := []struct {
		name    string
		err     error
		exit    adapter.ExitInfo
		want    StartFailureCategory
		want127 bool
	}{
		{"docker down", fmt.Errorf("%w: cannot connect", adapter.ErrDockerUnavailable), adapter.ExitInfo{}, StartFailureDockerUnavailable, false},
		{"layer timeout", adapter.ClassifyError(errors.New("did not answer"), adapter.ErrHarnessContainerTimeout), adapter.ExitInfo{}, StartFailureDockerContainerTimeout, false},
		{"killed launcher", adapter.ClassifyError(errors.New("signal: killed"), adapter.ErrLauncherKilled), adapter.ExitInfo{}, StartFailureLauncherKilled, false},
		{"outdated image", adapter.ClassifyError(errors.New("rebuild the harness image"), adapter.ErrHarnessImageOutdated), adapter.ExitInfo{}, StartFailureHarnessImageOutdated, false},
		{"invalid spec", adapter.ClassifyError(errors.New("empty model"), adapter.ErrInvalidTurnSpec), adapter.ExitInfo{}, StartFailureInvalidTurnSpec, false},
		{"launcher binary missing", exec.ErrNotFound, startFailureExit(exec.ErrNotFound, true), StartFailureHarnessBinaryMissing, true},
		{"fs not exist is ambiguous", fs.ErrNotExist, startFailureExit(fs.ErrNotExist, true), StartFailureUnknown, true},
		{"warm unconfirmed", fmt.Errorf("start: %w", errWarmUnconfirmed), adapter.ExitInfo{}, StartFailureWarmProcessUnconfirmed, false},
		{"keepalive unconfirmed", fmt.Errorf("the scope could not be lifted: %w", errUnconfirmed), adapter.ExitInfo{}, StartFailureKeepaliveScopeUnconfirmed, false},
		{"keepalive scope not here", fmt.Errorf("refused: %w", errScopeNotHere), adapter.ExitInfo{}, StartFailureKeepaliveScopeUnconfirmed, false},
		{"legacy copy rejected", legacy, adapter.ExitInfo{}, StartFailureLegacySessionCopyRejected, false},
		{"launcher probe timeout", fmt.Errorf("%w after 22s and 2 attempts: Docker launcher feature probe: context deadline exceeded", adapter.ErrLauncherProbeTimeout), adapter.ExitInfo{}, StartFailureLauncherDeadline, false},
		{"oversize compaction failed", overflow, adapter.ExitInfo{}, StartFailureContextOverflowCompactionFailed, false},
		{"resource never started", resourceErr, resourceExit, StartFailureResourceExhausted, false},
		{"preflight resource excluded", resourceErr, preflightResourceExit, StartFailureUnknown, false},
		{"disk full evidence", diskErr, startFailureExit(diskErr, true), StartFailureDiskFull, false},
		{"message text alone is unknown", errors.New("Error: Directory '/x' is not mounted in the harness container."), adapter.ExitInfo{}, StartFailureUnknown, false},
		{"plain unknown", errors.New("something broke"), adapter.ExitInfo{}, StartFailureUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := startFailureCategory(tc.err, tc.exit); got != tc.want {
				t.Fatalf("category = %q, want %q", got, tc.want)
			}
			if tc.want127 && tc.exit.ExitCode != 127 {
				t.Fatalf("exit code = %d, want 127", tc.exit.ExitCode)
			}
		})
	}
	if !startFailureCategory(nil, adapter.ExitInfo{}).Valid() {
		t.Fatal("classification always returns a valid category")
	}
}

// In one capture window (ResetCaptured only before it) two resource-exhausted failures and one disk-full failure
// produce exactly two events: the repeated category is deduplicated under its own fingerprint, the other category is
// its own event at its own level, and every event carries only the fixed category-qualified phrase and validated tag.
// The working journal and the Process frames keep the exit flags and exact sanitized exit text unchanged.
func TestStartFailureReportsCategoryCauseTagAndKeepsExitUnchanged(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	ctx := context.Background()
	const agentID = "agt_category"
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	peer := newMachinePeer(t, activeAck(agentID))
	startErrors := []error{
		errors.New("exec /Users/alice/bin/tool: resource temporarily unavailable for agt_secret turn_secret"),
		errors.New("exec /Users/alice/bin/tool: resource temporarily unavailable for agt_other turn_other"),
		errors.New("open /Users/alice/worktree/.aimebu/codex-schemas/x: no space left on device for agt_secret"),
	}
	flaky := &flakyStart{Fake: adapter.NewFake(), errs: startErrors}
	var mu sync.Mutex
	var logged []string
	c := NewClient("machine", "key", peer.server.URL, journal, flaky)
	c.OnError = func(err error) { mu.Lock(); logged = append(logged, err.Error()); mu.Unlock() }
	if err := c.setAgentKey(agentID, "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	runClient(t, c, true)

	steps := []struct {
		turn     string
		resource bool
	}{
		{"turn_res_1", true},
		{"turn_res_2", true},
		{"turn_disk_3", false},
	}
	wantExits := make([]adapter.ExitInfo, 0, len(steps))
	for i, step := range steps {
		peer.out <- testDelivery(agentID, step.turn, "fake", "test", t.TempDir())
		process := peer.next(t, protocol.Process)
		reason := adapter.SanitizeStderr(startErrors[i].Error())
		want := adapter.ExitInfo{ExitCode: 1, StderrTail: "harness failed to start: " + reason, ErrorSummary: reason,
			DefiniteFailure: true, StartFailure: true, ResourceExhausted: step.resource, ResourceNeverStarted: step.resource}
		if process.TurnID != step.turn || process.Exit == nil || *process.Exit != want {
			t.Fatalf("turn %s exit = %+v, want %+v", step.turn, process.Exit, want)
		}
		wantExits = append(wantExits, want)
	}
	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != len(wantExits) {
		t.Fatalf("journal exits = %+v, err = %v", exits, err)
	}
	byTurn := map[string]adapter.ExitInfo{}
	for _, exit := range exits {
		byTurn[exit.TurnID] = exit.Exit
	}
	for i, want := range wantExits {
		// PendingExits replays the persisted exit fields; StartFailure is on the Process frame only (unchanged).
		wantJournal := want
		wantJournal.StartFailure = false
		if got := byTurn[steps[i].turn]; got != wantJournal {
			t.Fatalf("journal exit for %s = %+v, want %+v", steps[i].turn, got, wantJournal)
		}
	}

	telemetry.Current().Flush(time.Second)
	events := transport.sent()
	if len(events) != 2 {
		t.Fatalf("want 2 events (resource once despite two failures, disk once), got %d", len(events))
	}
	check := func(event *sentry.Event, level sentry.Level, category StartFailureCategory) {
		t.Helper()
		cause := "harness failed to start: " + string(category)
		if event.Level != level || len(event.Exception) == 0 || event.Exception[0].Value != cause ||
			len(event.Fingerprint) == 0 || event.Fingerprint[0] != "supervisor: "+cause ||
			event.Tags["area"] != "supervisor" || event.Tags["cause_category"] != string(category) {
			t.Fatalf("event for %s: level=%v exception=%+v fingerprint=%v tags=%v", category, event.Level, event.Exception, event.Fingerprint, event.Tags)
		}
		for _, text := range []string{event.Exception[0].Value, event.Fingerprint[0], event.Tags["cause_category"]} {
			for _, secret := range []string{"agt_", "turn_", "/Users/alice", "resource temporarily unavailable", "no space left"} {
				if strings.Contains(text, secret) {
					t.Fatalf("event for %s leaked %q in %q", category, secret, text)
				}
			}
		}
	}
	check(events[0], sentry.LevelWarning, StartFailureResourceExhausted)
	check(events[1], sentry.LevelError, StartFailureDiskFull)

	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 3 {
		t.Fatalf("every start failure still reaches the local log once, got %d: %v", len(logged), logged)
	}
	for i, line := range logged {
		if !strings.Contains(line, agentID) || !strings.Contains(line, steps[i].turn) || !strings.Contains(line, "harness failed to start") {
			t.Fatalf("local log line %d lacks the identifying failure: %q", i, line)
		}
	}
}

// A confirmed Docker-down failure stays local-only before every dispatch path, including degraded and a warning
// category; the local log still keeps each whole error.
func TestConfirmedDockerDownHasLocalOnlyPrecedenceIncludingDegraded(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged []string
	c := &Client{OnError: func(err error) { logged = append(logged, err.Error()) }}
	down := fmt.Errorf("%w: cannot connect to the Docker daemon at /Users/alice/docker.sock", adapter.ErrDockerUnavailable)
	c.report("harness failed to start: docker_container_timeout", down)
	c.degraded("harness failed to start: docker_container_timeout", down)
	c.reportStartFailureCategory(StartFailureResourceExhausted, down)
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("confirmed Docker-down must send nothing, got %+v", got)
	}
	if len(logged) != 3 || !strings.Contains(logged[0], "alice") {
		t.Fatalf("confirmed Docker-down stays in the local log whole, got %v", logged)
	}
}

// A stored session the pre-turn compaction could not shrink because nothing is left to compact (the adapter's
// ErrSessionUncompactable, carried by Pi's exact "Nothing to compact (session too small)" refusal) is an overflow
// outcome of the session, not a harness start defect: the exit keeps the full sanitized overflow evidence — without
// the "harness failed to start: " prefix — with DefiniteFailure but without StartFailure, the store's overflow
// continuation reads it as before, and the reporting stays local-only: telemetry gets nothing even though the
// session's own overflow category is a warning one, and the local log keeps the whole agent- and turn-scoped error.
func TestUncompactableSessionStartFailureKeepsEvidenceWithoutFailedStart(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	journal, err := openJournalForTest(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	journal.Close() // the exit cannot be recorded, so reportStartFailure returns before any frame would be written
	var logged []string
	c := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	c.OnError = func(err error) { logged = append(logged, err.Error()) }
	refusal := adapter.ClassifyError(errors.New("Pi compact: Nothing to compact (session too small)"), adapter.ErrSessionUncompactable)
	oversize := adapter.ClassifyError(fmt.Errorf("the stored native session (300000 tokens) exceeds the model's context window (262144 tokens) and compaction failed: %w", refusal),
		adapter.ErrContextOverflowCompactionFailed)
	exit := startFailureExit(oversize, true)
	reason := adapter.SanitizeStderr(oversize.Error())
	want := adapter.ExitInfo{ExitCode: 1, StderrTail: reason, ErrorSummary: reason, DefiniteFailure: true}
	if exit != want {
		t.Fatalf("exit = %+v, want %+v", exit, want)
	}
	if !adapter.ContextOverflow(exit.StderrTail) || !strings.Contains(exit.StderrTail, "300000") {
		t.Fatalf("the exit lost the overflow evidence: %+v", exit)
	}
	delivery := protocol.Delivery{AgentID: "agt_uncompactable", Generation: 1, TurnID: "turn_uncompactable"}
	if err := c.reportStartFailure(context.Background(), nil, delivery, oversize); err == nil {
		t.Fatal("the exit was recorded in a closed journal")
	}
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("an uncompactable session must send nothing to telemetry, got %+v", got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "agt_uncompactable") || !strings.Contains(logged[0], "turn_uncompactable") ||
		!strings.Contains(logged[0], "Nothing to compact") {
		t.Fatalf("the failure must stay in the local log whole, got %v", logged)
	}
	if strings.Contains(logged[0], "failed to start") {
		t.Fatalf("an uncompactable session must not be logged as a failed start, got %q", logged[0])
	}
}

// A preflight start failure is excluded from the launch-resource category: even an EAGAIN text there is unknown,
// not resource_exhausted, and the exit carries neither resource flag.
func TestPreflightResourceFailureIsNotClassifiedResourceExhausted(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	journal, err := openJournalForTest(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	journal.Close()
	c := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	c.OnError = func(error) {}
	delivery := protocol.Delivery{AgentID: "agt_preflight", Generation: 1, TurnID: "turn_preflight",
		Agent: adapter.AgentSpec{ID: "agt_preflight", Tool: "claude", Variant: "native"}}
	if err := c.reportStartFailurePreflight(context.Background(), nil, delivery, errors.New("copy failed: EAGAIN")); err == nil {
		t.Fatal("the exit was recorded in a closed journal")
	}
	preflight := startFailureExit(errors.New("copy failed: EAGAIN"), false)
	if preflight.ResourceExhausted || preflight.ResourceNeverStarted {
		t.Fatalf("preflight exit carries resource flags: %+v", preflight)
	}
	telemetry.Current().Flush(time.Second)
	got := transport.sent()
	if len(got) != 1 || got[0].Level != sentry.LevelError || got[0].Exception[0].Value != "harness failed to start: unknown" ||
		got[0].Tags["cause_category"] != "unknown" {
		t.Fatalf("preflight resource failure must be unknown, not resource_exhausted: %+v", got)
	}
}
