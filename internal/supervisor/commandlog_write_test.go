package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// The supervisor's own writes around a job's log — creating it, clearing its exit marker, reading the marker — run on the host, also for a
// job of a Docker agent, and must not follow a link an agent planted in its own checkout: the write side must walk <checkout>/.aimebu/commands
// through os.Root like the read side (openJobLog) does, and a log path anywhere else must be refused.
func writeTestCheckout(t *testing.T) (checkout, outside string) {
	t.Helper()
	root := t.TempDir()
	checkout = filepath.Join(root, "checkout")
	outside = filepath.Join(root, "outside")
	for _, dir := range []string{filepath.Join(checkout, ".aimebu", "commands"), outside} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return checkout, outside
}

// swapForOutsideLink replaces one level of the walk with a symlink to a directory outside the checkout, where an agent would want the
// supervisor's owner-rights writes to land.
func swapForOutsideLink(t *testing.T, checkout, outside, level string) {
	t.Helper()
	link := filepath.Join(checkout, level)
	if err := os.RemoveAll(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
}

func assertOutsideUntouched(t *testing.T, outside, logName string) {
	t.Helper()
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != logName+".log.exit" {
			t.Errorf("the outside directory gained %q", entry.Name())
		}
	}
	if data, err := os.ReadFile(filepath.Join(outside, logName+".log.exit")); err != nil || string(data) != "9\n" {
		t.Errorf("the outside exit marker changed: %q %v", data, err)
	}
}

// A job whose log directory an agent replaced with a link to a directory outside the checkout fails with a clear error, and nothing is
// created, written or removed outside the checkout: the outside exit marker an agent planted there survives. Covered for the plain log
// (openCommandLog) and the detachable one (createCommandLog), for a link at either level of the walk.
func TestCommandStartFailsWhenALogDirectoryIsALink(t *testing.T) {
	for _, detachable := range []bool{false, true} {
		for _, level := range []string{".aimebu", filepath.Join(".aimebu", "commands")} {
			name := "plain"
			if detachable {
				name = "detachable"
			}
			t.Run(name+" "+level, func(t *testing.T) {
				c, _, _ := commandTestClient(t)
				sink := make(chan protocol.CommandExit, 1)
				c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
				if detachable {
					c.CommandLogger = func() (string, error) { return filepath.Join(t.TempDir(), "logger"), nil }
				}
				checkout, outside := writeTestCheckout(t)
				if err := os.WriteFile(filepath.Join(outside, "cmd_linked.log.exit"), []byte("9\n"), 0600); err != nil {
					t.Fatal(err)
				}
				swapForOutsideLink(t, checkout, outside, level)
				result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_linked", AgentID: "agt_one", Generation: 1,
					CheckoutPath: checkout, Cmd: "true", TimeoutSeconds: 60})
				if result.Result != "error" || !strings.Contains(result.Message, "not a plain directory") {
					t.Fatalf("the job did not fail with the clear error: %+v", result)
				}
				assertOutsideUntouched(t, outside, "cmd_linked")
				select {
				case exit := <-sink:
					t.Fatalf("a refused start still reported an end: %+v", exit)
				default:
				}
			})
		}
	}
}

// A log directory swapped for a link while the supervisor is opening it must not be written through either: the check and the open are one
// step, on the write side as on the read side. The hook stands in for the agent's race, between the open of each level and its check.
func TestCommandStartFailsWhenALogDirectoryIsSwappedWhileOpening(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout, outside := writeTestCheckout(t)
	if err := os.WriteFile(filepath.Join(outside, "cmd_raced.log.exit"), []byte("9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	orig := afterJobLogDirOpened
	t.Cleanup(func() { afterJobLogDirOpened = orig })
	var swapped bool
	afterJobLogDirOpened = func(dir string) {
		if filepath.Base(dir) != "commands" || swapped {
			return
		}
		swapped = true
		if err := os.Rename(dir, dir+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, dir); err != nil {
			t.Fatal(err)
		}
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_raced", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "true", TimeoutSeconds: 60})
	if result.Result != "error" || !strings.Contains(result.Message, "not a plain directory") {
		t.Fatalf("the job did not fail with the clear error: %+v", result)
	}
	assertOutsideUntouched(t, outside, "cmd_raced")
}

// A log path that is not <checkout>/.aimebu/commands/<name> is refused, whatever a string containment check said: the supervisor creates
// nothing and writes nothing elsewhere in the checkout.
func TestCommandStartRefusesALogPathOutsideTheCommandsDirectory(t *testing.T) {
	c, _, _ := commandTestClient(t)
	checkout, _ := writeTestCheckout(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_elsewhere", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "true", LogPath: filepath.Join(checkout, "elsewhere", "cmd_elsewhere.log"), TimeoutSeconds: 60})
	if result.Result != "error" || !strings.Contains(result.Message, ".aimebu/commands") {
		t.Fatalf("the job did not fail with the clear error: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(checkout, "elsewhere")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a directory was created for a refused log path: %v", err)
	}
}

// The exit marker read must not follow a link planted at the marker's own path, and must not read through a linked level of the walk: a
// marker behind a link is no marker.
func TestCommandExitMarkerReadDoesNotFollowALink(t *testing.T) {
	for _, level := range []string{"", ".aimebu", filepath.Join(".aimebu", "commands")} {
		name := "marker-path"
		if level != "" {
			name = level
		}
		t.Run(name, func(t *testing.T) {
			checkout, outside := writeTestCheckout(t)
			if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("7\n"), 0600); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(checkout, ".aimebu", "commands", "cmd_x.log.exit")
			if level == "" {
				if err := os.RemoveAll(marker); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(outside, "secret"), marker); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(marker, []byte("7\n"), 0600); err != nil {
					t.Fatal(err)
				}
				swapForOutsideLink(t, checkout, outside, level)
			}
			if code, found := readExitMarker(marker); found {
				t.Fatalf("the marker was read through a link (%s): %d", name, code)
			}
		})
	}
}
