package supervisor

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// A queued manual compaction runs before the very next turn of an agent with a warm process: the warm process is retired,
// the explicit Compact operation runs on the session, its result is reported under the request's source id, and only then
// does the turn start.
func TestManualCompactRunsBeforeTheTurnOnAWarmProcess(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A first turn leaves a warm process idle on the agent's session.
	h.run("agt_a", nil)
	h.f.mu.Lock()
	started := h.f.started
	h.f.mu.Unlock()
	if started == 0 {
		t.Fatal("no warm process was started")
	}
	conn, frames := frameCatcher(t)
	h.c.currentConn = conn
	delivery := protocol.Delivery{AgentID: "agt_a", TurnID: "turn_m", Generation: 1, DesiredRev: 1, Mode: adapter.ModeNormal,
		Agent: adapter.AgentSpec{ID: "agt_a", Tool: "fake", Variant: "native", Model: "haiku"}, CompactRequestID: "cmp_warm",
		NativeSessionHandle: "ses-native-1", NativeSessionStarted: true, CheckoutPath: checkout, Context: json.RawMessage(`{}`),
		Notes: []protocol.DeliveryNote{{NoteID: "note_m", RoomID: "room", MessageID: "msg", Body: "next part", From: "server"}}}
	if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
		t.Fatal(err)
	}
	var compaction *protocol.Frame
	sawAnswer := false
	deadline := time.Now().Add(10 * time.Second)
	for compaction == nil && time.Now().Before(deadline) {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Compaction && frame.TurnID == "turn_m" {
				copy := frame
				compaction = &copy
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	if compaction == nil {
		t.Fatal("no compaction frame for the queued manual request")
	}
	if compaction.SourceEventID != "manual-cmp_warm" {
		t.Fatalf("compaction source id = %q, want manual-cmp_warm", compaction.SourceEventID)
	}
	if got := compactionFramePayload(t, compaction); got.PreTokens != 900000 || got.PostTokens != 120000 {
		t.Fatalf("compaction frame = %+v", got)
	}
	h.f.mu.Lock()
	specs := append([]adapter.TurnSpec(nil), h.f.compactSpecs...)
	h.f.mu.Unlock()
	if len(specs) != 1 || specs[0].NativeSessionHandle != "ses-native-1" || !specs[0].NativeSessionStarted {
		t.Fatalf("compact specs = %+v", specs)
	}
	// The turn itself started after the compaction, and nothing it said overtook the compaction frame.
	eventually(t, "the turn starting", func() bool {
		h.f.mu.Lock()
		defer h.f.mu.Unlock()
		return len(h.f.coldSpecs)+len(h.f.sessions) > started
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

func compactionFramePayload(t *testing.T, frame *protocol.Frame) adapter.Compaction {
	t.Helper()
	raw, err := json.Marshal(frame.Compaction)
	if err != nil {
		t.Fatal(err)
	}
	var got adapter.Compaction
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}
