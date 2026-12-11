package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// The writer lock records its owner beside the flock, so a filesystem that
// cannot lock across hosts (the shared folders of a container host, say) can
// still refuse a second server while the first lives. These tests write owner
// records by hand and check what the lock helpers do with them.

const writerLockTestOtherHost = "writerlock-test-other-host"

func writeTestWriterLockRecord(t *testing.T, dir, host string, pid int, boot string, beat time.Time) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	record := map[string]string{
		"host":  host,
		"pid":   strconv.Itoa(pid),
		"boot":  boot,
		"since": beat.Format(time.RFC3339),
		"beat":  beat.Format(time.RFC3339),
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".writer.lock"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func readTestWriterLockRecord(t *testing.T, dir string) (host string, pid int, boot string, beat time.Time) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf(".writer.lock does not hold an owner record: %v (%q)", err, string(data))
	}
	switch value := record["pid"].(type) {
	case string:
		pid, _ = strconv.Atoi(value)
	case float64:
		pid = int(value)
	}
	beat, _ = time.Parse(time.RFC3339, record["beat"].(string))
	host, _ = record["host"].(string)
	boot, _ = record["boot"].(string)
	return host, pid, boot, beat
}

func thisBootID(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the boot id of this host is read from /proc, which is Linux-only")
	}
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Skipf("no boot id: %v", err)
	}
	return strings.TrimSpace(string(data))
}

// aDeadPID returns the pid of a process that has exited, so a test can prove
// that a same-host record of a dead process does not refuse.
func aDeadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot run true: %v", err)
	}
	return cmd.Process.Pid
}

func TestWriterLockRefusesLiveOtherHost(t *testing.T) {
	for _, open := range []struct {
		name string
		lock func(dir string) (*os.File, error)
	}{
		{"openServerLock", func(dir string) (*os.File, error) { return openServerLock(dir, true) }},
		{"pruneLock", func(dir string) (*os.File, error) { return pruneLock(filepath.Join(dir, ".writer.lock"), "server") }},
	} {
		t.Run(open.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now())
			file, err := open.lock(dir)
			if err == nil {
				unlockServerDirectory(file)
				t.Fatal("the lock was taken although another host holds a live record of it")
			}
			if !strings.Contains(err.Error(), writerLockTestOtherHost) {
				t.Fatalf("the refusal does not name the other host: %v", err)
			}
			// A refused acquisition must not leave the flock held by this
			// process: the next attempt with an aged record must get through.
			writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now().Add(-time.Hour))
			file, err = open.lock(dir)
			if err != nil {
				t.Fatalf("an aged other-host record still refused: %v", err)
			}
			unlockServerDirectory(file)
		})
	}
}

func TestWriterLockRecordsItsOwner(t *testing.T) {
	dir := t.TempDir()
	writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now().Add(-time.Hour))
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatalf("an aged other-host record refused: %v", err)
	}
	defer unlockServerDirectory(file)
	host, pid, _, beat := readTestWriterLockRecord(t, dir)
	if want, _ := os.Hostname(); host != want {
		t.Fatalf("the lock record names host %q, want %q", host, want)
	}
	if pid != os.Getpid() {
		t.Fatalf("the lock record names pid %d, want %d", pid, os.Getpid())
	}
	if age := time.Since(beat); age > time.Minute {
		t.Fatalf("the lock record's heartbeat is %s old, want a fresh one", age)
	}
}

func TestWriterLockOverwritesSameHostRecord(t *testing.T) {
	// The flock is the authority on one host: once it is held, a record of
	// this host — even one naming a live pid, which can only be a pid
	// another process has come to reuse — is overwritten, never a refusal.
	boot := thisBootID(t)
	dir := t.TempDir()
	writeTestWriterLockRecord(t, dir, testHostname(), os.Getpid(), boot, time.Now().Add(-time.Hour))
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatalf("a same-host record refused although the flock was free: %v", err)
	}
	defer unlockServerDirectory(file)
	if _, pid, _, _ := readTestWriterLockRecord(t, dir); pid != os.Getpid() {
		t.Fatalf("the record still names pid %d, want the new owner's pid %d", pid, os.Getpid())
	}
}

func TestWriterLockAllowsSameHostDeadProcess(t *testing.T) {
	boot := thisBootID(t)
	dir := t.TempDir()
	writeTestWriterLockRecord(t, dir, testHostname(), aDeadPID(t), boot, time.Now().Add(-time.Hour))
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatalf("a dead same-host process refused: %v", err)
	}
	defer unlockServerDirectory(file)
	if _, pid, _, _ := readTestWriterLockRecord(t, dir); pid != os.Getpid() {
		t.Fatalf("the record still names the dead process (pid %d), want the new owner's pid %d", pid, os.Getpid())
	}
}

func TestWriterLockRecordClearedOnRelease(t *testing.T) {
	dir := t.TempDir()
	writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now().Add(-time.Hour))
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatalf("an aged other-host record refused: %v", err)
	}
	unlockServerDirectory(file)
	data, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(data))) != 0 {
		t.Fatalf("the record outlived its holder: %q", string(data))
	}
}

func TestWriterLockProbeRefusesLiveOtherHost(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server")
	writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now())
	ran := false
	free, err := withServerLockFree(root, func() { ran = true })
	if err == nil {
		t.Fatal("withServerLockFree ignored a live other-host record")
	}
	if free || ran {
		t.Fatalf("withServerLockFree ran its function over a live other-host lock (free=%v, ran=%v)", free, ran)
	}
}

func TestWriterLockIfPresentChecksButDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now())
	if file, err := lockServerDirectoryIfPresent(dir); err == nil {
		unlockServerDirectory(file)
		t.Fatal("lockServerDirectoryIfPresent ignored a live other-host record")
	}
	// An aged record passes, and the release clears the record: a probe
	// (create=false) never writes one, so a v1 root that happens to hold a
	// lock file must not grow v2 state.
	writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now().Add(-time.Hour))
	file, err := lockServerDirectoryIfPresent(dir)
	if err != nil {
		t.Fatalf("an aged other-host record refused the probe: %v", err)
	}
	unlockServerDirectory(file)
	data, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(data))) != 0 {
		t.Fatalf("the probe left a record in the lock file: %q", string(data))
	}
}

func testHostname() string {
	host, err := os.Hostname()
	if err != nil {
		return "localhost"
	}
	return host
}

// The server itself records its owner while it runs and clears it when it
// stops, end to end through the daemon commands.
func TestServerWritesWriterLockRecord(t *testing.T) {
	root, _ := daemonFixture(t)
	var stdout, stderr strings.Builder
	if code := run([]string{"server", "start"}, &stdout, &stderr); code != 0 {
		t.Fatalf("server start: exit %d, stderr %q", code, stderr.String())
	}
	deadline := time.Now().Add(daemonStartLimit)
	for time.Now().Before(deadline) {
		if running, err := serverRunning(root); err == nil && running {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if running, err := serverRunning(root); err != nil || !running {
		t.Fatalf("the started server never held its lock (running=%v, err=%v); start stderr %q", running, err, stderr.String())
	}
	host, pid, _, beat := readTestWriterLockRecord(t, filepath.Join(root, "server"))
	if want, _ := os.Hostname(); host != want {
		t.Fatalf("the running server's record names host %q, want %q", host, want)
	}
	if want := readPID(root); pid != want {
		t.Fatalf("the running server's record names pid %d, want the pid file's %d", pid, want)
	}
	if age := time.Since(beat); age > time.Minute {
		t.Fatalf("the running server's heartbeat is %s old", age)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"server", "stop"}, &stdout, &stderr); code != 0 {
		t.Fatalf("server stop: exit %d, stderr %q", code, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(root, "server", ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(data))) != 0 {
		t.Fatalf("the stopped server left its record behind: %q", string(data))
	}
}
