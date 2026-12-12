package usages

import (
	"os"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) {
	root, cleanup := testenv.Isolate()
	// An empty PATH keeps the Claude user-agent probe from running a real claude.
	if err := os.Setenv("PATH", root); err != nil {
		panic(err)
	}
	// The Keychain platform seam answers runtime.GOOS in production
	// (target_commit.go:276), so a test binary compiled on a darwin host would
	// take the Keychain branch in every test that does not pin it: the active
	// Claude profile is then skipped as a Keychain-sourced login, because the
	// isolated test home never has the live credentials file the skip needs to
	// be missing (target_refresher.go:613). Tests behave the same on every
	// host: the seam is pinned off here, and only the Keychain tests re-enable
	// it, restoring the pin when they end.
	previousPlatform := keychainPlatform
	keychainPlatform = func() bool { return false }
	code := m.Run()
	keychainPlatform = previousPlatform
	cleanup()
	os.Exit(code)
}
