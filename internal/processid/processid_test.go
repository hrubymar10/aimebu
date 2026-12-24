package processid

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func fakePS(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := testenv.WriteExecutable(filepath.Join(bin, "ps"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func noProc(t *testing.T) {
	t.Helper()
	previous := procRoot
	procRoot = t.TempDir()
	t.Cleanup(func() { procRoot = previous })
}

func deadProcessID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestKnownPSStartIsReturnedVerbatim(t *testing.T) {
	fakePS(t, `printf '  Thu Dec 24 18:19:42 2026  \n'`)
	state, start := State(os.Getpid())
	if state != StartKnown || start != "Thu Dec 24 18:19:42 2026" {
		t.Fatalf("State=%v %q, want StartKnown with the trimmed lstart", state, start)
	}
	if got := Start(os.Getpid()); got != start {
		t.Fatalf("Start=%q, want %q", got, start)
	}
}

// A ps that exits 0 with something that is not an lstart string is not a known identity, and neither is an unreadable procfs
// entry. Red on the parent for the garbage cases, which returned that garbage as StartKnown.
func TestGarbagePSOutputIsNotKnown(t *testing.T) {
	for _, output := range []string{"", "garbage", "1 2 3 4 5", "Thu Dec 24 18:19:42 26",
		"Thu Dec 24 18:19 2026", "Thu Dec 24 25:00:00 2026", "Thu Dec 24 18:19:42 2026 extra"} {
		t.Run(strconv.Quote(output), func(t *testing.T) {
			noProc(t)
			fakePS(t, "printf '%s' '"+output+"'")
			state, start := State(os.Getpid())
			if state != StartUnknown || start != "" {
				t.Fatalf("live pid with ps %q: State=%v %q, want StartUnknown", output, state, start)
			}
			if got := Start(os.Getpid()); got != "" {
				t.Fatalf("live pid with ps %q: Start=%q, want empty", output, got)
			}
		})
	}
}

func TestGoneOnlyWhenTheSystemConfirmsNoSuchProcess(t *testing.T) {
	noProc(t)
	fakePS(t, "exit 1")
	dead := deadProcessID(t)
	if state, start := State(dead); state != StartGone || start != "" {
		t.Fatalf("dead pid with no lookup answer: State=%v %q, want StartGone", state, start)
	}
	if got := Start(dead); got != "" {
		t.Fatalf("Start(dead)=%q, want empty", got)
	}
	if state, _ := State(os.Getpid()); state != StartUnknown {
		t.Fatalf("live pid with no lookup answer: State=%v, want StartUnknown", state)
	}
	fakePS(t, "exit 0")
	if state, _ := State(dead); state != StartGone {
		t.Fatalf("dead pid with empty ps answer: State=%v, want StartGone", state)
	}
}

func TestNonPositivePIDIsUnknown(t *testing.T) {
	for _, pid := range []int{0, -1} {
		if state, start := State(pid); state != StartUnknown || start != "" {
			t.Fatalf("State(%d)=%v %q, want StartUnknown", pid, state, start)
		}
		if got := Start(pid); got != "" {
			t.Fatalf("Start(%d)=%q, want empty", pid, got)
		}
	}
}

func TestLstartShape(t *testing.T) {
	for _, valid := range []string{"Thu Dec 24 18:19:42 2026", "Thu Dec  4 08:03:05 2026", "Sun Feb 29 23:59:59 2000"} {
		if !isLstart(valid) {
			t.Errorf("isLstart(%q)=false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "Thu Dec 24 18:19:42", "Thu Dec 24 18:19:42 2026 extra", "Thu Dec 32 18:19:42 2026",
		"Thu Dec 24 24:19:42 2026", "Thu Dec 24 18:60:42 2026", "Thu Dec 0 18:19:42 2026", "Thu Dec 24 18:19:42 202"} {
		if isLstart(invalid) {
			t.Errorf("isLstart(%q)=true, want false", invalid)
		}
	}
}

func TestStartWithValidPSDoesNotNeedProc(t *testing.T) {
	noProc(t)
	fakePS(t, `printf 'Thu Jan  1 00:00:00 2026\n'`)
	if state, start := State(os.Getpid()); state != StartKnown || !strings.Contains(start, "2026") {
		t.Fatalf("State=%v %q, want the ps lstart without procfs", state, start)
	}
}
