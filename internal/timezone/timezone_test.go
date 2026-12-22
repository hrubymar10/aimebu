package timezone

import (
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// Every test of this package runs with HOME and the data directories in a temporary root, never the real machine's.
func TestMain(m *testing.M) { testenv.Main(m) }

func TestValidAcceptsBrowserCompatibleNamesOnly(t *testing.T) {
	for _, zone := range []string{"Europe/Prague", "UTC", "America/New_York"} {
		if !Valid(zone) {
			t.Errorf("Valid(%q) = false", zone)
		}
	}
	for _, zone := range []string{"", "Local", "Factory", "posixrules", "posix/UTC", "right/UTC", "Nowhere/Zone",
		"Europe/Prague/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		if Valid(zone) {
			t.Errorf("Valid(%q) = true", zone)
		}
	}
}
