package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func scratchFixture(t *testing.T) (string, Result) {
	t.Helper()
	root := repoFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.log\nbuild/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", ".gitignore"}, {"commit", "-qm", "ignore"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	item, err := Ensure(context.Background(), root, "room_scratch", "")
	if err != nil {
		t.Fatal(err)
	}
	return root, item
}

func writeScratch(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectScratchClassifiesKeepsAndDigest(t *testing.T) {
	root, item := scratchFixture(t)
	writeScratch(t, item.Path, "scratch.txt", "one")
	writeScratch(t, item.Path, "dir/other.txt", "two")
	writeScratch(t, item.Path, "ignored.log", "ignored")
	writeScratch(t, item.Path, "build/output.bin", "build")
	writeScratch(t, item.Path, ".aimebu/loose.txt", "loose")
	writeScratch(t, item.Path, ".aimebu/commands/run.log", "runtime")
	result, err := InspectScratch(context.Background(), root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "ready" || result.TrackedChanges != 0 || result.UntrackedTotal != 2 || len(result.UntrackedPaths) != 2 {
		t.Fatalf("result=%+v", result)
	}
	ignored := map[string]bool{}
	for _, path := range result.IgnoredPaths {
		ignored[path] = true
	}
	if result.IgnoredTotal != 2 || len(result.IgnoredPaths) != 2 || !ignored["ignored.log"] || !ignored[".aimebu/loose.txt"] {
		t.Fatalf("ignored=%+v", result)
	}
	if result.ScratchTruncated || result.PathsDigest == "" {
		t.Fatalf("digest/truncated=%+v", result)
	}
	// The ignored build output and aimebu runtime are not scratch, and the list is capped with a total.
	for i := 0; i < scratchListLimit+3; i++ {
		writeScratch(t, item.Path, fmt.Sprintf("many/file-%03d.txt", i), "x")
	}
	capped, err := InspectScratch(context.Background(), root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if len(capped.UntrackedPaths) != scratchListLimit || capped.UntrackedTotal != scratchListLimit+5 || !capped.ScratchTruncated {
		t.Fatalf("capped=%+v", capped)
	}
	if capped.PathsDigest == result.PathsDigest {
		t.Fatal("digest did not change when scratch changed")
	}
	// A tracked change is reported separately and refuses every discard.
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tracked, err := InspectScratch(context.Background(), root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if tracked.TrackedChanges != 1 || tracked.UntrackedTotal != scratchListLimit+5 {
		t.Fatalf("tracked=%+v", tracked)
	}
}

func TestDiscardScratchDeletesConfirmedCategoryOnly(t *testing.T) {
	root, item := scratchFixture(t)
	writeScratch(t, item.Path, "scratch.txt", "one")
	writeScratch(t, item.Path, "ignored.log", "ignored")
	writeScratch(t, item.Path, ".aimebu/loose.txt", "loose")
	ctx := context.Background()
	shown, err := InspectScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "untracked", "wrong", []string{"build"}, nil); err == nil {
		t.Fatal("stale digest accepted")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "scratch_changed" {
			t.Fatalf("stale digest err=%v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); err != nil {
		t.Fatalf("stale digest deleted the file: %v", err)
	}
	discarded, err := DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "untracked", shown.PathsDigest, []string{"build"}, nil)
	if err != nil || discarded.State != "scratch_discarded" || discarded.ScratchRemoved != 1 {
		t.Fatalf("discard untracked=%+v %v", discarded, err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); !os.IsNotExist(err) {
		t.Fatalf("scratch.txt still exists: %v", err)
	}
	for _, keep := range []string{filepath.Join(item.Path, "ignored.log"), filepath.Join(item.Path, ".aimebu", "loose.txt"), item.Path} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("discard removed %s: %v", keep, err)
		}
	}
	if _, err := DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "ignored", shown.PathsDigest, []string{"build"}, nil); err == nil {
		t.Fatal("old digest accepted after scratch changed")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "scratch_changed" {
			t.Fatalf("changed digest err=%v", err)
		}
	}
	shown, err = InspectScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	discarded, err = DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "ignored", shown.PathsDigest, []string{"build"}, nil)
	if err != nil || discarded.ScratchRemoved != 2 {
		t.Fatalf("discard ignored=%+v %v", discarded, err)
	}
	for _, gone := range []string{filepath.Join(item.Path, "ignored.log"), filepath.Join(item.Path, ".aimebu", "loose.txt")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s still exists: %v", gone, err)
		}
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("worktree removed: %v", err)
	}
}

func TestDiscardScratchValidatesEveryPathBeforeRemovingAny(t *testing.T) {
	root, item := scratchFixture(t)
	ctx := context.Background()
	writeScratch(t, item.Path, "a-scratch.txt", "one")
	writeScratch(t, item.Path, "m-scratch.txt", "two")
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(item.Path, "z-link.txt")); err != nil {
		t.Fatal(err)
	}
	shown, err := InspectScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if len(shown.UntrackedPaths) != 3 || shown.UntrackedPaths[2] != "z-link.txt" {
		t.Fatalf("refused path does not sort last: %+v", shown.UntrackedPaths)
	}
	_, err = DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "untracked", shown.PathsDigest, []string{"build"}, nil)
	for _, keep := range []string{"a-scratch.txt", "m-scratch.txt"} {
		if _, statErr := os.Stat(filepath.Join(item.Path, keep)); statErr != nil {
			t.Fatalf("refused discard removed %s: %v (err=%v)", keep, statErr, err)
		}
	}
	if err == nil {
		t.Fatal("symlink accepted")
	}
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "unsafe_path" || !strings.Contains(problem.Error(), "z-link.txt") {
		t.Fatalf("symlink err=%v", err)
	}
	if data, readErr := os.ReadFile(outside); readErr != nil || string(data) != "outside" {
		t.Fatalf("symlink target changed: %q %v", data, readErr)
	}
}

func TestDiscardScratchRefusesTrackedChangesSymlinkAndNestedRepo(t *testing.T) {
	root, item := scratchFixture(t)
	ctx := context.Background()
	writeScratch(t, item.Path, "scratch.txt", "one")
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	shown, err := InspectScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "untracked", shown.PathsDigest, []string{"build"}, nil); err == nil {
		t.Fatal("tracked change accepted")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "tracked_changes" {
			t.Fatalf("tracked err=%v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); err != nil {
		t.Fatalf("tracked refusal deleted scratch: %v", err)
	}
	// A symlinked scratch path is refused and its target outside the worktree survives.
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(item.Path, "link.txt")); err != nil {
		t.Fatal(err)
	}
	shown, err = InspectScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "untracked", shown.PathsDigest, []string{"build"}, nil); err == nil {
		t.Fatal("symlink accepted")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "unsafe_path" {
			t.Fatalf("symlink err=%v", err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "outside" {
		t.Fatalf("symlink target changed: %q %v", data, err)
	}
	if err := os.Remove(filepath.Join(item.Path, "link.txt")); err != nil {
		t.Fatal(err)
	}
	// A nested repository keeps the whole worktree out of scratch discard.
	if err := os.MkdirAll(filepath.Join(item.Path, "nested", ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	shown, err = InspectScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscardScratch(ctx, root, "room_scratch", item.BaseRef, item.BaseCommit, "untracked", shown.PathsDigest, []string{"build"}, nil); err == nil {
		t.Fatal("nested repo accepted")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "nested_repo" {
			t.Fatalf("nested err=%v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); err != nil {
		t.Fatalf("nested refusal deleted scratch: %v", err)
	}
}

// The scratch listing is untouched by the sweeps' rule for .aimebu/tmp: a live room's scratch view still names the reserved
// scratch below .aimebu/tmp as ignored work a person may discard, because the sweeps' skip is the closed-room mode's alone.
func TestInspectScratchStillListsTheReservedTmpScratch(t *testing.T) {
	root, item := scratchFixture(t)
	writeScratch(t, item.Path, ".aimebu/tmp/gohome/gitconfig", "cache")
	writeScratch(t, item.Path, ".aimebu/tmp/cache/blob", "cache")
	result, err := InspectScratch(context.Background(), root, "room_scratch", item.BaseRef, item.BaseCommit, []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	ignored := map[string]bool{}
	for _, path := range result.IgnoredPaths {
		ignored[path] = true
	}
	if result.IgnoredTotal != 2 || len(result.IgnoredPaths) != 2 || !ignored[".aimebu/tmp/gohome/gitconfig"] || !ignored[".aimebu/tmp/cache/blob"] {
		t.Fatalf("ignored=%+v", result)
	}
}
