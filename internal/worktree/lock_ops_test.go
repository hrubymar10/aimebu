package worktree

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/processid"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func testWorktreeErrorCode(err error) string {
	var wtErr *Error
	if errors.As(err, &wtErr) {
		return wtErr.Code
	}
	return ""
}

func TestWorktreeLockHelperProcess(t *testing.T) {
	if os.Getenv("AIMEBU_TEST_WORKTREE_LOCK_HELPER") != "1" {
		return
	}
	hold, err := time.ParseDuration(os.Getenv("AIMEBU_TEST_WORKTREE_LOCK_HOLD"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad hold:", err)
		os.Exit(2)
	}
	file, err := os.OpenFile(os.Getenv("AIMEBU_TEST_WORKTREE_LOCK_PATH"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		os.Exit(2)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(os.Stderr, "flock:", err)
		os.Exit(3)
	}
	fmt.Println("locked")
	time.Sleep(hold)
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	_ = file.Close()
	os.Exit(0)
}

func holdWorktreeLock(t *testing.T, root string, hold time.Duration) {
	t.Helper()
	_, exclude, err := repo(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(filepath.Dir(exclude), "aimebu-worktrees.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorktreeLockHelperProcess$")
	cmd.Env = append(os.Environ(),
		"AIMEBU_TEST_WORKTREE_LOCK_HELPER=1",
		"AIMEBU_TEST_WORKTREE_LOCK_PATH="+lockPath,
		"AIMEBU_TEST_WORKTREE_LOCK_HOLD="+hold.String(),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("lock helper did not lock: %v: %s", err, stderr.String())
	}
	if strings.TrimSpace(line) != "locked" {
		t.Fatalf("lock helper output=%q stderr=%s", line, stderr.String())
	}
}

func TestLockWaitIsBoundedAndReturnsWorktreeLocked(t *testing.T) {
	const hold = 3 * time.Second
	t.Run("ensure", func(t *testing.T) {
		root := repoFixture(t)
		holdWorktreeLock(t, root, hold)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := Ensure(ctx, root, "room_lock_ensure", "")
		elapsed := time.Since(start)
		if code := testWorktreeErrorCode(err); code != "worktree_locked" {
			t.Fatalf("Ensure error=%v code=%q, want worktree_locked", err, code)
		}
		if elapsed >= 2*time.Second {
			t.Fatalf("Ensure waited %v instead of honoring the context deadline", elapsed)
		}
		if _, err := os.Stat(filepath.Join(root, ".aimebu", "worktrees", "room_lock_ensure")); !os.IsNotExist(err) {
			t.Fatalf("Ensure created a worktree despite the lock error: %v", err)
		}
	})
	t.Run("remove", func(t *testing.T) {
		root := repoFixture(t)
		item, err := Ensure(context.Background(), root, "room_lock_remove", "")
		if err != nil {
			t.Fatal(err)
		}
		holdWorktreeLock(t, root, hold)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err = Remove(ctx, root, "room_lock_remove", item.BaseRef, false)
		elapsed := time.Since(start)
		if code := testWorktreeErrorCode(err); code != "worktree_locked" {
			t.Fatalf("Remove error=%v code=%q, want worktree_locked", err, code)
		}
		if elapsed >= 2*time.Second {
			t.Fatalf("Remove waited %v instead of honoring the context deadline", elapsed)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatalf("Remove changed the worktree despite the lock error: %v", err)
		}
	})
}

type testOperationMarker struct {
	Op           string `json:"op"`
	Target       string `json:"target"`
	PID          int    `json:"pid"`
	ProcessStart string `json:"process_start"`
	Nonce        string `json:"nonce"`
}

func writeTestOperationMarker(t *testing.T, root, op, target string, pid int, start, nonce string) string {
	t.Helper()
	dir := filepath.Join(root, ".aimebu", "worktrees", ".ops")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, nonce+".json")
	data, err := json.Marshal(testOperationMarker{Op: op, Target: target, PID: pid, ProcessStart: start, Nonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func currentProcessStartString(t *testing.T) string {
	t.Helper()
	start := processid.Start(os.Getpid())
	if start == "" {
		t.Fatal("could not determine this process's start")
	}
	return start
}

func deadProcessID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func markerFolder(t *testing.T, root string) string {
	t.Helper()
	return filepath.Join(root, ".aimebu", "worktrees", ".ops")
}

func TestActiveOperationMarkerBlocksDestructiveOperations(t *testing.T) {
	t.Run("remove", func(t *testing.T) {
		root := repoFixture(t)
		item, err := Ensure(context.Background(), root, "room_marker_remove", "")
		if err != nil {
			t.Fatal(err)
		}
		markerPath := writeTestOperationMarker(t, root, "ensure", item.Path, os.Getpid(), currentProcessStartString(t), "live-remove")
		_, err = Remove(context.Background(), root, "room_marker_remove", item.BaseRef, false)
		if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
			t.Fatalf("Remove error=%v code=%q, want worktree_operation_active", err, code)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatalf("Remove touched the worktree despite an active marker: %v", err)
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("live marker was removed: %v", err)
		}
		entries, err := os.ReadDir(markerFolder(t, root))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("operation left its own marker behind: %v", entries)
		}
	})
	t.Run("closed room removal", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", ".gitignore")
		gitIn(t, root, "commit", "-qm", "ignore")
		item, err := Ensure(context.Background(), root, "room_marker_closed", "")
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(item.Path, "target")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "a"), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
		markerPath := writeTestOperationMarker(t, root, "ensure", item.Path, os.Getpid(), currentProcessStartString(t), "live-closed")
		_, err = RemoveClosedRoom(context.Background(), root, "room_marker_closed", "", DefaultReclaimableBuildDirs)
		if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
			t.Fatalf("RemoveClosedRoom error=%v code=%q, want worktree_operation_active", err, code)
		}
		if _, err := os.Stat(filepath.Join(target, "a")); err != nil {
			t.Fatalf("closed-room removal reclaimed output despite an active marker: %v", err)
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("live marker was removed: %v", err)
		}
	})
	t.Run("reclaim", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", ".gitignore")
		gitIn(t, root, "commit", "-qm", "ignore")
		item, err := Ensure(context.Background(), root, "room_marker_reclaim", "")
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(item.Path, "target")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "a"), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
		markerPath := writeTestOperationMarker(t, root, "ensure", item.Path, os.Getpid(), currentProcessStartString(t), "live-reclaim")
		_, err = ReclaimBuildOutput(context.Background(), item.Path, DefaultReclaimableBuildDirs, false)
		if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
			t.Fatalf("ReclaimBuildOutput error=%v code=%q, want worktree_operation_active", err, code)
		}
		if _, err := os.Stat(filepath.Join(target, "a")); err != nil {
			t.Fatalf("reclaim removed output despite an active marker: %v", err)
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("live marker was removed: %v", err)
		}
	})
	t.Run("remove orphan", func(t *testing.T) {
		root := repoFixture(t)
		worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
		if err := os.MkdirAll(worktreeRoot, 0700); err != nil {
			t.Fatal(err)
		}
		orphan := filepath.Join(worktreeRoot, "orphan_marker")
		gitIn(t, root, "worktree", "add", "-q", "-b", "orphan_marker_branch", orphan, "HEAD")
		markerPath := writeTestOperationMarker(t, root, "ensure", orphan, os.Getpid(), currentProcessStartString(t), "live-orphan")
		_, err := RemoveOrphan(context.Background(), root, orphan, true)
		if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
			t.Fatalf("RemoveOrphan error=%v code=%q, want worktree_operation_active", err, code)
		}
		if _, err := os.Stat(orphan); err != nil {
			t.Fatalf("RemoveOrphan touched the orphan despite an active marker: %v", err)
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("live marker was removed: %v", err)
		}
	})
}

func TestStaleOperationMarkersAreIgnoredAndCleaned(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pid   func(t *testing.T) int
		start string
		nonce string
	}{
		{"gone", deadProcessID, "", "stale-gone"},
		{"reused pid", func(t *testing.T) int { return os.Getpid() }, "an-earlier-start-time", "stale-reused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := repoFixture(t)
			item, err := Ensure(context.Background(), root, "room_marker_stale", "")
			if err != nil {
				t.Fatal(err)
			}
			markerPath := writeTestOperationMarker(t, root, "ensure", item.Path, tc.pid(t), tc.start, tc.nonce)
			removed, err := Remove(context.Background(), root, "room_marker_stale", item.BaseRef, false)
			if err != nil || removed.State != "removed" {
				t.Fatalf("Remove=%+v err=%v, want removed", removed, err)
			}
			if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
				t.Fatalf("worktree survived: %v", err)
			}
			if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
				t.Fatalf("stale marker was not cleaned: %v", err)
			}
		})
	}
}

func TestUnknownOperationMarkerOwnerBlocksRemoval(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(context.Background(), root, "room_marker_unknown", "")
	if err != nil {
		t.Fatal(err)
	}
	markerPath := writeTestOperationMarker(t, root, "ensure", item.Path, os.Getpid(), "unknown-owner-start", "unknown-owner")
	originalState := processState
	processState = func(pid int) (processid.StartState, string) {
		if pid != os.Getpid() {
			t.Errorf("processState pid=%d, want marker pid %d", pid, os.Getpid())
		}
		return processid.StartUnknown, ""
	}
	t.Cleanup(func() { processState = originalState })
	_, err = Remove(context.Background(), root, "room_marker_unknown", item.BaseRef, false)
	if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
		t.Fatalf("Remove error=%v code=%q, want worktree_operation_active", err, code)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("Remove touched the worktree while the owner state was unknown: %v", err)
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("unknown-state marker was removed: %v", err)
	}
}

func fakeBusyBoxPS(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
case " $* " in
  *" -o "*|*" -p "*|*" lstart="*) echo "ps: bad -o argument" >&2; exit 1;;
esac
echo "ps: bad -p argument" >&2
exit 1
`
	if err := testenv.WriteExecutable(filepath.Join(bin, "ps"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// On a Linux host whose ps rejects the lstart query (BusyBox), a live marker owner is still identified through procfs: the
// marker blocks removal as an active operation and an unmarked leftover trash is swept by the next operation. Red on the
// parent, where the failed ps left the marker owner unknown and the sweep skipped.
func TestBusyBoxPSResolvesLiveMarkerAndSweepsTrash(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the procfs fallback is Linux-only")
	}
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_busybox_live", "")
	if err != nil {
		t.Fatal(err)
	}
	start := currentProcessStartString(t)
	markerPath := writeTestOperationMarker(t, root, "ensure", item.Path, os.Getpid(), start, "busybox-live")
	fakeBusyBoxPS(t)
	_, err = Remove(ctx, root, "room_busybox_live", item.BaseRef, false)
	if code := testWorktreeErrorCode(err); code != "worktree_operation_active" || !strings.Contains(err.Error(), "is active") {
		t.Fatalf("Remove error=%v code=%q, want an active-operation refusal from the resolved marker owner", err, code)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("Remove touched the worktree while the live marker owner was resolved: %v", err)
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("live marker was removed: %v", err)
	}
	trashRoot := filepath.Join(root, ".aimebu", "worktrees")
	trash := filepath.Join(trashRoot, ".trash-fedcba9876543210fedcba9876543210")
	if err := os.MkdirAll(trash, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trash, "file.txt"), []byte("sweep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(ctx, root, "room_busybox_next", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(trash); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unmarked leftover trash survived the next operation while a live marker was resolved via procfs: %v", err)
	}
}

func TestListOrphansSkipsOperationMarkerFolder(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(context.Background(), root, "room_marker_list", "")
	if err != nil {
		t.Fatal(err)
	}
	writeTestOperationMarker(t, root, "ensure", item.Path, os.Getpid(), currentProcessStartString(t), "list-marker")
	orphans, err := ListOrphans(context.Background(), root, map[string]bool{item.Path: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, orphan := range orphans {
		if orphan.Name == ".ops" || strings.HasPrefix(orphan.Name, ".ops/") {
			t.Fatalf("operation marker folder listed as an orphan: %+v", orphans)
		}
	}
	t.Run("remove orphan refuses marker folder", func(t *testing.T) {
		_, err := RemoveOrphan(context.Background(), root, filepath.Join(root, ".aimebu", "worktrees", ".ops"), true)
		if code := testWorktreeErrorCode(err); code != "unsafe_path" {
			t.Fatalf("RemoveOrphan on marker folder error=%v code=%q, want unsafe_path", err, code)
		}
		if _, err := os.Stat(markerFolder(t, root)); err != nil {
			t.Fatalf("marker folder was removed: %v", err)
		}
	})
}

func TestOperationDirectoryRemovedAfterLastMarker(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_lifecycle")
	first, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatal(err)
	}
	second, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatal(err)
	}
	first.remove()
	if _, err := os.Stat(markerFolder(t, root)); err != nil {
		t.Fatalf("operation directory disappeared while a marker was active: %v", err)
	}
	if _, err := os.Stat(second.path); err != nil {
		t.Fatalf("second marker disappeared: %v", err)
	}
	second.remove()
	if _, err := os.Stat(markerFolder(t, root)); !os.IsNotExist(err) {
		t.Fatalf("operation directory remained after the last marker: %v", err)
	}
}

func TestOperationDirectoryHandlesConcurrentMarkers(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_concurrent")
	const workers = 8
	const rounds = 25
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			for j := 0; j < rounds; j++ {
				marker, err := beginOperation(root, "test", target)
				if err != nil {
					errCh <- err
					return
				}
				marker.remove()
			}
			errCh <- nil
		}()
	}
	for i := 0; i < workers; i++ {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(markerFolder(t, root)); !os.IsNotExist(err) {
		t.Fatalf("operation directory remained after concurrent markers: %v", err)
	}
}

func TestBeginOperationRetriesWhenOperationDirectoryDisappearsAfterCreate(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_race")
	opsRoot := markerFolder(t, root)
	orig := afterDirectoryMkdir
	removed := false
	afterDirectoryMkdir = func(path string) {
		if path == opsRoot && !removed {
			removed = true
			if err := os.Remove(opsRoot); err != nil {
				t.Errorf("remove ops directory in hook: %v", err)
			}
		}
	}
	t.Cleanup(func() { afterDirectoryMkdir = orig })
	marker, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatalf("beginOperation failed after concurrent ops directory cleanup: %v", err)
	}
	defer marker.remove()
	if !removed {
		t.Fatal("test hook did not remove the ops directory after mkdir")
	}
	if _, err := os.Stat(marker.path); err != nil {
		t.Fatalf("operation marker was not written: %v", err)
	}
}

func TestBeginOperationRefusesNonDirectoryRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	if err := os.Symlink(filepath.Join(base, "missing"), root); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := beginOperation(root, "test", filepath.Join(root, ".aimebu", "worktrees", "room_marker_non_dir"))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("beginOperation accepted a non-directory root")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("beginOperation retried forever on a non-directory root")
	}
}

func TestBeginOperationRetriesWhenOperationDirectoryDisappearsDuringCreate(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_create_race")
	opsRoot := markerFolder(t, root)
	origCreate := createOperationTemp
	removed := false
	createOperationTemp = func(dir, pattern string) (*os.File, error) {
		if dir == opsRoot && !removed {
			removed = true
			if err := os.Remove(opsRoot); err != nil {
				t.Errorf("remove ops directory in create seam: %v", err)
			}
			return nil, &os.PathError{Op: "open", Path: filepath.Join(opsRoot, ".tmp-race"), Err: syscall.EINVAL}
		}
		return origCreate(dir, pattern)
	}
	t.Cleanup(func() { createOperationTemp = origCreate })
	marker, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatalf("beginOperation failed after .ops disappeared during create: %v", err)
	}
	defer marker.remove()
	if !removed {
		t.Fatal("test seam did not remove the ops directory")
	}
	if _, err := os.Stat(marker.path); err != nil {
		t.Fatalf("operation marker was not written: %v", err)
	}
}

func TestBeginOperationRetriesWhenOperationDirectoryDisappearsDuringRename(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_rename_race")
	opsRoot := markerFolder(t, root)
	origRename := renameOperationTemp
	removed := false
	renameOperationTemp = func(oldPath, newPath string) error {
		if filepath.Dir(newPath) == opsRoot && !removed {
			removed = true
			if err := os.Remove(oldPath); err != nil {
				t.Errorf("remove temp marker in rename seam: %v", err)
			}
			if err := os.Remove(opsRoot); err != nil {
				t.Errorf("remove ops directory in rename seam: %v", err)
			}
			return &os.PathError{Op: "rename", Path: newPath, Err: syscall.EINVAL}
		}
		return origRename(oldPath, newPath)
	}
	t.Cleanup(func() { renameOperationTemp = origRename })
	marker, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatalf("beginOperation failed after .ops disappeared during rename: %v", err)
	}
	defer marker.remove()
	if !removed {
		t.Fatal("test seam did not remove the ops directory")
	}
	if _, err := os.Stat(marker.path); err != nil {
		t.Fatalf("operation marker was not written: %v", err)
	}
}

func TestBeginOperationBoundsRetriesWhenOperationDirectoryKeepsDisappearing(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_create_race_bound")
	opsRoot := markerFolder(t, root)
	origCreate := createOperationTemp
	attempts := 0
	createOperationTemp = func(dir, pattern string) (*os.File, error) {
		if dir != opsRoot {
			return origCreate(dir, pattern)
		}
		attempts++
		if err := os.Remove(opsRoot); err != nil && !os.IsNotExist(err) {
			t.Errorf("remove ops directory in create seam: %v", err)
		}
		return nil, &os.PathError{Op: "open", Path: filepath.Join(opsRoot, ".tmp-race"), Err: syscall.EINVAL}
	}
	t.Cleanup(func() { createOperationTemp = origCreate })
	_, err := beginOperation(root, "test", target)
	if !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("beginOperation error=%v, want the persistent EINVAL", err)
	}
	if attempts != operationMarkerDirectoryRetryLimit+1 {
		t.Fatalf("beginOperation attempts=%d, want %d", attempts, operationMarkerDirectoryRetryLimit+1)
	}
}

func TestCheckActiveOperationsTreatsVanishedOpsDirectoryAsNoMarkers(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_check_vanish")
	opsRoot := markerFolder(t, root)
	marker, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatal(err)
	}
	defer marker.remove()
	orig := readOperationDir
	calls := 0
	readOperationDir = func(dir string) ([]os.DirEntry, error) {
		if dir == opsRoot && calls == 0 {
			calls++
			if err := os.RemoveAll(opsRoot); err != nil {
				t.Errorf("remove ops directory in read seam: %v", err)
			}
			return nil, &os.PathError{Op: "readdir", Path: opsRoot, Err: syscall.EINVAL}
		}
		return orig(dir)
	}
	t.Cleanup(func() { readOperationDir = orig })
	if err := checkActiveOperations(opsRoot, marker); err != nil {
		t.Fatalf("a vanished .ops during read must be no markers, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("read seam calls=%d, want 1", calls)
	}
}

func TestCheckActiveOperationsRetriesAndReadsReplacedOpsDirectory(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_check_replace")
	opsRoot := markerFolder(t, root)
	marker, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatal(err)
	}
	orig := readOperationDir
	calls := 0
	readOperationDir = func(dir string) ([]os.DirEntry, error) {
		if dir == opsRoot && calls == 0 {
			calls++
			if err := os.RemoveAll(opsRoot); err != nil {
				t.Errorf("remove ops directory in read seam: %v", err)
			}
			writeTestOperationMarker(t, root, "ensure", target, os.Getpid(), currentProcessStartString(t), "recreated-live")
			return nil, &os.PathError{Op: "readdir", Path: opsRoot, Err: syscall.EINVAL}
		}
		return orig(dir)
	}
	t.Cleanup(func() { readOperationDir = orig })
	err = checkActiveOperations(opsRoot, marker)
	if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
		t.Fatalf("checkActiveOperations error=%v code=%q, want worktree_operation_active from the recreated .ops", err, code)
	}
	if calls != 1 {
		t.Fatalf("read seam calls=%d, want 1", calls)
	}
}

func TestCheckActiveOperationsRetriesTransientReadErrorOnUnreplacedOpsDirectory(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_check_einval")
	opsRoot := markerFolder(t, root)
	marker, err := beginOperation(root, "test", target)
	if err != nil {
		t.Fatal(err)
	}
	defer marker.remove()
	writeTestOperationMarker(t, root, "ensure", target, os.Getpid(), currentProcessStartString(t), "live-einval-read")
	orig := readOperationDir
	reads := 0
	injected := false
	readOperationDir = func(dir string) ([]os.DirEntry, error) {
		if dir == opsRoot {
			reads++
			if !injected {
				injected = true
				return nil, &os.PathError{Op: "readdir", Path: opsRoot, Err: syscall.EINVAL}
			}
		}
		return orig(dir)
	}
	t.Cleanup(func() { readOperationDir = orig })
	err = checkActiveOperations(opsRoot, marker)
	if code := testWorktreeErrorCode(err); code != "worktree_operation_active" {
		t.Fatalf("checkActiveOperations error=%v code=%q, want worktree_operation_active after a retried transient read error", err, code)
	}
	if reads != 2 {
		t.Fatalf("read seam calls=%d, want 2", reads)
	}
}

func TestLiveOperationTargetsRetriesTransientReadErrorOnUnreplacedOpsDirectory(t *testing.T) {
	root := repoFixture(t)
	target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_targets_einval")
	opsRoot := markerFolder(t, root)
	writeTestOperationMarker(t, root, "ensure", target, os.Getpid(), currentProcessStartString(t), "live-einval-targets")
	orig := readOperationDir
	reads := 0
	injected := false
	readOperationDir = func(dir string) ([]os.DirEntry, error) {
		if dir == opsRoot {
			reads++
			if !injected {
				injected = true
				return nil, &os.PathError{Op: "readdir", Path: opsRoot, Err: syscall.EINVAL}
			}
		}
		return orig(dir)
	}
	t.Cleanup(func() { readOperationDir = orig })
	targets, err := liveOperationTargets(opsRoot)
	if err != nil {
		t.Fatalf("liveOperationTargets failed after a retried transient read error: %v", err)
	}
	if len(targets) != 1 || targets[0] != target {
		t.Fatalf("liveOperationTargets targets=%v, want [%s]", targets, target)
	}
	if reads != 2 {
		t.Fatalf("read seam calls=%d, want 2", reads)
	}
}

func TestOperationDirectoryReadBoundsPersistentEINVAL(t *testing.T) {
	t.Run("checkActiveOperations", func(t *testing.T) {
		root := repoFixture(t)
		target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_check_einval_bound")
		opsRoot := markerFolder(t, root)
		marker, err := beginOperation(root, "test", target)
		if err != nil {
			t.Fatal(err)
		}
		defer marker.remove()
		orig := readOperationDir
		calls := 0
		readOperationDir = func(dir string) ([]os.DirEntry, error) {
			if dir == opsRoot {
				calls++
				return nil, &os.PathError{Op: "readdir", Path: opsRoot, Err: syscall.EINVAL}
			}
			return orig(dir)
		}
		t.Cleanup(func() { readOperationDir = orig })
		err = checkActiveOperations(opsRoot, marker)
		if !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("checkActiveOperations error=%v, want the persistent EINVAL", err)
		}
		if code := testWorktreeErrorCode(err); code != "" {
			t.Fatalf("checkActiveOperations error=%v code=%q, want the raw unwrapped error", err, code)
		}
		if calls != operationMarkerDirectoryRetryLimit+1 {
			t.Fatalf("read seam calls=%d, want %d", calls, operationMarkerDirectoryRetryLimit+1)
		}
	})
	t.Run("liveOperationTargets", func(t *testing.T) {
		root := repoFixture(t)
		target := filepath.Join(root, ".aimebu", "worktrees", "room_marker_targets_einval_bound")
		opsRoot := markerFolder(t, root)
		writeTestOperationMarker(t, root, "ensure", target, os.Getpid(), currentProcessStartString(t), "live-einval-bound")
		orig := readOperationDir
		calls := 0
		readOperationDir = func(dir string) ([]os.DirEntry, error) {
			if dir == opsRoot {
				calls++
				return nil, &os.PathError{Op: "readdir", Path: opsRoot, Err: syscall.EINVAL}
			}
			return orig(dir)
		}
		t.Cleanup(func() { readOperationDir = orig })
		targets, err := liveOperationTargets(opsRoot)
		if len(targets) != 0 {
			t.Fatalf("liveOperationTargets targets=%v, want none", targets)
		}
		if !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("liveOperationTargets error=%v, want the persistent EINVAL", err)
		}
		if code := testWorktreeErrorCode(err); code != "" {
			t.Fatalf("liveOperationTargets error=%v code=%q, want the raw unwrapped error", err, code)
		}
		if calls != operationMarkerDirectoryRetryLimit+1 {
			t.Fatalf("read seam calls=%d, want %d", calls, operationMarkerDirectoryRetryLimit+1)
		}
	})
}
