package releasearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Main(m)
}

// writeBinary stages a source file that stands in for the built aimebu binary. The
// mode is irrelevant to the tests below: the archive entry mode comes from the
// writer's File.Mode, never from the source file.
func writeBinary(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aimebu")
	if err := testenv.WriteExecutable(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// readArchive unpacks a written archive and returns its entries in order.
func readArchive(t *testing.T, path string) ([]tar.Header, map[string][]byte) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	var headers []tar.Header
	content := map[string][]byte{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return headers, content
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", header.Name, err)
		}
		headers = append(headers, *header)
		content[header.Name] = data
	}
}

func TestWriteProducesExactlyTheGivenEntries(t *testing.T) {
	source := writeBinary(t, []byte("#!/bin/sh\n"))
	dest := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	if err := Write(dest, []File{{Name: "aimebu", Source: source, Mode: 0o755}}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	headers, content := readArchive(t, dest)
	if len(headers) != 1 {
		t.Fatalf("archive has %d entries, want exactly 1: %v", len(headers), headerNames(headers))
	}
	header := headers[0]
	if header.Name != "aimebu" {
		t.Errorf("entry name %q, want aimebu", header.Name)
	}
	if header.Typeflag != tar.TypeReg {
		t.Errorf("entry type %q, want regular file", string(header.Typeflag))
	}
	if header.Mode != 0o755 {
		t.Errorf("entry mode %o, want 755", header.Mode)
	}
	if header.Uid != 0 || header.Gid != 0 {
		t.Errorf("entry owner uid=%d gid=%d, want 0 and 0", header.Uid, header.Gid)
	}
	if header.Uname != "" || header.Gname != "" {
		t.Errorf("entry owner names %q and %q, want empty", header.Uname, header.Gname)
	}
	if !header.ModTime.IsZero() && header.ModTime.Unix() != 0 {
		t.Errorf("entry mtime %v, want the epoch", header.ModTime)
	}
	if header.Format != tar.FormatUSTAR {
		t.Errorf("entry format %v, want USTAR (no PAX or GNU metadata records)", header.Format)
	}
	if !bytes.Equal(content["aimebu"], []byte("#!/bin/sh\n")) {
		t.Errorf("entry content changed: %q", content["aimebu"])
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	source := writeBinary(t, []byte("binary bytes"))
	dir := t.TempDir()
	files := []File{{Name: "aimebu", Source: source, Mode: 0o755}}
	write := func(name string) []byte {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := Write(path, files); err != nil {
			t.Fatalf("Write: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	// Host metadata on the source file must not reach the archive: the writer
	// reads only contents and never stats the source, so different mtime or
	// owner metadata between two runs must not change the bytes.
	baseline := write("first.tar.gz")
	sameMetadata := write("second.tar.gz")
	if !bytes.Equal(baseline, sameMetadata) {
		t.Error("second write of the same input differs, archive is not deterministic")
	}

	// The mtime part always runs and is always compared: move the source's
	// modification time and write again.
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	stamp := info.ModTime().Add(7 * time.Hour)
	if err := os.Chtimes(source, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	afterMtime := write("third.tar.gz")
	if !bytes.Equal(baseline, afterMtime) {
		t.Error("archive differs after the source's mtime changed, archive is not deterministic")
	}

	// The owner part is a separate fourth archive, compared only where the
	// runner may chown; changing the group owner needs privileges the runner
	// may lack, so it logs and continues there.
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok {
		t.Logf("skipping the owner part of the determinism check: no Stat_t on %s", runtime.GOOS)
	} else if err := os.Chown(source, -1, int(stat.Gid)+1); err != nil {
		t.Logf("skipping the owner part of the determinism check: chown: %v", err)
	} else {
		afterOwner := write("fourth.tar.gz")
		if !bytes.Equal(baseline, afterOwner) {
			t.Error("archive differs after the source's group owner changed, archive is not deterministic")
		}
	}
}

func TestWriteFailsOnMissingSource(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	if err := Write(dest, []File{{Name: "aimebu", Source: filepath.Join(t.TempDir(), "missing"), Mode: 0o755}}); err == nil {
		t.Fatal("Write of a missing source succeeded")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("a failed Write left %s behind", dest)
	}
}

// setXattr gives the file an extended attribute where the OS and file system
// allow it, so the test covers the macOS failure mode of the recipe: a staged
// binary carrying an xattr such as com.apple.provenance (or user.* on Linux).
func setXattr(t *testing.T, path string) {
	t.Helper()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("xattr"); err != nil {
			t.Skip("xattr(1) is not on PATH: cannot give the staged file an extended attribute")
		}
		cmd = exec.Command("xattr", "-w", "com.apple.provenance", "1", path)
	case "linux":
		if _, err := exec.LookPath("setfattr"); err != nil {
			t.Skip("setfattr(1) is not on PATH: cannot give the staged file an extended attribute")
		}
		cmd = exec.Command("setfattr", "-n", "user.provenance", "-v", "1", path)
	default:
		t.Skipf("setting extended attributes is not scripted on %s", runtime.GOOS)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("the file system refused the extended attribute: %v: %s", err, out)
	}
}

func TestWriteIgnoresHostMetadataOnSourcesWithXattrs(t *testing.T) {
	source := writeBinary(t, []byte("binary bytes"))
	setXattr(t, source)
	dest := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	if err := Write(dest, []File{{Name: "aimebu", Source: source, Mode: 0o755}}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	headers, _ := readArchive(t, dest)
	if len(headers) != 1 || headers[0].Name != "aimebu" {
		t.Fatalf("archive of a file with an xattr has entries %v, want exactly [aimebu]", headerNames(headers))
	}
}

func headerNames(headers []tar.Header) []string {
	names := make([]string, len(headers))
	for i, header := range headers {
		names[i] = header.Name
	}
	return names
}
