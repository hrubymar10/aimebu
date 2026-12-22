package worktree

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

// reclaimableIgnored matches only the directory components of an ignored path: an ignored regular file whose own name equals a listed
// directory name is a person's file and keeps the worktree, while the same name as a directory, or as a parent directory component, is
// regenerable build output.
func TestReclaimableIgnoredMatchesDirectoryComponentsOnly(t *testing.T) {
	set := reclaimableSet([]string{"build", "node_modules"})
	cases := []struct {
		name string
		want bool
	}{
		{"build", false},      // an ignored regular file named build is a person's file
		{"build/", true},      // the same name as a directory is build output
		{"build/out.o", true}, // output inside the listed directory
		{"nested/build/out.o", true},
		{"node_modules", false}, // an ignored regular file named node_modules
		{"node_modules/", true},
		{"pkg/node_modules/dep", true},
		{"src/build.go", false}, // only whole components match
		{"scratch.go", false},
	}
	for _, tc := range cases {
		if got := reclaimableIgnored(tc.name, set); got != tc.want {
			t.Errorf("reclaimableIgnored(%q)=%v want %v", tc.name, got, tc.want)
		}
	}
	if reclaimableIgnored("build", nil) {
		t.Error("an empty list must reclaim nothing")
	}
}

// An ignored regular FILE named like a listed build directory keeps a closed room's worktree: the sweep's exception is for build output
// inside the listed directories, and a person's file named build is not regenerable output. A file inside a listed directory still
// reclaims, as TestRemoveClosedRoomReclaimsBuildDirs covers.
func TestRemoveClosedRoomKeepsIgnoredFileNamedBuild(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("build\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore a build name")
	item, err := Ensure(ctx, root, "room_buildfile", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "build"), []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_buildfile", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("an ignored file named build was reclaimed: %+v err=%v", kept, err)
	}
	if !strings.Contains(kept.Reason, "build") {
		t.Fatalf("the reason does not name the kept file: %q", kept.Reason)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("worktree path gone after a preserved removal: %v", err)
	}
}

// The adapter-allowlist and the shared runtime list must not drift: ignoredAdapterPath accepts exactly the RuntimeDirs names (plus
// .aimebu itself and its own .gitignore), so a producer built from a name the list lacks — or a list entry no producer writes — fails
// this test instead of leaving a closed worktree looking kept for ever.
func TestIgnoredAdapterPathAcceptsExactlyTheRuntimeDirs(t *testing.T) {
	probes := append(append([]string{}, runtimeignore.RuntimeDirs...), "tmp", "scratch", "notes", "uploads")
	accepted := make(map[string]bool, len(runtimeignore.RuntimeDirs))
	for _, name := range probes {
		if ignoredAdapterPath(".aimebu/" + name + "/entry") {
			accepted[name] = true
		}
	}
	for _, name := range runtimeignore.RuntimeDirs {
		if !accepted[name] {
			t.Errorf("runtime dir %q is not accepted by ignoredAdapterPath", name)
		}
	}
	for name := range accepted {
		if !slices.Contains(runtimeignore.RuntimeDirs, name) {
			t.Errorf("ignoredAdapterPath accepts %q, which no RuntimeDirs entry names", name)
		}
	}
	if !ignoredAdapterPath(".aimebu") || !ignoredAdapterPath(".aimebu/.gitignore") {
		t.Error(".aimebu itself and its .gitignore must stay accepted")
	}
	if ignoredAdapterPath("cmd/output.log") || ignoredAdapterPath("aimebu/commands/x") {
		t.Error("paths outside .aimebu/ must stay refused")
	}
}
