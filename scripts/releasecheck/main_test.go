package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
	"github.com/hrubymar10/aimebu/v2/internal/updatecheck"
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

func TestValidTagMatchesParseTag(t *testing.T) {
	for _, tag := range []string{
		"v2.0.0", "v0.0.0", "v12345.6789.0", "v2.0.0-alpha.0", "v2.0.0-beta.12345", "v2.0.0-rc.9",
		"v02.0.0", "v2.00.0", "v2.0.0-rc.01", "v123456.0.0", "v2.0.0-alpha.123456",
		"v2.0", "2.0.0", "v2.0.0-rc", "v2.0.0-RC.1", "v2.0.0-preview.1", "v2.0.0+meta", "",
	} {
		_, want := updatecheck.ParseTag(tag)
		if got := validTag(tag); got != want {
			t.Errorf("validTag(%q) = %v, want %v from updatecheck.ParseTag", tag, got, want)
		}
	}
}

func TestReleaseBuildUsesTheSameTagGrammar(t *testing.T) {
	emptyPath := t.TempDir()
	for _, tag := range []string{"v02.1.0", "v2.01.0", "v2.1.0-rc.01", "v123456.0.0", "v2.1.0-alpha.123456", "v2.1.0-preview.1"} {
		cmd := exec.Command("bash", filepath.Join("..", "..", "scripts", "release-build.sh"), tag)
		cmd.Env = withEnv(withEnv(os.Environ(), "PATH", emptyPath), "AIMEBU_RELEASE_DIST", t.TempDir())
		output, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
			t.Errorf("release-build.sh %q: exit error %v, output %q; want usage exit 2", tag, err, output)
			continue
		}
		if !strings.Contains(string(output), "usage: scripts/release-build.sh") {
			t.Errorf("release-build.sh %q output %q does not show usage", tag, output)
		}
	}
}

func buildReleaseFixtureBinary(t *testing.T, path, versionLine string) []byte {
	t.Helper()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module fixture\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf("package main\nimport \"fmt\"\nfunc main() { fmt.Println(%q) }\n", versionLine)
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", path, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fixture binary: %v %s", err, output)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeReleaseFixture(t *testing.T, dist, tag string) {
	t.Helper()
	version := strings.TrimPrefix(tag, "v")
	host := buildReleaseFixtureBinary(t, filepath.Join(t.TempDir(), "aimebu"), "aimebu "+tag)
	var checksums []string
	for _, targetOS := range []string{"darwin", "linux"} {
		for _, arch := range []string{"arm64", "amd64"} {
			name := fmt.Sprintf("aimebu_%s_%s_%s.tar.gz", version, targetOS, arch)
			content := []byte{0x7f, 0x45, 0x4c, 0x46, 'x'}
			if targetOS == "darwin" {
				content = []byte{0xcf, 0xfa, 0xed, 0xfe, 'x'}
			}
			if targetOS == runtime.GOOS && arch == runtime.GOARCH {
				content = host
			}
			archive := filepath.Join(dist, name)
			writeArchive(t, archive, map[string][]byte{"aimebu": content})
			data, err := os.ReadFile(archive)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(data)
			checksums = append(checksums, fmt.Sprintf("%s  %s", hex.EncodeToString(sum[:]), name))
		}
	}
	if err := os.WriteFile(filepath.Join(dist, "checksums.txt"), []byte(strings.Join(checksums, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckUsesCustomDistFromASubdirectory(t *testing.T) {
	realRoot, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	const tag = "v2.0.0"
	for _, absolute := range []bool{true, false} {
		name := "relative"
		if absolute {
			name = "absolute"
		}
		t.Run(name, func(t *testing.T) {
			// A tiny checkout whose root is the temporary directory: links make the
			// release scripts and template reachable, and a subdirectory makes a
			// relative dist resolve differently for the root and the caller.
			fakeRoot := t.TempDir()
			for _, entry := range []string{"go.mod", "go.sum", "scripts", "internal", "packaging"} {
				if err := os.Symlink(filepath.Join(realRoot, entry), filepath.Join(fakeRoot, entry)); err != nil {
					t.Fatal(err)
				}
			}
			dist := filepath.Join(fakeRoot, "out")
			if err := os.MkdirAll(dist, 0o755); err != nil {
				t.Fatal(err)
			}
			subdir := filepath.Join(fakeRoot, "sub")
			if err := os.MkdirAll(subdir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeReleaseFixture(t, dist, tag)
			value := dist
			if !absolute {
				value = filepath.Join("..", "out")
			}
			t.Setenv("AIMEBU_RELEASE_DIST", value)
			t.Chdir(subdir)
			if err := check(tag, true); err != nil {
				t.Fatalf("check with %s AIMEBU_RELEASE_DIST=%q from %s: %v", name, value, subdir, err)
			}
			if _, err := os.Stat(filepath.Join(dist, "aimebu.rb")); err != nil {
				t.Fatalf("formula not written to the custom dist: %v", err)
			}
		})
	}
}
