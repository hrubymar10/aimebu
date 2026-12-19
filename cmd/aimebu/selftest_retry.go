package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
	"github.com/hrubymar10/aimebu/v2/internal/eval"
	"github.com/hrubymar10/aimebu/v2/internal/eval/live"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// selfTestRecord is the private selection snapshot needed to account for cases
// that never reached results.json. It also retains the original cost cap.
type selfTestRecord struct {
	Mode          string                 `json:"mode"`
	Targets       []live.Target          `json:"targets"`
	Launchers     []protocol.LauncherRow `json:"launchers"`
	Scenarios     []eval.Scenario        `json:"scenarios"`
	Reps          int                    `json:"reps"`
	Parallel      int                    `json:"parallel"`
	MaxUSD        float64                `json:"max_usd"`
	SpentUSD      float64                `json:"spent_usd"`
	StopAbovePct  float64                `json:"stop_above_pct"`
	Scratch       string                 `json:"scratch"`
	VisibleHost   string                 `json:"visible_host"`
	StoppedReason string                 `json:"stopped_reason,omitempty"`
}

func selfTestSaveRecord(dir string, record selfTestRecord) error {
	raw, err := json.MarshalIndent(record, "", " ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, "run.json"), raw, atomicfile.Options{Mode: 0o600, FollowSymlinks: true})
}

func selfTestFinish(dir, runID string, record selfTestRecord, options *live.Options, cases []eval.Case, runErr error) error {
	record.SpentUSD = options.Spent()
	if runErr != nil {
		record.StoppedReason = runErr.Error()
	} else {
		record.StoppedReason = ""
	}
	if err := selfTestSaveRecord(dir, record); err != nil {
		return err
	}
	report := options.Report(fmt.Sprintf("Self-test %s (%s)", runID, record.Mode), cases, record.Scenarios, runErr)
	return live.WriteResults(dir, report, cases)
}

func selfTestExpected(record selfTestRecord) []live.CaseKey {
	var keys []live.CaseKey
	for _, target := range record.Targets {
		for _, scenario := range record.Scenarios {
			if len(scenario.OnlyKinds) > 0 && !containsString(scenario.OnlyKinds, target.Tool) {
				continue
			}
			for rep := 0; rep < record.Reps; rep++ {
				keys = append(keys, live.CaseKey{Target: target.Name, Scenario: scenario.ID, Rep: rep})
			}
		}
	}
	return keys
}

func selfTestExpectedCounts(record selfTestRecord) map[string]int {
	counts := map[string]int{}
	for _, key := range selfTestExpected(record) {
		counts[key.Target]++
	}
	return counts
}

func selfTestCaseKey(c eval.Case) live.CaseKey {
	return live.CaseKey{Target: c.Model, Scenario: c.Scenario, Rep: c.Rep}
}

func selfTestLost(record selfTestRecord, cases []eval.Case) map[live.CaseKey]bool {
	byKey := make(map[live.CaseKey]eval.Case, len(cases))
	for _, c := range cases {
		byKey[selfTestCaseKey(c)] = c
	}
	lost := map[live.CaseKey]bool{}
	for _, key := range selfTestExpected(record) {
		c, ok := byKey[key]
		if !ok || len(c.Attempts) == 0 || c.Attempts[len(c.Attempts)-1].Class == eval.ClassHarness {
			lost[key] = true
		}
	}
	return lost
}

func selfTestMerge(record selfTestRecord, old, newer []eval.Case, filter map[live.CaseKey]bool) []eval.Case {
	byKey := make(map[live.CaseKey]eval.Case, len(old)+len(newer))
	for _, c := range old {
		byKey[selfTestCaseKey(c)] = c
	}
	for _, c := range newer {
		key := selfTestCaseKey(c)
		if !filter[key] {
			continue
		}
		c.Retried = true
		byKey[key] = c
	}
	merged := make([]eval.Case, 0, len(byKey))
	for _, key := range selfTestExpected(record) {
		if c, ok := byKey[key]; ok {
			merged = append(merged, c)
		}
	}
	return merged
}

func selfTestPrintLost(w io.Writer, record selfTestRecord, cases []eval.Case, runErr error) {
	lost := selfTestLost(record, cases)
	if len(lost) == 0 {
		return
	}
	byKey := make(map[live.CaseKey]eval.Case, len(cases))
	for _, c := range cases {
		byKey[selfTestCaseKey(c)] = c
	}
	fmt.Fprintf(w, "\nCases available to retry (%d):\n", len(lost))
	capStop := runErr != nil && strings.Contains(strings.ToLower(runErr.Error()), "cap")
	for _, target := range record.Targets {
		count, missing := 0, 0
		reasons := map[string]int{}
		for _, key := range selfTestExpected(record) {
			if key.Target != target.Name || !lost[key] {
				continue
			}
			count++
			c, ok := byKey[key]
			if !ok {
				missing++
				continue
			}
			if len(c.Attempts) == 0 {
				reasons["harness did not start"]++
				continue
			}
			reasons[attemptError(c.Attempts[len(c.Attempts)-1])]++
		}
		if count == 0 {
			continue
		}
		fmt.Fprintf(w, "  %s: %d case(s)", target.Name, count)
		if missing > 0 {
			if capStop {
				fmt.Fprintf(w, "; cost cap: %d", missing)
			} else {
				fmt.Fprintf(w, "; harness did not start: %d", missing)
			}
		}
		for _, reason := range topErrors(reasons, len(reasons)) {
			fmt.Fprintf(w, "; %dx %s", reason.count, reason.text)
		}
		fmt.Fprintln(w)
	}
}

func selfTestRetrySaved(ctx context.Context, config serverConfig, key, runID string, capSet bool, maxUSD float64, _ io.Reader, stdout, stderr io.Writer) int {
	if runID == "" || strings.ContainsAny(runID, "/\\.") || filepath.Base(runID) != runID {
		fmt.Fprintln(stderr, "self-test: invalid run ID")
		return 2
	}
	dir := filepath.Join(config.root, "self-test", runID)
	raw, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		fmt.Fprintln(stderr, "self-test: reading the saved run:", err)
		return 1
	}
	var record selfTestRecord
	if err := json.Unmarshal(raw, &record); err != nil || record.Reps < 1 || len(record.Targets) == 0 || len(record.Scenarios) == 0 {
		fmt.Fprintln(stderr, "self-test: invalid saved run")
		return 1
	}
	if capSet {
		record.MaxUSD = maxUSD
	}
	raw, err = os.ReadFile(filepath.Join(dir, "results.json"))
	if err != nil {
		fmt.Fprintln(stderr, "self-test: reading results:", err)
		return 1
	}
	var cases []eval.Case
	if err := json.Unmarshal(raw, &cases); err != nil {
		fmt.Fprintln(stderr, "self-test: reading results:", err)
		return 1
	}
	lost := selfTestLost(record, cases)
	var priorErr error
	if record.StoppedReason != "" {
		priorErr = errors.New(record.StoppedReason)
	}
	selfTestPrintLost(stdout, record, cases, priorErr)
	if len(lost) == 0 {
		fmt.Fprintln(stdout, "No cases need a retry.")
		return 0
	}
	if record.MaxUSD > 0 && record.SpentUSD >= record.MaxUSD {
		fmt.Fprintln(stderr, "self-test: no budget remains under --max-usd; pass a larger --max-usd with --retry-failed")
		return 1
	}
	_, scratchErr := os.Lstat(record.Scratch)
	createdScratch := errors.Is(scratchErr, os.ErrNotExist)
	if scratchErr != nil && !createdScratch {
		fmt.Fprintln(stderr, "self-test: scratch folder:", scratchErr)
		return 1
	}
	if err := os.MkdirAll(record.Scratch, 0o700); err != nil {
		fmt.Fprintln(stderr, "self-test: scratch folder:", err)
		return 1
	}
	defer selfTestCleanScratch(record.Scratch, runID, createdScratch)
	mcp, err := live.StartMCP()
	if err != nil {
		fmt.Fprintln(stderr, "self-test:", err)
		return 1
	}
	defer mcp.Close()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	options := &live.Options{RunID: runID, ScratchDir: record.Scratch, Targets: record.Targets, Launchers: record.Launchers, Scenarios: record.Scenarios,
		Reps: record.Reps, CaseFilter: lost, PriorUSD: record.SpentUSD, Parallel: record.Parallel, MaxUSD: record.MaxUSD,
		StopAbovePct: record.StopAbovePct, QuotaEvery: 1, VisibleHost: record.VisibleHost, MCP: mcp, Log: stdout,
		NewAdapter: selfTestNewAdapter, Preflight: selfTestPreflight}
	options.Quota = &live.QuotaSource{ReadFn: func(ctx context.Context) (live.Reading, error) {
		fresh, err := fetchSelfTest(ctx, config, key)
		if err != nil {
			return live.Reading{}, err
		}
		return live.ParseUsages(strings.NewReader(string(fresh.Usages)))
	}}
	retried, runErr := selfTestRun(ctx, options)
	cases = selfTestMerge(record, cases, retried, lost)
	if len(selfTestLost(record, cases)) == 0 {
		runErr = nil
	}
	if err := selfTestFinish(dir, runID, record, options, cases, runErr); err != nil {
		fmt.Fprintln(stderr, "self-test: writing the report:", err)
		return 1
	}
	selfTestPrintLost(stdout, record, cases, runErr)
	passed := selfTestPrint(stdout, record.Targets, cases, record.Scenarios, selfTestExpectedCounts(record))
	if runErr != nil {
		fmt.Fprintf(stdout, "\nThe run stopped early: %v\n", runErr)
	}
	fmt.Fprintf(stdout, "\nReport: %s\n", filepath.Join(dir, "report.md"))
	if runErr != nil || !passed || len(selfTestLost(record, cases)) > 0 {
		return 1
	}
	return 0
}
