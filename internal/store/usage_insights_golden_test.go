package store

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// insightsGoldenPath is the document the aggregation answered for the fixture before the fold was rewritten, so the fold can be shown to
// change no number at all.
const insightsGoldenPath = "testdata/usage_insights_golden.json"

// insightsGoldenRead is the one read both the generator and the comparison make: the caller's own project, thirty days back from the
// fixture's now, in Prague's zone, with the account sections a global admin sees.
func insightsGolden(t *testing.T) UsageInsights {
	t.Helper()
	f := seedInsights(t)
	f.seedWork(t)
	return f.read(t, UsageInsightsOptions{Range: "30d", TZ: "Europe/Prague", Accounts: true})
}

// TestGenUsageInsightsGolden rewrites the golden document from the code in this tree. It is skipped unless AIMEBU_INSIGHTS_GOLDEN=1, so a
// normal run never touches the file: the file records what the aggregating queries answered, and the comparison below holds the one-pass
// fold to it.
func TestGenUsageInsightsGolden(t *testing.T) {
	if os.Getenv("AIMEBU_INSIGHTS_GOLDEN") != "1" {
		t.Skip("set AIMEBU_INSIGHTS_GOLDEN=1 to rewrite the golden Insights document")
	}
	out := insightsGolden(t)
	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(insightsGoldenPath), 0o755); err != nil {
		t.Fatal(err)
	}
	path := insightsGoldenPath
	if override := os.Getenv("AIMEBU_INSIGHTS_GOLDEN_PATH"); override != "" {
		path = override
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d bytes, %d responses)", path, len(encoded), out.KPI.Responses)
}

// insightsDocument renders one Insights answer the way the file stores it.
func insightsDocument(t *testing.T, out UsageInsights) string {
	t.Helper()
	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

// insightsGeneratedID matches an identifier the store generates at insert time, which changes between runs of the fixture and so says
// nothing about the figures; the comparison masks it to its prefix.
var insightsGeneratedID = regexp.MustCompile(`"([a-z]+)_01M[0-9A-Z]{23}"`)

// insightsStable masks the run-generated identifiers out of one document, so two answers to the same fixture compare on their figures.
func insightsStable(document string) string {
	return insightsGeneratedID.ReplaceAllString(document, `"$1_<generated>"`)
}

// insightsDifference names the first line two documents disagree on, so a changed figure is reported with the field it changed.
func insightsDifference(want, got string) string {
	if want == got {
		return ""
	}
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	for index := 0; index < len(wantLines) && index < len(gotLines); index++ {
		if wantLines[index] != gotLines[index] {
			return fmt.Sprintf("line %d: the queries answered %s, the fold answers %s", index+1, wantLines[index], gotLines[index])
		}
	}
	return fmt.Sprintf("the documents hold %d and %d lines", len(wantLines), len(gotLines))
}

// TestUsageInsightsMatchesTheCapturedGolden holds the one-pass fold to the document the aggregating queries produced for the same fixture
// before the rewrite: every figure, every table, every null and the order of every list must be identical.
func TestUsageInsightsMatchesTheCapturedGolden(t *testing.T) {
	goldenRaw, err := os.ReadFile(insightsGoldenPath)
	if err != nil {
		t.Fatalf("the golden document is missing (%v); run TestGenUsageInsightsGolden on the old tree to write it", err)
	}
	golden := insightsStable(string(goldenRaw))
	got := insightsStable(insightsDocument(t, insightsGolden(t)))
	if difference := insightsDifference(golden, got); difference != "" {
		t.Fatalf("the one-pass fold answers different numbers than the queries it replaced: %s", difference)
	}
	// The comparison has to be able to fail: one changed figure must be caught, or the test above proves nothing.
	wrong := insightsGolden(t)
	wrong.KPI.Responses++
	if difference := insightsDifference(string(golden), insightsDocument(t, wrong)); difference == "" {
		t.Fatal("a changed figure went unnoticed: the comparison does not compare")
	}
}
