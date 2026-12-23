package protocol

import (
	"testing"
	"time"
)

func TestTurnLimitReasonRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		value  time.Duration
		reason string
	}{
		{"max", 90 * time.Minute, MaxTurnLimitReason(90 * time.Minute)},
		{"idle", 30 * time.Minute, IdleTurnLimitReason(30 * time.Minute)},
		{"ack", 90 * time.Second, PromptAckLimitReason(90 * time.Second)},
	} {
		kind, value, ok := ParseTurnLimitReason(tc.reason)
		if !ok || kind != tc.kind || value != tc.value {
			t.Fatalf("parse %q = %q, %s, %t", tc.reason, kind, value, ok)
		}
	}
	if _, _, ok := ParseTurnLimitReason("stalled"); ok {
		t.Fatal("old supervisor evidence must keep the generic fallback")
	}
}
