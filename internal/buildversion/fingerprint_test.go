package buildversion

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/updatecheck"
)

func TestUnstamped(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		version   string
		unstamped bool
	}{
		{"", true},
		{"aimebu v2", true},
		{"dev", true},
		{"aimebu dev", true},
		{"aimebu v2.0.0-alpha.17", false},
		{"aimebu v2.0.0-alpha.17-3-gabc123-dirty", false},
		{"custom-stamp", false},
	} {
		if got := Unstamped(test.version); got != test.unstamped {
			t.Errorf("Unstamped(%q)=%t, want %t", test.version, got, test.unstamped)
		}
	}
}

func TestFingerprintSeparatesBuilds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first := Fingerprint(write("first", "build one"))
	second := Fingerprint(write("second", "build two"))
	if len(first) != 12 || len(second) != 12 {
		t.Fatalf("fingerprint length: %q %q", first, second)
	}
	if first == second {
		t.Fatal("two different builds fingerprinted the same")
	}
	if again := Fingerprint(write("first-again", "build one")); again != first {
		t.Fatalf("fingerprint unstable: %q then %q", first, again)
	}
	if gone := Fingerprint(filepath.Join(dir, "missing")); gone != "" {
		t.Fatalf("missing file fingerprinted as %q", gone)
	}
}

// The fingerprinted build string must stay unparseable: a hash that read as a
// release tag or a commit would corrupt the older-build badge and the update
// check.
func TestAFingerprintedBuildHasNoReleaseTag(t *testing.T) {
	t.Parallel()
	for _, build := range []string{"aimebu v2 build-0123456789ab", "aimebu dev build-0123456789ab"} {
		if _, ok := updatecheck.ParseDescribe(build); ok {
			t.Errorf("ParseDescribe(%q) read a release out of a fingerprinted build", build)
		}
		for _, field := range strings.Fields(build) {
			if len(field) >= 7 && isHexField(field) {
				t.Errorf("field %q of %q reads as a commit hash", field, build)
			}
		}
	}
}

// isHexField mirrors the update check's running-version scan, which reads a
// hex field of seven characters or more as the build's commit.
func isHexField(field string) bool {
	for _, r := range field {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
