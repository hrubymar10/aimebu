package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	json "github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

func decode(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Every check below used to turn a missing value into an empty one and pass; each must now fail.
func TestLostEventsRequiresTheEventsList(t *testing.T) {
	for name, answer := range map[string]string{"missing": `{}`, "null": `{"events":null}`, "not a list": `{"events":"x"}`, "not an object": `[]`} {
		if _, err := lostEvents(decode(t, answer)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	lost, err := lostEvents(decode(t, `{"events":[{"kind":"turn_lost"},{"kind":"fine"},{"kind":"turn_interrupted"}]}`))
	if err != nil || !reflect.DeepEqual(lost, []string{"turn_lost", "turn_interrupted"}) {
		t.Fatalf("got %v, %v", lost, err)
	}
	if lost, err := lostEvents(decode(t, `{"events":[]}`)); err != nil || len(lost) != 0 {
		t.Fatalf("an empty list is a clean run: got %v, %v", lost, err)
	}
}

func TestSqliteChecksRequiresTheChecksList(t *testing.T) {
	for name, out := range map[string]string{"missing": `{}`, "null": `{"checks":null}`, "not json": `oops`, "empty output": ``} {
		if _, err := sqliteChecks(out); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	schema, err := sqliteChecks(`{"checks":[{"name":"other"},{"name":"sqlite database","status":"ok"}]}`)
	if err != nil || len(schema) != 1 || schema[0]["status"] != "ok" {
		t.Fatalf("got %v, %v", schema, err)
	}
}

func TestSelectRowsRejectsWhatIsNotAListOfObjects(t *testing.T) {
	for name, answer := range map[string]string{"object": `{"id":"a"}`, "null": `null`, "string": `"x"`, "row is not an object": `[1]`} {
		if _, err := selectRows(decode(t, answer), "id"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	rows, err := selectRows(decode(t, `[{"id":"a","name":"n"},{"id":"b"}]`), "id", "name")
	if err != nil || !reflect.DeepEqual(rows, []any{[]any{"a", "n"}, []any{"b", nil}}) {
		t.Fatalf("got %v, %v", rows, err)
	}
}

func TestFieldAndGetStringFailOnAbsence(t *testing.T) {
	answer := decode(t, `{"config":{"id":"x"},"empty":"","n":1,"nothing":null}`)
	if got, err := getString(answer, "config", "id"); err != nil || got != "x" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, path := range [][]string{{"config", "missing"}, {"missing"}, {"empty"}, {"n"}, {"nothing"}, {"n", "deeper"}} {
		if _, err := getString(answer, path...); err == nil {
			t.Errorf("%v: no error", path)
		}
	}
	if _, err := getList(answer, "config"); err == nil {
		t.Error("an object is not a list")
	}
}

func TestRootOfNeedsTheScratchLayout(t *testing.T) {
	if root, err := rootOf("/scratch/upgrade-1/bin/claude"); err != nil || root != "/scratch/upgrade-1" {
		t.Fatalf("got %q, %v", root, err)
	}
	for _, bad := range []string{"claude", "/scratch/sbin/claude", "/scratch/bin/other", "/tmp/go-build/exe/upgradesmoke"} {
		if _, err := rootOf(bad); err == nil || !strings.Contains(err.Error(), "<scratch>/bin/claude") {
			t.Errorf("%s: got %v", bad, err)
		}
	}
}

// fakePS puts a `ps` on PATH that prints the given text and exits with the given code.
func fakePS(t *testing.T, output string, code int) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s' '" + output + "'\nexit " + strconv.Itoa(code) + "\n"
	if err := testenv.WriteExecutable(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// A ps that fails must never be read as "the process is gone": alive answers with an error.
func TestAliveReadsTheProcessTable(t *testing.T) {
	fakePS(t, "    1 Ss\n  777 S\n  888 Z+\n", 0)
	if running, err := alive(777); err != nil || !running {
		t.Errorf("a listed process: got %v, %v", running, err)
	}
	if running, err := alive(999); err != nil || running {
		t.Errorf("an unlisted process: got %v, %v", running, err)
	}
	if running, err := alive(888); err != nil || running {
		t.Errorf("a zombie counts as gone: got %v, %v", running, err)
	}
	if running, err := alive(77); err != nil || running {
		t.Errorf("a pid that only prefixes a listed one: got %v, %v", running, err)
	}
	fakePS(t, "    1 Ss\n  777\n", 0)
	if running, err := alive(777); err == nil || running {
		t.Errorf("a row with the pid and no stat: got %v, %v", running, err)
	}
	if running, err := alive(1); err != nil || !running {
		t.Errorf("a well-formed row next to a malformed one: got %v, %v", running, err)
	}
	fakePS(t, "", 1)
	if running, err := alive(777); err == nil || running {
		t.Errorf("a failing ps: got %v, %v", running, err)
	}
	fakePS(t, "", 0)
	if _, err := alive(777); err == nil {
		t.Error("an empty listing is a broken ps, not an empty machine")
	}
}

// A scratch root reached through a symlink (macOS $TMPDIR is one) must resolve to its canonical path: the server refuses a launcher whose visible root is not canonical.
func TestScratchTreeResolvesSymlinkedParents(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	canonicalParent, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	tree, err := scratchTree(link)
	if err != nil {
		t.Fatal(err)
	}
	if tree != filepath.Join(canonicalParent, filepath.Base(tree)) {
		t.Fatalf("scratch tree %s is not under the canonical parent %s", tree, canonicalParent)
	}
	if canonical, err := filepath.EvalSymlinks(tree); err != nil || canonical != tree {
		t.Fatalf("scratch tree %s is not canonical (%s, %v)", tree, canonical, err)
	}
}
