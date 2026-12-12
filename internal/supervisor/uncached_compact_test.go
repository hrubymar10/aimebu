package supervisor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// Compact makes the warm fake an adapter.Compacter: it records the specs it was asked to compact, so a test can see the explicit
// compaction run before the turn starts.
func (f *warmFake) Compact(ctx context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.compactErr != nil {
		return adapter.Compaction{}, f.compactErr
	}
	f.compactSpecs = append(f.compactSpecs, spec)
	return adapter.Compaction{PreTokens: 900000, PostTokens: 120000}, nil
}

// TestCompactSessionRunsBeforeTheTurnStarts delivers a turn marked compact_session: the explicit Compact operation runs on the
// session before the turn starts, and its result is reported as the turn's compaction frame, ahead of anything the turn itself sends.
func TestCompactSessionRunsBeforeTheTurnStarts(t *testing.T) {
	h := newWarmHarness(t)
	h.c.Warm = WarmConfig{} // warm mode off: the turn runs cold, as a compacted continuation does when no process holds the session
	h.spawn("agt_a")
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	conn, frames := frameCatcher(t)
	h.c.currentConn = conn // the turn's own frames (its answer) go out on the current connection, not the delivery's
	delivery := protocol.Delivery{AgentID: "agt_a", TurnID: "turn_c", Generation: 1, DesiredRev: 1, Mode: adapter.ModeNormal,
		Agent: adapter.AgentSpec{ID: "agt_a", Tool: "fake", Variant: "native", Model: "test"}, CompactSession: true,
		NativeSessionHandle: "ses-native-1", CheckoutPath: checkout, Context: json.RawMessage(`{}`),
		Notes: []protocol.DeliveryNote{{NoteID: "note_c", RoomID: "room", MessageID: "msg", Body: "hi", From: "server"}}}
	if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
		t.Fatal(err)
	}
	var compaction *protocol.Frame
	sawAnswer := false // the turn only starts after the compaction frame is sent, so an answer read here is still ordered after it
	deadline := time.Now().Add(10 * time.Second)
	for compaction == nil && time.Now().Before(deadline) {
		select {
		case frame := <-frames:
			switch {
			case frame.Type == protocol.Compaction && frame.TurnID == "turn_c":
				copy := frame
				compaction = &copy
			case frame.Type == protocol.Answer:
				sawAnswer = true
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	if compaction == nil {
		t.Fatal("no compaction frame for the turn marked compact_session")
	}
	if compaction.Compaction == nil || compaction.Compaction.PreTokens != 900000 || compaction.Compaction.PostTokens != 120000 {
		t.Fatalf("compaction frame = %+v", compaction.Compaction)
	}
	if compaction.SourceEventID != "turn_c:compact" {
		t.Fatalf("compaction source id = %q, want turn_c:compact", compaction.SourceEventID)
	}
	h.f.mu.Lock()
	specs := append([]adapter.TurnSpec(nil), h.f.compactSpecs...)
	h.f.mu.Unlock()
	if len(specs) != 1 {
		t.Fatalf("compact calls = %d, want 1", len(specs))
	}
	if !specs[0].CompactSession || specs[0].NativeSessionHandle != "ses-native-1" {
		t.Fatalf("compact spec = %+v", specs[0])
	}
	// The turn itself started, and nothing it said overtook the compaction frame: the answer frame, read after it, proves the order.
	eventually(t, "the turn starting", func() bool {
		h.f.mu.Lock()
		defer h.f.mu.Unlock()
		return len(h.f.coldSpecs) > 0
	})
answered:
	for !sawAnswer {
		select {
		case frame := <-frames:
			switch frame.Type {
			case protocol.Answer:
				break answered
			case protocol.Compaction:
				t.Fatal("a second compaction frame")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no answer frame after the compacted turn started")
		}
	}
}

// TestCompactSessionFailureStartsTheTurnAnyway delivers a turn marked compact_session whose compact fails: the failure is reported
// and the turn starts without a compaction frame.
func TestCompactSessionFailureStartsTheTurnAnyway(t *testing.T) {
	h := newWarmHarness(t)
	h.c.Warm = WarmConfig{} // warm mode off: the turn runs cold, as a compacted continuation does when no process holds the session
	h.spawn("agt_a")
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.f.mu.Lock()
	h.f.compactErr = errors.New("compact refused")
	h.f.mu.Unlock()
	conn, frames := frameCatcher(t)
	delivery := protocol.Delivery{AgentID: "agt_a", TurnID: "turn_f", Generation: 1, DesiredRev: 1, Mode: adapter.ModeNormal,
		Agent: adapter.AgentSpec{ID: "agt_a", Tool: "fake", Variant: "native", Model: "test"}, CompactSession: true,
		CheckoutPath: checkout, Context: json.RawMessage(`{}`),
		Notes: []protocol.DeliveryNote{{NoteID: "note_f", RoomID: "room", MessageID: "msg", Body: "hi", From: "server"}}}
	if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the turn starting", func() bool {
		h.f.mu.Lock()
		defer h.f.mu.Unlock()
		return len(h.f.coldSpecs) > 0
	})
	h.f.mu.Lock()
	if len(h.f.compactSpecs) != 0 {
		t.Fatal("a failed compact must not record a result")
	}
	h.f.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Compaction {
				t.Fatal("no compaction frame may follow a failed compact")
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
}
