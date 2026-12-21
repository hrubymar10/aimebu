package supervisor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// The `ensure_guarded` worktree action asks the server's worktree guard before it touches a folder left on another
// branch: an in-use answer refuses with the folder untouched, a clean answer returns the folder to the room branch.
func TestWorktreeOpEnsureGuardedAsksTheGuardBeforeItSwitches(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "master")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "tracked.txt")
	git("commit", "-qm", "base")
	item, err := worktree.Ensure(ctx, root, "room_guard", "")
	if err != nil {
		t.Fatal(err)
	}
	// A worker left the checkout on a feature branch with one committed file.
	gitIn(item.Path, "checkout", "-qb", "feature")
	if err := os.WriteFile(filepath.Join(item.Path, "room-work.txt"), []byte("room work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(item.Path, "add", "room-work.txt")
	gitIn(item.Path, "commit", "-qm", "feature work")
	t.Setenv("PATH", t.TempDir()+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	peer := newMachinePeer(t, func(protocol.Frame) protocol.Frame {
		return protocol.Frame{V: protocol.Version, Type: protocol.HelloAck, SupportsWorktreeGuard: true}
	})
	c := NewClient("machine", "key", peer.server.URL, journal, adapter.NewMulti(adapter.NewFake()))
	c.OnError = func(error) {}
	runClient(t, c, true)
	waitHello(t, peer)

	// The guard answers in use: the refusal travels typed, and the folder stays on the feature branch.
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-guarded-in-use", CheckoutPath: root, RoomID: "room_guard", WorktreeAction: "ensure_guarded"}
	guardFrame := peer.next(t, protocol.WorktreeGuard)
	if guardFrame.WorktreeTarget != item.Path {
		t.Fatalf("guard frame=%+v", guardFrame)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID, WorktreeInUse: true}
	refused := peer.next(t, protocol.WorktreeResult)
	if refused.ReqID != "req-guarded-in-use" || refused.Code != "worktree_in_use" {
		t.Fatalf("in-use refusal=%+v", refused)
	}
	if ref := gitSymbolicRef(t, item.Path); ref != "refs/heads/feature" {
		t.Fatalf("the folder moved under an in-use answer: %q", ref)
	}

	// The guard answers clean: the folder is returned to the room branch, and the feature branch keeps its work.
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-guarded-clean", CheckoutPath: root, RoomID: "room_guard", WorktreeAction: "ensure_guarded"}
	guardFrame = peer.next(t, protocol.WorktreeGuard)
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID}
	recovered := peer.next(t, protocol.WorktreeResult)
	if recovered.ReqID != "req-guarded-clean" || recovered.Code != "" {
		t.Fatalf("clean recovery=%+v", recovered)
	}
	var result worktree.Result
	if err := json.Unmarshal(recovered.Details, &result); err != nil {
		t.Fatal(err)
	}
	if result.State != "ready" || result.Branch != "aimebu/room_guard" {
		t.Fatalf("result=%+v", result)
	}
	if ref := gitSymbolicRef(t, item.Path); ref != "refs/heads/aimebu/room_guard" {
		t.Fatalf("the folder did not return to the room branch: %q", ref)
	}
	if work := gitShow(t, root, "feature:room-work.txt"); work != "room work" {
		t.Fatalf("the feature work vanished: %q", work)
	}
}

// gitIn runs a git command inside one checkout of the test repository; the test fails when it errors.
func gitIn(dir string, args ...string) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("git -C %s %v: %v\n%s", dir, args, err, out))
	}
}

func gitSymbolicRef(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "symbolic-ref", "--quiet", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("symbolic-ref %s: %v: %s", dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitShow(t *testing.T, dir, rev string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "show", rev).CombinedOutput()
	if err != nil {
		t.Fatalf("show %s: %v: %s", rev, err, out)
	}
	return strings.TrimSpace(string(out))
}
