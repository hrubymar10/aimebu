package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// guardCapabilityFixture starts a supervisor against a peer whose hello_ack advertises supports_worktree_guard only when
// advertise says so. The ack is built from JSON so the test also pins the wire spelling of the flag.
func guardCapabilityFixture(t *testing.T, advertise bool) (*machinePeer, protocol.Frame, string) {
	t.Helper()
	ctx := context.Background()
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
	t.Setenv("PATH", t.TempDir()+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	ackBody := fmt.Sprintf(`{"v":%d,"type":"hello_ack","supports_worktree_guard":%t}`, protocol.Version, advertise)
	peer := newMachinePeer(t, func(protocol.Frame) protocol.Frame {
		var ack protocol.Frame
		if err := json.Unmarshal([]byte(ackBody), &ack); err != nil {
			t.Errorf("the ack JSON did not parse: %v", err)
			return protocol.Frame{}
		}
		return ack
	})
	c := NewClient("machine", "key", peer.server.URL, journal, adapter.NewMulti(adapter.NewFake()))
	c.OnError = func(error) {}
	runClient(t, c, true)
	hello := waitHello(t, peer)
	return peer, hello, root
}

// assertNoGuardFrame fails when the supervisor sent the server anything after the result it already answered: a guarded
// mutation against a server without the capability must go unanswered by design, so nothing may travel the wire.
func assertNoGuardFrame(t *testing.T, peer *machinePeer) {
	t.Helper()
	select {
	case frame := <-peer.in:
		t.Fatalf("an unexpected frame reached the server: type=%s req_id=%s", frame.Type, frame.ReqID)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestWorktreeGuardRefusesAMutationWhenTheServerDidNotAdvertiseIt(t *testing.T) {
	peer, hello, root := guardCapabilityFixture(t, false)
	announced, err := json.Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(announced), `"supports_worktree_guard":true`) {
		t.Fatalf("the hello did not announce supports_worktree_guard: %s", announced)
	}
	orphan := filepath.Join(root, ".aimebu", "worktrees", "orphan_unadvertised")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "leftover.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-orphan", CheckoutPath: root, WorktreeAction: "remove_orphan", WorktreeTarget: orphan, WorktreeForce: true}
	result := peer.next(t, protocol.WorktreeResult)
	if result.ReqID != "req-orphan" || result.Code == "" || !strings.Contains(result.Message, "unsupported ownership check") {
		t.Fatalf("remove_orphan result=%+v", result)
	}
	assertNoGuardFrame(t, peer)
	if _, err := os.Stat(filepath.Join(orphan, "leftover.txt")); err != nil {
		t.Fatalf("the orphan did not survive the refused mutation: %v", err)
	}
}

func TestWorktreeGuardDryRunReclaimStaysLocalWhenTheServerDidNotAdvertiseIt(t *testing.T) {
	peer, _, root := guardCapabilityFixture(t, false)
	item, err := worktree.Ensure(context.Background(), root, "room_guardcap", "")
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
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-dry", CheckoutPath: root, WorktreeAction: "reclaim", WorktreeTarget: item.Path, WorktreeReclaimable: []string{"target"}, WorktreeDryRun: true}
	result := peer.next(t, protocol.WorktreeResult)
	if result.ReqID != "req-dry" || result.Code != "" {
		t.Fatalf("dry-run reclaim result=%+v", result)
	}
	assertNoGuardFrame(t, peer)
	if _, err := os.Stat(filepath.Join(target, "a.bin")); err != nil {
		t.Fatalf("the dry run removed the build directory: %v", err)
	}
}

func TestWorktreeGuardStillRoundTripsWhenTheServerAdvertisesIt(t *testing.T) {
	peer, _, root := guardCapabilityFixture(t, true)
	orphan := filepath.Join(root, ".aimebu", "worktrees", "orphan_advertised")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "leftover.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-orphan", CheckoutPath: root, WorktreeAction: "remove_orphan", WorktreeTarget: orphan, WorktreeForce: true}
	guardFrame := peer.next(t, protocol.WorktreeGuard)
	if guardFrame.ReqID == "" || guardFrame.WorktreeTarget != orphan {
		t.Fatalf("guard frame=%+v", guardFrame)
	}
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: guardFrame.ReqID}
	result := peer.next(t, protocol.WorktreeResult)
	if result.ReqID != "req-orphan" || result.Code != "" {
		t.Fatalf("advertised removal result=%+v", result)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("the orphan survived the advertised removal: %v", err)
	}
}
