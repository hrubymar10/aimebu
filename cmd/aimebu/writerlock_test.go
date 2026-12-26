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
	// The test looks at the server's lock record, not at its web page, and each start would otherwise bundle the web UI with esbuild
	// before it listens: on a loaded 2-core CI runner that bundling alone pushed a start past the default 30 s (rc.8 CI).
	t.Setenv("AIMEBU_WEB_BUNDLE", "off")
	waitGenerouslyForADetachedStart(t)
	code, _, startStderr := runServerStart(t)
	if code != 0 {
		t.Fatalf("server start: exit %d, stderr %q", code, startStderr)
	}
	deadline := time.Now().Add(daemonStartLimit)
	for time.Now().Before(deadline) {
		if running, err := serverRunning(root); err == nil && running {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if running, err := serverRunning(root); err != nil || !running {
		t.Fatalf("the started server never held its lock (running=%v, err=%v); start stderr %q", running, err, startStderr)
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
	var stdout, stderr strings.Builder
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

// writeTestWriterLockClaim puts a claim in place the way another process does:
// a regular file holding one owner record.
func writeTestWriterLockClaim(t *testing.T, claimPath, host string, pid int, beat time.Time) {
	t.Helper()
	record := map[string]string{
		"host":  host,
		"pid":   strconv.Itoa(pid),
		"since": beat.Format(time.RFC3339),
		"beat":  beat.Format(time.RFC3339),
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claimPath, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func testClaimPath(dir string) string {
	return filepath.Join(dir, ".writer.lock"+writerLockClaimSuffix)
}

func readTestWriterLockSince(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf(".writer.lock does not hold an owner record: %v (%q)", err, string(data))
	}
	since, _ := record["since"].(string)
	return since
}

// One read, judgement and write of the record runs under a claim beside the
// lock, because the flock cannot order two hosts: a host that holds the claim is
// the one deciding on the record, and an acquisition that finds the claim waits
// for it rather than claiming the lock on the empty record the claimant has
// already read.
func TestWriterLockAcquisitionWaitsForAnotherHostsClaim(t *testing.T) {
	dir := t.TempDir()
	writeTestWriterLockClaim(t, testClaimPath(dir), writerLockTestOtherHost, 4321, time.Now())
	// The lock file is empty: the state the other host's claimant read, and
	// the state it is about to write over.
	if err := os.WriteFile(filepath.Join(dir, ".writer.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		file *os.File
		err  error
	}
	done := make(chan result, 1)
	go func() {
		file, err := openServerLock(dir, true)
		done <- result{file, err}
	}()
	select {
	case got := <-done:
		if got.file != nil {
			unlockServerDirectory(got.file)
		}
		t.Fatalf("the lock was claimed while another host held the claim (err=%v)", got.err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := os.Remove(testClaimPath(dir)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("the acquisition was refused after the claim went away: %v", got.err)
		}
		unlockServerDirectory(got.file)
	case <-time.After(10 * time.Second):
		t.Fatal("the acquisition never finished once the claim went away")
	}
}

// A claim another process holds only for its decision is taken down by the host
// whose acquisition took it: nothing of it outlives the acquisition.
func TestWriterLockClaimIsReleasedWithTheAcquisition(t *testing.T) {
	dir := t.TempDir()
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(testClaimPath(dir)); !os.IsNotExist(err) {
		unlockServerDirectory(file)
		t.Fatalf("the acquisition left its claim in place: %v", err)
	}
	unlockServerDirectory(file)
}

// A claim of a process that died holding it does not keep the next acquisition
// out: it is stale, taken down, and the record decides as it always did.
func TestWriterLockAbandonedClaimIsTakenDown(t *testing.T) {
	dir := t.TempDir()
	writeTestWriterLockClaim(t, testClaimPath(dir), writerLockTestOtherHost, 4321, time.Now().Add(-writerLockClaimStale-time.Minute))
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatalf("an abandoned claim refused the acquisition: %v", err)
	}
	defer unlockServerDirectory(file)
	if _, pid, _, _ := readTestWriterLockRecord(t, dir); pid != os.Getpid() {
		t.Fatalf("the record names pid %d, want this process's %d", pid, os.Getpid())
	}
}

// writeTestWriterLockClaimRenamed puts a claim at claimPath the way a
// successor appears in the race this file tests: a new file published over
// the path by rename, so the claim's identity changes under whoever read the
// old one (a write into the old file would keep the inode and prove nothing).
func writeTestWriterLockClaimRenamed(t *testing.T, claimPath, host string, pid int, beat time.Time) {
	t.Helper()
	record := map[string]string{
		"host":  host,
		"pid":   strconv.Itoa(pid),
		"since": beat.Format(time.RFC3339),
		"beat":  beat.Format(time.RFC3339),
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	temp, err := os.CreateTemp(filepath.Dir(claimPath), filepath.Base(claimPath)+".successor-*")
	if err != nil {
		t.Fatal(err)
	}
	tempPath := temp.Name()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		_ = os.Remove(tempPath)
		t.Fatal(err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		t.Fatal(err)
	}
	if err := os.Rename(tempPath, claimPath); err != nil {
		_ = os.Remove(tempPath)
		t.Fatal(err)
	}
}

// readTestClaim reads the owner record that sits at the claim path. It fails
// the test when the claim is gone or holds no record, so a test that expects
// a claim to survive a takedown never passes over a vanished file.
func readTestClaim(t *testing.T, claimPath string) (host string, pid int) {
	t.Helper()
	data, err := os.ReadFile(claimPath)
	if err != nil {
		t.Fatalf("the claim at %s is gone: %v", claimPath, err)
	}
	record, ok := decodeWriterLockRecord(data)
	if !ok {
		t.Fatalf("the claim at %s holds no record: %q", claimPath, string(data))
	}
	return record.Host, record.PID
}

// A claim that replaced ours between our release's judgement and its takedown
// — same host, even a reused pid, so the record alone cannot tell it apart —
// must survive the release: the identity the read pinned, not the path,
// decides what is taken down.
func TestWriterLockClaimReleaseNeverRemovesASuccessorsClaim(t *testing.T) {
	dir := t.TempDir()
	claimPath := testClaimPath(dir)
	writeTestWriterLockClaim(t, claimPath, testHostname(), os.Getpid(), time.Now())
	swapped := false
	writerLockClaimTakedownHook = func() {
		if swapped {
			return
		}
		swapped = true
		// A successor's claim replaces ours at the path while our release
		// sits between its judgement and its takedown.
		writeTestWriterLockClaimRenamed(t, claimPath, writerLockTestOtherHost, 4321, time.Now())
	}
	t.Cleanup(func() { writerLockClaimTakedownHook = nil })
	releaseWriterLockClaim(claimPath, writerLockOwnerRecord{Host: testHostname(), PID: os.Getpid()})
	if !swapped {
		t.Fatal("the takedown hook never ran: the release never reached its takedown")
	}
	if host, pid := readTestClaim(t, claimPath); host != writerLockTestOtherHost || pid != 4321 {
		t.Fatalf("the successor's claim did not survive the release: the claim path holds host %q pid %d", host, pid)
	}
}

// A takeover that judged a stale claim must never remove a live claimant's
// fresh claim that replaced it between the judgement and the takedown: the
// takeover waits for the fresh claim instead, and the claim survives.
func TestWriterLockStaleTakeoverNeverRemovesAFreshClaim(t *testing.T) {
	dir := t.TempDir()
	claimPath := testClaimPath(dir)
	// A claim whose holder died mid-decision: its beat is long stale, so the
	// takeover judges it abandoned.
	writeTestWriterLockClaim(t, claimPath, "writerlock-test-stale-host", 4321, time.Now().Add(-writerLockClaimStale-time.Minute))
	swapped := false
	writerLockClaimTakedownHook = func() {
		if swapped {
			return
		}
		swapped = true
		// While the takeover sits between its judgement and its takedown, a
		// live claimant publishes its own fresh claim at the path.
		writeTestWriterLockClaimRenamed(t, claimPath, writerLockTestOtherHost, 4321, time.Now())
	}
	t.Cleanup(func() { writerLockClaimTakedownHook = nil })
	previousWait := writerLockClaimWait
	writerLockClaimWait = 300 * time.Millisecond
	t.Cleanup(func() { writerLockClaimWait = previousWait })
	file, err := openServerLock(dir, true)
	if err == nil {
		unlockServerDirectory(file)
		t.Fatal("the lock was taken although a live claim sat at the claim path")
	}
	if !swapped {
		t.Fatal("the takedown hook never ran: the takeover never judged the stale claim")
	}
	if !strings.Contains(err.Error(), writerLockTestOtherHost) {
		t.Fatalf("the refusal does not name the live claimant's host: %v", err)
	}
	if host, pid := readTestClaim(t, claimPath); host != writerLockTestOtherHost || pid != 4321 {
		t.Fatalf("the live claimant's claim did not survive the takeover: the claim path holds host %q pid %d", host, pid)
	}
}

// A claim that cannot be opened at all — a symlink in the claim's place
// (refused by O_NOFOLLOW), a permission refusal — holds no record, so its
// holder is unknown: when the takeover gives up at the deadline the error
// must say so and name the open error, never print the zero record with its
// empty host and pid 0.
func TestWriterLockTakeoverNamesAnUnopenableClaim(t *testing.T) {
	dir := t.TempDir()
	claimPath := testClaimPath(dir)
	// A symlink where the claim would be: the open refuses it with ELOOP,
	// readWriterLockClaimFile gets no file at all.
	if err := os.Symlink(filepath.Join(dir, "not-a-claim"), claimPath); err != nil {
		t.Fatal(err)
	}
	previousWait := writerLockClaimWait
	writerLockClaimWait = 50 * time.Millisecond
	t.Cleanup(func() { writerLockClaimWait = previousWait })
	_, err := openServerLock(dir, true)
	if err == nil {
		t.Fatal("the lock was taken although the claim path holds an unopenable symlink")
	}
	msg := err.Error()
	if strings.Contains(msg, "pid 0") || strings.Contains(msg, "process on ") {
		t.Fatalf("the error prints a holder that was never read: %q", msg)
	}
	if !strings.Contains(msg, "could not be read") {
		t.Fatalf("the error does not say the claim could not be read: %q", msg)
	}
	// The open error is named: the symlink refusal is ELOOP ("too many levels
	// of symbolic links" on Linux, the same syscall error's text elsewhere).
	if !strings.Contains(msg, "symbolic link") && !strings.Contains(msg, "ELOOP") {
		t.Fatalf("the error does not name the open error: %q", msg)
	}
}

// The heartbeat keeps the time the lock was taken and stops writing once
// another host's record has replaced its own: it never overwrites a record that
// is no longer its own.
func TestWriterLockHeartbeatKeepsSinceAndYieldsToANewOwner(t *testing.T) {
	dir := t.TempDir()
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockServerDirectory(file)
	since := readTestWriterLockSince(t, dir)
	if since == "" {
		t.Fatal("the acquired record names no time it was taken")
	}
	data, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	record, ok := decodeWriterLockRecord(data)
	if !ok {
		t.Fatalf(".writer.lock does not hold a record: %q", string(data))
	}
	time.Sleep(1100 * time.Millisecond) // one beat is a second wide in the record
	if !beatWriterLockRecord(file, &record) {
		t.Fatal("this holder's own beat reported the lock as another's")
	}
	if sinceNow := readTestWriterLockSince(t, dir); sinceNow != since {
		t.Fatalf("the beat moved the time the lock was taken from %s to %s", since, sinceNow)
	}
	// Another host took the lock after judging this holder stale: the next
	// beat must leave that record alone and stop.
	writeTestWriterLockRecord(t, dir, writerLockTestOtherHost, 4321, "other-boot", time.Now())
	if beatWriterLockRecord(file, &record) {
		t.Fatal("the beat reported the lock as this holder's although another host's record replaced it")
	}
	if host, _, _, _ := readTestWriterLockRecord(t, dir); host != writerLockTestOtherHost {
		t.Fatalf("the beat overwrote another host's record with %q", host)
	}
}

// Stopping the heartbeat waits for the loop to exit, so no beat can land after
// the stop returns: the caller clears the record and releases the flock next,
// and a late beat would leave a record behind for a lock nobody holds.
func TestWriterLockHeartbeatStopWaitsForTheLoop(t *testing.T) {
	dir := t.TempDir()
	file, err := openServerLock(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockServerDirectory(file)
	previous := writerLockHeartbeat
	writerLockHeartbeat = time.Millisecond
	defer func() { writerLockHeartbeat = previous }()
	stop := startWriterLockHeartbeat(file)
	time.Sleep(50 * time.Millisecond)
	stop()
	stopped, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	after, err := os.ReadFile(filepath.Join(dir, ".writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stopped) != string(after) {
		t.Fatalf("a beat landed after the stop returned:\n%s\n%s", stopped, after)
	}
}
