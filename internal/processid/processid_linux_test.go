//go:build linux

package processid

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func busyBoxPS(t *testing.T) {
	t.Helper()
	fakePS(t, `case " $* " in
  *" -o "*|*" -p "*|*" lstart="*) echo "ps: bad -o argument" >&2; exit 1;;
esac
exit 1`)
}

func skipWithoutProc(t *testing.T) {
	t.Helper()
	if _, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(os.Getpid()), "stat")); err != nil {
		t.Skipf("procfs start unavailable: %v", err)
	}
}

// A BusyBox ps rejects the -o lstart= query with a nonzero exit; on Linux the start must still be known through procfs.
// Red on the parent, where the failed ps left a live pid StartUnknown.
func TestBusyBoxPSFallsBackToProc(t *testing.T) {
	skipWithoutProc(t)
	busyBoxPS(t)
	state, start := State(os.Getpid())
	if state != StartKnown || start == "" || !isLstart(start) {
		t.Fatalf("State=%v %q, want a known lstart-shaped start through procfs", state, start)
	}
	if got := Start(os.Getpid()); got != start {
		t.Fatalf("Start=%q, want %q", got, start)
	}
}

// ps is asked first and its lstart is preserved even where procfs could also answer, so hosts with a working ps keep the exact
// string earlier markers and journals were written with.
func TestPSIsPreferredOverProcfs(t *testing.T) {
	skipWithoutProc(t)
	fakePS(t, `printf 'Thu Jan  1 00:00:00 2026\n'`)
	if state, start := State(os.Getpid()); state != StartKnown || start != "Thu Jan  1 00:00:00 2026" {
		t.Fatalf("State=%v %q, want the ps lstart verbatim", state, start)
	}
}

func writeFakeProc(t *testing.T, pid int, stat string, btime string) {
	t.Helper()
	root := t.TempDir()
	previous := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = previous })
	if btime != "" {
		if err := os.WriteFile(filepath.Join(root, "stat"), []byte("cpu  0 0 0 0 0 0 0 0 0 0\nbtime "+btime+"\nprocesses 1\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if stat != "" {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func procStatLine(pid int, comm string, startTicks string) string {
	fields := []string{"S"}
	for i := 0; i < 18; i++ {
		fields = append(fields, "0")
	}
	fields = append(fields, startTicks)
	return fmt.Sprintf("%d (%s) %s\n", pid, comm, strings.Join(fields, " "))
}

func TestProcfsRendersLstartFromBootTimeAndTicks(t *testing.T) {
	pid := os.Getpid()
	writeFakeProc(t, pid, procStatLine(pid, "comm ) with spaces", "250"), "1700000000")
	busyBoxPS(t)
	want := time.Unix(1700000002, 0).In(time.Local).Format(lstartLayout)
	state, start := State(pid)
	if state != StartKnown || start != want {
		t.Fatalf("State=%v %q, want StartKnown with %q", state, start, want)
	}
}

func TestMalformedProcfsFallsThroughInsteadOfClaimingGone(t *testing.T) {
	pid := os.Getpid()
	short := procStatLine(pid, "short", "1")
	short = strings.Join(strings.Fields(short)[:21], " ") + "\n"
	cases := []struct {
		name  string
		stat  string
		btime string
	}{
		{"missing pid stat and boot time", "", ""},
		{"missing pid stat", "", "1700000000"},
		{"missing boot time", procStatLine(pid, "comm", "250"), ""},
		{"short stat", short, "1700000000"},
		{"non-numeric ticks", procStatLine(pid, "comm", "abc"), "1700000000"},
		{"garbage boot time", procStatLine(pid, "comm", "250"), "later"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeFakeProc(t, pid, tc.stat, tc.btime)
			busyBoxPS(t)
			state, start := State(pid)
			if state != StartUnknown || start != "" {
				t.Fatalf("State=%v %q, want StartUnknown for a live pid with an unusable procfs entry", state, start)
			}
			if state == StartGone {
				t.Fatalf("live pid with an unusable procfs entry was reported gone")
			}
		})
	}
}

func psLstart(t *testing.T, pid int) (string, bool) {
	t.Helper()
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", false
	}
	start := strings.TrimSpace(string(out))
	if !isLstart(start) {
		return "", false
	}
	return start, true
}

// Informational parity check: procfs and ps must both be lstart-shaped; a differing value (for example one-second drift)
// is logged rather than failing the test.
func TestProcfsAndPSAgreeInShape(t *testing.T) {
	skipWithoutProc(t)
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	for _, tc := range []struct {
		name string
		pid  int
	}{
		{"self", os.Getpid()},
		{"child", child.Process.Pid},
	} {
		psStart, ok := psLstart(t, tc.pid)
		if !ok {
			t.Skip("ps cannot report lstart on this host")
		}
		procStartText, ok := procStart(tc.pid)
		if !ok {
			t.Skip("procfs start unavailable")
		}
		if !isLstart(procStartText) {
			t.Fatalf("%s: procfs start %q is not lstart-shaped", tc.name, procStartText)
		}
		if procStartText != psStart {
			t.Logf("%s: procfs %q and ps %q differ (informational)", tc.name, procStartText, psStart)
		}
	}
}
