package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/harness"
)

const envSession = "11111111-2222-3333-4444-555555555555"

func envFixture(t *testing.T) (config, dir string) {
	t.Helper()
	config = t.TempDir()
	dir = filepath.Join(config, "session-env", envSession)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return config, dir
}

func writeEnv(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// An oversized file of plain assignments keeps each name once, at its last value, in the order of the last occurrences (a/b/a ends with
// a), with its mode; sourcing the result gives the same environment. No temporary file is left.
func TestDedupeSessionEnvKeepsLastValueInOrderOfLastOccurrence(t *testing.T) {
	config, dir := envFixture(t)
	var in strings.Builder
	in.WriteString("export X=a\nexport Y=1\nexport X=b\nexport X=a\nZ='p q'\n")
	for in.Len() < 200<<10 {
		in.WriteString("export Y=1\nexport W=\"w w\"\n")
	}
	in.WriteString("export X=a\n")
	path := filepath.Join(dir, "sessionstart-hook-0.sh")
	writeEnv(t, path, in.String(), 0o640)
	if got := dedupeSessionEnv(config, envSession); len(got) != 0 {
		t.Fatalf("notices=%v", got)
	}
	data, _ := os.ReadFile(path)
	if want := "Z='p q'\nexport Y=1\nexport W=\"w w\"\nexport X=a\n"; string(data) != want {
		t.Fatalf("content=%q", data)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Fatalf("mode=%v", info.Mode())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("leftover files: %v", entries)
	}
}

// A file of 64 KB or less is untouched (mtime kept), whatever it holds; an oversized file with anything but plain assignments is
// untouched too and gives one notice naming it and its size; a file that is not *.sh, and a bad session id, are not looked at.
func TestDedupeSessionEnvLeavesOtherFilesAlone(t *testing.T) {
	config, dir := envFixture(t)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	small := filepath.Join(dir, "small.sh")
	writeEnv(t, small, "export A=1\nexport A=1\n", 0o600)
	edge := filepath.Join(dir, "edge.sh")
	writeEnv(t, edge, strings.Repeat("A=1\n", 64<<10/4), 0o600) // exactly 64 KB
	mixed := filepath.Join(dir, "mixed.sh")
	mixedContent := "if true; then\n" + strings.Repeat("export A=1\n", 8<<10) + "fi\n"
	writeEnv(t, mixed, mixedContent, 0o600)
	dollar := filepath.Join(dir, "dollar.sh")
	dollarContent := strings.Repeat("export PATH=$PATH:/x\n", 4<<10)
	writeEnv(t, dollar, dollarContent, 0o600)
	other := filepath.Join(dir, "note.txt")
	writeEnv(t, other, strings.Repeat("x\n", 40<<10), 0o600)
	for _, p := range []string{small, edge, mixed, dollar, other} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	notices := dedupeSessionEnv(config, envSession)
	if len(notices) != 2 || !strings.Contains(strings.Join(notices, "\n"), mixed) || !strings.Contains(strings.Join(notices, "\n"), fmt.Sprintf("%d bytes", len(mixedContent))) {
		t.Fatalf("notices=%v", notices)
	}
	dedupeSessionEnv(config, "../x")
	for _, p := range []string{small, edge, mixed, dollar, other} {
		if info, _ := os.Stat(p); !info.ModTime().Equal(old) {
			t.Fatalf("%s was rewritten", p)
		}
	}
	if data, _ := os.ReadFile(mixed); string(data) != mixedContent {
		t.Fatal("mixed file changed")
	}
}

// An oversized file whose values hold an expanding tilde while the variable it expands against is reassigned is left as it is:
// the rewrite keeps every name's last value in the order of the last occurrences, so HOME=/tmp/a, X=~/f, HOME=/tmp/b would make
// the kept X=~/f expand against /tmp/b instead of /tmp/a on resume. With the base assigned once the same file is rewritten.
func TestDedupeSessionEnvKeepsATildeValueWhoseBaseIsReassigned(t *testing.T) {
	build := func(homeFirst, homeSecond bool) string {
		var in strings.Builder
		if homeFirst {
			in.WriteString("HOME=/tmp/a\n")
		}
		in.WriteString("X=~/f\n")
		for in.Len() < 200<<10 {
			in.WriteString("export W=1\n")
		}
		if homeSecond {
			in.WriteString("export HOME=/tmp/b\n")
		}
		return in.String()
	}
	// HOME reassigned: the file is left as it is, with one notice naming it and its size.
	config, dir := envFixture(t)
	reassigned := filepath.Join(dir, "reassigned.sh")
	content := build(true, true)
	writeEnv(t, reassigned, content, 0o600)
	notices := dedupeSessionEnv(config, envSession)
	if len(notices) != 1 || !strings.Contains(notices[0], reassigned) {
		t.Fatalf("notices=%v", notices)
	}
	if data, _ := os.ReadFile(reassigned); string(data) != content {
		t.Fatalf("the file was rewritten: %q", data)
	}
	// A PATH-like value whose expanding tilde's base is assigned once is rewritten like any other plain assignment.
	config, dir = envFixture(t)
	single := filepath.Join(dir, "single.sh")
	singleContent := build(false, false)
	writeEnv(t, single, singleContent, 0o600)
	if got := dedupeSessionEnv(config, envSession); len(got) != 0 {
		t.Fatalf("notices=%v", got)
	}
	data, _ := os.ReadFile(single)
	if !strings.HasPrefix(string(data), "X=~/f\n") || strings.Count(string(data), "\n") > 3 {
		t.Fatalf("content=%q", data)
	}
	// A quoted tilde is literal, and a file that holds one is rewritten even with HOME reassigned.
	config, dir = envFixture(t)
	quoted := filepath.Join(dir, "quoted.sh")
	quotedContent := "HOME=/tmp/a\nX='~'/f\n" + strings.Repeat("export W=1\n", 100<<10) + "export HOME=/tmp/b\n"
	writeEnv(t, quoted, quotedContent, 0o600)
	if got := dedupeSessionEnv(config, envSession); len(got) != 0 {
		t.Fatalf("notices=%v", got)
	}
	data, _ = os.ReadFile(quoted)
	if !strings.HasPrefix(string(data), "X='~'/f\n") {
		t.Fatalf("content=%q", data)
	}
}

// A launch dedupes before it starts, for a native turn and for the Docker variant (which uses the host's own config dir).
func TestPrepareDedupesSessionEnv(t *testing.T) {
	for _, variant := range []string{"native", "docker"} {
		t.Run(variant, func(t *testing.T) {
			config, dir := envFixture(t)
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			path := filepath.Join(dir, "x.sh")
			if err := os.WriteFile(path, []byte("export A=1\n"+strings.Repeat("export A=2\n", 8<<10)), 0o600); err != nil {
				t.Fatal(err)
			}
			a := New()
			if variant == "docker" {
				a = NewDocker()
			}
			checkout := t.TempDir()
			spec := adapter.TurnSpec{TurnID: "t1", Agent: adapter.AgentSpec{ID: "a1", Model: "m"}, CheckoutPath: checkout, NativeSessionHandle: envSession, NativeSessionStarted: true}
			_, _ = a.prepare(spec, false) // an error after the dedupe (no docker here) does not matter
			if data, _ := os.ReadFile(path); string(data) != "export A=2\n" {
				t.Fatalf("content=%q", data)
			}
		})
	}
}

// The notice about E2BIG is given once per session, however many results carry it, and not for a result that does not.
func TestE2BIGNoticeIsGivenOncePerSession(t *testing.T) {
	tr := &turn{id: "t1", expectedSession: "sess-e2big-once", events: make(chan adapter.Event, 8)}
	line := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","is_error":true,"content":"Could not start /bin/zsh: arguments exceed the OS exec argument limit (E2BIG)"}]}}`
	for _, l := range []string{`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"y","content":"fine"}]}}`, line, line} {
		event, _ := harness.ParseClaude([]byte(l))
		tr.transcribe(event)
	}
	if len(tr.events) != 1 {
		t.Fatalf("notices=%d", len(tr.events))
	}
	ev := <-tr.events
	if ev.Kind != adapter.EventActivity || !strings.Contains(ev.Detail, "restart") || !strings.Contains(ev.Detail, "session-env") {
		t.Fatalf("event=%+v", ev)
	}
}

// A notice found at launch reaches the agent once, with the first turn of that session, and is not repeated by a later launch that finds it again.
func TestSessionEnvNoticesReachTheAgentOnce(t *testing.T) {
	const session = "sess-notes-once"
	for i := 0; i < 2; i++ {
		queueEnvNotes(session, []string{"session-env file /x/a.sh is 70000 bytes"})
		tr := &turn{id: "t1", expectedSession: session, events: make(chan adapter.Event, 4)}
		tr.flushEnvNotes()
		if want := 1 - i; len(tr.events) != want {
			t.Fatalf("round %d: events=%d, want %d", i, len(tr.events), want)
		}
	}
}

// A line that looks like an assignment but is a command, a list of commands or several bindings keeps the whole oversized file as it is
// (with a notice), whatever else it holds; quoted spaces and operators stay plain.
func TestDedupeSessionEnvRefusesLinesThatAreMoreThanOneAssignment(t *testing.T) {
	for name, line := range map[string]string{
		"semicolon":       "A=1;B=2",
		"and":             "A=1 && curl example.invalid",
		"export two":      "export A=1 B=2",
		"export semi":     "export A=1; export B=2",
		"pipe":            "A=1|cat",
		"subshell":        "A=(1 2)",
		"comment":         "A=1 # x",
		"escaped":         `A=a\ b`,
		"double dollar":   `A="$B"`,
		"open quote":      "A='x",
		"redirect":        "A=1>f",
		"brace":           "A={1,2}",
		"command":         "rm -rf x",
		"function header": "f() {",
	} {
		t.Run(name, func(t *testing.T) {
			config, dir := envFixture(t)
			path := filepath.Join(dir, "a.sh")
			content := line + "\n" + strings.Repeat("A=3\n", 20<<10)
			writeEnv(t, path, content, 0o600)
			if notices := dedupeSessionEnv(config, envSession); len(notices) != 1 {
				t.Fatalf("notices=%v", notices)
			}
			if data, _ := os.ReadFile(path); string(data) != content {
				t.Fatal("file changed")
			}
		})
	}
	config, dir := envFixture(t)
	path := filepath.Join(dir, "q.sh")
	writeEnv(t, path, "export Q='a b; c && d'\nexport R=\"x y\"\n"+strings.Repeat("export Q='a b; c && d'\n", 5<<10), 0o600)
	if notices := dedupeSessionEnv(config, envSession); len(notices) != 0 {
		t.Fatalf("notices=%v", notices)
	}
	if data, _ := os.ReadFile(path); string(data) != "export R=\"x y\"\nexport Q='a b; c && d'\n" {
		t.Fatalf("content=%q", data)
	}
}

// A file that changed after it was read (Claude appended a line) is re-read
// and rebuilt from the fresh content: the appended line is deduped with the
// rest, never dropped, and no temporary file is left.
func TestRewriteAssignmentsRebuildsFromAFileThatChanged(t *testing.T) {
	_, dir := envFixture(t)
	path := filepath.Join(dir, "a.sh")
	writeEnv(t, path, strings.Repeat("A=1\n", 20<<10), 0o600)
	stale, _ := os.Lstat(path)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("B=2\n")
	f.Close()
	changed, err := rewriteAssignments(path, stale)
	if err != nil || !changed {
		t.Fatalf("changed=%t err=%v", changed, err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "A=1\nB=2\n" {
		t.Fatalf("the appended line was lost or the dedupe is wrong: %q", data)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("leftover: %v", entries)
	}
}
