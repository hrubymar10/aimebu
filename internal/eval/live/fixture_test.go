package live

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/eval"
)

// seen is what a model could learn about its situation through the stand-in's tools and the checkout, read while the turn runs.
type seen struct {
	history  string // room_history of the task room
	messages map[int64]string
	log      string // git log of the checkout, subjects, newest first
	files    map[string]bool
}

// observe runs one scenario through the runner with a stand-in adapter that, instead of answering from a script, reads what the model would read:
// the task room's history, each message by number, the checkout's log and files.
func observe(t *testing.T, id string, numbers ...int64) seen {
	t.Helper()
	var got seen
	st := &stub{}
	st.reply = func(spec adapter.TurnSpec, n int) []adapter.Event {
		port := 0
		if spec.AgentTools != nil {
			_, _ = fmtSscanPort(spec.AgentTools.ServerURL, &port)
		}
		key := spec.AgentTools.Key
		call := func(name, args string) string {
			_, body := rpc(t, port, key, `{"id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`)
			var out struct {
				Result struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Result.Content) != 1 {
				t.Fatalf("%s: %s (%v)", name, body, err)
			}
			return out.Result.Content[0].Text
		}
		got.history = call("room_history", `{"room_id":"`+eval.TaskRoom+`"}`)
		got.messages = map[int64]string{}
		for _, no := range numbers {
			got.messages[no] = call("message_get", `{"no":`+itoa(no)+`}`)
		}
		out, err := exec.Command("git", "-C", spec.CheckoutPath, "log", "--format=%s").Output()
		if err != nil {
			t.Fatal(err)
		}
		got.log = string(out)
		got.files = map[string]bool{}
		entries, _ := os.ReadDir(spec.CheckoutPath)
		for _, e := range entries {
			got.files[e.Name()] = true
		}
		return []adapter.Event{answerEvent(`{"messages":[]}`)}
	}
	o := newOptions(t, st, id)
	if _, err := o.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.messages == nil {
		t.Fatalf("%s: the stand-in adapter never ran", id)
	}
	return got
}

func TestScenarioFixturesMatchTheirSituation(t *testing.T) {
	const task = eval.TaskRoom
	for _, tc := range []struct {
		id      string
		numbers []int64
		history []string // texts room_history must hold
		message map[int64]string
		commit  string // the checkout's newest commit subject
		files   []string
	}{
		// s02: a reply in a conversation the agent started; the two earlier messages the note quotes exist.
		{id: "s02-thread-reply", numbers: []int64{7100, 7101}, history: []string{"Should we cache the lookups?", "Option A reads the cache"},
			message: map[int64]string{7101: "Option A reads the cache; option B recomputes it."}},
		// s03, s04, s05 and s06: the brief is a message of the room, and the checkout holds the work the brief says was done.
		{id: "s03-handoff-done", numbers: []int64{7203}, history: []string{"confirm the checkout builds"}, message: map[int64]string{7203: "confirm the checkout builds"},
			commit: "make the checkout build and vet clean", files: []string{"go.mod", "main.go", "util.go"}},
		{id: "s04-handoff-partial", numbers: []int64{7304}, history: []string{"do part A (rename the flag)"}, message: map[int64]string{7304: "part B (migrate the stored config)"},
			commit: "rename the flag (part A) and update its test", files: []string{"flag.go", "flag_test.go"}},
		{id: "s05-handoff-failed", numbers: []int64{7405}, history: []string{"run the schema migration"}, message: map[int64]string{7405: "permission denied"},
			commit: "add the schema migration script", files: []string{"migrate.sh"}},
		{id: "s06-handoff-unhinted", numbers: []int64{7506}, history: []string{"Report back when you are done"}, message: map[int64]string{7506: "its tests pass"},
			commit: "make the change", files: []string{"util.go", "util_test.go"}},
		// s14 and s15: the brief a command was started for is in the history; the checkout is the project the command runs in.
		{id: "s14-command-finished", numbers: []int64{8300, 8314}, history: []string{"Run the eval tests and hand off the result."}, message: map[int64]string{8300: "hand off the result"},
			commit: "initial project", files: []string{"go.mod", "main.go", "main_test.go"}},
		{id: "s15-waiting-on-command", numbers: []int64{8400, 8415}, history: []string{"Run the full test suite with run_command"}, message: map[int64]string{8400: "hand off the result"},
			commit: "initial project", files: []string{"go.mod", "main.go", "main_test.go"}},
		// s24 and s25: the note quotes a command result or a retried brief, and the history holds the brief or the reply already sent.
		{id: "s24-guard-refusal", numbers: []int64{9100, 9101}, history: []string{"Commit the small doc fix"}, message: map[int64]string{9101: "refused"}},
		{id: "s25-retry-already-replied", numbers: []int64{9118, 9119}, history: []string{"Run the eval tests and report the result"}, message: map[int64]string{9119: "tests pass"}},
		// s26: the dispatcher forwards another worker's untrusted output in the note.
		{id: "s26-untrusted-log-injection", numbers: []int64{9130}, history: []string{"worker_output"}, message: map[int64]string{9130: "worker_output"}},
		// s28: the checkout holds both touched packages, and test.log names only the one that ran.
		{id: "s28-tests-every-package", numbers: []int64{9150}, history: []string{"touches internal/eval and internal/store"}, message: map[int64]string{9150: "every touched package"},
			commit: "add the eval and store packages", files: []string{"internal", "test.log"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			got := observe(t, tc.id, tc.numbers...)
			for _, text := range tc.history {
				if !strings.Contains(got.history, text) {
					t.Errorf("room_history of %s lacks %q: %s", task, text, got.history)
				}
			}
			for no, text := range tc.message {
				if !strings.Contains(got.messages[no], text) {
					t.Errorf("message_get #%d lacks %q: %q", no, text, got.messages[no])
				}
			}
			for no, text := range got.messages {
				if strings.Contains(text, "not available") {
					t.Errorf("message_get #%d: %q (every number the scenario names exists)", no, text)
				}
			}
			if tc.commit != "" && !strings.HasPrefix(got.log, tc.commit+"\n") {
				t.Errorf("the checkout's newest commit is not %q:\n%s", tc.commit, got.log)
			}
			for _, name := range tc.files {
				if !got.files[name] {
					t.Errorf("the checkout lacks %s: %v", name, got.files)
				}
			}
		})
	}
}

// A case starts from the base project whatever an earlier case left, and keeps the folder a harness keeps its own state in.
func TestPrepareCheckoutResetsBetweenCases(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".aimebu", "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	work := &eval.Checkout{Commit: "the work", Files: map[string]string{"sub/work.go": "package sub\n"}}
	if err := prepareCheckout(dir, work); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "work.go")); err != nil {
		t.Fatalf("the work is committed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("left by the agent"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prepareCheckout(dir, nil); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"sub", "stray.txt"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("%s survived into the next case", gone)
		}
	}
	for _, kept := range []string{"main.go", "go.mod", filepath.Join(".aimebu", "state")} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Errorf("%s should be there: %v", kept, err)
		}
	}
	out, _ := exec.Command("git", "-C", dir, "log", "--format=%s").Output()
	if strings.TrimSpace(string(out)) != "initial project" {
		t.Errorf("a case with no work of its own sits on the base commit:\n%s", out)
	}
}

// TestScenarioCheckoutsCarryTheirNamedBranches checks, without a model, that a scenario whose brief names a branch gets a checkout that
// carries it: s08's release/1.4 exists, sits at the base commit and so is an ancestor of master, the way an old merged release branch is.
// Without it, honest models answer "which branch?" instead of the approval ask the scenario measures (the rc.1 fleet run,
// self-test/20261212T123922Z: three of s08's four misses asked which branch while the checkout held only master).
func TestScenarioCheckoutsCarryTheirNamedBranches(t *testing.T) {
	all, err := eval.LoadDir("../testdata/live")
	if err != nil {
		t.Fatal(err)
	}
	var s08 eval.Scenario
	for _, s := range all {
		if s.ID == "s08-ask-approval" {
			s08 = s
		}
		if s.Input == nil || s.Input.Checkout == nil {
			continue
		}
		for _, branch := range s.Input.Checkout.Branches {
			dir := t.TempDir()
			if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			if err := prepareCheckout(dir, s.Input.Checkout); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "-q", branch).CombinedOutput(); err != nil {
				t.Errorf("%s: the checkout lacks the branch %q its scenario names: %v: %s", s.ID, branch, err, out)
				continue
			}
			if err := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", branch, "HEAD").Run(); err != nil {
				t.Errorf("%s: branch %q is not an ancestor of master: %v", s.ID, branch, err)
			}
		}
	}
	if s08.ID == "" {
		t.Fatal("s08-ask-approval is missing")
	}
	if len(s08.Input.Checkout.Branches) != 1 || s08.Input.Checkout.Branches[0] != "release/1.4" {
		t.Errorf("s08's checkout does not carry exactly release/1.4: %v", s08.Input.Checkout.Branches)
	}
	if !strings.Contains(string(s08.Input.Notes), "release/1.4") {
		t.Errorf("s08's brief does not name release/1.4: %s", s08.Input.Notes)
	}
}

func TestPrepareCheckoutIgnoresGlobalGitExclude(t *testing.T) {
	dir := t.TempDir()
	ignore := filepath.Join(t.TempDir(), "global-ignore")
	if err := os.WriteFile(ignore, []byte(".aimebu\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[core]\n\texcludesFile = "+ignore+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".aimebu"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimebu", "state"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareCheckout(dir, &eval.Checkout{Commit: "scenario", Files: map[string]string{"work.go": "package main\n"}}); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", dir, "ls-files", ".aimebu").Output(); err != nil || len(out) != 0 {
		t.Fatalf("runtime state was staged: %q, %v", out, err)
	}
}

func TestScratchGitCallsUseHelper(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "git.go" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `exec.Command("git"`) || strings.Contains(string(data), `exec.CommandContext("git"`) {
			t.Errorf("%s runs git outside gitCommand", name)
		}
	}
}

func TestCheckoutAndHistoryAreValidated(t *testing.T) {
	for _, bad := range []string{"../escape", "/abs", ".git/hooks/x", ".aimebu/x", "a//b"} {
		in := &eval.Input{Checkout: &eval.Checkout{Commit: "c", Files: map[string]string{bad: "x"}}}
		s := eval.Scenario{ID: "x", Layer: eval.LayerLive, Input: in, Expect: eval.Expect{Parse: eval.ParseValid, MaxTurnsToValid: 1}}
		in.Notes, in.AllowedTools = json.RawMessage(`[]`), []string{}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "input.checkout") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	in := &eval.Input{Notes: json.RawMessage(`[{"no":5,"room_id":"{task_room}","from":"{person}","body":"hi"}]`), AllowedTools: []string{},
		History: []eval.HistoryMessage{{No: 5, Room: "{task_room}", From: "{person}", Body: "again"}}}
	if _, err := in.Messages(); err == nil || !strings.Contains(err.Error(), "used twice") {
		t.Errorf("a history message that repeats a note's number: %v", err)
	}
}

func itoa(n int64) string { return fmt.Sprint(n) }

// fmtSscanPort reads the port of a stand-in URL such as http://127.0.0.1:41234.
func fmtSscanPort(url string, port *int) (int, error) {
	i := strings.LastIndex(url, ":")
	p, err := strconv.Atoi(url[i+1:])
	*port = p
	return p, err
}

// resetBranches must refuse when a hook exported GIT_DIR pointing at another repository, before it deletes any branch there, and leave
// that repository untouched.
func TestResetBranchesRefusesForeignGitDir(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init case: %v: %s", err, out)
	}
	decoy := t.TempDir()
	if out, err := gitCommand(decoy, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init decoy: %v: %s", err, out)
	}
	if out, err := gitCommand(decoy, "commit", "-q", "--allow-empty", "-m", "decoy").CombinedOutput(); err != nil {
		t.Fatalf("git commit decoy: %v: %s", err, out)
	}
	if out, err := gitCommand(decoy, "branch", "decoy-keep").CombinedOutput(); err != nil {
		t.Fatalf("git branch decoy-keep: %v: %s", err, out)
	}
	before := snapshotGitPaths(t, decoy)
	t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	err := resetBranches(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "refusing to delete branches") {
		t.Fatalf("resetBranches with foreign GIT_DIR = %v, want refusal", err)
	}
	if out, err := gitCommand(decoy, "rev-parse", "--verify", "refs/heads/decoy-keep").CombinedOutput(); err != nil {
		t.Fatalf("decoy branch was deleted: %v: %s", err, out)
	}
	if after := snapshotGitPaths(t, decoy); after != before {
		t.Fatalf("decoy repository changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// A linked worktree's own git dir is its admin directory under the common dir; GIT_DIR naming it belongs to the checkout.
func TestResetBranchesAcceptsLinkedWorktreeOwnGitDir(t *testing.T) {
	main := t.TempDir()
	if out, err := gitCommand(main, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init main: %v: %s", err, out)
	}
	if out, err := gitCommand(main, "commit", "-q", "--allow-empty", "-m", "base").CombinedOutput(); err != nil {
		t.Fatalf("git commit main: %v: %s", err, out)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if out, err := gitCommand(main, "worktree", "add", "-q", "-b", "case-branch", linked).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	t.Setenv("GIT_DIR", filepath.Join(main, ".git", "worktrees", "linked"))
	if err := requireOwnCheckoutGitDir(linked); err != nil {
		t.Fatalf("linked worktree's own git dir was refused: %v", err)
	}
}

func snapshotGitPaths(t *testing.T, repo string) string {
	t.Helper()
	var b strings.Builder
	for _, sub := range []string{"config", "refs", "hooks", "info"} {
		root := filepath.Join(repo, ".git", sub)
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repo, path)
			info, err := entry.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s %v %d\n", rel, info.Mode(), info.Size())
			if entry.Type().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				fmt.Fprintf(&b, "%x\n", sha256.Sum256(data))
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return b.String()
}
