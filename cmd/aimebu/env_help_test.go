package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/secretpattern"
)

// TestEnvironmentHelpMatchesSourceAndDocs keeps three things in step: the
// variables the non-test sources name, the `aimebu help` table, and the guides.
func TestEnvironmentHelpMatchesSourceAndDocs(t *testing.T) {
	literal := regexp.MustCompile(`"(AIMEBU_[A-Z0-9_]+)"`)
	inSource := map[string]string{}
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || filepath.Base(path) == "env_help.go" {
				return err
			}
			// internal/testenv is test support, imported by _test.go files only: it names the variables it clears, it does not read them.
			if strings.HasPrefix(filepath.ToSlash(path), "../../internal/testenv/") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range literal.FindAllSubmatch(data, -1) {
				if _, seen := inSource[string(match[1])]; !seen {
					inSource[string(match[1])] = path
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	devRunner := "../../scripts/dev-run.sh"
	devSource, err := os.ReadFile(devRunner)
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`\b(AIMEBU_DEV_[A-Z0-9_]+)`).FindAllSubmatch(devSource, -1) {
		inSource[string(match[1])] = devRunner
	}
	inTable := map[string]bool{}
	for _, entry := range environment {
		if len(entry.help) == 0 {
			t.Fatalf("%v has no help text", entry.names)
		}
		for _, name := range entry.names {
			if inTable[name] {
				t.Fatalf("%s is listed twice", name)
			}
			inTable[name] = true
		}
	}
	var problems []string
	for name, path := range inSource {
		if !inTable[name] {
			problems = append(problems, name+" is read in "+path+" but missing from the help table (cmd/aimebu/env_help.go)")
		}
	}
	for name := range inTable {
		if _, ok := inSource[name]; !ok {
			problems = append(problems, name+" is in the help table but no source names it any more")
		}
	}

	docs := []string{"../../README.md"}
	guides, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, path := range append(docs, guides...) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text.Write(data)
	}
	var help bytes.Buffer
	printUsage(&help)
	for name := range inTable {
		if !strings.Contains(text.String(), name) {
			problems = append(problems, name+" is not documented in README.md or docs/")
		}
		if !strings.Contains(help.String(), name) {
			problems = append(problems, name+" is missing from the `aimebu help` output")
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("environment variable drift:\n  %s", strings.Join(problems, "\n  "))
	}
}

// The help for AIMEBU_COMMAND_ENV_PASS names every pattern the supervisor refuses, not a shorter list.
func TestCommandEnvPassHelpListsEveryRefusedNamePattern(t *testing.T) {
	for _, entry := range environment {
		if len(entry.names) != 1 || entry.names[0] != "AIMEBU_COMMAND_ENV_PASS" {
			continue
		}
		help := strings.Join(entry.help, " ")
		for _, pattern := range secretpattern.SecretNamePatterns() {
			if !strings.Contains(help, pattern) {
				t.Errorf("help %q lacks the refused pattern %s", help, pattern)
			}
		}
		return
	}
	t.Fatal("AIMEBU_COMMAND_ENV_PASS is not in the environment help")
}

// TestEnvironmentFileKeysMatchRegistry keeps the help table's config-file
// keys and internal/appconfig's registry in step, both ways: a key in the
// table must name its own variable in the registry, and every registered
// setting must show its key in the table.
// `aimebu help env` spells a bool setting's effective value true/false
// whatever the raw source holds: AIMEBU_USAGES=false (which enables, the
// ne0 rule) shows "true", not the raw spelling a person would misread.
func TestHelpEnvCanonicalizesBoolValues(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[server]\nport = 9998\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.Load(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMEBU_USAGES", "false")
	var out bytes.Buffer
	printEnvironmentSources(&out)
	text := out.String()
	// The usages line in the values table: env source, canonical true. The
	// variable's help line in the table above also mentions it, so match the
	// values-table row by its leading variable name and source column.
	found := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " "), "AIMEBU_USAGES ") && strings.Contains(line, " env ") {
			found = true
			if !strings.Contains(line, " true") {
				t.Fatalf("AIMEBU_USAGES=false (which enables) is not shown as env true: %q", line)
			}
			if strings.Contains(line, " false") {
				t.Fatalf("AIMEBU_USAGES line shows the raw spelling: %q", line)
			}
		}
	}
	if !found {
		t.Fatalf("AIMEBU_USAGES missing from the help env values table:\n%s", text)
	}
}

func TestEnvironmentFileKeysMatchRegistry(t *testing.T) {
	for _, entry := range environment {
		parts := strings.Split(entry.file, ",")
		if len(parts) != len(entry.names) {
			t.Fatalf("%v: the config-file key list %q does not name every variable", entry.names, entry.file)
		}
		for i, name := range entry.names {
			key := strings.TrimSpace(parts[i])
			if key == "" {
				continue
			}
			setting, ok := appconfig.ByTable(key)
			if !ok {
				t.Fatalf("%s names the config-file key %q, which the appconfig registry does not know", name, key)
			}
			if setting.Env != name {
				t.Fatalf("%s names the config-file key %q, which belongs to %s", name, key, setting.Env)
			}
		}
	}
	for _, setting := range appconfig.Registry() {
		found := false
		for _, entry := range environment {
			parts := strings.Split(entry.file, ",")
			for i, name := range entry.names {
				if i < len(parts) && strings.TrimSpace(parts[i]) == setting.Table+"."+setting.Key {
					if name != setting.Env {
						t.Fatalf("the config-file key %s.%s is listed under %s, but the registry names %s", setting.Table, setting.Key, name, setting.Env)
					}
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("%s is registered with the config-file key %s.%s but the help table does not show it", setting.Env, setting.Table, setting.Key)
		}
	}
}
