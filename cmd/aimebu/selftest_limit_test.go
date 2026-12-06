package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/eval"
	"github.com/hrubymar10/aimebu/v2/internal/eval/live"
)

// A provider usage limit stops a target's account: the run records the cases it never started as "skipped: provider limit", they appear in
// the retry list, and --retry-failed (and the terminal's retry question) dispatches them again.
func TestSelfTestSkippedProviderLimitCasesAreRetryable(t *testing.T) {
	s := newSelfTestServer(t, "alpha", "beta")
	previousRun, previousTerminal := selfTestRun, selfTestIsTerminal
	t.Cleanup(func() { selfTestRun, selfTestIsTerminal = previousRun, previousTerminal })
	selfTestIsTerminal = func(io.Reader) bool { return true }
	calls := 0
	const reset = "2026-12-06T02:00:00.000000000Z"
	selfTestRun = func(_ context.Context, o *live.Options) ([]eval.Case, error) {
		calls++
		var cases []eval.Case
		for _, target := range o.Targets {
			for _, scenario := range o.Scenarios {
				for rep := 0; rep < o.Reps; rep++ {
					key := live.CaseKey{Target: target.Name, Scenario: scenario.ID, Rep: rep}
					if o.CaseFilter != nil && !o.CaseFilter[key] {
						continue
					}
					a := eval.Attempt{Valid: true, Correct: true}
					if calls == 1 && target.Name == "alpha" {
						switch scenario.ID {
						case "s01-plain-reply":
							a = eval.Attempt{Class: eval.ClassHarness, Err: "no final answer: exit 1, error_event=usage limit reached; resets 2026-12-06T02:00:00Z",
								ProviderLimit: true, ProviderLimitReset: reset}
						default:
							a = eval.Attempt{Class: eval.ClassHarness, Err: "skipped: provider limit until " + reset}
						}
					}
					cases = append(cases, eval.Case{Model: target.Name, Scenario: scenario.ID, Rep: rep, Attempts: []eval.Attempt{a}})
				}
			}
		}
		return cases, nil
	}
	code, stdout, stderr := runSelfTest(t, "y\ny\n", "--yes", "--scratch", s.scratch)
	if code != 0 || stderr != "" || calls != 2 || !strings.Contains(stdout, "retry them now? (y/N)") {
		t.Fatalf("code %d calls %d stderr %q stdout %q", code, calls, stderr, stdout)
	}
	if !strings.Contains(stdout, "skipped: provider limit until "+reset) || !strings.Contains(stdout, "usage limit reached; resets 2026-12-06T02:00:00Z") {
		t.Fatalf("the skipped cases are not in the retry list: %q", stdout)
	}
	reportPath := strings.TrimSpace(strings.SplitN(stdout, "Report: ", 2)[1])
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(reportPath), "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got []eval.Case
	if err := json.Unmarshal(raw, &got); err != nil || len(got) != 4 {
		t.Fatalf("cases %+v: %v", got, err)
	}
	for _, c := range got {
		if c.Model == "beta" && c.Retried {
			t.Fatalf("the other target was not retried: %+v", c)
		}
		if c.Model == "alpha" && !c.Retried {
			t.Fatalf("the limited target's cases were not retried: %+v", c)
		}
	}
}
