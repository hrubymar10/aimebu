package appconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The config file may itself be a symlink (some setups point config.toml at
// an already-managed file). WriteFile follows every component of the path,
// bounded, and replaces the file behind the link, so the link survives and
// whatever reads the file through it sees the new contents.

func setConfigRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	return dir
}

func isSymlink(t *testing.T, path string) bool {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return fi.Mode()&os.ModeSymlink != 0
}

func TestWriteFileKeepsSymlinkAndUpdatesTarget(t *testing.T) {
	dir := setConfigRoot(t)
	target := filepath.Join(dir, "real.toml")
	if err := os.WriteFile(target, []byte("# old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink("real.toml", link); err != nil {
		t.Fatal(err)
	}
	body := RenderFile(map[string]string{"server.port": "9998"})
	if err := WriteFile(body); err != nil {
		t.Fatal(err)
	}
	if !isSymlink(t, link) {
		t.Fatal("the config file's symlink was replaced by a regular file")
	}
	if got, err := os.Readlink(link); err != nil || got != "real.toml" {
		t.Fatalf("link text changed: %q %v", got, err)
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != body {
		t.Fatalf("the file behind the link was not updated: %q %v", raw, err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("target mode: %v %v", info, err)
	}
}

func TestWriteFileCreatesDanglingSymlinkTarget(t *testing.T) {
	dir := setConfigRoot(t)
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink("managed/real.toml", link); err != nil {
		t.Fatal(err)
	}
	// The link's target directory exists, so the file is created there and
	// the dangling link is left alone.
	if err := os.MkdirAll(filepath.Join(dir, "managed"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := RenderFile(map[string]string{"server.port": "9998"})
	if err := WriteFile(body); err != nil {
		t.Fatal(err)
	}
	if !isSymlink(t, link) {
		t.Fatal("the dangling symlink was replaced instead of followed")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "managed", "real.toml"))
	if err != nil || string(raw) != body {
		t.Fatalf("the missing target was not created: %q %v", raw, err)
	}
}

func TestWriteFileFollowsSymlinkChainAndBoundsHops(t *testing.T) {
	dir := setConfigRoot(t)
	target := filepath.Join(dir, "real.toml")
	if err := os.WriteFile(target, []byte("# old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A three-link chain: config.toml -> l2 -> l1 -> l0 -> real.toml.
	prev := "real.toml"
	for i := 0; i < 3; i++ {
		name := "l" + strconv.Itoa(i)
		if err := os.Symlink(prev, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		prev = name
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(prev, link); err != nil {
		t.Fatal(err)
	}
	body := RenderFile(map[string]string{"server.port": "9998"})
	if err := WriteFile(body); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(target); err != nil || string(raw) != body {
		t.Fatalf("the chain did not reach the real file: %q %v", raw, err)
	}
	if !isSymlink(t, link) {
		t.Fatal("the head of the chain was replaced")
	}

	// A loop of more than the bound must fail with ELOOP and publish
	// nothing: every link keeps pointing where it did.
	loopDir := setConfigRoot(t)
	const loopLen = 45
	for i := 0; i < loopLen; i++ {
		name := filepath.Join(loopDir, "l"+strconv.Itoa(i))
		if err := os.Symlink("l"+strconv.Itoa((i+1)%loopLen), name); err != nil {
			t.Fatal(err)
		}
	}
	loopLink := filepath.Join(loopDir, "config.toml")
	if err := os.Symlink("l0", loopLink); err != nil {
		t.Fatal(err)
	}
	err := WriteFile(RenderFile(map[string]string{"server.port": "9998"}))
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("symlink loop: want ELOOP, got %v", err)
	}
	if !isSymlink(t, loopLink) {
		t.Fatal("a failed write replaced the loop's head link")
	}
	entries, err := os.ReadDir(loopDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temp %s survived a failed write", entry.Name())
		}
	}
}
