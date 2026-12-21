package supervisor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// breakerDelivery is a delivery of one turn the harness wants to admit: generation and desired_rev match the spawn, the
// control context asks for active at that revision.
func breakerDelivery(turn string) protocol.Delivery {
	return protocol.Delivery{AgentID: "agt_a", TurnID: turn, Generation: 1, DesiredRev: 1,
		Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{ID: "agt_a", Tool: "fake", Variant: "native"},
		Context: json.RawMessage(`{"control_changes":{"desired":"active","desired_rev":1}}`)}
}

// refuseAsBusy puts the agent's slot to another turn, so every delivery of turn is refused as busy and nothing changes
// between calls: the server-side state the breaker guards against is a turn that stays pending forever.
func refuseAsBusy(h *warmHarness, busyTurn string) {
	h.c.mu.Lock()
	h.c.active["agt_a"] = busyTurn
	h.c.mu.Unlock()
}

// refuseOnce delivers turn on one fresh catcher socket, the way a reconnecting connection replays it, and expects the
// ordinary admission rejection: an error, no frame on that socket.
func refuseOnce(t *testing.T, h *warmHarness, delivery protocol.Delivery, label string) *websocket.Conn {
	t.Helper()
	conn, frames := frameCatcher(t)
	err := h.c.handleDeliver(context.Background(), conn, delivery)
	if err == nil || !strings.Contains(err.Error(), "delivery admission rejected") {
		t.Fatalf("%s: expected the admission rejection, got %v", label, err)
	}
	select {
	case frame := <-frames:
		t.Fatalf("%s sent a frame on refusal: %+v", label, frame)
	case <-time.After(200 * time.Millisecond):
	}
	return conn
}

func TestAdmissionBreakerSettlesATurnRefusedOnEnoughConnectionsInARow(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	refuseAsBusy(h, "turn_other")
	delivery := breakerDelivery("turn_looped")
	// Two connections refuse the turn and stay up: each call its own conn, the way reconnects replay the pending turn.
	refuseOnce(t, h, delivery, "refusal 1")
	refuseOnce(t, h, delivery, "refusal 2")
	// The third distinct connection is answered with the turn failed, not another rejection: the socket stays up.
	conn, frames := frameCatcher(t)
	if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
		t.Fatalf("the settling delivery returned %v: the socket must stay up", err)
	}
	select {
	case frame := <-frames:
		if frame.Type != protocol.Process || frame.AgentID != "agt_a" || frame.TurnID != "turn_looped" {
			t.Fatalf("settling frame=%+v", frame)
		}
		if frame.Exit == nil || !frame.Exit.DefiniteFailure {
			t.Fatalf("exit=%+v", frame.Exit)
		}
		if !strings.Contains(frame.Exit.StderrTail, "refused on 3 connections in a row") {
			t.Fatalf("exit tail=%q", frame.Exit.StderrTail)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no Process frame reached the server")
	}
	started, err := h.c.Journal.HasStart(context.Background(), "turn_looped")
	if err != nil || !started {
		t.Fatalf("start not journaled: %v", err)
	}
	// The busy turn's slot was preserved: the agent is still busy for the other turn.
	h.c.mu.Lock()
	busy := h.c.active["agt_a"]
	h.c.mu.Unlock()
	if busy != "turn_other" {
		t.Fatalf("the other turn's slot was not preserved: %q", busy)
	}
	// A later turn starts from zero: two refusals of a fresh turn are ordinary rejections, the settled turn's count does
	// not leak into other turns (a replay of the settled turn itself is answered from the journal before admission).
	refuseOnce(t, h, breakerDelivery("turn_fresh"), "fresh turn refusal 1")
	refuseOnce(t, h, breakerDelivery("turn_fresh"), "fresh turn refusal 2")
}

func TestAdmissionBreakerClearsWhenTheTurnIsAdmitted(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	delivery := breakerDelivery("turn_recover")
	refuseAsBusy(h, "turn_other")
	refuseOnce(t, h, delivery, "refusal 1")
	refuseOnce(t, h, delivery, "refusal 2")
	// Admission frees the slot again: the turn runs instead of being refused a third time.
	h.c.mu.Lock()
	delete(h.c.active, "agt_a")
	h.c.mu.Unlock()
	h.c.OnError = func(error) {}
	conn, frames := frameCatcher(t)
	if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
		t.Fatalf("admitting delivery: %v", err)
	}
	// The socket saw the turn's acks, not a failure.
	drained := false
	for !drained {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Process {
				t.Fatalf("an admitted turn reported a failure: %+v", frame)
			}
		case <-time.After(200 * time.Millisecond):
			drained = true
		}
	}
	// The counter's reason is gone with the admission: two refusals of a fresh turn do not settle it (the admitted
	// turn's own replay is answered from the journal before admission, so a fresh turn is the observable probe).
	refuseAsBusy(h, "turn_other")
	refuseOnce(t, h, breakerDelivery("turn_next"), "post-admission refusal 1")
	refuseOnce(t, h, breakerDelivery("turn_next"), "post-admission refusal 2")
}

func TestAdmissionBreakerDuplicateRefusalsOnOneSocketDoNotConsumeTheBudget(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	refuseAsBusy(h, "turn_other")
	delivery := breakerDelivery("turn_dupes")
	conn, frames := frameCatcher(t)
	// Five replays of the same refused turn on one socket: duplicates consume nothing, so the turn never settles here
	// and the socket keeps answering with the rejection.
	for i := 0; i < 5; i++ {
		err := h.c.handleDeliver(context.Background(), conn, delivery)
		if err == nil || !strings.Contains(err.Error(), "delivery admission rejected") {
			t.Fatalf("duplicate refusal %d: %v", i, err)
		}
	}
	select {
	case frame := <-frames:
		t.Fatalf("duplicates on one socket settled the turn: %+v", frame)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAdmissionBreakerPingAndDeliveryWorkOnTheSameSocketAfterSettlement(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	refuseAsBusy(h, "turn_other")
	delivery := breakerDelivery("turn_settled")
	refuseOnce(t, h, delivery, "refusal 1")
	refuseOnce(t, h, delivery, "refusal 2")
	conn, frames := frameCatcher(t)
	if err := h.c.handleDeliver(context.Background(), conn, delivery); err != nil {
		t.Fatalf("settling delivery: %v", err)
	}
	select {
	case frame := <-frames:
		if frame.Type != protocol.Process {
			t.Fatalf("frame=%s", frame.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no settling frame")
	}
	// A healthy delivery of another turn still works on the same socket after the settlement.
	h.c.OnError = func(error) {}
	h.c.mu.Lock()
	delete(h.c.active, "agt_a")
	h.c.mu.Unlock()
	if err := h.c.handleDeliver(context.Background(), conn, breakerDelivery("turn_after")); err != nil {
		t.Fatalf("a delivery after the settlement was refused: %v", err)
	}
}
