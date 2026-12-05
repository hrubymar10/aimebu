package main

import (
	"strings"
	"testing"
)

// A build without a usable stamp (the bare default, an empty stamp, or the dev
// fallback a checkout whose git describe failed reports) must never be
// reported bare: another build can report the same string, the server compares
// their supervisors equal and never retires the older one. resolveVersion
// appends the VCS revision the toolchain embedded when it has one, and
// otherwise a hash of the binary itself.
func TestResolveVersionFingerprintsAnUnstampedBuild(t *testing.T) {
	saved := version
	t.Cleanup(func() { version = saved })
	for _, base := range []string{"", "aimebu v2", "dev", "aimebu dev"} {
		version = base
		got := resolveVersion()
		if got == base {
			t.Fatalf("resolveVersion() with the unstamped base %q returned it bare", base)
		}
		if !strings.HasPrefix(got, base) {
			t.Fatalf("resolveVersion() with the unstamped base %q = %q, want a base prefix", base, got)
		}
	}
	version = "aimebu v2.0.0-alpha.17-3-gabc123-dirty"
	if got := resolveVersion(); got != "aimebu v2.0.0-alpha.17-3-gabc123-dirty" {
		t.Fatalf("resolveVersion() rewrote a stamped version: %q", got)
	}
}

// When the toolchain embedded no VCS revision at all (a buildvcs failure, a
// non-checkout build), the identity is the executable's own hash.
func TestUnstampedVersionUsesTheExecutableHash(t *testing.T) {
	if got := unstampedVersion("aimebu dev"); !strings.HasPrefix(got, "aimebu dev build-") {
		t.Fatalf("unstampedVersion() = %q, want a build- hash", got)
	}
	if got := unstampedVersion(""); !strings.HasPrefix(got, " build-") {
		t.Fatalf("unstampedVersion() = %q, want a build- hash", got)
	}
}
