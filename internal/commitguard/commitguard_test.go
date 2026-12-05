package commitguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) {
	_, cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func load(t *testing.T, text string) *Patterns {
	t.Helper()
	path := filepath.Join(t.TempDir(), "patterns")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const list = "# the owner's list\n\n  forbidden-word  \nsecret-thing[0-9]+\n"

func TestMessageTable(t *testing.T) {
	p := load(t, list)
	for _, tc := range []struct {
		name, text, match string
	}{
		{"hit, case-insensitive", "fix: the FORBIDDEN-Word case\n", "FORBIDDEN-Word"},
		{"second pattern only", "uses secret-thing42\n", "secret-thing42"},
		{"clean", "fix: clean message\n\nbody\n", ""},
		{"comment lines are not the message", "clean\n# forbidden-word in a comment\n", ""},
		{"below the scissors is not the message", "clean\n# ------------------------ >8 ------------------------\ndiff --git a/x b/x\n+forbidden-word\n", ""},
		{"body line", "subject\n\nsee forbidden-word here\n", "forbidden-word"},
	} {
		hit, ok := p.Message(tc.text)
		if ok != (tc.match != "") || hit.Match != tc.match || (ok && hit.Where != "message") {
			t.Errorf("%s: %+v %t", tc.name, hit, ok)
		}
	}
}

var diff = strings.ReplaceAll(`diff --git a/old.txt b/old.txt
index 1..2 100644
--- a/old.txt
+++ b/old.txt
@@ -1,3 +1,3 @@
-gone forbidden-word
 keep forbidden-word
+clean new line
+  also clean
diff --git a/forbidden-word.txt b/a b.txt
new file mode 100644
--- /dev/null
+++ b/a b.txt<TAB>
@@ -0,0 +1,3 @@
+one
+two
+see Secret-Thing7 here
`, "<TAB>", "\t")

func TestAddedTable(t *testing.T) {
	p := load(t, list)
	hit, ok := p.Added(diff)
	if !ok || hit.Where != "a b.txt:3" || hit.Match != "Secret-Thing7" {
		t.Fatalf("%+v %t", hit, ok)
	}
	// Context, removed lines and file names never match.
	clean := strings.Replace(diff, "+see Secret-Thing7 here", "+fine", 1)
	if hit, ok := p.Added(clean); ok {
		t.Fatalf("refused: %+v", hit)
	}
	// A line that looks like a header, added by the diff, is content.
	if hit, ok := p.Added("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -0,0 +1,2 @@\n+++ forbidden-word\n+two\n"); !ok || hit.Where != "x:1" {
		t.Fatalf("%+v %t", hit, ok)
	}
}

func TestLoadNeverGuessesAndNeverPrintsTheList(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"empty": "", "comments": "# a\n\n   \n"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if p, err := Load(path); p != nil || err != nil {
			t.Errorf("%s: %v %v", name, p, err)
		}
	}
	if p, err := Load(filepath.Join(dir, "missing")); p != nil || err != nil {
		t.Errorf("missing: %v %v", p, err)
	}
	if p, err := Load(""); p != nil || err != nil {
		t.Errorf("no path: %v %v", p, err)
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("fine\nbroken(pattern\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(bad)
	if !errors.Is(err, ErrDoesNotCompile) || strings.Contains(err.Error(), "broken") {
		t.Fatalf("%v", err)
	}
	// An existing file that cannot be read is an error, not a pass.
	if _, err := Load(dir); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("a directory: %v", err)
	}
	if os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked")
		if err := os.WriteFile(locked, []byte("x\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(locked); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("an unreadable file: %v", err)
		}
	}
}

// A match of the empty string names nothing, so it never refuses: a pattern that only matches nothing is a no-op, and one that can also match
// text (`x|`) still refuses on that text.
func TestEmptyMatchesAreNoOps(t *testing.T) {
	p := load(t, "a*\nx|\n")
	if hit, ok := p.Message("bcd\n"); ok {
		t.Fatalf("empty match refused: %+v", hit)
	}
	if hit, ok := p.Message("baab\n"); !ok || hit.Match != "aa" {
		t.Fatalf("%+v %t", hit, ok)
	}
	if hit, ok := load(t, "x|\n").Message("an x here\n"); !ok || hit.Match != "x" {
		t.Fatalf("x|: %+v %t", hit, ok)
	}
	if _, ok := load(t, "x|\n").Message("nothing\n"); ok {
		t.Fatal("x| refused a line without x")
	}
	var none *Patterns
	if _, ok := none.Message("anything"); ok {
		t.Fatal("nil matched")
	}
}

func TestPatternsPath(t *testing.T) {
	t.Setenv(EnvPatterns, "")
	t.Setenv("AIMEBU_CONFIG_DIR", "/cfg/home")
	if got := PatternsPath(); got != "/cfg/home/commit-guard-patterns" {
		t.Fatalf("default: %q", got)
	}
	t.Setenv(EnvPatterns, "/elsewhere/p")
	if got := PatternsPath(); got != "/elsewhere/p" {
		t.Fatalf("override: %q", got)
	}
}

func TestParseSettingNamesTheBrokenLine(t *testing.T) {
	_, err := ParseSetting("# comment\n\nfine\nbroken(pattern\n")
	var lineErr *LineError
	if !errors.As(err, &lineErr) || lineErr.Line != 4 || !strings.HasPrefix(err.Error(), "line 4 ") {
		t.Fatalf("want a line-4 error, got %v", err)
	}
	if _, err := ParseSetting("x\n" + strings.Repeat("a", MaxSettingBytes)); !errors.Is(err, ErrSettingTooLarge) {
		t.Fatalf("an oversized setting: %v", err)
	}
	if p, err := ParseSetting("  \n# only a comment\n"); p != nil || err != nil {
		t.Fatalf("comments only: %v %v", p, err)
	}
}

func TestUnionKeepsBothListsAndNamesTheSource(t *testing.T) {
	file := load(t, "alpha-word\n")
	project, err := ParseSetting("# mine\nbeta-word\n(?i)GAMMA\n")
	if err != nil {
		t.Fatal(err)
	}
	both := Union(file, project)
	for text, want := range map[string]string{
		"an alpha-word here": "server file line 1",
		"a beta-word here":   "project setting line 2",
		"a gamma here":       "project setting line 3",
	} {
		hit, ok := both.Message(text)
		if !ok || hit.Pattern != want || hit.Where != "message" {
			t.Errorf("%q: %+v %v, want pattern %q", text, hit, ok, want)
		}
	}
	if _, ok := both.Message("clean"); ok {
		t.Error("a clean message hit")
	}
	if hit, ok := both.Added("diff --git a/f b/f\n+++ b/f\n@@ -0,0 +1,4 @@\n+ok\n+ok\n+ok\n+uses Beta-WORD\n"); !ok || hit.Where != "f:4" || hit.Pattern != "project setting line 2" {
		t.Errorf("added: %+v %v", hit, ok)
	}
	if cs, err := ParseSetting("Exact-Case\n(?-i)Exact-Case\n"); err != nil {
		t.Fatal(err)
	} else if _, ok := cs.Message("exact-case"); !ok {
		t.Error("the default is case-insensitive")
	} else if hit, _ := cs.Message("exact-case"); hit.Pattern != "project setting line 1" {
		t.Errorf("case-insensitive line: %q", hit.Pattern)
	}
	if only, err := ParseSetting("(?-i)Exact-Case\n"); err != nil {
		t.Fatal(err)
	} else if _, ok := only.Message("exact-case"); ok {
		t.Error("(?-i) should make the line case-sensitive")
	}
	if Union(nil, nil) != nil || Union(file, nil) != file || Union(nil, project) != project {
		t.Error("a nil list adds nothing")
	}
}
