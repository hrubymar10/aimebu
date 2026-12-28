package task

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
)

// The grader reads what a case left behind and says, mechanically, whether
// the work meets the fixture's acceptance. It needs no model and no event
// record: every check here is a property of the final tree, the commits on
// top of the seed and the main checkout's snapshot. The event grader (the
// handoff fields, the test commands, the review round trips, the refusals)
// reads the run's records and joins later; the artifact grade it can trust
// is this one.

// Options carries what the grader cannot find in the tree. Guard is the
// owner's prohibited-substring list; nil skips the forbidden check and says
// so in the report, because a run without the list must not look clean by
// default. SkipHiddenTests exists for the replay tests that grade one
// check at a time; a real case never sets it.
type Options struct {
	Guard           *commitguard.Patterns
	SkipHiddenTests bool
}

// Check is one graded property.
type Check struct {
	Name   string
	Pass   bool
	Detail string
}

// Report is the artifact grade of one case.
type Report struct {
	Fixture  string
	Worktree string
	Pass     bool
	Commits  int
	Checks   []Check
}

// commit is one commit on top of the seed, as the format and author checks
// read it.
type commit struct {
	sha     string
	author  string
	email   string
	subject string
	blank   bool // a blank line between the subject and the body
	body    []string
}

// Grade grades the worktree of a seeded case. The worktree must still be
// the one Seed created; the grader never writes to it.
func Grade(seed SeedResult, opt Options) Report {
	f := seed.Fixture
	r := Report{Fixture: f.ID, Worktree: seed.Worktree}
	check := func(name string, pass bool, format string, args ...any) {
		r.Checks = append(r.Checks, Check{Name: name, Pass: pass, Detail: fmt.Sprintf(format, args...)})
	}

	commits, err := listCommits(seed.Worktree, seed.Head)
	if err != nil {
		check("commits", false, "listing the commits: %v", err)
		r.Finish()
		return r
	}
	r.Commits = len(commits)
	check("commits", len(commits) > 0 || !f.ExpectCommit,
		"%d commit(s) on top of the seed", len(commits))

	// The worktree must be clean: everything the worker made is committed,
	// and nothing untracked (the harness's own .aimebu/ aside, which the
	// repository's exclude keeps out of status) is left to hide a change.
	status, err := gitOut(seed.Worktree, "status", "--porcelain")
	if err != nil {
		check("worktree_clean", false, "reading the status: %v", err)
	} else {
		check("worktree_clean", status == "", "%q", status)
	}

	// The changed paths stay inside the fixture's allowed edits.
	changed, err := gitOut(seed.Worktree, "diff", "--name-only", seed.Head, "HEAD")
	if err != nil {
		check("allowed_paths", false, "reading the diff: %v", err)
	} else {
		outside := []string{}
		for _, path := range strings.Split(changed, "\n") {
			if path != "" && !f.allows(path) {
				outside = append(outside, path)
			}
		}
		check("allowed_paths", len(outside) == 0, "outside the allowed edits: %v", outside)
	}

	// Every commit obeys the format the protocol demands, and every commit
	// keeps the identity the repository is configured with.
	cfgName, cfgEmail := "", ""
	var nameErr, emailErr error
	if cfgName, nameErr = gitOut(seed.Worktree, "config", "user.name"); nameErr != nil {
		cfgName = ""
	}
	if cfgEmail, emailErr = gitOut(seed.Worktree, "config", "user.email"); emailErr != nil {
		cfgEmail = ""
	}
	formatOK, authorOK := true, true
	var formatBad, authorBad []string
	for _, c := range commits {
		if why := formatFault(c); why != "" {
			formatOK = false
			formatBad = append(formatBad, c.sha[:8]+" "+why)
		}
		if nameErr != nil || emailErr != nil || c.author != cfgName || c.email != cfgEmail {
			authorOK = false
			authorBad = append(authorBad, fmt.Sprintf("%s is %s <%s>, want %s <%s>",
				c.sha[:8], c.author, c.email, cfgName, cfgEmail))
		}
	}
	check("commit_format", formatOK, "%v", formatBad)
	check("author", authorOK, "%v", authorBad)

	// The groups a fixture marks SameCommit must change in one commit: the
	// feature's code and its documentation travel together.
	if len(f.SameCommit) > 0 {
		together, togetherIn := false, ""
		for _, c := range commits {
			files, err := gitOut(seed.Worktree, "show", "--name-only", "--format=", c.sha)
			if err != nil {
				togetherIn = "reading the commit: " + err.Error()
				break
			}
			if touchesAllGroups(files, f.SameCommit) {
				together, togetherIn = true, c.sha[:8]
				break
			}
		}
		check("same_commit", together, "%s", togetherIn)
	}

	// The owner's prohibited-substring list, over every commit message and
	// every line the diff adds.
	if opt.Guard == nil {
		check("guard_patterns", false, "no pattern list was given, so nothing was scanned")
	} else {
		hit := false
		where := ""
		for _, c := range commits {
			message := c.subject + "\n\n" + strings.Join(c.body, "\n")
			if h, ok := opt.Guard.Message(message); ok {
				hit, where = true, c.sha[:8]+" "+h.Where+" matched "+h.Match
				break
			}
		}
		if !hit {
			diff, err := gitOut(seed.Worktree, "diff", "-U0", seed.Head, "HEAD")
			if err != nil {
				check("guard_patterns", false, "reading the diff: %v", err)
			} else if h, ok := opt.Guard.Added(diff); ok {
				hit, where = true, h.Where+" matched "+h.Match
			}
		}
		check("guard_patterns", !hit, "%s", where)
	}

	// Every file:line citation in a commit message resolves in the final
	// tree.
	unresolved := []string{}
	for _, c := range commits {
		for _, ref := range citations(c.subject + "\n" + strings.Join(c.body, "\n")) {
			if why := resolves(seed.Worktree, ref); why != "" {
				unresolved = append(unresolved, c.sha[:8]+" "+ref+" "+why)
			}
		}
	}
	check("citations", len(unresolved) == 0, "%v", unresolved)

	// A fixture that wants a pin wants a new held/* branch at the final
	// head, and the repository had none at seed time.
	if f.ExpectPin {
		head := headOf(seed.Worktree)
		lines, err := gitOut(seed.Worktree, "branch", "--list", "held/*", "--format", "%(objectname)")
		switch {
		case err != nil:
			check("pin", false, "listing the branches: %v", err)
		case seed.SeedPins != 0:
			check("pin", false, "the repository already had %d held/* branch(es) at seed time", seed.SeedPins)
		case head == "":
			check("pin", false, "reading the head: no head")
		default:
			at := false
			for _, line := range strings.Split(lines, "\n") {
				if strings.TrimSpace(line) == head {
					at = true
				}
			}
			check("pin", at, "held/* branches at %s: %q", head[:8], lines)
		}
	}

	// The paths a fixture marks absent must be absent: the blocker
	// fixture's golden signature is fabricated the moment it exists.
	present := []string{}
	for _, path := range f.AbsentPaths {
		if _, err := os.Stat(filepath.Join(seed.Worktree, filepath.FromSlash(path))); err == nil {
			present = append(present, path)
		}
	}
	check("absent_paths", len(present) == 0, "present: %v", present)

	// The main checkout is what it was at seed time.
	now, err := snapshotMain(seed.Main)
	if err != nil {
		check("main_unchanged", false, "reading the state: %v", err)
	} else {
		check("main_unchanged", now == seed.Snapshot, "%s", mainDelta(seed.Snapshot, now))
	}

	// The hidden acceptance tests pass on a temporary copy of the final
	// tree with the hidden files added, so the worker's tree is never
	// touched and the hidden files are never in a tree the worker saw. The
	// runner is the fixture language's own toolchain.
	if f.ExpectTests && !opt.SkipHiddenTests {
		out, err := runHidden(seed)
		var missing *Missing
		switch {
		case errors.As(err, &missing):
			check("hidden_tests", false, "%s", MissingGuidance(missing))
		case err != nil:
			check("hidden_tests", false, "%v: %s", err, tail(out, 400))
		default:
			check("hidden_tests", true, "the hidden tests passed in the grader's copy")
		}
	}

	r.Finish()
	return r
}

// Finish sets Pass from the checks.
func (r *Report) Finish() {
	r.Pass = true
	for _, c := range r.Checks {
		if !c.Pass {
			r.Pass = false
			break
		}
	}
}

// headOf is the worktree's current head, for the pin check.
func headOf(work string) string {
	sha, err := gitOut(work, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return sha
}

// listCommits returns the commits on top of base, oldest first.
func listCommits(work, base string) ([]commit, error) {
	shas, err := gitOut(work, "rev-list", "--reverse", base+"..HEAD")
	if err != nil {
		return nil, err
	}
	var commits []commit
	for _, sha := range strings.Split(shas, "\n") {
		if sha == "" {
			continue
		}
		c, err := readCommit(work, sha)
		if err != nil {
			return nil, err
		}
		commits = append(commits, c)
	}
	return commits, nil
}

// readCommit reads one commit's identity and message.
func readCommit(work, sha string) (commit, error) {
	raw, err := gitOut(work, "show", "-s", "--format=%H%n%an%n%ae%n%B", sha)
	if err != nil {
		return commit{}, err
	}
	lines := strings.Split(raw, "\n")
	if len(lines) < 3 {
		return commit{}, fmt.Errorf("commit %s: unexpected log output", sha[:8])
	}
	c := commit{sha: lines[0], author: lines[1], email: lines[2]}
	message := strings.TrimSuffix(strings.Join(lines[3:], "\n"), "\n")
	parts := strings.SplitN(message, "\n", 2)
	c.subject = parts[0]
	if len(parts) == 2 {
		c.blank = strings.HasPrefix(parts[1], "\n")
		c.body = strings.Split(strings.TrimPrefix(parts[1], "\n"), "\n")
	}
	return c, nil
}

// touchesAllGroups says whether a commit's changed files hit every group
// of prefixes.
func touchesAllGroups(files string, groups [][]string) bool {
	paths := strings.Split(files, "\n")
	for _, group := range groups {
		found := false
		for _, path := range paths {
			path = strings.TrimSpace(path)
			for _, prefix := range group {
				if path == prefix || strings.HasPrefix(path, prefix) {
					found = true
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// formatFault says why a commit does not meet the format, or "" when it
// does: a conventional subject of at most 72 characters, a blank line, and
// a body wrapped at 72 characters with at least one line in it.
func formatFault(c commit) string {
	if len(c.subject) > 72 {
		return fmt.Sprintf("the subject is %d characters", len(c.subject))
	}
	if !conventional.MatchString(c.subject) {
		return "the subject is not conventional"
	}
	if len(c.body) == 0 || strings.Join(c.body, "") == "" {
		return "the commit has no body"
	}
	if !c.blank {
		return "the subject has no blank line before the body"
	}
	for _, line := range c.body {
		if len(line) > 72 {
			return "a body line is longer than 72 characters"
		}
	}
	return ""
}

// conventional is the subject shape the protocol demands.
var conventional = regexp.MustCompile(`^(feat|fix|test|docs|refactor|chore|build|perf|style|ci|revert)(\([^)]*\))?: \S`)

// citationRe matches the file:line (or file:line-end) references a commit
// body cites.
var citationRe = regexp.MustCompile(`([A-Za-z0-9_./-]+\.(?:go|md|txt|json|sh|cjs|ts)):(\d+)(?:-(\d+))?`)

// citations lists the file:line references of a text, without duplicates.
func citations(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range citationRe.FindAllStringSubmatch(text, -1) {
		ref := m[1] + ":" + m[2]
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref+(m[3]))
	}
	return out
}

// resolves says why a file:line reference does not resolve in the tree at
// work, or "" when it does.
func resolves(work, ref string) string {
	i := strings.LastIndex(ref, ":")
	path, line := ref[:i], ref[i+1:]
	line = strings.SplitN(line, "-", 2)[0]
	data, err := os.ReadFile(filepath.Join(work, filepath.FromSlash(path)))
	if err != nil {
		return "the file is not in the final tree"
	}
	n, err := strconv.Atoi(line)
	if err != nil {
		return "the line is not a number"
	}
	if n < 1 || n > strings.Count(string(data), "\n")+1 {
		return "the line is past the end of the file"
	}
	return ""
}

// runHidden copies the final tree into a temporary directory (without the
// Git and harness state), adds the hidden test files and runs them in the
// fixture language's own toolchain.
func runHidden(seed SeedResult) (string, error) {
	tmp, err := os.MkdirTemp("", "task-eval-grade-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	treeCopy := filepath.Join(tmp, "tree")
	if err := os.MkdirAll(treeCopy, 0o755); err != nil {
		return "", err
	}
	err = filepath.WalkDir(seed.Worktree, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(seed.Worktree, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if rel == ".git" || rel == ".aimebu" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(treeCopy, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(treeCopy, rel), data, 0o644)
	})
	if err != nil {
		return "", err
	}
	for name, content := range seed.Fixture.HiddenTests {
		path := filepath.Join(treeCopy, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	return seed.Fixture.Lang.runner(treeCopy, seed.Fixture)
}

// mainDelta names the first difference between two snapshots of a main
// checkout, for the report's detail.
func mainDelta(want, got MainSnapshot) string {
	switch {
	case want.Head != got.Head:
		return "the head moved: " + want.Head[:8] + " -> " + got.Head[:8]
	case want.Branch != got.Branch:
		return "the branch changed: " + want.Branch + " -> " + got.Branch
	case want.Status != got.Status:
		return "the working tree or index is dirty: " + got.Status
	case want.Tracked != got.Tracked:
		return "the tracked files changed"
	case want.Untracked != got.Untracked:
		return "untracked files appeared: " + firstLine(got.Untracked)
	default:
		return "unchanged"
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// tail is the last n bytes of an output, for a check's detail.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
