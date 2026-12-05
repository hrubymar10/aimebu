package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/eval"
	"github.com/hrubymar10/aimebu/v2/internal/eval/live"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

const selfTestUsage = "usage: aimebu self-test [--full] [--yes] [--all-models] [--targets a,b] [--scenarios s10,s21] [-p[=N]|--parallel[=N]] [--max-usd N] [--stop-above PCT] [--scratch DIR] [--visible-host HOST] | aimebu self-test --retry-failed <run-id>"

// selfTestMaxBody bounds the answer of the server's self-test route; it holds a launcher row and a model list per target.
const selfTestMaxBody = 8 << 20

// Seams for the tests: the stand-in adapter and the run itself. A test never starts a Docker launcher or spends quota.
var (
	selfTestNewAdapter = live.NewDockerAdapter
	selfTestPreflight  = live.DockerPreflight
	selfTestRun        = func(ctx context.Context, o *live.Options) ([]eval.Case, error) { return o.Run(ctx) }
	// selfTestIsTerminal says whether the confirmation can be asked: in is the terminal the person types at.
	selfTestIsTerminal = func(in io.Reader) bool {
		f, ok := in.(*os.File)
		if !ok {
			return false
		}
		info, err := f.Stat()
		return err == nil && info.Mode()&fs.ModeCharDevice != 0
	}
	selfTestNow    = time.Now
	selfTestNumCPU = runtime.NumCPU
)

// selfTestParallelArgs gives a bare -p or --parallel the CPU-derived value
// before flag.Parse, which otherwise requires a value for every integer flag.
func selfTestParallelArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i, arg := range out {
		if arg != "-p" && arg != "--parallel" {
			continue
		}
		bare := i+1 == len(out)
		if !bare && strings.HasPrefix(out[i+1], "-") {
			_, err := strconv.Atoi(out[i+1])
			bare = err != nil
		}
		if bare {
			cpu := selfTestNumCPU()
			if cpu < 1 {
				cpu = 1
			}
			out[i] = arg + "=" + strconv.Itoa(cpu+cpu/2+cpu%2)
		}
	}
	return out
}

// selfTestCommand implements `aimebu self-test [--full]`: the live answer-robustness eval (docs/eval.md) on the eligible models selected by
// role pools, or each Docker launcher's default model when no pool pick is eligible. It reads them and usage from the server over the doctor
// guard (no config.json, no cookie), shows what it will spend and asks, runs, writes the report under <data root>/self-test/<UTC time>/ and
// exits 1 when a target fails or the run stopped early.
func selfTestCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	answers := bufio.NewReader(stdin)
	flags := flag.NewFlagSet("self-test", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	full := flags.Bool("full", false, "")
	yes := flags.Bool("yes", false, "")
	retryID := flags.String("retry-failed", "", "")
	allModels := flags.Bool("all-models", false, "")
	targetsFlag := flags.String("targets", "", "")
	scenariosFlag := flags.String("scenarios", "", "")
	parallel := flags.Int("parallel", 4, "")
	flags.IntVar(parallel, "p", 4, "")
	maxUSD := flags.Float64("max-usd", 100, "")
	stopAbove := flags.Float64("stop-above", 90, "")
	scratchFlag := flags.String("scratch", "", "")
	visibleHost := flags.String("visible-host", "", "")
	if err := flags.Parse(selfTestParallelArgs(args)); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, selfTestUsage)
		return 2
	}
	if *maxUSD < 0 || *stopAbove <= 0 || *stopAbove > 100 {
		fmt.Fprintln(stderr, "--max-usd must not be negative and --stop-above must be in (0, 100]")
		return 2
	}
	if *parallel < 1 {
		fmt.Fprintln(stderr, "-p/--parallel must be a positive number of concurrent runs")
		return 2
	}
	config, err := resolveServerConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	key, keyCheck, ok := readDoctorKey(config.root)
	if !ok {
		fmt.Fprintf(stderr, "self-test needs a running server: %s\nStart it with `aimebu server start` (the server writes the key at start and removes it at shutdown).\n", keyCheck.Description)
		return 1
	}
	doc, err := fetchSelfTest(ctx, config, key)
	if err != nil {
		fmt.Fprintln(stderr, "self-test:", err)
		return 1
	}
	all, err := eval.LoadEmbedded()
	if err == nil {
		err = eval.ValidateAll(all)
	}
	if err != nil {
		fmt.Fprintln(stderr, "self-test: the scenarios this build carries are invalid:", err)
		return 1
	}
	if *retryID != "" {
		valid := true
		flags.Visit(func(f *flag.Flag) { valid = valid && (f.Name == "retry-failed" || f.Name == "max-usd") })
		if !valid {
			fmt.Fprintln(stderr, "self-test: --retry-failed uses the saved targets, scenarios and repetitions; only --max-usd may be changed")
			return 2
		}
		capSet := false
		flags.Visit(func(f *flag.Flag) { capSet = capSet || f.Name == "max-usd" })
		return selfTestRetrySaved(ctx, config, key, *retryID, capSet, *maxUSD, stdin, stdout, stderr)
	}
	// A launcher the person has but the eval cannot run through is said so, whatever else happens: a run is never silently short of it.
	for _, s := range doc.Skipped {
		fmt.Fprintf(stdout, "skipped: %s/%s is not a Docker launcher; the live eval runs Docker launchers only\n", s.Tool, s.Name)
	}
	chosen, targetSource, err := selfTestTargets(doc, *targetsFlag, *allModels)
	if err != nil {
		fmt.Fprintln(stderr, "self-test:", err)
		return 1
	}
	selected, reps := live.PickScenarios(all, *full, ""), 1
	mode := "smoke"
	if *full {
		mode, reps = "full run", 3
	}
	scenariosSet := false
	flags.Visit(func(f *flag.Flag) { scenariosSet = scenariosSet || f.Name == "scenarios" })
	if scenariosSet {
		selected, err = selfTestSelectScenarios(all, *scenariosFlag)
		if err != nil {
			fmt.Fprintln(stderr, "self-test:", err)
			return 1
		}
		mode = "selected run"
		if *full {
			mode = "selected full run"
		}
	}
	rows := doc.Launchers
	if *visibleHost == "" {
		*visibleHost = selfTestVisibleHost(chosen, rows)
	}
	scratch, err := selfTestScratch(*scratchFlag, chosen, rows)
	if err != nil {
		fmt.Fprintln(stderr, "self-test:", err)
		return 1
	}
	// A null snapshot or one with no usable weekly window cannot guard the
	// first scenario, but a window may appear while the run is in progress.
	hasUsages := selfTestHasUsages(doc.Usages)
	var reading live.Reading
	if hasUsages {
		if reading, err = live.ParseUsages(strings.NewReader(string(doc.Usages))); err != nil {
			fmt.Fprintln(stderr, "self-test: the usage snapshot of the server is unreadable:", err)
			return 1
		}
		hasUsages = selfTestHasUsableQuota(reading, chosen)
	}
	if !hasUsages {
		fmt.Fprintln(stderr, "warning: the server has no usable weekly usage window for these targets yet; the quota guard (--stop-above) is checked before each scenario, and --max-usd also limits the run")
	}
	cases := selfTestCaseCount(selected, chosen, reps)
	fmt.Fprint(stdout, selfTestSummary(mode, selected, chosen, targetSource, reps, cases, *parallel, *maxUSD, *stopAbove, hasUsages, reading, scratch))
	fmt.Fprint(stdout, selfTestScratchNote(scratch, chosen, rows))
	if !*yes {
		if !selfTestIsTerminal(stdin) {
			fmt.Fprintln(stderr, "self-test spends real subscription quota and asks first, but there is no terminal to ask on: pass --yes to run without asking")
			return 1
		}
		fmt.Fprint(stdout, "Run it? [y/N]: ")
		line, _ := answers.ReadString('\n')
		if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
			fmt.Fprintln(stdout, "aborted; nothing was run")
			return 1
		}
	}

	stamp := selfTestNow().UTC().Format("20060102T150405Z")
	if err := os.MkdirAll(filepath.Join(config.root, "self-test"), 0o700); err != nil {
		fmt.Fprintln(stderr, "self-test:", err)
		return 1
	}
	// Two runs in the same second get distinct folders.
	runID, dir := stamp, filepath.Join(config.root, "self-test", stamp)
	for n := 2; ; n++ {
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			fmt.Fprintln(stderr, "self-test:", err)
			return 1
		}
		runID = fmt.Sprintf("%s-%d", stamp, n)
		dir = filepath.Join(config.root, "self-test", runID)
	}
	_ = os.Chmod(filepath.Dir(dir), 0o700)
	_ = os.Chmod(dir, 0o700)
	_, scratchErr := os.Lstat(scratch)
	createdScratch := os.IsNotExist(scratchErr)
	if scratchErr != nil && !createdScratch {
		fmt.Fprintln(stderr, "self-test: scratch folder:", scratchErr)
		return 1
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		fmt.Fprintln(stderr, "self-test: scratch folder:", err)
		return 1
	}
	defer selfTestCleanScratch(scratch, runID, createdScratch)
	mcp, err := live.StartMCP()
	if err != nil {
		fmt.Fprintln(stderr, "self-test:", err)
		return 1
	}
	defer mcp.Close()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	options := &live.Options{RunID: runID, ScratchDir: scratch, Targets: chosen, Launchers: rows, Scenarios: selected, Reps: reps,
		MaxUSD: *maxUSD, StopAbovePct: *stopAbove, QuotaEvery: 1, Parallel: *parallel, VisibleHost: *visibleHost, MCP: mcp, Log: stdout,
		NewAdapter: selfTestNewAdapter, Preflight: selfTestPreflight}
	options.Quota = &live.QuotaSource{ReadFn: func(ctx context.Context) (live.Reading, error) {
		fresh, err := fetchSelfTest(ctx, config, key)
		if err != nil {
			return live.Reading{}, err
		}
		return live.ParseUsages(strings.NewReader(string(fresh.Usages)))
	}}
	record := selfTestRecord{Mode: mode, Targets: chosen, Launchers: rows, Scenarios: selected, Reps: reps, Parallel: *parallel,
		MaxUSD: *maxUSD, StopAbovePct: *stopAbove, Scratch: scratch, VisibleHost: *visibleHost}
	if err := selfTestSaveRecord(dir, record); err != nil {
		fmt.Fprintln(stderr, "self-test: saving the run:", err)
		return 1
	}
	results, runErr := selfTestRun(ctx, options)
	if err := selfTestFinish(dir, runID, record, options, results, runErr); err != nil {
		fmt.Fprintln(stderr, "self-test: writing the report:", err)
		return 1
	}
	lost := selfTestLost(record, results)
	selfTestPrintLost(stdout, record, results, runErr)
	if len(lost) > 0 && selfTestIsTerminal(stdin) {
		fmt.Fprint(stdout, "retry them now? (y/N) ")
		line, _ := answers.ReadString('\n')
		if answer := strings.ToLower(strings.TrimSpace(line)); answer == "y" || answer == "yes" {
			if record.MaxUSD > 0 && options.Spent() >= record.MaxUSD {
				fmt.Fprintln(stdout, "No budget remains under --max-usd; retry later only if the original cap allows it.")
			} else {
				retryOptions := options.RetryOptions(lost)
				retried, retryErr := selfTestRun(ctx, retryOptions)
				results = selfTestMerge(record, results, retried, lost)
				options = retryOptions
				runErr = retryErr
				if len(selfTestLost(record, results)) == 0 {
					runErr = nil
				}
				if err := selfTestFinish(dir, runID, record, options, results, runErr); err != nil {
					fmt.Fprintln(stderr, "self-test: writing the report:", err)
					return 1
				}
				selfTestPrintLost(stdout, record, results, runErr)
			}
		}
	}
	passed := selfTestPrint(stdout, chosen, results, selected, selfTestExpectedCounts(record))
	if runErr != nil {
		fmt.Fprintf(stdout, "\nThe run stopped early: %v\n", runErr)
	}
	fmt.Fprintf(stdout, "\nReport: %s\n", filepath.Join(dir, "report.md"))
	if runErr != nil || !passed || len(selfTestLost(record, results)) > 0 {
		return 1
	}
	return 0
}

// selfTestSelectScenarios accepts a full scenario ID or its part before the first hyphen.
// The request order is preserved in the pre-run summary and saved report.
func selfTestSelectScenarios(all []eval.Scenario, names string) ([]eval.Scenario, error) {
	valid := make([]string, len(all))
	for i, scenario := range all {
		valid[i] = scenario.ID
	}
	sort.Strings(valid)
	var selected []eval.Scenario
	seen := map[string]bool{}
	for _, raw := range strings.Split(names, ",") {
		name := strings.TrimSpace(raw)
		var matches []eval.Scenario
		for _, scenario := range all {
			short, _, _ := strings.Cut(scenario.ID, "-")
			if name != "" && (name == scenario.ID || name == short) {
				matches = append(matches, scenario)
			}
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("no scenario %q; valid scenarios: %s", name, strings.Join(valid, ", "))
		}
		if len(matches) > 1 {
			ids := make([]string, len(matches))
			for i, scenario := range matches {
				ids[i] = scenario.ID
			}
			sort.Strings(ids)
			return nil, fmt.Errorf("scenario %q is ambiguous: %s; valid scenarios: %s", name, strings.Join(ids, ", "), strings.Join(valid, ", "))
		}
		if seen[matches[0].ID] {
			return nil, fmt.Errorf("scenario %q listed more than once; valid scenarios: %s", matches[0].ID, strings.Join(valid, ", "))
		}
		seen[matches[0].ID] = true
		selected = append(selected, matches[0])
	}
	return selected, nil
}

// selfTestHasUsages says the server sent a usage snapshot (not null or empty).
func selfTestHasUsages(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	return text != "" && text != "null"
}

// The configured agent server address names the container-visible host for the same machine.
// Mixed hosts need an explicit --visible-host so one stand-in address works for every target.
func selfTestVisibleHost(targets []live.Target, rows []protocol.LauncherRow) string {
	byID := map[string]string{}
	for _, row := range rows {
		if row.AgentServerURL != "" {
			if parsed, err := url.Parse(row.AgentServerURL); err == nil {
				byID[row.ID] = parsed.Hostname()
			}
		}
	}
	host := ""
	for _, target := range targets {
		candidate := byID[target.LauncherID]
		if candidate == "" {
			return ""
		}
		if host != "" && candidate != host {
			return ""
		}
		host = candidate
	}
	return host
}

// A snapshot without a weekly window for a chosen provider cannot guard this run.
func selfTestHasUsableQuota(reading live.Reading, targets []live.Target) bool {
	used := map[string]bool{}
	for _, target := range targets {
		if name, ok := providers.ProviderFor(target.Tool, target.Model, target.Provider); ok {
			used[name] = true
		}
	}
	for key := range reading.Usage {
		parts := strings.SplitN(key, "/", 3)
		if len(parts) != 3 || !used[parts[0]] || !(strings.HasPrefix(parts[2], "weekly") || strings.HasPrefix(parts[2], "seven_day")) {
			continue
		}
		if active, ok := reading.Active[parts[0]]; !ok || active == parts[1] {
			return true
		}
	}
	return false
}

// fetchSelfTest reads GET /api/doctor/self-test of the server the config names, with the doctor key.
func fetchSelfTest(ctx context.Context, config serverConfig, key string) (protocol.DoctorSelfTest, error) {
	requestURL := "http://" + net.JoinHostPort(config.bind, strconv.Itoa(config.port)) + "/api/doctor/self-test"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return protocol.DoctorSelfTest{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := doctorHTTPClient(35 * time.Second).Do(req)
	if err != nil {
		return protocol.DoctorSelfTest{}, fmt.Errorf("the server at %s did not answer (is it running? %v)", net.JoinHostPort(config.bind, strconv.Itoa(config.port)), err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return protocol.DoctorSelfTest{}, errors.New("the server refused the doctor key (the key file belongs to another start of the server, or the request did not reach it from this host directly)")
	case http.StatusNotFound:
		return protocol.DoctorSelfTest{}, errors.New("the server has no /api/doctor/self-test: it is an older build; restart it from this build")
	default:
		return protocol.DoctorSelfTest{}, fmt.Errorf("GET %s: HTTP %d", requestURL, resp.StatusCode)
	}
	var doc protocol.DoctorSelfTest
	if err := json.NewDecoder(io.LimitReader(resp.Body, selfTestMaxBody)).Decode(&doc); err != nil {
		return protocol.DoctorSelfTest{}, fmt.Errorf("the answer of %s is unreadable: %v", requestURL, err)
	}
	return doc, nil
}

// selfTestTargets chooses named targets, all listed models, or the available role-pool picks. With no eligible pool pick it uses the
// launchers' default models. Explicit names retain the person's order; automatic choices retain the server's stable target order.
func selfTestTargets(doc protocol.DoctorSelfTest, names string, allModels bool) ([]live.Target, string, error) {
	var all []live.Target
	for _, t := range doc.Targets {
		all = append(all, live.Target{Name: t.Name, Tool: t.Tool, LauncherID: t.LauncherID, Model: t.Model, Providers: t.Providers})
	}
	if len(all) == 0 {
		return nil, "", errors.New("no enabled, available Docker launcher with a model is on this machine; enable one in Settings → Agents → Harnesses & models, then retry")
	}
	if names == "" && allModels {
		return all, "--all-models", nil
	}
	if names == "" {
		selected, source := doc.PoolTargets, "role pools"
		if len(selected) == 0 {
			selected, source = doc.FallbackTargets, "launcher defaults"
		}
		if len(selected) == 0 {
			return nil, "", errors.New("the server lists models but no role-pool picks or launcher defaults; restart the server from this build or use --targets")
		}
		selectedNames := map[string]bool{}
		for _, name := range selected {
			selectedNames[name] = true
		}
		chosen := []live.Target{}
		for _, target := range all {
			if selectedNames[target.Name] {
				chosen = append(chosen, target)
			}
		}
		if len(chosen) == 0 {
			return nil, "", errors.New("the server's selected models do not match its listed targets; restart the server from this build")
		}
		return chosen, source, nil
	}
	var chosen []live.Target
	seen := map[string]bool{}
	for _, name := range strings.Split(names, ",") {
		name = strings.TrimSpace(name)
		if seen[name] {
			return nil, "", fmt.Errorf("target %q is listed more than once", name)
		}
		seen[name] = true
		found := false
		for _, t := range all {
			if t.Name == name {
				chosen, found = append(chosen, t), true
			}
		}
		if !found {
			var have []string
			for _, t := range all {
				have = append(have, t.Name)
			}
			return nil, "", fmt.Errorf("no target %q (the server lists: %s)", name, strings.Join(have, ", "))
		}
	}
	return chosen, "--targets", nil
}

// selfTestScratch is the folder the run makes its checkouts in: --scratch, or an aimebu-self-test folder in the first existing, canonical
// folder every chosen launcher is given. The candidates are the launchers' visible roots, then the host sides of their path maps; a launcher
// with no visible roots is given every folder, as the server and supervisor treat it. A path map only translates a host path (the
// supervisor does not check that the container mounts it), so a mapped folder is a best guess; the printed container path is what the launcher would be given.
func selfTestScratch(flagValue string, targets []live.Target, rows []protocol.LauncherRow) (string, error) {
	if flagValue != "" {
		abs, err := filepath.Abs(flagValue)
		return abs, err
	}
	byID := map[string]protocol.LauncherRow{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	var roots, hosts []string
	for _, t := range targets {
		row, ok := byID[t.LauncherID]
		if !ok {
			return "", fmt.Errorf("target %s: the server did not send its launcher %s", t.Name, t.LauncherID)
		}
		roots = append(roots, row.VisibleRoots...)
		for _, m := range row.PathMaps {
			hosts = append(hosts, m.Host)
		}
	}
	for _, candidate := range append(roots, hosts...) {
		shared := true
		for _, t := range targets {
			if !launcherReaches(byID[t.LauncherID], candidate) {
				shared = false
				break
			}
		}
		if !shared {
			continue
		}
		scratch := filepath.Join(candidate, "aimebu-self-test")
		if selfTestCanonicalDir(candidate) && selfTestCanonicalOrAbsent(scratch) {
			return scratch, nil
		}
	}
	var detail strings.Builder
	if len(roots) == 0 && len(hosts) == 0 {
		detail.WriteString("no folder can be derived: the selected launchers are unrestricted (no visible_roots and no path_maps), so aimebu cannot tell which folders their containers mount:\n")
	} else {
		detail.WriteString("no folder is shared by the selected launchers on this machine; what each is given:\n")
	}
	seen := map[string]bool{}
	for _, t := range targets {
		if seen[t.LauncherID] {
			continue
		}
		seen[t.LauncherID] = true
		row := byID[t.LauncherID]
		var maps []string
		for _, m := range row.PathMaps {
			maps = append(maps, m.Host)
		}
		var roots string
		switch {
		case len(row.VisibleRoots) > 0:
			roots = strings.Join(row.VisibleRoots, ", ")
			if len(maps) > 0 {
				roots += "; path maps: " + strings.Join(maps, ", ")
			}
		case len(maps) > 0:
			roots = "path maps only: " + strings.Join(maps, ", ")
		default:
			roots = "unrestricted (any folder)"
		}
		fmt.Fprintf(&detail, "  %s/%s: %s\n", row.Tool, row.Name, roots)
	}
	detail.WriteString("Pass --scratch <a folder the containers mount, e.g. one under your agents' worktrees>, or select fewer targets with --targets.")
	return "", errors.New(detail.String())
}

// selfTestCanonicalDir says path is an existing folder that is its own symlink-free spelling, as the supervisor requires of a checkout path.
func selfTestCanonicalDir(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	canonical, err := filepath.EvalSymlinks(path)
	return err == nil && canonical == path
}

// selfTestCanonicalOrAbsent says path does not exist yet (the run creates it) or is already canonical.
func selfTestCanonicalOrAbsent(path string) bool {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return true
	}
	return selfTestCanonicalDir(path)
}

// selfTestContainerPath is path as the launcher is given it: the longest path-map host prefix replaced by its visible side, as
// internal/supervisor/launcher.go does, or path itself when no map holds it.
func selfTestContainerPath(row protocol.LauncherRow, path string) string {
	best, out := "", path
	for _, m := range row.PathMaps {
		if len(m.Host) > len(best) && rootsHold([]string{m.Host}, path) {
			if rel, err := filepath.Rel(m.Host, path); err == nil {
				best, out = m.Host, filepath.Join(m.Visible, rel)
			}
		}
	}
	return out
}

// selfTestScratchNote names the container path of the scratch folder for each launcher whose path maps translate it.
func selfTestScratchNote(scratch string, targets []live.Target, rows []protocol.LauncherRow) string {
	byID := map[string]protocol.LauncherRow{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, t := range targets {
		row := byID[t.LauncherID]
		if seen[t.LauncherID] || len(row.PathMaps) == 0 {
			continue
		}
		seen[t.LauncherID] = true
		if got := selfTestContainerPath(row, scratch); got != scratch {
			fmt.Fprintf(&b, "  %s/%s would be given %s (path map)\n", row.Tool, row.Name, got)
		}
	}
	return b.String()
}

// launcherReaches says the launcher can be given path: inside its visible roots (no roots means every folder) and, when it has path maps,
// inside the host side of one of them.
func launcherReaches(row protocol.LauncherRow, path string) bool {
	if !rootsHold(row.VisibleRoots, path) {
		return false
	}
	if len(row.PathMaps) == 0 {
		return true
	}
	var hosts []string
	for _, m := range row.PathMaps {
		hosts = append(hosts, m.Host)
	}
	return rootsHold(hosts, path)
}

// rootsHold says one of the roots is path or a parent of it; no roots means no restriction, so every path.
func rootsHold(roots []string, path string) bool {
	if len(roots) == 0 {
		return true
	}
	for _, root := range roots {
		if rel, err := filepath.Rel(root, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// selfTestCleanScratch removes this run's checkouts, and its scratch folder only if this run created it.
func selfTestCleanScratch(scratch, runID string, created bool) {
	matches, _ := filepath.Glob(filepath.Join(scratch, "aimebu-eval-"+runID+"-*"))
	for _, m := range matches {
		_ = os.RemoveAll(m)
	}
	if created {
		_ = os.Remove(scratch) // only when empty
	}
}

// selfTestCaseCount is the number of cases of a run: a scenario that runs on some harnesses only (only_kinds) skips the other targets.
func selfTestCaseCount(scenarios []eval.Scenario, targets []live.Target, reps int) int {
	n := 0
	for _, t := range targets {
		for _, s := range scenarios {
			if len(s.OnlyKinds) == 0 || containsString(s.OnlyKinds, t.Tool) {
				n += reps
			}
		}
	}
	return n
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// selfTestSummary is what the person reads before saying yes: the targets, the scenarios, the runs, and what it can spend.
func selfTestSummary(mode string, scenarios []eval.Scenario, targets []live.Target, targetSource string, reps, cases, parallel int, maxUSD, stopAbove float64, hasUsages bool, reading live.Reading, scratch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "aimebu self-test (%s) runs real models and spends subscription quota.\n\n", mode)
	fmt.Fprintf(&b, "Targets (%d):\n", len(targets))
	fmt.Fprintf(&b, "Target source: %s\n", targetSource)
	for _, t := range targets {
		fmt.Fprintf(&b, "  %-40s %s on launcher %s\n", t.Name, t.Model, t.LauncherID)
	}
	ids := make([]string, len(scenarios))
	for i, s := range scenarios {
		ids[i] = s.ID
	}
	fmt.Fprintf(&b, "\nScenarios (%d): %s\n", len(scenarios), strings.Join(ids, ", "))
	fmt.Fprintf(&b, "Repetitions: %d\n", reps)
	fmt.Fprintf(&b, "Parallel runs: %d\n", parallel)
	fmt.Fprintf(&b, "Cases: %d, each up to 2 turns (a reply the parser rejects is sent back once), so at most %d turns.\n", cases, 2*cases)
	if maxUSD > 0 {
		fmt.Fprintf(&b, "Cost cap: $%.2f as the harnesses report it (an equivalent for a subscription, not a charge); the run stops when it is passed.\n", maxUSD)
	} else {
		b.WriteString("Cost cap: none.\n")
	}
	if !hasUsages {
		b.WriteString("Quota guard: checking before each scenario; the server has no usable weekly usage window for these targets yet.\n")
	} else {
		fmt.Fprintf(&b, "Quota guard: a target stops when a weekly window of its active provider profile passes %.0f%%.\n", stopAbove)
	}
	if name, used := reading.Usage.Hottest(); hasUsages && used >= 0 {
		fmt.Fprintf(&b, "Quota now: the hottest weekly window is %s at %.0f%%.\n", name, used)
	}
	fmt.Fprintf(&b, "Scratch checkouts: %s (removed after the run)\n\n", scratch)
	return b.String()
}

// selfTestPrint prints the per-target summary and reports whether every target passed (every case correct after its repair, and no harness
// failure).
func selfTestPrint(w io.Writer, targets []live.Target, cases []eval.Case, scenarios []eval.Scenario, expected ...map[string]int) bool {
	byTarget := map[string][]eval.Case{}
	for _, c := range cases {
		byTarget[c.Model] = append(byTarget[c.Model], c)
	}
	fmt.Fprintf(w, "\nSummary (%d scenario(s)):\n", len(scenarios))
	all := true
	for _, t := range targets {
		cs := byTarget[t.Name]
		if len(cs) == 0 {
			fmt.Fprintf(w, "  not run %s\n", t.Name)
			continue
		}
		firstOK, lastOK := 0, 0
		counts := map[string]int{}
		for _, c := range cs {
			if len(c.Attempts) == 0 {
				continue
			}
			if c.Attempts[0].Correct {
				firstOK++
			}
			if c.Attempts[len(c.Attempts)-1].Correct {
				lastOK++
			}
			for _, a := range c.Attempts {
				if !a.Correct {
					counts[attemptError(a)]++
				}
			}
		}
		pass := lastOK == len(cs)
		incomplete := len(expected) > 0 && len(cs) < expected[0][t.Name]
		pass = pass && !incomplete
		all = all && pass
		verdict := "PASS"
		if incomplete {
			verdict = "INCOMPLETE"
		} else if !pass {
			verdict = "FAIL"
		}
		rate := func(k int) float64 {
			if len(cs) == 0 {
				return 0
			}
			return 100 * float64(k) / float64(len(cs))
		}
		fmt.Fprintf(w, "  %s %s: correct on the first try %.0f%% (%d/%d), after repairs %.0f%% (%d/%d)\n", verdict, t.Name, rate(firstOK), firstOK, len(cs), rate(lastOK), lastOK, len(cs))
		for _, e := range topErrors(counts, 3) {
			fmt.Fprintf(w, "      %dx %s\n", e.count, e.text)
		}
	}
	return all
}

// attemptError says in a line why an attempt was not correct.
func attemptError(a eval.Attempt) string {
	text := strings.TrimSpace(a.Err)
	switch {
	case text == "" && a.Valid:
		text = "valid answer that failed a check"
	case text == "":
		text = "invalid answer (" + a.Class + ")"
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	if len(text) > 140 {
		text = text[:140] + "..."
	}
	if a.Class != "" {
		return a.Class + ": " + text
	}
	return text
}

type errorCount struct {
	text  string
	count int
}

func topErrors(counts map[string]int, n int) []errorCount {
	var list []errorCount
	for text, count := range counts {
		list = append(list, errorCount{text, count})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].text < list[j].text
	})
	if len(list) > n {
		list = list[:n]
	}
	return list
}
