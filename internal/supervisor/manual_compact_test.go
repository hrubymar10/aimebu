package supervisor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

type recordingCompactor struct {
	adapter.Adapter
	called int
	err    error
}

func (a *recordingCompactor) Compact(_ context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	a.called++
	if spec.NativeSessionHandle != "session" || !spec.NativeSessionStarted {
		return adapter.Compaction{}, errors.New("wrong session")
	}
	return adapter.Compaction{PreTokens: 1200, PostTokens: 150}, a.err
}

func TestManualCompactJournalsBoundaryBeforeTurnStart(t *testing.T) {
	j, err := OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, err := j.RecordStart(t.Context(), StartRecord{TurnID: "turn", AgentID: "agent", Generation: 1, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	a := &recordingCompactor{Adapter: adapter.NewFake()}
	c := NewClient("machine", "key", "", j, a)
	delivery := protocol.Delivery{TurnID: "turn", AgentID: "agent", Generation: 1, CompactRequestID: "request"}
	spec := adapter.TurnSpec{NativeSessionHandle: "session", NativeSessionStarted: true, Agent: adapter.AgentSpec{Tool: "pi"}}
	if err := c.compactBeforeTurn(t.Context(), delivery, spec); err != nil {
		t.Fatal(err)
	}
	events, err := j.PendingUsageEvents(t.Context())
	if err != nil || len(events) != 1 || events[0].Event.SourceEventID != "manual-request" ||
		events[0].Event.Kind != adapter.EventCompaction || events[0].Event.Compaction == nil || events[0].Event.Compaction.PostTokens != 150 || a.called != 1 {
		t.Fatalf("events=%+v calls=%d err=%v", events, a.called, err)
	}
	if err := c.compactBeforeTurn(t.Context(), protocol.Delivery{TurnID: "turn", AgentID: "agent", Generation: 1, CompactRequestID: "second"}, adapter.TurnSpec{}); err != nil || a.called != 1 {
		t.Fatalf("missing-session result error=%v calls=%d", err, a.called)
	}
	events, err = j.PendingUsageEvents(t.Context())
	if err != nil || len(events) != 2 || events[1].Event.SourceEventID != "manual-second" || events[1].Event.Compaction != nil {
		t.Fatalf("missing-session event=%+v err=%v", events, err)
	}
}

func TestManualCompactFailureRecordsResultAndContinues(t *testing.T) {
	j, err := OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, err := j.RecordStart(t.Context(), StartRecord{TurnID: "turn", AgentID: "agent", Generation: 1, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	a := &recordingCompactor{Adapter: adapter.NewFake(), err: errors.New("compact failed")}
	c := NewClient("machine", "key", "", j, a)
	delivery := protocol.Delivery{TurnID: "turn", AgentID: "agent", Generation: 1, CompactRequestID: "request"}
	spec := adapter.TurnSpec{NativeSessionHandle: "session", NativeSessionStarted: true, Agent: adapter.AgentSpec{Tool: "pi"}}
	if err := c.compactBeforeTurn(t.Context(), delivery, spec); err != nil {
		t.Fatalf("failure should not block turn: %v", err)
	}
	events, err := j.PendingUsageEvents(t.Context())
	if err != nil || len(events) != 1 || events[0].Event.SourceEventID != "manual-request" || events[0].Event.Kind != adapter.EventCompaction || events[0].Event.Compaction != nil || a.called != 1 {
		t.Fatalf("events=%+v calls=%d err=%v", events, a.called, err)
	}
}

// An explicit compact that Pi refuses because the stored session has nothing left to compact ("Nothing to compact
// (session too small)") is an overflow outcome the store continues on its own: the result event is still journaled for
// the requesting room, the refusal stays in the local log with the agent and turn, and telemetry gets nothing — the
// same way an ordinary failed compact is reported, minus the defect dispatch a structural refusal must not raise.
func TestManualCompactNothingToCompactRefusalIsLocalOnly(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged []string
	j, err := OpenJournal(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, err := j.RecordStart(t.Context(), StartRecord{TurnID: "turn", AgentID: "agent", Generation: 1, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	refusal := adapter.ClassifyError(errors.New("Pi compact: Nothing to compact (session too small)"), adapter.ErrSessionUncompactable)
	a := &recordingCompactor{Adapter: adapter.NewFake(), err: refusal}
	c := NewClient("machine", "key", "", j, a)
	c.OnError = func(err error) { logged = append(logged, err.Error()) }
	delivery := protocol.Delivery{TurnID: "turn", AgentID: "agent", Generation: 1, CompactRequestID: "request"}
	spec := adapter.TurnSpec{NativeSessionHandle: "session", NativeSessionStarted: true, Agent: adapter.AgentSpec{Tool: "pi"}}
	if err := c.compactBeforeTurn(t.Context(), delivery, spec); err != nil {
		t.Fatalf("refusal should not block the turn: %v", err)
	}
	events, err := j.PendingUsageEvents(t.Context())
	if err != nil || len(events) != 1 || events[0].Event.SourceEventID != "manual-request" ||
		events[0].Event.Compaction != nil || events[0].Event.Summary != refusal.Error() || a.called != 1 {
		t.Fatalf("events=%+v calls=%d err=%v", events, a.called, err)
	}
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("the refusal must send nothing to telemetry, got %+v", got)
	}
	// The client's test URL is empty, so the event's send after the journal record fails and adds its own
	// disconnected-send note; the refusal itself is the first logged line, whole, with the agent and the turn.
	if len(logged) == 0 || !strings.Contains(logged[0], "agent") || !strings.Contains(logged[0], "turn") ||
		!strings.Contains(logged[0], "Nothing to compact") {
		t.Fatalf("the refusal must stay in the local log with the agent and turn, got %v", logged)
	}
}
