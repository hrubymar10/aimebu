package live

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/eval"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

// Target is one model on one launcher: a column of the report.
type Target struct {
	Name       string `json:"name"`        // the column label, a plain word
	Tool       string `json:"tool"`        // claude, codex, pi, opencode or vibe
	LauncherID string `json:"launcher_id"` // the id of a row of the launchers file
	Model      string `json:"model"`
	Provider   string `json:"provider,omitempty"`
	// Providers are the custom providers the model may need (OpenCode); see providersFor.
	Providers []adapter.CustomProvider `json:"providers,omitempty"`
}

// ErrStopped says the run ended early on purpose: the budget, the quota guard or a cancel.
var ErrStopped = errors.New("run stopped")

// CaseKey identifies one selected repetition, independent of dispatch order.
type CaseKey struct {
	Target, Scenario string
	Rep              int
}

// Options is one run.
type Options struct {
	RunID string
	// ScratchDir is a folder the launchers mount (their visible roots); each target gets a checkout named aimebu-eval-<RunID>-<target> in it, which
	// is what marks the Claude transcripts of the run (Claude names a session's folder after the working directory).
	ScratchDir string
	Targets    []Target
	// Launchers are the launcher rows the targets run through; they come from the owner (docs/eval.md), never from the supervisor's own files.
	Launchers []protocol.LauncherRow
	Scenarios []eval.Scenario
	Reps      int
	// CaseFilter, when set, runs only these selected repetitions.
	CaseFilter map[CaseKey]bool
	// PriorUSD counts cost already spent in the same self-test run.
	PriorUSD float64
	// Parallel runs up to this many cases at once. Zero keeps the sequential eval behaviour.
	Parallel int
	// MaxUSD stops the run once the cost the harnesses report (an estimate for a subscription) passes it; 0 means no cap.
	MaxUSD float64
	// Quota is read before the run, every QuotaEvery cases and after it. A weekly window above StopAbovePct stops the run.
	Quota         *QuotaSource
	QuotaEvery    int
	StopAbovePct  float64
	TurnTimeout   time.Duration
	VisibleHost   string // how a container reaches this machine, when it is not host.docker.internal
	MCP           *MCPServer
	Log           io.Writer
	NewAdapter    func(tool string) (adapter.Adapter, error)
	Preflight     func(tool, checkout, launcher string) error
	QuotaBefore   Usage
	QuotaAfter    Usage
	spentUSD      float64
	turnCounter   int
	repOffset     int
	preflightDone map[string]bool
	sharedSpend   *spendState
	// quietLimits silences the provider-limit stop line a sequential child of a parallel run would otherwise log twice (the dispatch loop
	// logs it once, when the case's result arrives).
	quietLimits bool
}

type spendState struct {
	mu   sync.Mutex
	used float64
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// Run runs every scenario of every target Reps times, with repairs, and returns the cases it finished. When the run is stopped on purpose it
// returns the cases so far and an error wrapping ErrStopped.
func (o *Options) Run(ctx context.Context) ([]eval.Case, error) {
	var cases []eval.Case
	var err error
	if o.Parallel > 0 {
		cases, err = o.runParallel(ctx)
	} else {
		cases, err = o.run(ctx)
	}
	o.finalQuota()
	return cases, err
}

// runParallel dispatches individual cases in target round-robin order. Each case
// gets its own checkout and run state, then results are assembled in target order.
func (o *Options) runParallel(ctx context.Context) ([]eval.Case, error) {
	if o.Reps < 1 || len(o.Targets) == 0 || len(o.Scenarios) == 0 || o.MCP == nil || o.NewAdapter == nil {
		return o.run(ctx)
	}
	type job struct {
		targetIndex int
		caseIndex   int
		rep         int
		scenario    eval.Scenario
	}
	type result struct {
		job    job
		cases  []eval.Case
		err    error
		spent  float64
		before Usage
	}
	queues := make([][]job, len(o.Targets))
	for i, target := range o.Targets {
		for _, scenario := range o.Scenarios {
			if len(scenario.OnlyKinds) > 0 && !contains(scenario.OnlyKinds, target.Tool) {
				continue
			}
			for rep := 0; rep < o.Reps; rep++ {
				if o.CaseFilter != nil && !o.CaseFilter[CaseKey{Target: target.Name, Scenario: scenario.ID, Rep: rep}] {
					continue
				}
				queues[i] = append(queues[i], job{targetIndex: i, caseIndex: len(queues[i]), rep: rep, scenario: scenario})
			}
		}
	}
	var jobs []job
	for round := 0; ; round++ {
		added := false
		for _, queue := range queues {
			if round < len(queue) {
				jobs = append(jobs, queue[round])
				added = true
			}
		}
		if !added {
			break
		}
	}
	if len(jobs) == 0 {
		return o.run(ctx)
	}
	results := make([][]result, len(queues))
	for i := range queues {
		results[i] = make([]result, len(queues[i]))
	}
	limit := o.Parallel
	if limit > len(jobs) {
		limit = len(jobs)
	}
	done := make(chan result, limit)
	var logMu sync.Mutex
	var quotaMu sync.Mutex
	spend := &spendState{used: o.PriorUSD}
	preflightOnce := make([]sync.Once, len(o.Targets))
	preflightErr := make([]error, len(o.Targets))
	var quota *QuotaSource
	if o.Quota != nil {
		quota = &QuotaSource{ReadFn: func(ctx context.Context) (Reading, error) {
			quotaMu.Lock()
			defer quotaMu.Unlock()
			return o.Quota.Read(ctx)
		}}
	}
	start := func(j job) {
		go func() {
			child := *o
			child.RunID = fmt.Sprintf("%s-%d-%d", o.RunID, j.targetIndex+1, j.caseIndex+1)
			child.Targets = []Target{o.Targets[j.targetIndex]}
			child.Scenarios = []eval.Scenario{j.scenario}
			child.Reps = 1
			child.CaseFilter = nil // the parent selected this job at its original repetition
			child.repOffset = j.rep
			child.Parallel = 0
			child.spentUSD = 0
			child.PriorUSD = o.PriorUSD
			child.turnCounter = 0
			child.sharedSpend = spend
			child.quietLimits = true
			child.QuotaBefore, child.QuotaAfter = nil, nil
			child.Quota = quota
			if o.Preflight != nil {
				child.Preflight = func(tool, checkout, launcher string) error {
					preflightOnce[j.targetIndex].Do(func() {
						preflightErr[j.targetIndex] = o.Preflight(tool, checkout, launcher)
					})
					return preflightErr[j.targetIndex]
				}
			}
			if o.Log != nil {
				child.Log = lockedWriter{mu: &logMu, w: o.Log}
			}
			cases, err := child.run(ctx)
			done <- result{job: j, cases: cases, err: err, spent: child.spentUSD, before: child.QuotaBefore}
		}()
	}
	stopped := make([]bool, len(o.Targets))
	// targetLimited is a target whose own case met the limit; limited maps a provider account to the reset time its limit reported, so the
	// targets that share the account stop too. Only the dispatch loop below touches them, so no lock is needed.
	targetLimited := make([]bool, len(o.Targets))
	targetResets := make([]string, len(o.Targets))
	limited := map[string]string{}
	next, active := 0, 0
	for next < len(jobs) || active > 0 {
		for active < limit && next < len(jobs) {
			j := jobs[next]
			next++
			target := o.Targets[j.targetIndex]
			// The target's own limit, then its account's: a stopped target's remaining cases are recorded as skipped, an errored target's
			// (a checkout that failed, say) stay missing as before.
			reset, limitedNow := "", false
			if targetLimited[j.targetIndex] {
				reset, limitedNow = targetResets[j.targetIndex], true
			} else if accountReset, hit := limitReached(target, limited); hit {
				reset, limitedNow = accountReset, true
			}
			if limitedNow {
				results[j.targetIndex][j.caseIndex] = result{job: j, cases: []eval.Case{skippedCase(target, j.scenario, j.rep, reset)}}
				continue
			}
			if stopped[j.targetIndex] {
				continue
			}
			start(j)
			active++
		}
		if active == 0 {
			break
		}
		r := <-done
		active--
		results[r.job.targetIndex][r.job.caseIndex] = r
		// The batch is settled through one door, so a limit its cases met is recorded even when the batch also errored: an error must not
		// swallow the limit that stops the target's account siblings. The jobs already running finish.
		parentLog := o.log()
		if o.Log != nil {
			parentLog = lockedWriter{mu: &logMu, w: o.Log}
		}
		o.settleBatch(r.job.targetIndex, r.cases, r.err, stopped, targetLimited, targetResets, limited, parentLog)
	}
	var cases []eval.Case
	var errs []error
	for i, targetResults := range results {
		for _, r := range targetResults {
			cases = append(cases, r.cases...)
			o.spentUSD += r.spent
			if o.QuotaBefore == nil && r.before != nil {
				o.QuotaBefore = r.before
			}
			if r.err != nil {
				errs = append(errs, fmt.Errorf("target %s scenario %s rep %d: %w", o.Targets[i].Name, r.job.scenario.ID, r.job.rep, r.err))
			}
		}
	}
	return cases, errors.Join(errs...)
}

// finalQuota is the reading the report's after column shows, taken on every way out of a run: after a clean run and after one that was
// stopped (the budget, the guard, an unreadable quota, a cancel). The run's own context may be cancelled by then, so it has a short one of its
// own. When the reading fails, the last successful one stands.
func (o *Options) finalQuota() {
	if o.Quota == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if usage, err := o.Quota.Fetch(ctx); err == nil {
		o.QuotaAfter = usage
	}
}

func (o *Options) run(ctx context.Context) ([]eval.Case, error) {
	if o.Reps < 1 || len(o.Targets) == 0 || len(o.Scenarios) == 0 || o.MCP == nil || o.NewAdapter == nil {
		return nil, errors.New("a run needs targets, scenarios, reps >= 1, an MCP stand-in and an adapter source")
	}
	if o.TurnTimeout == 0 {
		o.TurnTimeout = 8 * time.Minute
	}
	if o.QuotaEvery == 0 {
		o.QuotaEvery = 10
	}
	if o.StopAbovePct == 0 {
		o.StopAbovePct = 90
	}
	o.preflightDone = map[string]bool{}
	rows := map[string]protocol.LauncherRow{}
	for _, row := range o.Launchers {
		rows[row.ID] = row
	}
	if o.Quota != nil {
		reading, err := o.Quota.Read(ctx)
		if err != nil {
			return nil, fmt.Errorf("reading the quota before the run: %w", err)
		}
		usage := reading.Usage
		o.QuotaBefore, o.QuotaAfter = usage, usage
		if over := usage.OverLimitFor(o.StopAbovePct, o.targetTools(), reading.Active); over != "" {
			return nil, fmt.Errorf("%w before it started: %s", ErrStopped, over)
		}
	}
	var cases []eval.Case
	count := 0
	// limited maps a provider account to the reset time its limit reported: no further case starts on a target whose account is in it.
	limited := map[string]string{}
	for _, target := range o.Targets {
		// targetLimited is this target's own limit, met in this loop: its remaining cases are skipped even when it shares no known account.
		targetLimited, targetReset := false, ""
		if o.CaseFilter != nil {
			selected := false
			for _, scenario := range o.Scenarios {
				for rep := 0; rep < o.Reps; rep++ {
					selected = selected || o.CaseFilter[CaseKey{Target: target.Name, Scenario: scenario.ID, Rep: rep}]
				}
			}
			if !selected {
				continue
			}
		}
		row, ok := rows[target.LauncherID]
		if !ok || !row.Containerized {
			return cases, fmt.Errorf("target %s: launcher %q is not in the launchers file or is not a Docker launcher (the eval runs through the containers agents run in)", target.Name, target.LauncherID)
		}
		impl, err := o.NewAdapter(target.Tool)
		if err != nil {
			return cases, err
		}
		checkout, err := o.checkout(target)
		if err != nil {
			return cases, err
		}
		if o.Preflight != nil && !o.preflightDone[target.Name] {
			if err := o.Preflight(target.Tool, checkout, row.ResolvedCommand); err != nil {
				return cases, fmt.Errorf("target %s: %w", target.Name, err)
			}
			o.preflightDone[target.Name] = true
		}
		for _, scenario := range o.Scenarios {
			if len(scenario.OnlyKinds) > 0 && !contains(scenario.OnlyKinds, target.Tool) {
				continue
			}
			for rep := 0; rep < o.Reps; rep++ {
				if o.CaseFilter != nil && !o.CaseFilter[CaseKey{Target: target.Name, Scenario: scenario.ID, Rep: rep}] {
					continue
				}
				caseRep := rep + o.repOffset
				if targetLimited {
					cases = append(cases, skippedCase(target, scenario, caseRep, targetReset))
					continue
				}
				if reset, stopped := limitReached(target, limited); stopped {
					cases = append(cases, skippedCase(target, scenario, caseRep, reset))
					continue
				}
				if err := ctx.Err(); err != nil {
					return cases, fmt.Errorf("%w: %v", ErrStopped, err)
				}
				if o.costReached() {
					return cases, fmt.Errorf("%w: the reported cost passed the cap of $%.2f", ErrStopped, o.MaxUSD)
				}
				if o.Quota != nil && count > 0 && count%o.QuotaEvery == 0 {
					reading, err := o.Quota.Read(ctx)
					if err != nil {
						return cases, fmt.Errorf("%w: the quota cannot be read: %v", ErrStopped, err)
					}
					usage := reading.Usage
					o.QuotaAfter = usage
					if over := usage.OverLimitFor(o.StopAbovePct, o.targetTools(), reading.Active); over != "" {
						return cases, fmt.Errorf("%w: %s", ErrStopped, over)
					}
				}
				c := o.runCase(ctx, impl, target, row, checkout, scenario, caseRep)
				cases = append(cases, c)
				count++
				if reset, hit := caseProviderLimit(c); hit {
					targetLimited, targetReset = true, reset
				}
				noteProviderLimit(o.log(), o.quietLimits, target, c, limited)
				fmt.Fprintf(o.log(), "%s %s rep %d: %s\n", target.Name, scenario.ID, caseRep, summary(c))
			}
		}
	}
	return cases, nil
}

// targetTools are the /api/usages provider names of the run's targets (providers.ProviderFor, the server's own mapping): the only
// providers whose quota windows the guard looks at. A target with no provider there (neither Target.Provider nor Target.Model names a usages provider; both reach the turn spec at runcase.go:102) adds none.
func (o *Options) targetTools() map[string]bool {
	tools := map[string]bool{}
	for _, t := range o.Targets {
		if name, ok := providers.ProviderFor(t.Tool, t.Model, t.Provider); ok {
			tools[name] = true
		}
	}
	return tools
}

// providerAccount is the provider account a target draws its quota from, named the way the quota guard names it (providers.ProviderFor, the
// server's own mapping). Targets that share an account share one subscription, so a usage limit met on one stops the others too. An empty
// account is no known provider: then only the target itself is stopped.
func providerAccount(target Target) string {
	name, ok := providers.ProviderFor(target.Tool, target.Model, target.Provider)
	if !ok {
		return ""
	}
	return name
}

// limitReached says the target's provider account has met its usage limit in this run, and the reset time that account reported, if any.
func limitReached(target Target, limited map[string]string) (string, bool) {
	account := providerAccount(target)
	if account == "" {
		return "", false
	}
	reset, hit := limited[account]
	return reset, hit
}

// caseProviderLimit says a finished case ended on the provider's usage limit (a harness-class attempt the turn classifier marked,
// runcase.go) and returns the reset time the provider reported, if any.
func caseProviderLimit(c eval.Case) (string, bool) {
	if len(c.Attempts) == 0 {
		return "", false
	}
	last := c.Attempts[len(c.Attempts)-1]
	if last.Class != eval.ClassHarness || !last.ProviderLimit {
		return "", false
	}
	return last.ProviderLimitReset, true
}

// noteProviderLimit records, on the run's account map, a usage limit a finished case met, and logs the stop: no further case starts on the
// target and, when its provider account is known, on every target that shares it. The reset time is printed when the provider reported one.
// quiet silences the log line: a parallel run's child cases must not log it, the dispatch loop does.
func noteProviderLimit(w io.Writer, quiet bool, target Target, c eval.Case, limited map[string]string) {
	reset, hit := caseProviderLimit(c)
	if !hit {
		return
	}
	if account := providerAccount(target); account != "" {
		limited[account] = reset
	}
	if quiet {
		return
	}
	until := ""
	if reset != "" {
		until = " until " + reset
	}
	if account := providerAccount(target); account != "" {
		fmt.Fprintf(w, "%s: provider usage limit%s; no further case starts on target %s or any other target of account %s\n", target.Name, until, target.Name, account)
		return
	}
	fmt.Fprintf(w, "%s: provider usage limit%s; no further case starts on target %s\n", target.Name, until, target.Name)
}

// settleBatch records what a finished parallel batch reported. Every case of the batch that met the provider's usage limit stops the batch's
// target and, when its provider account is known, every target that shares it, and it is recorded before the batch's own error is settled, so
// a batch that reports an error and a limit together still stops the siblings (an error alone stops the target; its remaining jobs stay
// missing, as before). The jobs already running finish. w is the run's log, already locked by the caller.
func (o *Options) settleBatch(targetIndex int, batch []eval.Case, batchErr error, stopped, targetLimited []bool, targetResets []string, limited map[string]string, w io.Writer) {
	for _, c := range batch {
		if reset, hit := caseProviderLimit(c); hit {
			stopped[targetIndex] = true
			targetLimited[targetIndex] = true
			targetResets[targetIndex] = reset
			noteProviderLimit(w, false, o.Targets[targetIndex], c, limited)
		}
	}
	if batchErr != nil {
		stopped[targetIndex] = true
	}
}

// skippedCase records a case the run never started because its target's provider account had met its usage limit: a harness-class attempt
// whose reason names the skip, which is what puts the case in the retry list (--retry-failed, self-test's lost cases).
func skippedCase(target Target, scenario eval.Scenario, rep int, reset string) eval.Case {
	reason := "skipped: provider limit"
	if reset != "" {
		reason += " until " + reset
	}
	return eval.Case{Model: target.Name, Scenario: scenario.ID, Rep: rep, Attempts: []eval.Attempt{{Class: eval.ClassHarness, Err: reason}}}
}

// Spent is the cost the harnesses reported so far, in dollars.
func (o *Options) Spent() float64 { return o.PriorUSD + o.spentUSD }

// RetryOptions keeps the run settings while starting a fresh dispatch with the
// original run's spend charged against its cap.
func (o *Options) RetryOptions(filter map[CaseKey]bool) *Options {
	next := *o
	next.CaseFilter = filter
	next.PriorUSD = o.Spent()
	next.spentUSD = 0
	next.turnCounter = 0
	next.sharedSpend = nil
	return &next
}

func (o *Options) costReached() bool {
	if o.MaxUSD <= 0 {
		return false
	}
	if o.sharedSpend == nil {
		return o.Spent() >= o.MaxUSD
	}
	o.sharedSpend.mu.Lock()
	defer o.sharedSpend.mu.Unlock()
	return o.sharedSpend.used >= o.MaxUSD
}

func (o *Options) addCost(cost float64) {
	o.spentUSD += cost
	if o.sharedSpend != nil {
		o.sharedSpend.mu.Lock()
		o.sharedSpend.used += cost
		o.sharedSpend.mu.Unlock()
	}
}

func (o *Options) log() io.Writer {
	if o.Log == nil {
		return io.Discard
	}
	return o.Log
}

// checkout makes the target's scratch checkout, a git repository named for the run.
func (o *Options) checkout(target Target) (string, error) {
	root, err := filepath.EvalSymlinks(o.ScratchDir)
	if err != nil {
		return "", fmt.Errorf("scratch dir: %w", err)
	}
	dir := filepath.Join(root, "aimebu-eval-"+o.RunID+"-"+target.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if out, err := gitCommand(dir, "init", "-q").CombinedOutput(); err != nil {
			return "", fmt.Errorf("git init: %v: %s", err, out)
		}
	}
	if err := ensureScratchExclude(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// uuid is a random version 4 UUID, the session id Claude and Pi take for a first turn.
func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func summary(c eval.Case) string {
	out := ""
	for i, a := range c.Attempts {
		if i > 0 {
			out += " -> "
		}
		switch {
		case a.Class == eval.ClassHarness:
			out += "harness failure"
		case a.Correct:
			out += "correct"
		case a.Valid:
			out += "valid but wrong"
		default:
			out += "invalid (" + a.Class + ")"
		}
	}
	return out
}

// withIdentity puts the target's harness and model into the context's you_are and its roster entry, the way a real delivery names them.
func withIdentity(context json.RawMessage, target Target) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(context, &fields); err != nil {
		return nil, err
	}
	set := func(entry map[string]any) {
		if entry["id"] == eval.WorkerID {
			entry["harness"], entry["model"] = target.Tool, target.Model
		}
	}
	var you map[string]any
	if json.Unmarshal(fields["you_are"], &you) == nil {
		set(you)
		fields["you_are"], _ = json.Marshal(you)
	}
	var roster []map[string]any
	if json.Unmarshal(fields["team_roster"], &roster) == nil {
		for _, entry := range roster {
			set(entry)
		}
		fields["team_roster"], _ = json.Marshal(roster)
	}
	return json.Marshal(fields)
}

// heldNote is the system note a repair turn carries, in the words the server uses when it holds a reply (internal/store/answers.go): the error
// only, since the agent has its own answer in its session.
func heldNote(noteNo int, reason string) json.RawMessage {
	note := map[string]any{"note_id": fmt.Sprintf("note_01EVALHELD%04d", noteNo), "room_id": eval.TaskRoom, "from": "system",
		"message_id": fmt.Sprintf("msg_01EVALHELD%04d", noteNo), "no": noteNo, "body": "Your previous reply was held: " + reason, "why": "your reply was held"}
	out, _ := json.Marshal([]any{note})
	return out
}
