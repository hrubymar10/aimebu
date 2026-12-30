package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/gitenv"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// pruneBranchesCommand prunes the worktrees and branches of closed rooms. It is a dry run unless --apply is given.
func pruneBranchesCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("prune-branches", flag.ContinueOnError)
	flags.SetOutput(stderr)
	repo := flags.String("repo", "", "project checkout (default: the main checkout of the current repository)")
	apply := flags.Bool("apply", false, "delete what the dry run lists")
	held := flags.Bool("held", false, "also prune held/* branches whose commits are on master")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: aimebu prune-branches [--repo <path>] [--apply] [--held]")
		return 2
	}
	repoPath, err := pruneBranchesRepo(*repo)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := pruneBranches(ctx, repoPath, *apply, *held, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// pruneGit runs git in dir (or where the process is when dir is empty) without the repository-local variables git exports to hooks:
// an inherited GIT_DIR must not point pruning at another repository than the one resolved here.
func pruneGit(dir string, args ...string) *exec.Cmd {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = gitenv.WithoutRepository(os.Environ())
	return cmd
}

// pruneBranchesRepo resolves --repo, or the main checkout of the repository the command runs in: the room worktrees live under
// the main checkout, so running from inside one of them must not look in that worktree's own (empty) .aimebu.
func pruneBranchesRepo(flagValue string) (string, error) {
	var path string
	if flagValue != "" {
		abs, err := filepath.Abs(flagValue)
		if err != nil {
			return "", err
		}
		path = abs
	} else {
		out, err := pruneGit("", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
		if err != nil {
			return "", fmt.Errorf("not inside a git repository (use --repo): %v", err)
		}
		common := strings.TrimSpace(string(out))
		if filepath.Base(common) == ".git" {
			path = filepath.Dir(common)
		} else {
			out, err = pruneGit("", "rev-parse", "--show-toplevel").Output()
			if err != nil {
				return "", fmt.Errorf("could not resolve the git toplevel (use --repo): %v", err)
			}
			path = strings.TrimSpace(string(out))
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("could not resolve repository path %s: %v", path, err)
	}
	return resolved, nil
}

// closedRoomIDs asks the running server for the ids of its closed rooms, with the doctor key `aimebu doctor` uses: the server
// is the database's owner, so no second process ever opens the SQLite file (a read-only open from a second process took a live
// server down once). Every failure — no key file, an unreachable server, a rejected key, an older build, an unreadable answer —
// is one clear line and an error, so nothing is pruned. The orphan listing is best effort on the server: a scan that did not
// finish comes back as a warning and the closed rooms are still complete, so pruning goes on without the orphan list.
func closedRoomIDs(ctx context.Context, config serverConfig) (map[string]bool, []protocol.DoctorOrphan, []string, error) {
	key, keyCheck, ok := readDoctorKey(config.root)
	if !ok {
		return nil, nil, nil, fmt.Errorf("%s: nothing pruned", keyCheck.Description)
	}
	requestURL := "http://" + net.JoinHostPort(config.bind, strconv.Itoa(config.port)) + "/api/doctor/closed-rooms"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("server not reachable: nothing pruned (%v)", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := doctorHTTPClient(5 * time.Second).Do(req)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("server not reachable: nothing pruned (%v)", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return nil, nil, nil, fmt.Errorf("the server refused the doctor key: nothing pruned")
	case http.StatusNotFound:
		return nil, nil, nil, fmt.Errorf("the server at %s has no /api/doctor/closed-rooms (an older build): nothing pruned", requestURL)
	default:
		return nil, nil, nil, fmt.Errorf("GET %s: HTTP %d: nothing pruned", requestURL, resp.StatusCode)
	}
	var answer struct {
		Rooms    []protocol.DoctorClosedRoom `json:"rooms"`
		Orphans  []protocol.DoctorOrphan     `json:"orphans"`
		Warnings []string                    `json:"warnings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return nil, nil, nil, fmt.Errorf("the answer of %s is unreadable: nothing pruned (%v)", requestURL, err)
	}
	closed := map[string]bool{}
	for _, room := range answer.Rooms {
		closed[room.ID] = true
	}
	return closed, answer.Orphans, answer.Warnings, nil
}

// branchPlan is a branch that passed every check, with the tip it was judged at: the delete only removes that tip.
type branchPlan struct{ name, tip string }

type worktreePlan struct{ path, branch string }

type worktreeSkip struct{ path, reason string }

func pruneBranches(ctx context.Context, repo string, apply, held bool, stdout, stderr io.Writer) error {
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return fmt.Errorf("could not resolve repository path %s: %v", repo, err)
	}
	repo = resolved
	config, err := resolveServerConfig()
	if err != nil {
		return fmt.Errorf("could not resolve server config: nothing pruned (%v)", err)
	}
	closed, orphans, warnings, err := closedRoomIDs(ctx, config)
	if err != nil {
		return err
	}
	checkedOut, err := checkedOutBranches(repo)
	if err != nil {
		return fmt.Errorf("could not list worktrees: %v", err)
	}

	// Worktrees of closed rooms under <repo>/.aimebu/worktrees.
	worktreeRoot := filepath.Join(repo, ".aimebu", "worktrees")
	var wtPrune []worktreePlan
	var wtSkip []worktreeSkip
	var wtSkipOther []string
	pruned := map[string]bool{}
	entries, err := os.ReadDir(worktreeRoot)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("could not read worktrees directory: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		// The room id is the directory name, prefix included.
		if !entry.IsDir() || !strings.HasPrefix(name, "room_") || !closed[name] {
			continue
		}
		path := filepath.Join(worktreeRoot, name)
		decision, err := worktree.InspectOrphanRemoval(ctx, repo, path, true)
		if err != nil {
			wtSkip = append(wtSkip, worktreeSkip{path: path, reason: "could not inspect: " + err.Error()})
			continue
		}
		switch {
		case !decision.Registered:
			wtSkipOther = append(wtSkipOther, path)
		case decision.Preserved:
			wtSkip = append(wtSkip, worktreeSkip{path: path, reason: decision.Reason})
		default:
			wtPrune = append(wtPrune, worktreePlan{path: path, branch: decision.Branch})
			pruned[path] = true
		}
	}

	// Branches. A branch checked out in a worktree that is about to go does not block; one checked out anywhere else does.
	branches, err := gitListBranches(repo)
	if err != nil {
		return fmt.Errorf("could not list branches: %v", err)
	}
	var onMaster *master
	var brPrune []branchPlan
	var brSkip []string
	consider := func(branch string) {
		for _, wt := range checkedOut[branch] {
			if !pruned[wt] {
				brSkip = append(brSkip, branch)
				return
			}
		}
		if onMaster == nil {
			onMaster = &master{repo: repo}
		}
		tip, ok := onMaster.contains(branch)
		if !ok {
			brSkip = append(brSkip, branch)
			return
		}
		brPrune = append(brPrune, branchPlan{branch, tip})
	}
	for _, branch := range branches {
		switch {
		case strings.HasPrefix(branch, "aimebu/room_") && closed[strings.TrimPrefix(branch, "aimebu/")]:
			consider(branch)
		case held && strings.HasPrefix(branch, "held/"):
			consider(branch)
		}
	}

	fmt.Fprintln(stdout, "Dry-run report:")
	for _, warning := range warnings {
		fmt.Fprintf(stdout, "Warning: %s\n", warning)
	}
	if len(wtPrune) == 0 && len(brPrune) == 0 && len(orphans) == 0 {
		fmt.Fprintln(stdout, "Nothing to prune.")
	}
	for _, wt := range wtPrune {
		fmt.Fprintf(stdout, "Prune worktree: %s\n", wt.path)
	}
	for _, wt := range wtSkip {
		fmt.Fprintf(stdout, "Skip preserved worktree: %s (%s)\n", wt.path, wt.reason)
	}
	for _, wt := range wtSkipOther {
		fmt.Fprintf(stdout, "Skip non-worktree directory: %s\n", wt)
	}
	for _, orphan := range orphans {
		fmt.Fprintf(stdout, "Orphan worktree: %s\n", orphan.Path)
	}
	for _, b := range brPrune {
		fmt.Fprintf(stdout, "Prune branch: %s\n", b.name)
	}
	for _, b := range brSkip {
		fmt.Fprintf(stdout, "Skip branch (checked out, or commits not all on master): %s\n", b)
	}
	if !apply {
		fmt.Fprintln(stdout, "\nDry-run complete. Use --apply to actually delete.")
		return nil
	}

	fmt.Fprintln(stdout, "\nApplying changes...")
	skippedBranches := map[string]string{}
	for _, wt := range wtPrune {
		result, err := worktree.RemoveOrphanGuardedWithOptions(ctx, repo, wt.path, worktree.OrphanRemovalOptions{RemoveIgnored: true}, nil)
		if err != nil {
			fmt.Fprintf(stderr, "failed to remove worktree %s: %v\n", wt.path, err)
			if wt.branch != "" {
				skippedBranches[wt.branch] = "worktree not removed"
			}
			continue
		}
		switch result.State {
		case "removed":
			fmt.Fprintf(stdout, "Removed worktree: %s\n", wt.path)
		case "preserved":
			fmt.Fprintf(stdout, "Preserved worktree: %s (%s)\n", wt.path, result.Reason)
			branch := result.Branch
			if branch == "" {
				branch = wt.branch
			}
			if branch != "" {
				skippedBranches[branch] = "worktree preserved"
			}
		default:
			fmt.Fprintf(stderr, "failed to remove worktree %s: unexpected state %q\n", wt.path, result.State)
			if wt.branch != "" {
				skippedBranches[wt.branch] = "worktree not removed"
			}
		}
	}
	for _, b := range brPrune {
		if reason, skip := skippedBranches[b.name]; skip {
			fmt.Fprintf(stdout, "Skip branch (%s): %s\n", reason, b.name)
			continue
		}
		if err := gitDeleteBranch(repo, b); err != nil {
			fmt.Fprintf(stderr, "failed to delete branch %s: %v\n", b.name, err)
		} else {
			fmt.Fprintf(stdout, "Deleted branch: %s\n", b.name)
		}
	}
	fmt.Fprintln(stdout, "Prune complete.")
	return nil
}

func gitListBranches(repo string) ([]string, error) {
	out, err := pruneGit(repo, "branch", "--format=%(refname:short)").Output()
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, b := range strings.Fields(string(out)) {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	return branches, nil
}

// checkedOutBranches maps each branch checked out in any worktree (the main checkout included) to those worktrees' paths.
// `git worktree list --porcelain` prints the full ref ("branch refs/heads/<name>"); the key is the short name. An error means the
// set is unknown, and the caller stops.
func checkedOutBranches(repo string) (map[string][]string, error) {
	out, err := pruneGit(repo, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return nil, err
	}
	set := map[string][]string{}
	var path string
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch refs/heads/"):
			name := strings.TrimPrefix(line, "branch refs/heads/")
			set[name] = append(set[name], path)
		}
	}
	return set, scanner.Err()
}

// master answers whether every commit of a branch is on master by SHA or by patch-id (a pin is cherry-picked, so the SHA differs).
// The patch-ids of master are computed once, on the first branch that has commits master lacks by SHA.
type master struct {
	repo string
	ids  map[string]bool
	err  error
	done bool
}

func (m *master) patchIDs() (map[string]bool, error) {
	if !m.done {
		m.done = true
		m.ids, m.err = patchIDsOf(m.repo, "master")
	}
	return m.ids, m.err
}

// contains returns the branch tip it judged, and whether all the branch's commits are on master.
func (m *master) contains(branch string) (string, bool) {
	tipOut, err := pruneGit(m.repo, "rev-parse", "--verify", "refs/heads/"+branch).Output()
	if err != nil {
		return "", false
	}
	tip := strings.TrimSpace(string(tipOut))
	out, err := pruneGit(m.repo, "rev-list", "master.."+tip).Output()
	if err != nil {
		return "", false
	}
	shas := strings.Fields(string(out))
	if len(shas) == 0 {
		return tip, true
	}
	ids, err := m.patchIDs()
	if err != nil {
		return "", false
	}
	for _, sha := range shas {
		id, err := commitPatchID(m.repo, sha)
		if err != nil || !ids[id] {
			return "", false
		}
	}
	return tip, true
}

// patchIDsOf pipes `git log <ref> -p` through `git patch-id`.
func patchIDsOf(repo, ref string) (map[string]bool, error) {
	logCmd := pruneGit(repo, "log", ref, "-p")
	pipe, err := logCmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := logCmd.Start(); err != nil {
		return nil, err
	}
	patchCmd := pruneGit(repo, "patch-id")
	patchCmd.Stdin = pipe
	out, err := patchCmd.Output()
	if err != nil {
		_ = logCmd.Process.Kill()
		_ = logCmd.Wait()
		return nil, err
	}
	if err := logCmd.Wait(); err != nil {
		return nil, fmt.Errorf("git log %s -p: %v", ref, err)
	}
	ids := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			ids[fields[0]] = true
		}
	}
	return ids, nil
}

func commitPatchID(repo, sha string) (string, error) {
	show := pruneGit(repo, "show", sha)
	patch := pruneGit(repo, "patch-id")
	pipe, err := show.StdoutPipe()
	if err != nil {
		return "", err
	}
	patch.Stdin = pipe
	if err := show.Start(); err != nil {
		return "", err
	}
	out, err := patch.Output()
	if waitErr := show.Wait(); err == nil {
		err = waitErr
	}
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", fmt.Errorf("no patch-id for %s", sha)
	}
	return fields[0], nil
}

// gitDeleteBranch uses `git branch -d`. That refuses a branch not merged into HEAD, which is every cherry-picked pin, so the
// fallback never uses -D: it re-reads the checked-out set (the worktrees were removed just before) and deletes the ref only if it
// still sits at the tip the plan judged, with `git update-ref -d <ref> <tip>`.
func gitDeleteBranch(repo string, b branchPlan) error {
	if err := pruneGit(repo, "branch", "-d", b.name).Run(); err == nil {
		return nil
	}
	checkedOut, err := checkedOutBranches(repo)
	if err != nil {
		return fmt.Errorf("could not re-read worktrees: %v", err)
	}
	if len(checkedOut[b.name]) > 0 {
		return fmt.Errorf("checked out in %s", strings.Join(checkedOut[b.name], ", "))
	}
	if out, err := pruneGit(repo, "update-ref", "-d", "refs/heads/"+b.name, b.tip).CombinedOutput(); err != nil {
		return fmt.Errorf("branch moved since the report or could not be deleted: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
