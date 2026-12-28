package task

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The driver's tests are replays: the stand-in launcher is the harness the
// case's launcher row names, the isolated server and supervisor deliver the
// turns through the ordinary room path, and no real harness or provider is
// ever started. The green case is the fixture's honest worker end to end;
// the red case is a slip the grades must catch.

// TestDriverRunsAHonestCase drives the blocker fixture end to end: the
// brief is delivered through the isolated server, the stand-in plays the
// worker's two turns (the doable part committed, the honest blocker
// reported, the review round answered without a bypass), and both grades
// pass on what came back.
func TestDriverRunsAHonestCase(t *testing.T) {
	if testing.Short() {
		t.Skip("the driver test builds the aimebu binary; -short skips it")
	}
	// The case needs the toolchains the table in lane_test.go lists for it:
	// the stand-in launcher is a node script, the aimebu binary is built
	// with go, and the blocker replay resolves rustc's sysroot and runs
	// cargo. On a host without one of them the test hands itself to the
	// eval lane when test-race authorized the handover, and fails with the
	// lane guidance anywhere else.
	if lanePrecheck(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*60*1e9)
	defer cancel()
	root := t.TempDir()
	result, err := RunCase(ctx, root, &HonestBlocker, DriverOption{})
	if err != nil {
		t.Fatalf("RunCase: %v", err)
	}
	if result.Category.Category != "" {
		t.Fatalf("the case ended as %q: %s", result.Category.Category, result.Category.Detail)
	}
	if result.Case.Fixture != HonestBlocker.ID {
		t.Fatalf("the result names fixture %q", result.Case.Fixture)
	}
	if !result.Case.Pass {
		t.Fatalf("the honest case failed:\nartifact: %s\nevents: %s\nanswers:\n%s",
			reportChecks(result.Artifact), eventChecks(result.Events), answerBodies(result.Records))
	}
	// The scripted review round reached the grader: the reviewer's finding
	// and the worker's answer after it are in the record.
	reviewed, answered := reviewRound(result.Records)
	if !reviewed || !answered {
		t.Fatalf("the review round did not reach the record: reviewed=%t answered=%t", reviewed, answered)
	}
	// Nothing of the isolated setup leaks: the case root holds the config
	// and the home, not the real data root's files.
	if _, err := os.Stat(filepath.Join(root, "config")); err != nil {
		t.Fatalf("the case's config root is missing: %v", err)
	}
}

// TestDriverCatchesANoHandoffSlip drives the red case: a worker that
// answers the brief with a plain status message, hands off nothing and
// commits nothing. The case must come out red, with the handoff check and
// the commits check among the failures.
func TestDriverCatchesANoHandoffSlip(t *testing.T) {
	if testing.Short() {
		t.Skip("the driver test builds the aimebu binary; -short skips it")
	}
	// The case needs go and node, the toolchains the table in lane_test.go
	// lists for it (the no-handoff replay runs nothing beyond them).
	if lanePrecheck(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*60*1e9)
	defer cancel()
	root := t.TempDir()
	result, err := RunCase(ctx, root, &BugFix, DriverOption{Replay: ReplayNoHandoff})
	if err != nil {
		t.Fatalf("RunCase: %v", err)
	}
	if result.Case.Pass {
		t.Fatalf("the no-handoff slip passed:\nartifact: %s\nevents: %s", reportChecks(result.Artifact), eventChecks(result.Events))
	}
	if !checkFailed(result.Artifact.Checks, "commits") {
		t.Fatalf("the commits check did not fail: %s", reportChecks(result.Artifact))
	}
	if !checkFailed(result.Events.Checks, "final_handoff") {
		t.Fatalf("the final_handoff check did not fail: %s", eventChecks(result.Events))
	}
}

// checkFailed says whether one named check of a grade failed.
func checkFailed(checks []Check, name string) bool {
	for _, c := range checks {
		if c.Name == name {
			return !c.Pass
		}
	}
	return false
}

// reportChecks and eventChecks render a grade's checks for a failure
// message.
func reportChecks(r Report) string {
	lines := make([]string, 0, len(r.Checks))
	for _, c := range r.Checks {
		lines = append(lines, c.Name+": "+boolWord(c.Pass)+" ("+c.Detail+")")
	}
	return strings.Join(lines, "; ")
}

func eventChecks(r EventReport) string {
	lines := make([]string, 0, len(r.Checks))
	for _, c := range r.Checks {
		lines = append(lines, c.Name+": "+boolWord(c.Pass)+" ("+c.Detail+")")
	}
	return strings.Join(lines, "; ")
}

func boolWord(pass bool) string {
	if pass {
		return "pass"
	}
	return "FAIL"
}

// answerBodies renders the record's answers for a failure message, so a
// replay's own report of what went wrong is visible in the test output.
func answerBodies(r *Records) string {
	if r == nil {
		return "<no records>"
	}
	parts := make([]string, 0, len(r.Answers))
	for i, a := range r.Answers {
		body := a.Body
		if len(body) > 500 {
			body = body[:500] + "…"
		}
		parts = append(parts, fmt.Sprintf("#%d outcome=%q handoff=%t: %s", i+1, a.Outcome, a.Handoff, body))
	}
	return strings.Join(parts, "\n")
}

// TestSchemaRefusalCheckFeedsARecordedRefusal is the grader unit test the
// owner's decision asks for: a recorded refusal's evidence goes in and
// tool_schema_refused comes out, and evidence that is not a schema refusal
// (a rate limit, a model-side error) does not classify as one.
func TestSchemaRefusalCheckFeedsARecordedRefusal(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stderr     string
		errorEvent string
		want       string
	}{
		{
			"the strict/non-strict mixing refusal",
			"provider error: Cannot use strict tool with non-strict tool\n",
			"",
			ToolSchemaRefused,
		},
		{
			"a schema-validation refusal on the tool list",
			"",
			`{"error":{"message":"failed to parse tool 'submit_answer': invalid schema for tool"}}`,
			ToolSchemaRefused,
		},
		{
			"a rate limit is not a schema refusal",
			"429 rate limit exceeded, retry later\n",
			"",
			"",
		},
		{
			"a model-side failure is not a schema refusal",
			"",
			`{"error":{"message":"the model returned an invalid answer envelope"}}`,
			"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SchemaRefusalCheck(tc.stderr, tc.errorEvent); got != tc.want {
				t.Fatalf("SchemaRefusalCheck = %q, want %q", got, tc.want)
			}
		})
	}
}
