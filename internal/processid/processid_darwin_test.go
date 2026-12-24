//go:build darwin

package processid

import (
	"os"
	"testing"
)

func TestDarwinValidPSLstartIsKnownVerbatim(t *testing.T) {
	fakePS(t, `printf 'Thu Dec 24 18:19:42 2026\n'`)
	state, start := State(os.Getpid())
	if state != StartKnown || start != "Thu Dec 24 18:19:42 2026" {
		t.Fatalf("State=%v %q, want StartKnown with the ps lstart", state, start)
	}
	if got := Start(os.Getpid()); got != start {
		t.Fatalf("Start=%q, want %q", got, start)
	}
}

func TestDarwinRejectingPSIsUnknownForLivePID(t *testing.T) {
	fakePS(t, "exit 1")
	state, start := State(os.Getpid())
	if state != StartUnknown || start != "" {
		t.Fatalf("live pid with rejecting ps: State=%v %q, want StartUnknown and empty", state, start)
	}
	if got := Start(os.Getpid()); got != "" {
		t.Fatalf("Start(live)=%q, want empty", got)
	}
	dead := deadProcessID(t)
	if state, start := State(dead); state != StartGone || start != "" {
		t.Fatalf("dead pid with rejecting ps: State=%v %q, want StartGone", state, start)
	}
}

func TestDarwinGarbagePSIsUnknownForLivePID(t *testing.T) {
	fakePS(t, `printf 'garbage\n'`)
	state, start := State(os.Getpid())
	if state != StartUnknown || start != "" {
		t.Fatalf("live pid with garbage ps: State=%v %q, want StartUnknown and empty", state, start)
	}
	if got := Start(os.Getpid()); got != "" {
		t.Fatalf("Start(live)=%q, want empty", got)
	}
}

func TestDarwinRealPSGivesUsableIdentity(t *testing.T) {
	state, start := State(os.Getpid())
	if state != StartKnown || !isLstart(start) {
		t.Fatalf("real ps gave State=%v %q, want a known lstart-shaped start", state, start)
	}
	if got := Start(os.Getpid()); got != start {
		t.Fatalf("Start=%q, want %q", got, start)
	}
}
