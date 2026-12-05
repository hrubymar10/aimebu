package buildversion

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/updatecheck"
)

// Older compares release tags carried by supervisor and server build strings.
// A describe-style development suffix identifies the same release tag, while
// unknown or unparseable builds never produce an outdated-build indication.
func Older(supervisor, server string) bool {
	parse := func(build string) (string, bool) {
		build = strings.TrimSpace(build)
		build = strings.TrimPrefix(build, "aimebu ")
		described, ok := updatecheck.ParseDescribe(build)
		return described.Tag, ok
	}
	left, leftOK := parse(supervisor)
	right, rightOK := parse(server)
	return leftOK && rightOK && updatecheck.CompareTags(left, right) < 0
}

// Unstamped reports whether a version string carries no build identity of its
// own: an empty stamp, the bare default, or the dev fallback the live-reload
// build stamps when git describe fails. Two builds reporting such a string
// compare equal even when their binaries differ, so an unstamped build must be
// identified some other way before two builds are compared.
func Unstamped(version string) bool {
	switch version {
	case "", "aimebu v2", "dev", "aimebu dev":
		return true
	}
	return false
}

// Fingerprint returns the first 12 hex characters of the SHA-256 of the file
// at path, or "" when the file cannot be read or hashed. Two builds of
// different sources differ; rebuilds of the same source do not.
func Fingerprint(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}
