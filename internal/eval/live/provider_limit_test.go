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
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The failure wording the store accepts for a provider usage limit on a Pi or OpenCode turn (internal/store, provider_limit.go), with the
// reset time the provider reports.
const limitEvent = "OpenCode error: APIError (HTTP 429): you have reached your weekly usage limit; resets 2026-12-06T02:00:00Z"

const limitReset = "2026-12-06T02:00:00.000000000Z"

// limitOptions is three targets on two launchers: two harnesses whose model draws from the ollama-cloud account (the run's siblings), and
// one Claude target on its own account.
func limitOptions(t *testing.T, st *stub) *Options {
	t.Helper()
	o := newOptions(t, st, "s01-plain-reply")
	o.Targets = []Target{
		{Name: "glm-opencode", Tool: "opencode", LauncherID: "lch_oc", Model: "ollama-cloud/gemma4:31b"},
		{Name: "glm-pi", Tool: "pi", LauncherID: "lch_pi", Model: "ollama-cloud/gemma4:31b"},
		{Name: "claude-x", Tool: "claude", LauncherID: "lch_1", Model: "claude-x"},
	}
	o.Launchers = append(o.Launchers,
		protocol.LauncherRow{LauncherDefinition: protocol.LauncherDefinition{ID: "lch_oc", Tool: "opencode", Containerized: true}, ResolvedCommand: "/bin/opencode-docker", Available: true},
		protocol.LauncherRow{LauncherDefinition: protocol.LauncherDefinition{ID: "lch_pi", Tool: "pi", Containerized: true}, ResolvedCommand: "/bin/pi-docker", Available: true})
	return o
}

// limitStub answers every Claude turn correctly and fails every other turn with the provider's usage-limit error, which the adapter keeps in
// its exit evidence (OpenCode reports a failure as an event on stdout, opencode_standin_test.go).
func limitStub() *stub {
	good := `{"messages":[{"room":"` + eval.TaskRoom + `","body":"It scores answers.","reply_to":"7001"}]}`
	return &stub{
		reply: func(spec adapter.TurnSpec, _ int) []adapter.Event {
			if spec.Agent.Tool == "claude" {
				return []adapter.Event{answerEvent(good)}
			}
			return nil
		},
		exit: func(int) adapter.ExitInfo { return adapter.ExitInfo{ExitCode: 1, ErrorEvent: limitEvent} },
	}
}

// specsPerTool counts the turns the stub started, per harness: a stopped target starts no further turns.
func specsPerTool(st *stub) map[string]int {
	counts := map[string]int{}
	for _, spec := range st.specs {
		counts[spec.Agent.Tool]++
	}
	return counts
}

func TestProviderLimitStopsTargetAndAccountSiblingsInParallel(t *testing.T) {
	st := limitStub()
	o := limitOptions(t, st)
	// Two at a time: the first case of each limited target is already running when the first result arrives, the rest are not.
	o.Reps, o.Parallel = 2, 2
	var log bytes.Buffer
	o.Log = &log
	cases, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[CaseKey]eval.Case{}
	for _, c := range cases {
		byKey[CaseKey{Target: c.Model, Scenario: c.Scenario, Rep: c.Rep}] = c
	}
	// Every selected case is recorded: the first case of each limited target failed on the limit, its second is the skipped record.
	if len(cases) != 6 {
		t.Fatalf("cases %+v", cases)
	}
	for _, name := range []string{"glm-opencode", "glm-pi"} {
		failed := byKey[CaseKey{Target: name, Scenario: "s01-plain-reply", Rep: 0}]
		skipped := byKey[CaseKey{Target: name, Scenario: "s01-plain-reply", Rep: 1}]
		if len(failed.Attempts) != 1 || failed.Attempts[0].Class != eval.ClassHarness || !failed.Attempts[0].ProviderLimit || failed.Attempts[0].ProviderLimitReset != limitReset {
			t.Fatalf("%s first case: %+v", name, failed)
		}
		if len(skipped.Attempts) != 1 || skipped.Attempts[0].Class != eval.ClassHarness || skipped.Attempts[0].ProviderLimit || skipped.Attempts[0].Err != "skipped: provider limit until "+limitReset {
			t.Fatalf("%s skipped case: %+v", name, skipped)
		}
	}
	for _, c := range cases {
		if c.Model == "claude-x" && (!c.Attempts[0].Correct || c.Attempts[0].ProviderLimit) {
			t.Fatalf("the other target did not complete: %+v", c)
		}
	}
	// Each limited target started one turn (its cases already running finish, the rest are skipped); Claude ran both of its cases.
	counts := specsPerTool(st)
	if counts["opencode"] != 1 || counts["pi"] != 1 || counts["claude"] != 2 {
		t.Fatalf("turns per tool: %v", counts)
	}
	if !strings.Contains(log.String(), "provider usage limit until "+limitReset) || !strings.Contains(log.String(), "account ollama-cloud") {
		t.Fatalf("the stop is not logged with the reset time: %q", log.String())
	}
}

func TestProviderLimitStopsTheAccountInSequenceToo(t *testing.T) {
	st := limitStub()
	o := limitOptions(t, st)
	o.Reps = 2
	// Parallel 0 runs the targets one after another, so the sibling never starts at all.
	cases, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("cases %+v", cases)
	}
	skipped := 0
	for _, c := range cases {
		if len(c.Attempts) == 1 && strings.HasPrefix(c.Attempts[0].Err, "skipped: provider limit") {
			skipped++
		}
	}
	if skipped != 3 { // opencode's second case, and both of pi's
		t.Fatalf("skipped records: %d in %+v", skipped, cases)
	}
	counts := specsPerTool(st)
	if counts["opencode"] != 1 || counts["pi"] != 0 || counts["claude"] != 2 {
		t.Fatalf("turns per tool: %v", counts)
	}
}

func TestProviderLimitIgnoresAPlainRateLimit(t *testing.T) {
	st := limitStub()
	st.exit = func(int) adapter.ExitInfo {
		// A bare rate limit is transient, not a cap: the store's classifier refuses it, so the run goes on.
		return adapter.ExitInfo{ExitCode: 1, ErrorEvent: "OpenCode error: APIError (HTTP 429): rate limit reached, slow down"}
	}
	o := limitOptions(t, st)
	o.Reps, o.Parallel = 2, 4
	cases, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("cases %+v", cases)
	}
	for _, c := range cases {
		if c.Model == "claude-x" {
			continue
		}
		if len(c.Attempts) != 1 || c.Attempts[0].Class != eval.ClassHarness || c.Attempts[0].ProviderLimit {
			t.Fatalf("an ordinary harness failure must not be a limit: %+v", c)
		}
		if strings.Contains(c.Attempts[0].Err, "skipped: provider limit") {
			t.Fatalf("nothing is skipped: %+v", c)
		}
	}
	if counts := specsPerTool(st); counts["opencode"] != 2 || counts["pi"] != 2 || counts["claude"] != 2 {
		t.Fatalf("every case must run: %v", counts)
	}
}

func TestProviderLimitOfAnUnknownAccountStopsOnlyItsTarget(t *testing.T) {
	st := limitStub()
	// Only the my-provider model meets the limit; the other target answers correctly.
	st.reply = func(spec adapter.TurnSpec, _ int) []adapter.Event {
		if spec.Agent.Model == "my-provider/glm-5.3-flash" {
			return nil
		}
		return []adapter.Event{answerEvent(`{"messages":[{"room":"` + eval.TaskRoom + `","body":"It scores answers.","reply_to":"7001"}]}`)}
	}
	o := limitOptions(t, st)
	o.Reps, o.Parallel = 2, 2
	// my-provider is no usages provider, so the targets share no known account: only the one that met the limit stops, the other OpenCode
	// and Pi targets run on.
	o.Targets[0].Model = "my-provider/glm-5.3-flash"
	o.Targets[1].Model = "other-provider/glm-5.3-flash"
	o.Targets[1].Name = "other-pi"
	cases, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("cases %+v", cases)
	}
	byKey := map[CaseKey]eval.Case{}
	for _, c := range cases {
		byKey[CaseKey{Target: c.Model, Scenario: c.Scenario, Rep: c.Rep}] = c
	}
	if got := byKey[CaseKey{Target: "glm-opencode", Scenario: "s01-plain-reply", Rep: 1}]; len(got.Attempts) != 1 || got.Attempts[0].Err != "skipped: provider limit until "+limitReset {
		t.Fatalf("the failing target's remaining case: %+v", got)
	}
	for _, name := range []string{"other-pi", "claude-x"} {
		for rep := 0; rep < 2; rep++ {
			if c := byKey[CaseKey{Target: name, Scenario: "s01-plain-reply", Rep: rep}]; len(c.Attempts) != 1 || c.Attempts[0].Class == eval.ClassHarness {
				t.Fatalf("the sibling of no known account must run: %s rep %d: %+v", name, rep, c)
			}
		}
	}
	if counts := specsPerTool(st); counts["opencode"] != 1 || counts["pi"] != 2 || counts["claude"] != 2 {
		t.Fatalf("turns per tool: %v", counts)
	}
}

// The exported classifier is the store's own, not a copy: a known piece of provider evidence classifies the same through both doors.
func TestProviderLimitEvidenceIsTheStores(t *testing.T) {
	now := time.Date(2026, 12, 5, 22, 0, 0, 0, time.UTC)
	reset, limited := store.ProviderLimitEvidence("pi", "", "Pi provider error: usage limit reached, try again in 3 hours", now)
	if !limited || reset != "2026-12-06T01:00:00.000000000Z" {
		t.Fatalf("reset=%q limited=%t", reset, limited)
	}
	if _, limited := store.ProviderLimitEvidence("opencode", "", "OpenCode error: APIError (HTTP 429): rate limit reached, slow down", now); limited {
		t.Fatal("a plain rate limit is not a provider limit")
	}
}

// A parallel batch that reports an error and a case that met the provider's usage limit together still stops the target and its account
// siblings: the batch's error must not swallow the limit. This is the mixed batch the owner's run hit (harness errors and 429s in the same
// parallel batches); the limits are settled before the batch's error, so the target's remaining jobs become retryable skips, not holes.
func TestSettleBatchRecordsTheLimitOfAnErroredBatch(t *testing.T) {
	o := limitOptions(t, limitStub())
	limited := map[string]string{}
	stopped := make([]bool, len(o.Targets))
	targetLimited := make([]bool, len(o.Targets))
	targetResets := make([]string, len(o.Targets))
	var log bytes.Buffer
	limitCase := eval.Case{Model: "glm-opencode", Scenario: "s01-plain-reply", Rep: 0,
		Attempts: []eval.Attempt{{Class: eval.ClassHarness, Err: "no final answer: exit 1, error_event=" + limitEvent, ProviderLimit: true, ProviderLimitReset: limitReset}}}
	o.settleBatch(0, []eval.Case{limitCase}, errors.New("the quota cannot be read: boom"), stopped, targetLimited, targetResets, limited, &log)
	if !stopped[0] || !targetLimited[0] || targetResets[0] != limitReset {
		t.Fatalf("the limit did not stop its target: stopped=%t limited=%t reset=%q", stopped[0], targetLimited[0], targetResets[0])
	}
	if limited["ollama-cloud"] != limitReset {
		t.Fatalf("the account was not limited: %v", limited)
	}
	if reset, hit := limitReached(o.Targets[1], limited); !hit || reset != limitReset {
		t.Fatalf("the account sibling is not stopped: reset=%q hit=%t", reset, hit)
	}
	if !strings.Contains(log.String(), "provider usage limit until "+limitReset) {
		t.Fatalf("the stop is not logged: %q", log.String())
	}
	// An error alone still stops its target, and a batch with neither a limit nor an error records nothing new.
	o.settleBatch(2, nil, errors.New("boom"), stopped, targetLimited, targetResets, limited, &log)
	if !stopped[2] {
		t.Fatal("an errored batch must stop its target")
	}
	if len(limited) != 1 {
		t.Fatalf("a batch without a limit records no account: %v", limited)
	}
}
