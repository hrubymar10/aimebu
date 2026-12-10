package appconfig

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoDirectEnvReads is the source guard for the one resolver: a non-test
// source under cmd/ or internal/ may not read a registered AIMEBU_* variable
// with os.Getenv or os.LookupEnv, whether by a literal name or by an
// identifier that names one in the same file. Covered variables go through
// this package's accessors, so the config file cannot be bypassed by a new
// call site. Unregistered variables (test-only, dev-only, per-agent ones)
// stay plain environment reads.
func TestNoDirectEnvReads(t *testing.T) {
	covered := map[string]bool{}
	for _, s := range Registry() {
		covered[s.Env] = true
	}
	literal := regexp.MustCompile(`os\.(Getenv|LookupEnv)\(\s*"([A-Z0-9_]+)"\s*\)`)
	identifier := regexp.MustCompile(`os\.(Getenv|LookupEnv)\(\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\)`)
	assigned := regexp.MustCompile(`(?:const|var)\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:[A-Za-z0-9_.\[\]]*\s*)?=\s*"([A-Z0-9_]+)"`)
	exempt := func(path string) bool {
		p := filepath.ToSlash(path)
		return strings.HasPrefix(p, "../../internal/appconfig/") ||
			strings.HasPrefix(p, "../../internal/configroot/") ||
			strings.HasPrefix(p, "../../internal/testenv/") ||
			strings.HasPrefix(p, "../../internal/eval/")
	}
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || exempt(path) {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(data)
			idents := map[string]bool{}
			for _, match := range assigned.FindAllStringSubmatch(text, -1) {
				if covered[match[2]] {
					idents[match[1]] = true
				}
			}
			for _, match := range literal.FindAllStringSubmatch(text, -1) {
				if covered[match[2]] {
					t.Errorf("%s: %s reads %s directly: covered variables go through internal/appconfig (env > file > default)", path, match[1], match[2])
				}
			}
			for _, match := range identifier.FindAllStringSubmatch(text, -1) {
				if idents[match[2]] {
					t.Errorf("%s: %s reads %s, which names a covered variable: covered variables go through internal/appconfig (env > file > default)", path, match[1], match[2])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
