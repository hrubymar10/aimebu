// Command releasecheck builds and checks the four release archives, checksums, version, and formula.
//
// usage: go run ./scripts/releasecheck <tag> [--verify-only]
//
// Without --verify-only it first runs scripts/release-build.sh. The archives are read from $AIMEBU_RELEASE_DIST (absolute, or relative to the working directory), or dist/.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/updatecheck"
)

var checksumPattern = regexp.MustCompile(`^([0-9a-f]{64})  (aimebu_\S+\.tar\.gz)$`)

func validTag(tag string) bool {
	_, ok := updatecheck.ParseTag(tag)
	return ok
}

func main() {
	args := os.Args[1:]
	if len(args) < 1 || len(args) > 2 || !validTag(args[0]) || (len(args) == 2 && args[1] != "--verify-only") {
		fmt.Fprintln(os.Stderr, "usage: scripts/releasecheck <tag> [--verify-only]")
		os.Exit(2)
	}
	if err := check(args[0], len(args) == 2); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("release archives, checksums, embedded version, and formula: passed")
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above the working directory")
		}
		dir = parent
	}
}

func releaseDist(root string) (string, error) {
	dist := os.Getenv("AIMEBU_RELEASE_DIST")
	if dist == "" {
		return filepath.Join(root, "dist"), nil
	}
	if filepath.IsAbs(dist) {
		return filepath.Clean(dist), nil
	}
	return filepath.Abs(dist)
}

func withEnv(env []string, name, value string) []string {
	prefix := name + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

func run(root, command string, args ...string) (string, error) {
	return runWithEnv(root, nil, command, args...)
}

func runWithEnv(root string, env []string, command string, args ...string) (string, error) {
	cmd := exec.Command(command, args...)
	cmd.Dir = root
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s failed: %v %s", command, strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// checkArchive verifies that one release archive contains exactly the expected
// executable entry and returns its content. The error names any unexpected
// entry, for example the AppleDouble ._aimebu sidecar bsdtar adds on macOS for
// a staged binary carrying extended attributes, so a failing archive can be
// diagnosed without unpacking it by hand.
func checkArchive(name, path string) ([]byte, error) {
	names, content, modes, err := unpack(path)
	if err != nil {
		return nil, fmt.Errorf("bad archive %s: %v", name, err)
	}
	var extra []string
	for _, entry := range names {
		if entry != "aimebu" {
			extra = append(extra, entry)
		}
	}
	if len(names) != 1 || names[0] != "aimebu" {
		if len(extra) > 0 {
			return nil, fmt.Errorf("bad archive contents: %s: unexpected entries %q", name, extra)
		}
		return nil, fmt.Errorf("bad archive contents: %s: entries %q", name, names)
	}
	if modes["aimebu"]&0o111 == 0 {
		return nil, fmt.Errorf("binary is not executable: %s", name)
	}
	magic := content["aimebu"]
	if len(magic) > 4 {
		magic = magic[:4]
	}
	if strings.Contains(name, "_linux_") && !bytes.Equal(magic, []byte{0x7f, 0x45, 0x4c, 0x46}) {
		return nil, fmt.Errorf("not ELF: %s", name)
	}
	if strings.Contains(name, "_darwin_") && hex.EncodeToString(magic) != "cffaedfe" && hex.EncodeToString(magic) != "feedfacf" {
		return nil, fmt.Errorf("not Mach-O: %s", name)
	}
	return content["aimebu"], nil
}

// unpack reads a .tar.gz and returns its entry names, the content of each entry and its mode.
func unpack(archive string) (names []string, content map[string][]byte, modes map[string]os.FileMode, err error) {
	file, err := os.Open(archive)
	if err != nil {
		return nil, nil, nil, err
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		return nil, nil, nil, err
	}
	content, modes = map[string][]byte{}, map[string]os.FileMode{}
	reader := tar.NewReader(zr)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return names, content, modes, nil
		}
		if err != nil {
			return nil, nil, nil, err
		}
		names = append(names, header.Name)
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, nil, nil, err
		}
		content[header.Name], modes[header.Name] = data, header.FileInfo().Mode()
	}
}

func check(tag string, verifyOnly bool) error {
	version := strings.TrimPrefix(tag, "v")
	root, err := repoRoot()
	if err != nil {
		return err
	}
	dist, err := releaseDist(root)
	if err != nil {
		return err
	}
	distEnv := withEnv(os.Environ(), "AIMEBU_RELEASE_DIST", dist)
	if !verifyOnly {
		cmd := exec.Command(filepath.Join(root, "scripts/release-build.sh"), tag)
		cmd.Dir, cmd.Stdout, cmd.Stderr = root, os.Stdout, os.Stderr
		cmd.Env = distEnv
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("scripts/release-build.sh failed: %v", err)
		}
	}

	expected := map[string]bool{}
	for _, targetOS := range []string{"darwin", "linux"} {
		for _, arch := range []string{"arm64", "amd64"} {
			expected[fmt.Sprintf("aimebu_%s_%s_%s.tar.gz", version, targetOS, arch)] = true
		}
	}
	entries, err := os.ReadDir(dist)
	if err != nil {
		return err
	}
	var actual []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "aimebu_"+version+"_") && strings.HasSuffix(entry.Name(), ".tar.gz") {
			actual = append(actual, entry.Name())
		}
	}
	if len(actual) != 4 {
		return fmt.Errorf("wrong archive set: %v", actual)
	}
	for _, name := range actual {
		if !expected[name] {
			return fmt.Errorf("wrong archive set: %v", actual)
		}
	}

	checksums := map[string]string{}
	raw, err := os.ReadFile(filepath.Join(dist, "checksums.txt"))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		match := checksumPattern.FindStringSubmatch(strings.TrimRight(line, " \t\r"))
		if match == nil || checksums[match[2]] != "" {
			return fmt.Errorf("bad or duplicate checksum line: %s", line)
		}
		checksums[match[2]] = match[1]
	}
	if len(checksums) != 4 {
		return fmt.Errorf("wrong checksum set")
	}
	for name := range expected {
		if checksums[name] == "" {
			return fmt.Errorf("wrong checksum set")
		}
	}

	var hostBinary []byte
	hostName := fmt.Sprintf("aimebu_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	for name := range expected {
		archive := filepath.Join(dist, name)
		data, err := os.ReadFile(archive)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != checksums[name] {
			return fmt.Errorf("checksum mismatch: %s", name)
		}
		content, err := checkArchive(name, archive)
		if err != nil {
			return err
		}
		if name == hostName {
			hostBinary = content
		}
	}
	if hostBinary != nil {
		binary := filepath.Join(dist, "aimebu")
		if err := os.WriteFile(binary, hostBinary, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(binary, 0o755); err != nil {
			return err
		}
		printed, err := run(root, binary, "version")
		if err != nil {
			return err
		}
		if strings.TrimSpace(printed) != "aimebu "+tag {
			return fmt.Errorf("wrong embedded version: %s", strings.TrimSpace(printed))
		}
	}

	formula := filepath.Join(dist, "aimebu.rb")
	if _, err := runWithEnv(root, distEnv, "go", "run", "./scripts/renderhomebrew", tag, formula); err != nil {
		return err
	}
	rendered, err := os.ReadFile(formula)
	if err != nil {
		return err
	}
	text := string(rendered)
	if !strings.Contains(text, `version "`+version+`"`) || strings.Contains(text, `version "`+tag+`"`) {
		return fmt.Errorf("formula version must omit the v prefix: %s", version)
	}
	// The formula describes the product, in brew-audit's terms: under 80 characters, no
	// article at the start, and not starting with the formula's own name.
	const desc = "Self-hosted chat for teams of AI coding agents"
	if !strings.Contains(text, `desc "`+desc+`"`) {
		return fmt.Errorf("formula desc must be: %s", desc)
	}
	if len(desc) >= 80 {
		return fmt.Errorf("formula desc must stay under 80 characters: %d", len(desc))
	}
	for name := range expected {
		if !strings.Contains(text, name) || !strings.Contains(text, checksums[name]) {
			return fmt.Errorf("formula missing URL or checksum: %s", name)
		}
	}
	return nil
}
