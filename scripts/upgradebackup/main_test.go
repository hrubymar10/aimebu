package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

// A manifest without a files list used to check no attachment and still print PASS; it must fail.
func TestParseManifest(t *testing.T) {
	for name, raw := range map[string]string{
		"no files list":      `{}`,
		"files is null":      `{"files":null}`,
		"missing attachment": `{"files":[],"missing_attachments":["a"]}`,
		"not json":           `nope`,
	} {
		if _, err := parseManifest([]byte(raw)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	m, err := parseManifest([]byte(`{"files":[{"path":"server/attachments/a","sha256":"x"},{"path":"manifest.json","sha256":"y"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.attachments(); len(got) != 1 || got[0].Path != "server/attachments/a" {
		t.Fatalf("got %v", got)
	}
	if _, err := parseManifest([]byte(`{"files":[]}`)); err != nil {
		t.Fatalf("an archive with no attachments is valid: %v", err)
	}
}

// A scratch directory reached through a symlink (macOS $TMPDIR is one) must resolve to its canonical path: the server refuses a launcher whose visible root is not canonical.
func TestCanonicalScratchResolvesSymlinks(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := canonicalScratch(link)
	if err != nil {
		t.Fatal(err)
	}
	if want, err := filepath.EvalSymlinks(real); err != nil || got != want {
		t.Fatalf("canonicalScratch(%s) = %s, want %s (%v)", link, got, want, err)
	}
}
