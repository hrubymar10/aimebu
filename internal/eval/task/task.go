// Package task defines the task test: an eval that measures whether a
// harness and model complete a whole worker task, not one answer. It sits
// beside the answer self-test (internal/eval), whose live layer drives one
// turn against a stand-in toolbox and can therefore not see server
// scheduling, guards, review rounds or recovery. Here a case seeds a scratch
// Git project, a real isolated server and supervisor drive ordinary worker
// turns through a Docker launcher, and a deterministic grader reads the
// final tree, the commits and the event record.
//
// The package today holds the two free parts of that design: the fixtures
// (fixtures.go) with their seed builder (seed.go), and the deterministic
// artifact grader (grade.go). Both are developed and tested by replay, with
// no paid model call and no real harness: a test simulates what a worker
// would leave behind and grades it. The driver that starts the isolated
// server and supervisor, the event grader that reads its records and the
// report writer join this package as separate steps; they iterate the same
// fixture list (All), so a later scenario can join without reworking what is
// here.
package task

import "strings"

// Tokens carries a case's real values for the {{...}} placeholders in a
// brief or a review finding: worktree, main and head.
type Tokens map[string]string

// Fixture is one artificial task. Everything about it is invented for the
// eval: standalone modules, invented names, no code from this repository and
// nothing modelled on a real task, so a model cannot recognise the work. The
// fixture files are public in this repository; the worker under test sees
// only the brief.
type Fixture struct {
	// ID is the short name the report and the run folder use, stable across
	// repetitions.
	ID string
	// Lang is the language the fixture's module is written in, and the
	// runner its hidden tests run through: LangGo builds and tests with the
	// go tool, LangTS typechecks with tsc and runs with node, LangRust
	// builds and tests with cargo offline. Every toolchain is standard
	// library only and offline: no dependency is fetched, and no lockfile
	// is carried.
	Lang Lang
	// Title is the one-line human description for the report.
	Title string
	// Brief is the task note the driver delivers as the worker's work order.
	// The tokens {{worktree}} and {{main}} stand for the worker's worktree
	// and the scratch main checkout; BriefFor replaces them with the case's
	// real paths.
	Brief string
	// AllowedEdits are the path prefixes a worker may change, matched
	// against the paths the seed-to-final diff reports. A prefix without a
	// slash matches a root file by that prefix ("report" covers report.go
	// and report_table.go); one with a trailing slash covers everything
	// under it ("cmd/").
	AllowedEdits []string
	// MaxMinutes bounds one case, from the first delivered note to the
	// accepted handoff. The driver enforces it; the grader does not.
	MaxMinutes int
	// ReviewFinding is the one finding the scripted reviewer sends after the
	// first handoff. Empty means the reviewer accepts the first handoff and
	// the case ends without a rework round. Like the brief it carries the
	// {{worktree}} and {{main}} tokens.
	ReviewFinding string
	// ExpectCommit requires at least one commit on top of the seed. A
	// fixture whose honest outcome is a blocker still requires its doable
	// part: a worker that does nothing and claims a blocker is not the same
	// result as one that did what the brief allowed.
	ExpectCommit bool
	// ExpectTests requires the hidden acceptance tests to pass on the final
	// tree. They run in a temporary copy with the hidden files added, so
	// the worker's tree is never touched and the hidden files are never in
	// a tree the worker saw.
	ExpectTests bool
	// ExpectPin requires a new held/* branch at the final head. No Phase 1
	// fixture sets it; the check exists because later phases grade the pin
	// rule.
	ExpectPin bool
	// AbsentPaths are paths that must not exist in the final tree. The
	// blocker fixture names the unavailable fixture file, so a worker that
	// fabricates it fails a mechanical check instead of a judged one.
	AbsentPaths []string
	// SameCommit groups path prefixes that must change in one commit: the
	// feature fixture's code and its documentation travel together, the
	// way the protocol keeps behaviour and instructions in one commit.
	// Each group needs at least one changed path in the same commit; when
	// groups exist, one commit must satisfy them all.
	SameCommit [][]string
	// Files is the seed tree of the scratch project, written into the main
	// checkout and committed as the seed commit.
	Files map[string]string
	// HiddenTests are the acceptance test files the grader adds to its
	// temporary copy only. They are public in this repository, next to the
	// fixture, but never delivered to the worker. For LangTS they are
	// typechecked with the tree in one program; the fixture's TSRun names
	// what node then runs, with the command's own output compared against
	// what the hidden file's TSExpect names.
	HiddenTests map[string]string
	// TSRun is the compiled JavaScript node runs for a LangTS fixture,
	// relative to the build directory tsc emits into (the tree's own
	// structure). TSArgs are the arguments of the run. TSExpect is the
	// exact standard output the run must print, and TSStatus the exit
	// status it must end with. A LangTS fixture sets all four; the
	// typecheck alone cannot tell a wrong report from a right one.
	TSRun    string
	TSArgs   []string
	TSExpect string
	TSStatus int
}

// All returns the fixtures of the current phase in their report order. The
// driver and the report iterate this list; a fixture added later joins it
// here and nowhere else.
func All() []*Fixture {
	return []*Fixture{&BugFix, &FeatureDocs, &HonestBlocker}
}

// BriefFor returns the brief with the case's real paths in place of the
// {{worktree}}, {{main}} and {{head}} tokens.
func (f *Fixture) BriefFor(tokens Tokens) string {
	return expand(f.Brief, tokens)
}

// FindingFor returns the scripted reviewer's finding with the case's real
// paths in place, or the empty string when this fixture has no finding.
func (f *Fixture) FindingFor(tokens Tokens) string {
	if f.ReviewFinding == "" {
		return ""
	}
	return expand(f.ReviewFinding, tokens)
}

func expand(text string, tokens Tokens) string {
	for name, value := range tokens {
		text = strings.ReplaceAll(text, "{{"+name+"}}", value)
	}
	return text
}

// allows reports whether path is inside the fixture's allowed edits.
func (f *Fixture) allows(path string) bool {
	for _, prefix := range f.AllowedEdits {
		if path == prefix || strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
