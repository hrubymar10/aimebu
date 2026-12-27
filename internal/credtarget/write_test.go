package credtarget

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// claudeTarget lays out a fake Claude config dir under t.TempDir.
func claudeTarget(t *testing.T) Target {
	t.Helper()
	return Target{ID: "live/claude", Tool: ToolClaude, Path: filepath.Join(t.TempDir(), ".claude", ".credentials.json"), Role: RoleLive}
}

func codexTarget(t *testing.T) Target {
	t.Helper()
	return Target{ID: "live/codex", Tool: ToolCodex, Path: filepath.Join(t.TempDir(), ".codex", "auth.json"), Role: RoleLive}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func inode(t *testing.T, path string) (uint64, time.Time) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino, info.ModTime()
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestWriteTargetCreatesTheFileAndItsDirectoryPrivately(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		target Target
		full   string
	}{{claudeTarget(t), fullClaudeA}, {codexTarget(t), fullCodexA}} {
		w := &Writer{}
		if err := w.WriteTarget(tc.target, []byte(tc.full)); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(tc.target.Path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: stat %v %v", tc.target.Tool, info, err)
		}
		if dirInfo, _ := os.Stat(filepath.Dir(tc.target.Path)); dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("%s: directory mode %v", tc.target.Tool, dirInfo.Mode().Perm())
		}
		want, _ := BuildTarget(tc.target.Tool, nil, []byte(tc.full))
		if got := readFile(t, tc.target.Path); !bytes.Equal(got, want) {
			t.Fatalf("%s: content\n got %s\nwant %s", tc.target.Tool, got, want)
		}
		if names := dirNames(t, filepath.Dir(tc.target.Path)); len(names) != 1 {
			t.Fatalf("%s: leftovers next to the target: %v", tc.target.Tool, names)
		}
	}
}

func TestWriteTargetPreservesWhatTheServerDoesNotOwn(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	if err := os.MkdirAll(filepath.Dir(target.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.Path, []byte(claudeTargetBefore), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&Writer{}).WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	got := string(readFile(t, target.Path))
	tail := claudeTargetBefore[strings.Index(claudeTargetBefore, `  "mcpOAuth"`):]
	if !strings.HasSuffix(got, tail) {
		t.Fatalf("members the server does not own changed:\n%s", got)
	}
}

func TestWriteTargetDoesNotTouchAnUnchangedFile(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
	ino, mtime := inode(t, target.Path)
	time.Sleep(20 * time.Millisecond)
	if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
	if ino2, mtime2 := inode(t, target.Path); ino2 != ino || !mtime2.Equal(mtime) {
		t.Fatalf("an idle write rewrote the file (inode %d→%d, mtime %v→%v)", ino, ino2, mtime, mtime2)
	}
	// A different credential does replace it.
	other := strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)
	if err := w.WriteTarget(target, []byte(other)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(readFile(t, target.Path), []byte(fakeAccessB)) {
		t.Fatal("new credential not written")
	}
}

func TestWriteTargetFixesALaxModeEvenWhenTheContentIsCurrent(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(target.Path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode left at %v", info.Mode().Perm())
	}
}

// A /login that landed in the target holds the only copy of a new refresh token.
func TestWriteTargetWillNotDestroyAnUnimportedLogin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		target Target
		login  string
		full   string
	}{
		{claudeTarget(t), `{"claudeAiOauth":{"accessToken":"NEW","refreshToken":"` + fakeRefresh + `"},"mcpOAuth":{}}`, fullClaudeA},
		{codexTarget(t), `{"tokens":{"access_token":"NEW","refresh_token":"` + fakeRefresh + `","account_id":"a"}}`, fullCodexA},
	} {
		if err := os.MkdirAll(filepath.Dir(tc.target.Path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tc.target.Path, []byte(tc.login), 0o600); err != nil {
			t.Fatal(err)
		}
		w := &Writer{}
		if err := w.WriteTarget(tc.target, []byte(tc.full)); !errors.Is(err, ErrRefreshTokenPresent) {
			t.Fatalf("%s: err = %v", tc.target.Tool, err)
		}
		if got := readFile(t, tc.target.Path); string(got) != tc.login {
			t.Fatalf("%s: the login was modified: %s", tc.target.Tool, got)
		}
		// A flag cannot be flipped under a concurrent fan-out: the guard stays.
		if err := w.WriteTarget(tc.target, []byte(tc.full)); !errors.Is(err, ErrRefreshTokenPresent) {
			t.Fatalf("%s: the guard is not unconditional: %v", tc.target.Tool, err)
		}
		// Only the explicit per-call method, used after the import, replaces it.
		if err := w.WriteImportedLogin(tc.target, []byte(tc.full)); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, tc.target.Path); bytes.Contains(got, []byte(fakeRefresh)) {
			t.Fatalf("%s: refresh token survived the overwrite: %s", tc.target.Tool, got)
		}
	}
}

// A blank refresh token (codex's own target form) is not a login.
func TestWriteTargetAcceptsTheTargetFormItWrote(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	for i := 0; i < 3; i++ {
		if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
}

func TestWriteTargetLockLifecycle(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	lockDir := StorageWriteLockPath(filepath.Dir(target.Path))
	w := &Writer{LockTimeout: 200 * time.Millisecond, afterLock: func() {
		if info, err := os.Stat(lockDir); err != nil || !info.IsDir() {
			t.Errorf("lock directory missing while held: %v", err)
		}
	}}
	if err := w.WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock left behind after a write: %v", err)
	}
	// Also released when the write fails.
	if err := os.WriteFile(target.Path, []byte(`{"broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteTarget(target, []byte(fullClaudeA)); err == nil {
		t.Fatal("a corrupt target was accepted")
	}
	if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock left behind after a failed write: %v", err)
	}
	if string(readFile(t, target.Path)) != `{"broken` {
		t.Fatal("a corrupt target was overwritten instead of reported")
	}
}

func TestWriteTargetCodexTakesNoLock(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	if err := (&Writer{afterLock: func() {
		if _, err := os.Stat(StorageWriteLockPath(filepath.Dir(target.Path))); err == nil {
			t.Error("codex write took a storage lock")
		}
	}}).WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
}

func TestWriteTargetBacksOffWhileAWorkerHoldsTheLock(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.Path, []byte(claudeTargetBefore), 0o600); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil { // a worker is mid-write
		t.Fatal(err)
	}
	start := time.Now()
	err := (&Writer{LockTimeout: 150 * time.Millisecond}).WriteTarget(target, []byte(fullClaudeA))
	if !errors.Is(err, ErrLockBusy) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatalf("gave up after %v, before the timeout", time.Since(start))
	}
	if string(readFile(t, target.Path)) != claudeTargetBefore {
		t.Fatal("file changed although the lock was not ours")
	}
	if _, err := os.Stat(lockDir); err != nil {
		t.Fatal("the worker's lock was removed by a contender that was not entitled to")
	}
}

func TestWriteTargetTakesOverAStaleLock(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, old, old); err != nil { // its holder died long ago
		t.Fatal(err)
	}
	if err := (&Writer{LockTimeout: time.Second}).WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatalf("stale lock not taken over: %v", err)
	}
	if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lock left behind")
	}
}

// A contender that took over the stale lock may have created a fresh one between our stat and our removal; the takeover
// must not delete a lock that is no longer the stale one.
func TestStaleLockTakeoverDoesNotRemoveAFreshlyAcquiredLock(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	swapped := false
	w := &Writer{LockTimeout: 300 * time.Millisecond, beforeStaleRemove: func() {
		if swapped {
			return
		}
		swapped = true
		// Another process removes the stale lock and takes a fresh one.
		if err := os.RemoveAll(lockDir); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(lockDir, 0o700); err != nil {
			t.Error(err)
		}
	}}
	err := w.WriteTarget(target, []byte(fullClaudeA))
	if !errors.Is(err, ErrLockBusy) {
		t.Fatalf("WriteTarget = %v, want ErrLockBusy: the fresh lock is held by someone else", err)
	}
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("the fresh lock was removed: %v", statErr)
	}
}

// Workers write mcpOAuth into the same file under the same lock; the server's
// read-modify-write must wait for them and keep what they saved.
func TestWriteTargetKeepsAWorkersMCPLogin(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.Path, []byte(`{"claudeAiOauth":{"accessToken":"OLD"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the worker saves an MCP login, then lets go
		defer wg.Done()
		time.Sleep(150 * time.Millisecond)
		if err := os.WriteFile(target.Path, []byte(`{"claudeAiOauth":{"accessToken":"OLD"},"mcpOAuth":{"plane":{"accessToken":"MCP-SAVED"}}}`), 0o600); err != nil {
			t.Error(err)
		}
		_ = os.RemoveAll(lockDir)
	}()
	if err := (&Writer{LockTimeout: 3 * time.Second}).WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	got := readFile(t, target.Path)
	if !bytes.Contains(got, []byte("MCP-SAVED")) || !bytes.Contains(got, []byte(fakeAccessA)) {
		t.Fatalf("lost update:\n%s", got)
	}
}

func TestWriteTargetKeepsItsLockAliveWhileWriting(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	lockDir := StorageWriteLockPath(filepath.Dir(target.Path))
	var before, after time.Time
	w := &Writer{HeartbeatInterval: 20 * time.Millisecond, afterLock: func() {
		info, _ := os.Stat(lockDir)
		before = info.ModTime()
		// A slow disk: wait for the heartbeat to move the mtime rather than guess how long that takes.
		after = before
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !after.After(before); time.Sleep(10 * time.Millisecond) {
			if info, err := os.Stat(lockDir); err == nil {
				after = info.ModTime()
			}
		}
	}}
	if err := w.WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	if !after.After(before) {
		t.Fatalf("lock mtime never refreshed (%v → %v): a contender would take it for stale", before, after)
	}
}

// A concurrent reader sees the previous document or the next one, never a
// partial file and never a refresh token.
func TestWriteTargetIsAtomicForReaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		target Target
		a, b   string
	}{
		{claudeTarget(t), fullClaudeA, fullClaudeBNo},
		{codexTarget(t), fullCodexA, strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)},
	} {
		w := &Writer{}
		if err := w.WriteTarget(tc.target, []byte(tc.a)); err != nil {
			t.Fatal(err)
		}
		var stop atomic.Bool
		var reads, bad atomic.Int64
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				data, err := os.ReadFile(tc.target.Path)
				if err != nil {
					bad.Add(1)
					continue
				}
				reads.Add(1)
				if !json.Valid(data) || bytes.Contains(data, []byte(fakeRefresh)) || len(data) == 0 {
					bad.Add(1)
				}
			}
		}()
		for i := 0; i < 60; i++ {
			next := tc.a
			if i%2 == 0 {
				next = tc.b
			}
			if err := w.WriteTarget(tc.target, []byte(next)); err != nil {
				t.Fatal(err)
			}
		}
		stop.Store(true)
		wg.Wait()
		if bad.Load() != 0 || reads.Load() == 0 {
			t.Fatalf("%s: %d bad reads out of %d", tc.target.Tool, bad.Load(), reads.Load())
		}
		if names := dirNames(t, filepath.Dir(tc.target.Path)); len(names) != 1 {
			t.Fatalf("%s: leftovers: %v", tc.target.Tool, names)
		}
	}
}

// A live credential file that is itself a symlink is written through, never
// replaced: the link stays a link and the file it resolves to holds the new
// content (the two paths keep showing the one real file). The unimported
// login behind the link is still refused first.
func TestWriteTargetFollowsALiveSymlink(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	store := filepath.Join(t.TempDir(), "profile", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte(fullClaudeA), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store, target.Path); err != nil {
		t.Fatal(err)
	}
	w := &Writer{}
	if err := w.WriteTarget(target, []byte(fullClaudeA)); !errors.Is(err, ErrRefreshTokenPresent) {
		t.Fatalf("a linked live file holds the full credential and must not be overwritten silently: %v", err)
	}
	// migrate-copies saved the full credential to the store first, so it may.
	if err := w.WriteImportedLogin(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(target.Path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the live link was replaced: %v %v", info, err)
	}
	if got := readFile(t, store); bytes.Contains(got, []byte(fakeRefresh)) {
		t.Fatalf("the file behind the link kept the refresh token:\n%s", got)
	}
	if got, want := readFile(t, target.Path), readFile(t, store); !bytes.Equal(got, want) {
		t.Fatalf("the link and its target diverged:\n%s\n%s", got, want)
	}
	if info, err := os.Stat(store); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the target behind the link is not 0600: %v %v", info, err)
	}
}

// A dangling live symlink is written through too: the resolved target is
// created and the link stays, so the harness's view of the path keeps working.
func TestWriteTargetFollowsADanglingSymlink(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	dir := filepath.Dir(target.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "auth.json")
	if err := os.Symlink(missing, target.Path); err != nil {
		t.Fatal(err)
	}
	w := &Writer{}
	if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(target.Path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the dangling link was replaced: %v %v", info, err)
	}
	if got := readFile(t, missing); len(got) == 0 || bytes.Contains(got, []byte(fakeRefresh)) {
		t.Fatalf("the resolved target was not created with the token-only content: %q", got)
	}
	if info, err := os.Stat(missing); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the created target is not 0600: %v %v", info, err)
	}
}

func TestWriteTargetLocksTheRealDirectoryBehindASymlink(t *testing.T) {
	t.Parallel()
	real := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	target := Target{Tool: ToolClaude, Path: filepath.Join(link, ".credentials.json")}
	var held string
	w := &Writer{afterLock: func() {
		if _, err := os.Stat(StorageWriteLockPath(real)); err == nil {
			held = "real"
		}
	}}
	if err := w.WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	if held != "real" {
		t.Fatal("the lock was not taken on the resolved directory, where Claude takes it")
	}
}

func TestWriteTargetRejectsWhatItCannotWrite(t *testing.T) {
	t.Parallel()
	w := &Writer{}
	if err := w.WriteTarget(Target{Tool: "mistral", Path: "/tmp/x"}, []byte(`{}`)); err == nil {
		t.Error("unknown tool accepted")
	}
	if err := w.WriteTarget(Target{Tool: ToolClaude, Path: "relative/.credentials.json"}, []byte(fullClaudeA)); err == nil {
		t.Error("relative path accepted")
	}
	target := claudeTarget(t)
	if err := w.WriteTarget(target, []byte(`{"claudeAiOauth":{}}`)); err == nil {
		t.Error("a credential without an access token was written")
	}
	if _, err := os.Stat(target.Path); err == nil {
		t.Error("a rejected credential left a file behind")
	}
}

// Concurrent fan-out and strip share one Writer: the strip's permission cannot
// leak into the fan-out running next to it.
func TestImportedLoginPermissionIsPerCall(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	login := `{"tokens":{"access_token":"NEW","refresh_token":"` + fakeRefresh + `","account_id":"a"}}`
	if err := os.MkdirAll(filepath.Dir(target.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.Path, []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Writer{}
	var wg sync.WaitGroup
	var refused atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if err := w.WriteTarget(target, []byte(fullCodexA)); errors.Is(err, ErrRefreshTokenPresent) {
					refused.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if refused.Load() != 160 || string(readFile(t, target.Path)) != login {
		t.Fatalf("a fan-out overwrote an unimported login (%d of 160 refused)", refused.Load())
	}
}

// The login guard runs under the storage-write lock, on what is really in the file: a pair its owner wrote after the
// caller's own check is not replaced, a removed target is not recreated, and the matching login is.
func TestWriteImportedLoginIfChecksTheTargetUnderTheLock(t *testing.T) {
	t.Parallel()
	login := `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r","expiresAt":4102444800000}}`
	newer := `{"claudeAiOauth":{"accessToken":"a2","refreshToken":"r2","expiresAt":4102444800000}}`
	tokenOnly := []byte(`{"claudeAiOauth":{"accessToken":"a","expiresAt":4102444800000}}`)
	guard := sameLoginGuard(ToolClaude, []byte(login))
	for _, tc := range []struct {
		name   string
		during func(path string)
		want   error
		check  func(t *testing.T, path string)
	}{
		{"matching login is replaced", func(string) {}, nil, func(t *testing.T, path string) {
			if got, _ := os.ReadFile(path); HasRefreshToken(ToolClaude, got) {
				t.Fatalf("not stripped: %s", got)
			}
		}},
		{"a newer pair survives", func(path string) { _ = os.WriteFile(path, []byte(newer), 0o600) }, errLoginMoved, func(t *testing.T, path string) {
			if got, _ := os.ReadFile(path); string(got) != newer {
				t.Fatalf("the newer login was overwritten: %s", got)
			}
		}},
		{"a removed target stays removed", func(path string) { _ = os.Remove(path) }, nil, func(t *testing.T, path string) {
			if _, err := os.Stat(path); err == nil {
				t.Fatal("a removed target was recreated")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := claudeTarget(t)
			if err := os.MkdirAll(filepath.Dir(target.Path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target.Path, []byte(login), 0o600); err != nil {
				t.Fatal(err)
			}
			w := &Writer{afterLock: func() { tc.during(target.Path) }}
			err := w.WriteImportedLoginIf(target, tokenOnly, guard)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			tc.check(t, target.Path)
		})
	}
}

// A holder that stalls past the stale window loses its lock directory to the
// contender that takes it over. The stalled holder must never touch or remove
// the successor's lock: its heartbeat must not refresh the new directory and
// its release must leave it in place.
func TestStalledHolderNeverTouchesOrRemovesTheNewHoldersLock(t *testing.T) {
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	lockDir := StorageWriteLockPath(dir)
	if err := (&Writer{}).WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, target.Path)

	// The stalled holder: parked in its afterLock hook, its heartbeat parked in
	// the beforeHeartbeat hook until the takeover has happened.
	oldHolderParked := make(chan struct{})
	heartbeatParked := make(chan struct{})
	heartbeatGated := make(chan struct{})
	oldDone := make(chan error, 1)
	old := &Writer{
		HeartbeatInterval: 20 * time.Millisecond,
		afterLock:         func() { close(oldHolderParked); <-heartbeatGated },
		beforeHeartbeat:   func() { close(heartbeatParked); <-heartbeatGated },
	}
	go func() { oldDone <- old.WriteTarget(target, []byte(fullClaudeBNo)) }()

	select {
	case <-oldHolderParked:
	case err := <-oldDone:
		t.Fatalf("the holder finished without ever being parked: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the holder never took the lock")
	}
	select {
	case <-heartbeatParked:
	case <-time.After(10 * time.Second):
		t.Fatal("the heartbeat never reached its first tick")
	}

	// The lock now looks stale: a contender takes it over and parks inside its
	// own write.
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	contenderParked := make(chan struct{})
	contenderGated := make(chan struct{})
	contenderDone := make(chan error, 1)
	contender := &Writer{
		HeartbeatInterval: time.Hour, // its own ticks must not move the mtime under observation
		afterLock:         func() { close(contenderParked); <-contenderGated },
	}
	go func() { contenderDone <- contender.WriteTarget(target, []byte(fullClaudeA)) }()

	select {
	case <-contenderParked:
	case err := <-contenderDone:
		t.Fatalf("the contender finished without ever being parked: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the contender never took the lock over")
	}
	newHolder, err := os.Stat(lockDir)
	if err != nil {
		t.Fatalf("the contender's lock directory is missing: %v", err)
	}

	// Let the stalled heartbeat tick: it must find a foreign directory and never
	// call Chtimes on it.
	close(heartbeatGated)
	time.Sleep(100 * time.Millisecond) // several heartbeat intervals, in case of a regression
	if again, statErr := os.Stat(lockDir); statErr != nil || !again.ModTime().Equal(newHolder.ModTime()) {
		t.Fatalf("the stalled holder refreshed the new holder's lock (mtime %v → %v)", newHolder.ModTime(), again.ModTime())
	}

	// Release the stalled holder: it must report the lost lock, not touch the
	// target, and leave the new holder's directory in place.
	if err := <-oldDone; !errors.Is(err, ErrLockLost) {
		t.Fatalf("the stalled holder's write err = %v, want ErrLockLost", err)
	}
	again, statErr := os.Stat(lockDir)
	if statErr != nil || !os.SameFile(newHolder, again) {
		t.Fatalf("the new holder's lock directory did not survive the old holder's release: %v", statErr)
	}
	if got := readFile(t, target.Path); !bytes.Equal(got, before) {
		t.Fatalf("the stalled holder overwrote the target: %s", got)
	}

	// The contender finishes normally and releases its own lock.
	close(contenderGated)
	if err := <-contenderDone; err != nil {
		t.Fatalf("the contender's write failed: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, err := os.Stat(lockDir); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the contender's lock directory was never released")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A lock directory replaced between acquisition and the first use is not ours:
// WriteTarget must abort with ErrLockLost and leave the target as it was.
func TestLostLockAbortsWriteTargetBeforeWriting(t *testing.T) {
	target := claudeTarget(t)
	dir := filepath.Dir(target.Path)
	lockDir := StorageWriteLockPath(dir)
	if err := (&Writer{}).WriteTarget(target, []byte(fullClaudeA)); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, target.Path)
	swapped := false
	w := &Writer{afterLock: func() {
		if swapped {
			return
		}
		swapped = true
		// Simulated takeover: another holder removed our lock and created its own.
		if err := os.RemoveAll(lockDir); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(lockDir, 0o700); err != nil {
			t.Error(err)
		}
	}}
	if err := w.WriteTarget(target, []byte(fullClaudeBNo)); !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	if got := readFile(t, target.Path); !bytes.Equal(got, before) {
		t.Fatalf("the target was touched: %s", got)
	}
	if _, err := os.Stat(lockDir); err != nil {
		t.Fatalf("the foreign lock directory was removed by our release: %v", err)
	}
}

// Releasing a lock whose directory has been replaced reports the loss and never
// removes the successor's directory.
func TestLockReleaseReportsLostAndLeavesAForeignDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(lockDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if lost, relErr := lock.Release(); !lost {
		t.Fatalf("release reported the replaced lock as intact: lost=%v err=%v", lost, relErr)
	}
	if info, err := os.Stat(lockDir); err != nil || !info.IsDir() {
		t.Fatalf("the foreign lock directory was removed: %v", err)
	}
}

// On a filesystem that reuses a removed directory's freed inode for the next
// mkdir of the same path (ext4 does this to the CI runners' /tmp), a takeover's
// directory passes an ownership check that compares dev+inode alone: the
// identity pinned at acquisition points at the successor's directory too, so
// the takeover looks like our own directory still being there. What survives
// the takeover is the change time (ctime) the holder recorded at acquisition:
// the successor's directory was created later, so its ctime differs, and a
// ctime cannot be set back. The takeover below is simulated independently of
// the host filesystem: the successor creates its own directory, and the
// holder's pinned identity is then re-pinned to the successor's directory,
// which is exactly what the reused inode does to every identity comparison the
// holder makes.
func TestStorageLockChangeTimeSurvivesInodeReuse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{}).lockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.check(); err != nil {
		t.Fatalf("our own fresh lock did not pass our own check: %v", err)
	}
	// The successor's takeover: remove our directory, create its own.
	if err := os.RemoveAll(lockDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The reused inode: the holder's pinned identity now describes the
	// successor's directory, so the identity comparison alone reports ours.
	reused, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	lock.id = reused
	if err := lock.check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	// Release must report the loss and never touch the successor's directory.
	if lost, relErr := lock.release(); !lost {
		t.Fatalf("release reported the taken-over lock as intact: lost=%v err=%v", lost, relErr)
	}
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("the successor's lock directory was removed by our release: %v", statErr)
	}
}

// A foreign holder's in-place refresh of the lock directory — a Chtimes that
// keeps the mtime it is judged by — must not make its directory pass for the
// stale one a contender is taking over: the refresh changes the change time
// (ctime), and the takeover re-checks the ctime it judged the staleness by
// right before the removal. The takeover must be refused and the foreign
// holder's directory left alone.
func TestStaleTakeoverRefusesAForeignRefreshThatKeepsTheOldMtime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	// The foreign holder refreshes the directory in place while the contender is
	// judging it, and keeps doing so: the mtime is written back unchanged, only
	// the ctime moves, so the takeover never stops reading the directory as
	// freshly held by someone else.
	w := &Writer{
		LockTimeout: 300 * time.Millisecond,
		beforeStaleRemove: func() {
			if err := os.Chtimes(lockDir, stale, stale); err != nil {
				t.Error(err)
			}
		},
	}
	if _, err := w.lockStorage(dir); !errors.Is(err, ErrLockBusy) {
		t.Fatalf("a refreshed lock directory was taken over: err = %v, want ErrLockBusy", err)
	}
	if _, err := os.Stat(lockDir); err != nil {
		t.Fatalf("the foreign holder's lock directory was removed: %v", err)
	}
}

// A foreign holder that refreshes the stale directory in place between the
// takeover's judgement and its rename aside loses that lock: the refresh moves
// the mtime the takeover judged the staleness by, so the moved directory fails
// the re-judgement and stays aside — never moved back, never removed — and the
// takeover takes the freed path. The foreign holder finds its lock compromised
// at its next check instead of keeping a lock someone else removed.
func TestForeignRefreshInTheTakeoverWindowIsLeftAsideAndItsHolderLosesTheLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	held, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The foreign holder's directory reads stale to a contender: backdate it,
	// and record the backdated identity and change time as the holder's own, as
	// an acquisition of that directory would have pinned them.
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	backdated, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	backdatedCT, ok := lockChangeTimeNS(backdated)
	if !ok {
		t.Skip("the platform cannot read a directory's change time")
	}
	held.lock.id = backdated
	held.lock.ctime.Store(backdatedCT)
	if err := held.Check(); err != nil {
		t.Fatalf("the holder's own check failed before the takeover: %v", err)
	}
	// The contender judges the directory stale; in the window between the
	// judgement and the rename aside the foreign holder refreshes it in place —
	// a Chtimes at the path that moves the mtime the judgement recorded.
	w := &Writer{
		LockTimeout: 300 * time.Millisecond,
		beforeAsideRename: func() {
			fresh := time.Now()
			if err := os.Chtimes(lockDir, fresh, fresh); err != nil {
				t.Error(err)
			}
		},
	}
	lock, err := w.lockStorage(dir)
	if err != nil {
		t.Fatalf("the takeover could not take the freed path: %v", err)
	}
	// The hook above was for the takeover's rename alone; the lock the takeover
	// took must release without it refreshing anything.
	lock.beforeAsideRename = nil
	defer func() {
		if lost, relErr := lock.release(); lost || relErr != nil {
			t.Errorf("the lock taken over the freed path reported lost: lost=%v err=%v", lost, relErr)
		}
	}()
	// The refreshed directory stayed aside, never moved back and never removed.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	asides := 0
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			t.Fatal(infoErr)
		}
		if !os.SameFile(backdated, info) {
			t.Fatalf("the aside entry is not the foreign holder's directory: %s", entry.Name())
		}
		asides++
	}
	if asides != 1 {
		t.Fatalf("the refreshed directory was not left aside: %d aside entries", asides)
	}
	// The path holds the takeover's fresh directory, not the foreign holder's.
	successor, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(backdated, successor) {
		t.Fatal("the refreshed directory is still at the path: the takeover moved it back")
	}
	// The foreign holder finds its lock compromised at its next check, and its
	// release removes nothing: its directory is still aside, and the takeover's
	// directory is still at the path.
	if err := held.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	if lost, relErr := held.Release(); !lost {
		t.Fatalf("the foreign holder's release reported the lock intact: lost=%v err=%v", lost, relErr)
	}
	if again, statErr := os.Lstat(lockDir); statErr != nil || !os.SameFile(successor, again) {
		t.Fatalf("the foreign holder's release touched the takeover's directory at the path: %v", statErr)
	}
	found := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
			found = true
		}
	}
	if !found {
		t.Fatal("the foreign holder's release removed the aside its directory was moved to")
	}
}

// A contender's takeover landing in the window between the stale directory's
// verification and its removal must never make the takeover delete the
// successor's fresh directory: the verification runs on the directory renamed
// aside, the removal removes that verified directory, and whatever appears at
// the path afterwards is left alone — the takeover then waits it out.
func TestStaleTakeoverNeverRemovesADirectoryCreatedInTheRaceWindow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	w := &Writer{
		LockTimeout: 300 * time.Millisecond,
		// The successor's takeover lands right after our verification, while the
		// judged directory sits aside: it creates its own directory at the path.
		afterOwnershipVerify: func() {
			if err := os.Mkdir(lockDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				t.Error(err)
			}
		},
	}
	if _, err := w.lockStorage(dir); !errors.Is(err, ErrLockBusy) {
		t.Fatalf("err = %v, want ErrLockBusy (the successor's directory must be waited out, not removed)", err)
	}
	if info, err := os.Stat(lockDir); err != nil || !info.IsDir() {
		t.Fatalf("the successor's lock directory did not survive the takeover: %v", err)
	}
}

// The same race on release: a directory created at the lock path after our
// directory was renamed aside for verification must survive the release.
func TestReleaseNeverRemovesADirectoryCreatedInTheRaceWindow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	lock.lock.afterOwnershipVerify = func() {
		if err := os.Mkdir(lockDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			t.Error(err)
		}
	}
	if lost, relErr := lock.Release(); lost || relErr != nil {
		t.Fatalf("release lost its own lock over a race-window directory: lost=%v err=%v", lost, relErr)
	}
	if info, err := os.Stat(lockDir); err != nil || !info.IsDir() {
		t.Fatalf("the successor's lock directory did not survive the release: %v", err)
	}
}

// A foreign holder's in-place refresh of our held lock directory — a Chtimes,
// with the mtime written back unchanged so no staleness rule would ever catch
// it — is the touch of someone else inside the exclusion we are supposed to
// hold alone: the check must report the lock lost, and the release must report
// the loss and leave the directory (the refresher's) in place.
func TestForeignRefreshOfTheHeldLockDirectoryIsDetected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Check(); err != nil {
		t.Fatalf("our own fresh lock did not pass our own check: %v", err)
	}
	info, err := os.Stat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lockDir, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := lock.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	if lost, relErr := lock.Release(); !lost {
		t.Fatalf("release reported the refreshed lock as intact: lost=%v err=%v", lost, relErr)
	}
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("the foreign holder's lock directory was removed by our release: %v", statErr)
	}
}

// A held lock's directory is empty — nothing inside marks it ours — so the
// stale lock a crashed aimebu holder leaves behind is cleared by Claude's
// proper-lockfile with a bare rmdir, the way it clears its own stale locks.
// Anything aimebu kept inside its lock directory (an owner token file, for
// instance) would make that rmdir fail with ENOTEMPTY and block Claude's
// takeovers forever.
func TestLegacyStaleLockDirectoryIsTakenOverByABareRmdir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	// The crashed holder: its lock outlives it, its heartbeat never ticks again.
	if _, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	// Claude's proper-lockfile clearing the stale lock: a bare rmdir.
	if err := os.Remove(lockDir); err != nil {
		t.Fatalf("Claude's bare rmdir of a stale aimebu lock failed: %v", err)
	}
	// And the lock is free to take again.
	lock2, err := (&Writer{}).LockStorage(dir)
	if err != nil {
		t.Fatalf("the lock could not be taken after the stale directory was cleared: %v", err)
	}
	if lost, relErr := lock2.Release(); lost || relErr != nil {
		t.Fatalf("the fresh lock reported lost: lost=%v err=%v", lost, relErr)
	}
}

// A release whose final removal fails for a reason other than the directory
// already being gone reports the error along with the loss, instead of
// silently reporting a clean release.
func TestReleaseReportsAFailedRemoval(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The directory renamed aside for verification is made unremovable: a file
	// appears inside it before the release's rmdir.
	lock.lock.afterOwnershipVerify = func() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Error(err)
			return
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
				if err := os.WriteFile(filepath.Join(dir, entry.Name(), "stuck"), []byte("x"), 0o600); err != nil {
					t.Error(err)
				}
				return
			}
		}
		t.Error("the lock directory was not renamed aside before its removal")
	}
	lost, relErr := lock.Release()
	if !lost {
		t.Fatal("release reported a lock it could not remove as intact")
	}
	if relErr == nil {
		t.Fatal("release reported no error for a removal that failed")
	}
	// The directory is still there, aside, waiting to age out and be collected.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	var stuckAside string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
			found = true
			stuckAside = filepath.Join(dir, entry.Name())
		}
	}
	if !found {
		t.Fatal("the unremovable lock directory vanished instead of being left aside")
	}
	// The collection is real: once the aside ages past the stale window, the
	// next acquisition of this lock removes it, its stray content included —
	// a lock directory carries nothing of ours, so an aside that is not empty
	// has something inside it that does not belong, and it must not block
	// every later collection with ENOTEMPTY forever.
	stale := time.Now().Add(-storageLockStale - time.Minute)
	if err := os.Chtimes(stuckAside, stale, stale); err != nil {
		t.Fatal(err)
	}
	lock2, err := (&Writer{}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if lost, relErr := lock2.Release(); lost || relErr != nil {
		t.Fatalf("the fresh lock reported lost: lost=%v err=%v", lost, relErr)
	}
	if _, statErr := os.Lstat(stuckAside); !os.IsNotExist(statErr) {
		t.Fatalf("the stale aside with content inside was not collected: %v", statErr)
	}
}

// Aside directories a holder left behind — it died between renaming its lock
// directory aside and removing it, or its rename back failed because another
// contender had already created a directory at the path — are invisible to
// every consumer of the lock (nothing reads the aside names) and are collected
// by the next acquisition of the same lock once they age past the stale
// window; a fresh aside, which an in-flight verification or removal may still
// own, is left alone.
func TestAsideLeftoversAreCollectedByTheNextAcquisition(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	oldAside := lockDir + ".aside-0000000000000001"
	if err := os.Mkdir(oldAside, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-storageLockStale - time.Minute)
	if err := os.Chtimes(oldAside, stale, stale); err != nil {
		t.Fatal(err)
	}
	freshAside := lockDir + ".aside-0000000000000002"
	if err := os.Mkdir(freshAside, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := (&Writer{}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if lost, relErr := lock.Release(); lost || relErr != nil {
		t.Fatalf("the fresh lock reported lost: lost=%v err=%v", lost, relErr)
	}
	if _, statErr := os.Stat(oldAside); !os.IsNotExist(statErr) {
		t.Fatalf("the stale aside leftover was not collected: %v", statErr)
	}
	if _, statErr := os.Stat(freshAside); statErr != nil {
		t.Fatalf("the fresh aside was removed while an in-flight removal may still own it: %v", statErr)
	}
}

// The heartbeat's refresh goes through the pinned descriptor: the refresh
// must really reach the directory the descriptor names — mtime advanced and
// change time moved — or every holder would read its own lock as lost at its
// first tick (the darwin path once passed a one-element timeval slice, which
// Go's Futimes refuses with EINVAL before reaching the syscall, something
// cross-builds cannot see). The test runs refreshLockDir on the current OS,
// so it exercises the platform's own implementation.
func TestRefreshLockDirRefreshesThePinnedDirectory(t *testing.T) {
	dir := t.TempDir()
	fd, err := openLockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	before, err := fd.Stat()
	if err != nil {
		t.Fatal(err)
	}
	beforeCT, ok := lockChangeTimeNS(before)
	if !ok {
		t.Skip("the platform cannot read a directory's change time")
	}
	time.Sleep(20 * time.Millisecond)
	now := time.Now()
	if err := refreshLockDir(fd, now); err != nil {
		t.Fatalf("the descriptor refresh failed: %v", err)
	}
	after, err := fd.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().After(before.ModTime()) {
		t.Fatalf("the refresh did not move the directory's mtime: before %v, after %v", before.ModTime(), after.ModTime())
	}
	afterCT, ok := lockChangeTimeNS(after)
	if !ok || afterCT == beforeCT {
		t.Fatalf("the refresh did not move the directory's change time: before %d, after %d (ok=%v)", beforeCT, afterCT, ok)
	}
}

// The heartbeat's refresh used to resolve the lock path at syscall time: a
// takeover that landed inside the window between the holder's ownership check
// and its Chtimes, on a filesystem that reuses the removed directory's inode
// (ext4 does to the CI runners' /tmp), passed the identity re-check, was
// refreshed by the stalled holder — keeping the successor's lock alive — had
// its fresh change time recorded, and was finally removed by the holder's
// release. The refresh now goes through the directory descriptor pinned at
// acquisition, so the path is never resolved at refresh time, and the
// ownership check itself names the pinned directory: identity and change time
// alone cannot make a successor pass. The takeover below leaves the holder in
// exactly the state that window used to leave behind — the successor's
// identity and change time recorded as ours — which the descriptor still
// refuses.
func TestHeartbeatNeverRefreshesAPathItDoesNotOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	var adoptedAt atomic.Pointer[time.Time]
	var adopted atomic.Pointer[os.FileInfo]
	var adoptedCtime atomic.Int64
	var adoptedCtimeOK atomic.Bool
	done := make(chan struct{})
	var once sync.Once
	var held atomic.Pointer[storageLock]
	// The takeover hook is set on the Writer before the lock is taken, so the
	// heartbeat goroutine reads it through the same write that started it —
	// never a write racing a heartbeat that is already running.
	w := &Writer{
		HeartbeatInterval: time.Millisecond,
		beforeHeartbeat: func() {
			once.Do(func() {
				// The takeover with the reused inode: the successor replaces
				// our directory with its own, fresh one. The hook runs before
				// the heartbeat takes the lock's mutex (a hook that took it
				// would deadlock against its caller), so the adoption of the
				// successor's identity and change time — the state the old
				// check-to-refresh window left behind, indistinguishable from
				// ours by metadata alone — happens in the test body once the
				// takeover is over; the descriptor pinned at acquisition
				// still names our removed directory.
				if err := os.RemoveAll(lockDir); err != nil {
					t.Error(err)
				}
				if err := os.Mkdir(lockDir, 0o700); err != nil {
					t.Error(err)
				}
				successor, err := os.Lstat(lockDir)
				if err != nil {
					t.Error(err)
					return
				}
				mod := successor.ModTime()
				adoptedAt.Store(&mod)
				adopted.Store(&successor)
				if c, ok := lockChangeTimeNS(successor); ok {
					adoptedCtime.Store(c)
					adoptedCtimeOK.Store(true)
				}
				close(done)
			})
		},
	}
	lock, err := w.lockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	held.Store(lock)
	// The heartbeat ticks every millisecond; the takeover lands inside its
	// first tick, and the ticks that follow must never refresh the successor.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the heartbeat did not tick")
	}
	// Adopt the successor: the identity and change time the holder records
	// become the successor's, exactly what the reused inode did to every
	// metadata comparison the old heartbeat made.
	{
		successor := adopted.Load()
		if successor == nil {
			t.Fatal("the takeover did not complete")
		}
		lock.mu.Lock()
		lock.id = *successor
		if adoptedCtimeOK.Load() {
			lock.ctime.Store(adoptedCtime.Load())
		}
		lock.mu.Unlock()
	}
	// Give the ticks that follow the takeover room to (wrongly) refresh the
	// successor before the mtime is judged.
	time.Sleep(50 * time.Millisecond)
	adoptedMtime := *adoptedAt.Load()
	successorAtPath, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if !successorAtPath.ModTime().Equal(adoptedMtime) {
		t.Fatalf("the stalled holder refreshed the successor's lock directory: its mtime moved from %v (at adoption) to %v", adoptedMtime, successorAtPath.ModTime())
	}
	// Release must report the loss and never touch the successor's directory.
	if lost, relErr := lock.release(); !lost {
		t.Fatalf("release reported the taken-over lock as intact: lost=%v err=%v", lost, relErr)
	}
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("the successor's lock directory was removed by our release: %v", statErr)
	}
}

// The same adoption on release: the directory a contender left at the lock
// path — its identity and change time both recorded as ours by the takeover
// that reused the removed directory's inode — must never be removed by the
// holder's release, whatever the recorded metadata says. The ownership proof
// names the pinned directory, not the path's metadata, so the release reports
// the lock lost and leaves the successor's directory in place.
func TestReleaseNeverRemovesASuccessorWhoseIdentityAndChangeTimeWereAdopted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(lockDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	successor, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	lock.lock.id = successor
	if ctime, ok := lockChangeTimeNS(successor); ok {
		lock.lock.ctime.Store(ctime)
	}
	if lost, relErr := lock.Release(); !lost {
		t.Fatalf("release reported the taken-over lock as intact: lost=%v err=%v", lost, relErr)
	}
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("the successor's lock directory was removed by our release: %v", statErr)
	}
}

// A check running beside the heartbeat must never observe the half of a
// refresh where the directory's change time has already moved and the fresh
// one is not recorded yet — the metadata on disk and the recorded change time
// disagree inside that window, and a check that read them would report a lock
// that is still ours as lost. The verify, the refresh and the record are
// serialized under the lock's mutex, so a check that hammers the lock while
// the heartbeat refreshes it every millisecond always sees a consistent pair.
func TestConcurrentCheckNeverReportsALockLostWhileTheHeartbeatRefreshes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := (&Writer{HeartbeatInterval: time.Millisecond}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := lock.Check(); err != nil {
			t.Fatalf("check reported a lock that is still ours as lost: %v", err)
		}
	}
	if lost, relErr := lock.Release(); lost || relErr != nil {
		t.Fatalf("the lock that never stopped being ours was reported lost at release: lost=%v err=%v", lost, relErr)
	}
}

// A directory that fails its re-judgement after the rename aside — a
// contender's, created in the window between the judgement and the rename —
// stays aside and is never moved back: a plain rename would replace an
// *empty* directory a contender has already created at the path (POSIX allows
// renaming a directory onto an empty directory), and no call the standard
// library offers on every supported platform moves a directory without that
// possibility. The stale takeover leaves it
// aside and waits the path out.
func TestStaleTakeoverLeavesAMismatchedDirectoryAsideInsteadOfMovingItBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	w := &Writer{
		LockTimeout: 300 * time.Millisecond,
		// The contender's takeover lands between the judgement and the rename:
		// it replaces the judged stale directory with its own fresh one, whose
		// rename aside then fails the re-judgement.
		beforeAsideRename: func() {
			if err := os.Remove(lockDir); err != nil {
				t.Error(err)
			}
			if err := os.Mkdir(lockDir, 0o700); err != nil {
				t.Error(err)
			}
		},
	}
	// The path is free once the contender's directory was moved aside, so the
	// takeover takes the lock; the contender's directory survives aside.
	lock, err := w.lockStorage(dir)
	if err != nil {
		t.Fatalf("the takeover could not take the freed path: %v", err)
	}
	// The hook above was for the takeover's rename alone; the lock the takeover
	// took must release without it replacing its own directory.
	lock.beforeAsideRename = nil
	if lost, relErr := lock.release(); lost || relErr != nil {
		t.Fatalf("the lock taken over the freed path reported lost: lost=%v err=%v", lost, relErr)
	}
	// The contender's directory survived the takeover — aside, not back at the
	// path, and not removed.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	asides := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
			asides++
			if !entry.IsDir() {
				t.Fatalf("the moved directory is not a directory anymore: %s", entry.Name())
			}
		}
	}
	if asides != 1 {
		t.Fatalf("the mismatched directory was not left aside: %d aside entries", asides)
	}
}

// The same on release: a successor's directory that landed between the
// ownership check and the rename is moved aside with everything else at the
// path, fails the re-judgement against the directory the check verified, and
// stays aside — never moved back (a plain rename would replace an *empty*
// directory at the path), never removed. The release reports the lock lost.
func TestReleaseLeavesAMismatchedDirectoryAsideInsteadOfMovingItBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	var successor os.FileInfo
	lock.lock.beforeAsideRename = func() {
		// The successor's takeover lands between our ownership check and our
		// rename: it replaces our directory with its own fresh one.
		if err := os.Remove(lockDir); err != nil {
			t.Error(err)
			return
		}
		if err := os.Mkdir(lockDir, 0o700); err != nil {
			t.Error(err)
			return
		}
		successor, err = os.Lstat(lockDir)
		if err != nil {
			t.Error(err)
		}
	}
	if lost, relErr := lock.Release(); !lost {
		t.Fatalf("release reported the replaced lock as intact: lost=%v err=%v", lost, relErr)
	}
	if successor == nil {
		t.Fatal("the successor's directory was not created in the race window")
	}
	// The successor's directory survived the release — aside, not back at the
	// path, and not removed.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			t.Fatal(infoErr)
		}
		if os.SameFile(successor, info) {
			found = true
		}
	}
	if !found {
		t.Fatal("the successor's directory did not survive the release aside")
	}
}

// A holder whose lock directory was moved aside by a contender's takeover —
// exactly what a takeover whose rename fails its re-judgement leaves behind —
// detects the loss at its next check (its descriptor no longer names the
// directory at the path) and aborts before it writes: a safe failure, not
// corruption. Its release reports the loss and touches neither the directory
// at the path nor the aside its own directory was moved to.
func TestAHolderWhoseDirectoryWasMovedAsideDetectsTheLoss(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	lock, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A contender renames the held directory aside and does not remove it (its
	// re-judgement failed), then takes the path with its own directory.
	aside := ""
	for i := 0; aside == ""; i++ {
		aside = lockDir + fmt.Sprintf(".aside-%016x", uint64(i))
		if _, statErr := os.Lstat(aside); statErr == nil {
			aside = ""
		} else if !os.IsNotExist(statErr) {
			t.Fatal(statErr)
		}
	}
	if err := os.Rename(lockDir, aside); err != nil {
		t.Fatal(err)
	}
	movedAside, err := os.Lstat(aside)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	successor, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	if lost, relErr := lock.Release(); !lost {
		t.Fatalf("release reported the moved-aside lock as intact: lost=%v err=%v", lost, relErr)
	}
	// The holder removed nothing: its own directory is still aside, and the
	// successor's directory is still at the path.
	if again, statErr := os.Lstat(aside); statErr != nil || !os.SameFile(movedAside, again) {
		t.Fatalf("the holder removed the aside its directory was moved to: %v", statErr)
	}
	if again, statErr := os.Lstat(lockDir); statErr != nil || !os.SameFile(successor, again) {
		t.Fatalf("the holder touched the successor's directory at the path: %v", statErr)
	}
}

// The takeover judges the stale directory through its own descriptor of it
// (open fd, fstat, path cross-check), so when a fresh holder replaces the
// stale directory between the judgement and the rename aside, the takeover's
// rename moves the fresh directory and the re-judgement against the
// descriptor's stat fails: the fresh directory stays aside, never moved back
// and never removed, and the fresh holder — whose directory was moved aside —
// detects the loss at its next check and removes nothing on release.
func TestAFreshHolderWhoseDirectoryTheTakeoverMovedAsideDetectsTheLoss(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := StorageWriteLockPath(dir)
	held, err := (&Writer{HeartbeatInterval: time.Hour}).LockStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The held directory reads stale to a contender: backdate it, and record
	// the backdated identity and change time as the holder's own, as an
	// acquisition of that directory would have pinned them.
	stale := time.Now().Add(-storageLockStale - 5*time.Second)
	if err := os.Chtimes(lockDir, stale, stale); err != nil {
		t.Fatal(err)
	}
	backdated, err := os.Lstat(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	backdatedCT, ok := lockChangeTimeNS(backdated)
	if !ok {
		t.Skip("the platform cannot read a directory's change time")
	}
	held.lock.id = backdated
	held.lock.ctime.Store(backdatedCT)
	if err := held.Check(); err != nil {
		t.Fatalf("the holder's own check failed before the takeover: %v", err)
	}
	// The fresh holder takes over in the window between the contender's
	// judgement and the rename aside: it removes the stale directory and
	// creates its own fresh one, as a takeover does.
	var successor *storageLock
	w := &Writer{
		LockTimeout: 300 * time.Millisecond,
		beforeAsideRename: func() {
			if err := os.Remove(lockDir); err != nil {
				t.Error(err)
				return
			}
			if err := os.Mkdir(lockDir, 0o700); err != nil {
				t.Error(err)
				return
			}
			fd, fdErr := openLockDir(lockDir)
			if fdErr != nil {
				t.Error(fdErr)
				return
			}
			id, idErr := os.Lstat(lockDir)
			if idErr != nil {
				t.Error(idErr)
				return
			}
			ct, ctOK := lockChangeTimeNS(id)
			if !ctOK {
				t.Error("the fresh directory's change time cannot be read")
				return
			}
			successor = &storageLock{path: lockDir, id: id, fd: fd, stop: make(chan struct{}), done: make(chan struct{})}
			successor.ctime.Store(ct)
			go successor.heartbeat(time.Hour)
			if err := successor.check(); err != nil {
				t.Errorf("the fresh holder's own check failed before the rename: %v", err)
			}
		},
	}
	// The takeover moves the fresh directory aside, fails the re-judgement
	// against its descriptor's stat, and takes the freed path.
	lock, err := w.lockStorage(dir)
	if err != nil {
		t.Fatalf("the takeover could not take the freed path: %v", err)
	}
	if successor == nil {
		t.Fatal("the fresh holder did not take over in the window")
	}
	// The hook above was for the takeover's rename alone; the lock the takeover
	// took must release without it replacing its own directory.
	lock.beforeAsideRename = nil
	defer func() {
		if lost, relErr := lock.release(); lost || relErr != nil {
			t.Errorf("the lock taken over the freed path reported lost: lost=%v err=%v", lost, relErr)
		}
	}()
	// The fresh holder detects the loss at its next check, and its release
	// removes nothing: its directory is still aside, and the takeover's
	// directory is still at the path.
	if err := successor.check(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	if lost, relErr := successor.release(); !lost {
		t.Fatalf("the fresh holder's release reported the lock intact: lost=%v err=%v", lost, relErr)
	}
	// The fresh directory survived the takeover — aside, not back at the path,
	// and not removed.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), filepath.Base(lockDir)+".aside-") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			t.Fatal(infoErr)
		}
		if os.SameFile(successor.id, info) {
			found = true
		}
	}
	if !found {
		t.Fatal("the fresh holder's directory did not survive the takeover aside")
	}
	if again, statErr := os.Lstat(lockDir); statErr != nil || os.SameFile(successor.id, again) {
		t.Fatalf("the fresh holder's directory is not aside: %v", statErr)
	}
}
