package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Main(m)
}

// writeArchive writes a tar.gz whose entries are name/content pairs, standing
// in for the archives the release recipe produces (or produced wrongly).
func writeArchive(t *testing.T, path string, entries map[string][]byte) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Format:   tar.FormatUSTAR,
			Typeflag: tar.TypeReg,
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(content)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckArchiveAcceptsTheSingleBinaryEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	writeArchive(t, path, map[string][]byte{"aimebu": {0x7f, 0x45, 0x4c, 0x46, 'x'}})
	content, err := checkArchive("aimebu_2.0.0_linux_amd64.tar.gz", path)
	if err != nil {
		t.Fatalf("checkArchive: %v", err)
	}
	if string(content) != string([]byte{0x7f, 0x45, 0x4c, 0x46, 'x'}) {
		t.Errorf("returned content %x, want the entry bytes", content)
	}
}

func TestCheckArchiveNamesTheAppleDoubleSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	writeArchive(t, path, map[string][]byte{
		"aimebu":   {0x7f, 0x45, 0x4c, 0x46},
		"._aimebu": []byte("macOS AppleDouble metadata"),
	})
	_, err := checkArchive("aimebu_2.0.0_linux_amd64.tar.gz", path)
	if err == nil {
		t.Fatal("checkArchive accepted an archive with an extra ._aimebu entry")
	}
	if !strings.Contains(err.Error(), "._aimebu") {
		t.Errorf("error %v does not name the unexpected ._aimebu entry", err)
	}
}

func TestCheckArchiveNamesAnyUnexpectedEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	writeArchive(t, path, map[string][]byte{
		"._aimebu": []byte("sidecar only"),
	})
	_, err := checkArchive("aimebu_2.0.0_darwin_arm64.tar.gz", path)
	if err == nil {
		t.Fatal("checkArchive accepted an archive without the binary entry")
	}
	if !strings.Contains(err.Error(), "._aimebu") {
		t.Errorf("error %v does not name the unexpected ._aimebu entry", err)
	}
}

func TestCheckArchiveRejectsAFlatFileEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimebu_test.tar.gz")
	writeArchive(t, path, map[string][]byte{
		"aimebu_2.0.0_linux_amd64.tar.gz": {0x7f, 0x45, 0x4c, 0x46},
	})
	_, err := checkArchive("aimebu_2.0.0_linux_amd64.tar.gz", path)
	if err == nil {
		t.Fatal("checkArchive accepted an archive with the wrong entry name")
	}
	if !strings.Contains(err.Error(), "bad archive contents") {
		t.Errorf("error %v is not a bad-archive-contents error", err)
	}
}
