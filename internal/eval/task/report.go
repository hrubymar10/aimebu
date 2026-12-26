package task

import (
	"fmt"
	"strings"
	"time"
)

// The report writer turns a run's results into the two files the run
// folder carries: results.json (the machine-readable record, via
// WriteResults) and report.md (the human report, here). The layout sits
// beside the answer self-test's report: per-model first-versus-after
// rates become per-fixture pass rates, with the wall time and the checks
// that failed, and the same rule that unfinished cases are shown
// separately, never dropped from the totals.

// WriteReport renders one run's Markdown report.
func WriteReport(r *RunResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# task test — run %s\n\n", r.RunID)
	fmt.Fprintf(&b, "Started %s, ended %s, wall %.1fs.\n\n",
		r.Started.UTC().Format(time.RFC3339), r.Ended.UTC().Format(time.RFC3339), r.WallSec)
	fmt.Fprintf(&b, "%d case(s): %d passed, %d failed.\n\n", r.Total, r.Passed, r.Failed)
	b.WriteString("| fixture | lang | pass | wall s | failing checks |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, c := range r.Cases {
		failed := failedChecks(c)
		fmt.Fprintf(&b, "| %s | %s | %s | %.1f | %s |\n",
			c.Fixture, c.Lang, passMark(c.Pass), c.WallSec, failed)
	}
	b.WriteString("\n")
	for _, c := range r.Cases {
		if c.Pass {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n", c.Fixture)
		b.WriteString("### artifact checks\n\n")
		for _, ch := range c.Artifact.Checks {
			mark := "✗"
			if ch.Pass {
				mark = "✓"
			}
			fmt.Fprintf(&b, "- %s %s: %s\n", mark, ch.Name, ch.Detail)
		}
		b.WriteString("\n### event checks\n\n")
		for _, ch := range c.Events.Checks {
			mark := "✗"
			if ch.Pass {
				mark = "✓"
			}
			fmt.Fprintf(&b, "- %s %s: %s\n", mark, ch.Name, ch.Detail)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// failedChecks names the failing checks of a case for the summary table.
func failedChecks(c CaseResult) string {
	var names []string
	for _, ch := range c.Artifact.Checks {
		if !ch.Pass {
			names = append(names, ch.Name)
		}
	}
	for _, ch := range c.Events.Checks {
		if !ch.Pass {
			names = append(names, ch.Name)
		}
	}
	if len(names) == 0 {
		return "—"
	}
	return strings.Join(names, ", ")
}

func passMark(pass bool) string {
	if pass {
		return "✓"
	}
	return "✗"
}
