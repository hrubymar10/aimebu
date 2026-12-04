package live

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/eval"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func parallelOptions(t *testing.T, st *stub) *Options {
	t.Helper()
	o := newOptions(t, st, "s18-fyi-silence")
	o.Targets = append(o.Targets, Target{Name: "codex-y", Tool: "codex", LauncherID: "lch_2", Model: "codex-y"})
	o.Launchers = append(o.Launchers, protocol.LauncherRow{LauncherDefinition: protocol.LauncherDefinition{ID: "lch_2", Tool: "codex", Containerized: true}, ResolvedCommand: "/bin/codex-docker", Available: true})
	return o
}

func TestCaseFilterRunsOnlySelectedRepetition(t *testing.T) {
	st := &stub{reply: func(adapter.TurnSpec, int) []adapter.Event {
		return []adapter.Event{answerEvent(`{"messages":[]}`)}
	}}
	o := parallelOptions(t, st)
	o.Reps = 2
	o.Parallel = 3
	o.CaseFilter = map[CaseKey]bool{{Target: "codex-y", Scenario: "s18-fyi-silence", Rep: 1}: true}
	cases, err := o.Run(context.Background())
	if err != nil || len(cases) != 1 || cases[0].Model != "codex-y" || cases[0].Rep != 1 || len(st.specs) != 1 {
		t.Fatalf("filtered cases %+v, specs %d, err %v", cases, len(st.specs), err)
	}
	o = parallelOptions(t, st)
	o.Reps = 2
	o.Parallel = 3
	o.CaseFilter = map[CaseKey]bool{{Target: "codex-y", Scenario: "s18-fyi-silence", Rep: 1}: true}
	o.PriorUSD, o.MaxUSD = 1, 1
	cases, err = o.Run(context.Background())
	if !errors.Is(err, ErrStopped) || len(cases) != 0 || len(st.specs) != 1 {
		t.Fatalf("exhausted cap: cases %+v, specs %d, err %v", cases, len(st.specs), err)
	}
}

func TestParallelTargetsOverlapAndKeepReportOrder(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	st := &stub{reply: func(spec adapter.TurnSpec, _ int) []adapter.Event {
		started <- spec.Agent.Tool
		<-release
		return []adapter.Event{answerEvent(`{"messages":[]}`)}
	}}
	o := parallelOptions(t, st)
	o.Parallel = 2
	var log bytes.Buffer
	o.Log = &log
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type result struct {
		cases         int
		first, second string
		err           error
	}
	done := make(chan result, 1)
	go func() {
		cases, err := o.Run(ctx)
		r := result{cases: len(cases), err: err}
		if len(cases) == 2 {
			r.first, r.second = cases[0].Model, cases[1].Model
		}
		done <- r
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			close(release)
			t.Fatal("two targets did not start concurrently")
		}
	}
	close(release)
	r := <-done
	if r.err != nil || r.cases != 2 || r.first != "claude-x" || r.second != "codex-y" {
		t.Fatalf("result %+v", r)
	}
	for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		if !strings.HasPrefix(line, "claude-x ") && !strings.HasPrefix(line, "codex-y ") {
			t.Fatalf("progress line has no target prefix: %q", line)
		}
	}
	if len(st.specs) != 2 || st.specs[0].TurnID == st.specs[1].TurnID {
		t.Fatalf("turn IDs are not distinct: %+v", st.specs)
	}
}

func TestParallelOneRunsTargetsInSequence(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	st := &stub{reply: func(spec adapter.TurnSpec, _ int) []adapter.Event {
		started <- spec.Agent.Tool
		<-release
		return []adapter.Event{answerEvent(`{"messages":[]}`)}
	}}
	o := parallelOptions(t, st)
	o.Parallel = 1
	done := make(chan error, 1)
	go func() { _, err := o.Run(context.Background()); done <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("first target did not start")
	}
	select {
	case second := <-started:
		close(release)
		t.Fatalf("second target started before first finished: %s", second)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("second target did not start")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestParallelQuotaStopDoesNotStopOtherTarget(t *testing.T) {
	st := &stub{reply: func(adapter.TurnSpec, int) []adapter.Event {
		return []adapter.Event{answerEvent(`{"messages":[]}`)}
	}}
	o := parallelOptions(t, st)
	o.Parallel = 2
	o.Quota = &QuotaSource{ReadFn: func(context.Context) (Reading, error) {
		return Reading{Usage: Usage{"claude-code/main/weekly": 95, "codex/main/weekly": 10}, Active: map[string]string{"claude-code": "main", "codex": "main"}}, nil
	}}
	cases, err := o.Run(context.Background())
	if !errors.Is(err, ErrStopped) || !strings.Contains(err.Error(), "claude-x") || len(cases) != 1 || cases[0].Model != "codex-y" {
		t.Fatalf("cases %+v err %v", cases, err)
	}
}

func TestParallelCasesRoundRobinAcrossTargets(t *testing.T) {
	started := make(chan string, 8)
	release := make(chan struct{})
	st := &stub{reply: func(spec adapter.TurnSpec, _ int) []adapter.Event {
		started <- spec.Agent.Tool
		<-release
		return []adapter.Event{answerEvent(`{"messages":[]}`)}
	}}
	o := parallelOptions(t, st)
	o.Scenarios = scenarios(t, "s18-fyi-silence", "s01-plain-reply")
	o.Reps = 2
	o.Parallel = 3
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type result struct {
		cases []eval.Case
		err   error
	}
	done := make(chan result, 1)
	go func() { cases, err := o.Run(ctx); done <- result{cases, err} }()
	counts := map[string]int{}
	for i := 0; i < 3; i++ {
		select {
		case name := <-started:
			counts[name]++
		case <-ctx.Done():
			close(release)
			t.Fatalf("only %d cases started: %v", i, counts)
		}
	}
	if counts["claude"] != 2 || counts["codex"] != 1 {
		close(release)
		t.Fatalf("first round of dispatch was not fair: %v", counts)
	}
	close(release)
	r := <-done
	if r.err != nil || len(r.cases) != 8 {
		t.Fatalf("cases %+v err %v", r.cases, r.err)
	}
	for i, want := range []string{"claude-x", "claude-x", "claude-x", "claude-x", "codex-y", "codex-y", "codex-y", "codex-y"} {
		if r.cases[i].Model != want {
			t.Fatalf("case %d model %q, want %q", i, r.cases[i].Model, want)
		}
		if r.cases[i].Rep != i%2 {
			t.Fatalf("case %d repetition %d, want %d", i, r.cases[i].Rep, i%2)
		}
	}
	if len(st.specs) != 8 {
		t.Fatalf("turns %d, want 8", len(st.specs))
	}
	seen := map[string]bool{}
	for _, spec := range st.specs {
		if seen[spec.CheckoutPath] {
			t.Fatalf("checkout reused by concurrent cases: %s", spec.CheckoutPath)
		}
		seen[spec.CheckoutPath] = true
	}
}
