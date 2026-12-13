package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// A room's worktree is removed with the room, and the checkout remembered as the first probe folder goes with it: the supervisor forgets
// that folder when the removal succeeds, so a later model detection or launcher feature probe is not pointed at a folder that is gone.
func TestWorktreeRemovalForgetsTheRememberedProbeFolder(t *testing.T) {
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
	git("commit", "-q", "--allow-empty", "-m", "one")
	info, err := worktree.Ensure(ctx, root, "room_gone", "")
	if err != nil {
		t.Fatal(err)
	}
	// No harness executable is found in this test, so nothing a container launcher could start is ever looked up.
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	peer := newMachinePeer(t, func(protocol.Frame) protocol.Frame {
		return protocol.Frame{V: protocol.Version, Type: protocol.HelloAck,
			Desired:         []protocol.DesiredAgent{{AgentID: "agt_probe", Desired: "active"}},
			HarnessProbeDir: info.Path, HarnessProbeDirs: []string{info.Path}}
	})
	c := NewClient("machine", "key", peer.server.URL, journal, adapter.NewMulti(adapter.NewFake()))
	runClient(t, c, true)
	if hello := waitHello(t, peer); hello.Type != protocol.Hello {
		t.Fatalf("hello: %+v", hello)
	}
	// The frame names the project root, as the server's own worktree requests do; the removed worktree is the room's.
	peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeOp, ReqID: "req-worktree", CheckoutPath: root, RoomID: "room_gone", WorktreeAction: "remove"}
	result := peer.next(t, protocol.WorktreeResult)
	if result.Code != "" {
		t.Fatalf("worktree removal: %+v", result)
	}
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("the worktree survived (%s %s): %v", info.Path, result.Details, err)
	}
	c.mu.Lock()
	remembered := c.harnessProbeDir
	c.mu.Unlock()
	if remembered != "" {
		t.Fatalf("the removed worktree is still the first probe folder: %q", remembered)
	}
}
