package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

func TestWorktreeOpReclaimUsesGuardRoundTripAndOrphansList(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".gitignore")
	git("commit", "-qm", "base")
	item, err := worktree.Ensure(ctx, root, "room_guard", "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(item.Path, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "a.bin"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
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

	// Orphan listing runs without a guard query and finds the unowned room worktree.
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-orphans", CheckoutPath: root, WorktreeAction: "orphans"}
	orphansFrame := peer.next(t, protocol.WorktreeResult)
	if orphansFrame.ReqID != "req-orphans" || orphansFrame.Code != "" {
		t.Fatalf("orphans frame=%+v", orphansFrame)
	}
	var listed worktree.Result
	if err := json.Unmarshal(orphansFrame.Details, &listed); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, orphan := range listed.Orphans {
		if orphan.Path == item.Path {
			found = true
		}
	}
	if !found {
		t.Fatalf("orphans=%+v did not include %s", listed.Orphans, item.Path)
	}

	// Reclaim asks the server for ownership first; a clean answer removes the ignored build directory.
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-reclaim", CheckoutPath: root, WorktreeAction: "reclaim", WorktreeTarget: item.Path, WorktreeReclaimable: []string{"target"}}
	guardFrame := peer.next(t, protocol.WorktreeGuard)
	if guardFrame.ReqID == "" || guardFrame.WorktreeTarget != item.Path {
		t.Fatalf("guard frame=%+v", guardFrame)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID, WorktreeOwned: false, WorktreeInUse: false}
	reclaimFrame := peer.next(t, protocol.WorktreeResult)
	if reclaimFrame.ReqID != "req-reclaim" || reclaimFrame.Code != "" {
		t.Fatalf("reclaim frame=%+v", reclaimFrame)
	}
	var reclaimed worktree.Result
	if err := json.Unmarshal(reclaimFrame.Details, &reclaimed); err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 1 || reclaimed.Reclaimed[0].Path != target || reclaimed.Reclaimed[0].Bytes != 5 {
		t.Fatalf("reclaimed=%+v", reclaimed)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target survived reclaim: %v", err)
	}

	// An owned answer refuses and leaves another build directory alone.
	target2 := filepath.Join(item.Path, "node_modules")
	if err := os.MkdirAll(target2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target2, "b.js"), []byte("ab"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-owned", CheckoutPath: root, WorktreeAction: "reclaim", WorktreeTarget: item.Path, WorktreeReclaimable: []string{"node_modules"}}
	guardFrame = peer.next(t, protocol.WorktreeGuard)
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID, WorktreeOwned: true}
	refused := peer.next(t, protocol.WorktreeResult)
	if refused.ReqID != "req-owned" || refused.Code != "worktree_owned" {
		t.Fatalf("owned refusal=%+v", refused)
	}
	if _, err := os.Stat(target2); err != nil {
		t.Fatalf("owned target was removed: %v", err)
	}

	// Removing an orphan asks the same guard before touching the folder: owned
	// refuses and leaves it, a clean answer removes it.
	orphan := filepath.Join(root, ".aimebu", "worktrees", "orphan_remove")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "leftover.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-orphan-owned", CheckoutPath: root, WorktreeAction: "remove_orphan", WorktreeTarget: orphan, WorktreeForce: true}
	guardFrame = peer.next(t, protocol.WorktreeGuard)
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID, WorktreeOwned: true}
	refused = peer.next(t, protocol.WorktreeResult)
	if refused.ReqID != "req-orphan-owned" || refused.Code != "worktree_owned" {
		t.Fatalf("owned orphan refusal=%+v", refused)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("owned orphan was removed: %v", err)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-orphan-remove", CheckoutPath: root, WorktreeAction: "remove_orphan", WorktreeTarget: orphan, WorktreeForce: true}
	guardFrame = peer.next(t, protocol.WorktreeGuard)
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID}
	removedFrame := peer.next(t, protocol.WorktreeResult)
	if removedFrame.ReqID != "req-orphan-remove" || removedFrame.Code != "" {
		t.Fatalf("clean orphan removal=%+v", removedFrame)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan survived removal: %v", err)
	}

	// Scratch inspection lists the room worktree's untracked files; discard deletes the confirmed category after the same guard round trip.
	scratch := filepath.Join(item.Path, "notes.txt")
	if err := os.WriteFile(scratch, []byte("scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-scratch-inspect", CheckoutPath: root, RoomID: "room_guard", WorktreeAction: "inspect_scratch"}
	inspectFrame := peer.next(t, protocol.WorktreeResult)
	if inspectFrame.ReqID != "req-scratch-inspect" || inspectFrame.Code != "" {
		t.Fatalf("scratch inspect frame=%+v", inspectFrame)
	}
	var scratchList worktree.Result
	if err := json.Unmarshal(inspectFrame.Details, &scratchList); err != nil {
		t.Fatal(err)
	}
	var listedScratch bool
	for _, path := range scratchList.UntrackedPaths {
		if path == "notes.txt" {
			listedScratch = true
		}
	}
	if !listedScratch || scratchList.UntrackedTotal == 0 || scratchList.PathsDigest == "" {
		t.Fatalf("scratch list=%+v", scratchList)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-scratch-discard", CheckoutPath: root, RoomID: "room_guard", WorktreeAction: "discard_scratch", WorktreeCategory: "untracked", WorktreeDigest: scratchList.PathsDigest}
	guardFrame = peer.next(t, protocol.WorktreeGuard)
	if guardFrame.ReqID == "" || guardFrame.WorktreeTarget != item.Path {
		t.Fatalf("scratch guard frame=%+v", guardFrame)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID}
	discardFrame := peer.next(t, protocol.WorktreeResult)
	if discardFrame.ReqID != "req-scratch-discard" || discardFrame.Code != "" {
		t.Fatalf("scratch discard frame=%+v", discardFrame)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Fatalf("scratch file survived discard: %v", err)
	}
}
