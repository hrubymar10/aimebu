package switcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A failed switch with no prior live credential file must remove the
// credentials the restore installed at the live path: the state write failed,
// so the incoming profile never became active, and the live path must go back
// to holding nothing. The rollback used to verify the removal against a
// snapshot of absence, which can never match the file the restore just
// published, so the incoming credentials stayed live while the state still
// named the outgoing profile.
func TestFailedSwitchWithoutPriorLiveRemovesInstalledCredentials(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions; the state write cannot be made to fail")
	}
	m, home := newTestManager(t)
	must(t, m.SetEnabled(true))

	// Capture the credential fixtures once: futureCodex embeds time.Now, so a
	// second call during the assertions could cross a wall-clock second.
	credA := futureCodex("a@example.test")
	credB := futureCodex("b@example.test")

	// Profile a is active with a plain stored credential file, and the live
	// credential file is absent: no prior live login of any shape.
	live := writeLive(t, home, ToolCodex, credA)
	must(t, m.Import(ToolCodex, "a"))
	stored := m.profileCredPath(ToolCodex, "a")
	must(t, os.Remove(stored)) // Import linked it to live: store a regular file
	must(t, os.WriteFile(stored, []byte(credA), 0o600))
	must(t, m.Add(ToolCodex, "b"))
	must(t, os.WriteFile(m.profileCredPath(ToolCodex, "b"), []byte(credB), 0o600))
	must(t, os.Remove(live))

	// Everything a switch writes before the state file goes to directories
	// under the root that already exist; only state.json (replaced in the
	// root itself) fails once the root is read-only.
	must(t, os.MkdirAll(filepath.Join(m.root, ".maintenance"), 0o700))
	f, err := os.OpenFile(filepath.Join(m.root, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	must(t, err)
	must(t, f.Close())
	must(t, os.Chmod(m.root, 0o500))
	t.Cleanup(func() { _ = os.Chmod(m.root, 0o700) })

	_, switched, err := m.Switch(ToolCodex, "b")
	if err == nil || switched || !strings.Contains(err.Error(), "update state") {
		t.Fatalf("Switch should fail at the state write, got switched=%v err=%v", switched, err)
	}
	// The installed credentials are gone from the live path again.
	if _, statErr := os.Stat(live); !os.IsNotExist(statErr) {
		if statErr == nil {
			t.Fatalf("the installed credentials are still at the live path %s", live)
		}
		t.Fatalf("the installed credentials were not removed from the live path: %v", statErr)
	}
	must(t, os.Chmod(m.root, 0o700))
	if a, _ := m.Active(ToolCodex); a != "a" {
		t.Fatalf("active = %q after a failed switch", a)
	}
	// Neither profile's own stored copy was touched.
	if got := readFile(t, m.profileCredPath(ToolCodex, "a")); got != credA {
		t.Fatalf("the outgoing profile's stored credentials changed: %s", got)
	}
	if got := readFile(t, m.profileCredPath(ToolCodex, "b")); got != credB {
		t.Fatalf("the incoming profile's stored credentials changed: %s", got)
	}
}
