// Command renderhomebrew renders the tap formula from locally checked release archives.
//
// usage: go run ./scripts/renderhomebrew <tag> <output.rb>
//
// It reads dist/checksums.txt (or $AIMEBU_RELEASE_DIST/checksums.txt, a relative path resolved from the working directory) and the four archives, and fills packaging/homebrew/aimebu.rb.tmpl.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/updatecheck"
)

var (
	checksumPattern = regexp.MustCompile(`^([0-9a-f]{64})  \*?(\S+)$`)
	placeholder     = regexp.MustCompile(`@[A-Z_0-9]+@`)
)

func validTag(tag string) bool {
	_, ok := updatecheck.ParseTag(tag)
	return ok
}

func main() {
	if len(os.Args) != 3 || !validTag(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: scripts/renderhomebrew <tag> <output.rb>")
		os.Exit(2)
	}
	if err := render(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func render(tag, output string) error {
	version := strings.TrimPrefix(tag, "v")
	root, err := repoRoot()
	if err != nil {
		return err
	}
	dist := os.Getenv("AIMEBU_RELEASE_DIST")
	if dist == "" {
		dist = filepath.Join(root, "dist")
	} else if !filepath.IsAbs(dist) {
		dist, err = filepath.Abs(dist)
		if err != nil {
			return err
		}
	}
	raw, err := os.ReadFile(filepath.Join(dist, "checksums.txt"))
	if err != nil {
		return err
	}
	checksums := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		match := checksumPattern.FindStringSubmatch(strings.TrimRight(line, " \t\r"))
		if match == nil || checksums[match[2]] != "" {
			return fmt.Errorf("bad or duplicate checksum line: %s", line)
		}
		checksums[match[2]] = match[1]
	}
	template, err := os.ReadFile(filepath.Join(root, "packaging/homebrew/aimebu.rb.tmpl"))
	if err != nil {
		return err
	}
	formula := strings.ReplaceAll(string(template), "@VERSION@", version)
	for _, osName := range []string{"darwin", "linux"} {
		for _, arch := range []string{"arm64", "amd64"} {
			name := fmt.Sprintf("aimebu_%s_%s_%s.tar.gz", version, osName, arch)
			archive, err := os.ReadFile(filepath.Join(dist, name))
			if err != nil {
				return err
			}
			sum := sha256.Sum256(archive)
			digest := hex.EncodeToString(sum[:])
			if checksums[name] != digest {
				return fmt.Errorf("missing or mismatched checksum for %s", name)
			}
			key := fmt.Sprintf("@%s_%s", strings.ToUpper(osName), strings.ToUpper(arch))
			formula = strings.ReplaceAll(formula, key+"_URL@", "https://github.com/hrubymar10/aimebu/releases/download/"+tag+"/"+name)
			formula = strings.ReplaceAll(formula, key+"_SHA256@", digest)
		}
	}
	if placeholder.MatchString(formula) {
		return fmt.Errorf("unreplaced formula placeholder")
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	return os.WriteFile(output, []byte(formula), 0o644)
}

// repoRoot is the nearest directory, from the working directory up, that holds go.mod: `go run` is started from inside the checkout.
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
