package codex

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/pricing"
)

type codexTokenUsage struct {
	Input   int64  `json:"inputTokens"`
	Output  int64  `json:"outputTokens"`
	Cached  int64  `json:"cachedInputTokens"`
	Written *int64 `json:"cacheWriteInputTokens"`
}

func (u codexTokenUsage) minus(before codexTokenUsage) codexTokenUsage {
	result := codexTokenUsage{Input: max(0, u.Input-before.Input), Output: max(0, u.Output-before.Output), Cached: max(0, u.Cached-before.Cached)}
	if u.Written != nil {
		written := *u.Written
		if before.Written != nil {
			written -= *before.Written
		}
		written = max(0, written)
		result.Written = &written
	}
	return result
}

type codexWarmTurn struct {
	id, model    string
	serverTurnID string
	warm         *codexWarmSession
	events       chan adapter.Event
	done         chan struct{}
	once         sync.Once
	mu           sync.Mutex
	next         int
	exit         adapter.ExitInfo
	err          error
	cancel       atomic.Bool
	// cancelCh is closed exactly once when the turn is asked to end (Cancel, Terminate, Kill): the session scan's
	// Finish waits on it instead of the cap while a handler is inside Emit, so a cancelled turn's end does not hang on
	// a consumer that never drains.
	cancelCh            chan struct{}
	stopOnce            sync.Once
	errorText           string
	lastOutput          atomic.Int64
	candidate, fallback []byte
	usage               codexTokenUsage
	hasUsage            bool
	usageReported       bool
	firstResumed        bool
	total               codexTokenUsage
	resumedBaseline     codexTokenUsage
	contextUsed         *int64
	contextWindow       *int64
	conv                *adapter.Conversation // the turn's conversation log, nil when it has none
	// autoCompact is the context size Codex auto-compacts at, from the person's config.toml (compaction.go) or the layered setting
	// applied on the command line for the turn; nil when it names none. autoCompactSource is "setting_<layer>" when the setting set it.
	autoCompact       *int64
	autoCompactSource string
	// scanGate is the turn's stdout scan, taken from the session (adapter.StdoutScan): emit consults it, and the
	// session's read seals it right before the exit record, so nothing queues behind that record.
	scanGate atomic.Pointer[adapter.StdoutScan]
}

// ProcessIdentity is the warm session's process, which this turn runs in. The process leads its own group (Setpgid, in the warm launch), so
// the group's id is the pid.
func (t *codexWarmTurn) ProcessIdentity() (pid, pgid int) {
	pid = t.warm.Pid()
	return pid, pid
}

func (w *codexWarmSession) Run(spec adapter.TurnSpec) (adapter.Turn, error) {
	if spec.TurnID == "" {
		return nil, fmt.Errorf("turn ID required")
	}
	input, err := turnInput(spec)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	if w.dead {
		w.mu.Unlock()
		return nil, adapter.ErrWarmGone
	}
	if w.cur != nil {
		w.mu.Unlock()
		return nil, adapter.ErrWarmBusy
	}
	if w.threadID != "" && (!spec.NativeSessionStarted || spec.NativeSessionHandle != w.threadID) {
		w.mu.Unlock()
		return nil, fmt.Errorf("Codex warm thread differs from the requested session")
	}
	t := &codexWarmTurn{id: spec.TurnID, model: spec.Agent.Model, warm: w, firstResumed: w.threadID == "" && spec.NativeSessionStarted,
		events: make(chan adapter.Event, 128), done: make(chan struct{}), cancelCh: make(chan struct{}), conv: adapter.ConversationFor(spec), autoCompact: w.autoCompactLimit()}
	if limit := compactionLimitForTurn(spec, w.compactionConfig); limit > 0 {
		t.autoCompact = &limit
		t.autoCompactSource = "setting_" + spec.Compaction.Source
	}
	t.scanGate.Store(w.scanGate.Load())
	w.cur = t
	threadID := w.threadID
	w.mu.Unlock()
	defer func() {
		if err != nil {
			w.mu.Lock()
			if w.cur == t {
				w.cur = nil
			}
			w.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if threadID == "" {
		method := "thread/start"
		params := map[string]any{"model": spec.Agent.Model, "cwd": w.cwd,
			"approvalPolicy": "never", "sandbox": "danger-full-access", "ephemeral": false}
		if spec.NativeSessionStarted {
			method = "thread/resume"
			params = map[string]any{"threadId": spec.NativeSessionHandle, "model": spec.Agent.Model,
				"cwd": w.cwd, "approvalPolicy": "never", "sandbox": "danger-full-access", "excludeTurns": true}
		}
		// A hook the launch installed outside the person's config is untrusted, and the app-server takes no bypass flag on its command
		// line: the per-thread config the probe verified (docs/adapter.md) carries the bypass instead, so the turn's hook runs at all.
		if w.guardHook {
			params["config"] = map[string]any{"bypass_hook_trust": true}
		}
		var answer struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		err = w.call(ctx, method, params, &answer)
		if err != nil {
			return nil, err
		}
		if answer.Thread.ID == "" || (spec.NativeSessionStarted && answer.Thread.ID != spec.NativeSessionHandle) {
			err = fmt.Errorf("Codex warm thread ID missing or changed")
			return nil, err
		}
		threadID = answer.Thread.ID
		w.mu.Lock()
		w.threadID = threadID
		w.mu.Unlock()
		if !spec.NativeSessionStarted {
			t.emit(adapter.Event{Kind: adapter.EventNativeSessionStarted, NativeSessionHandle: threadID})
		}
	}
	// The preference wins over the model/list default: an agent that asked for an effort gets it warm and cold alike. Without a
	// preference today's behaviour stands, the model/list default, and that is the one case where the value sent is known but decided
	// inside the session, not at the dispatch.
	effort := w.defaultEffort
	if spec.Agent.Effort != nil {
		if !adapter.EffortSupported("codex", *spec.Agent.Effort) {
			return nil, adapter.EffortRefusal("codex", *spec.Agent.Effort)
		}
		effort = *spec.Agent.Effort
	}
	var answer struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	err = w.call(ctx, "turn/start", map[string]any{"threadId": threadID,
		"input":        []map[string]any{{"type": "text", "text": string(input), "text_elements": []any{}}},
		"outputSchema": json.RawMessage(codexSchemaFor(spec)), "model": spec.Agent.Model, "cwd": w.cwd,
		"approvalPolicy": "never", "effort": effort}, &answer)
	if err != nil {
		return nil, err
	}
	if answer.Turn.ID == "" {
		err = fmt.Errorf("Codex warm turn ID missing")
		return nil, err
	}
	t.mu.Lock()
	t.serverTurnID = answer.Turn.ID
	t.mu.Unlock()
	return t, nil
}

func (t *codexWarmTurn) Events() <-chan adapter.Event { return t.events }
func (t *codexWarmTurn) LastOutput() time.Time        { return time.Unix(0, t.lastOutput.Load()) }
func (t *codexWarmTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exit, t.err
}
func (t *codexWarmTurn) Cancel() error {
	select {
	case <-t.done:
		return nil
	default:
	}
	t.cancel.Store(true)
	t.signalStop()
	if pid := t.warm.Pid(); pid > 0 {
		return adapter.SignalGroup(pid, syscall.SIGTERM, t.warm.reap.Reaped)
	}
	return nil
}
func (t *codexWarmTurn) Kill() error {
	t.signalStop()
	return t.warm.Kill()
}
func (t *codexWarmTurn) Terminate(grace time.Duration) bool {
	t.signalStop()
	return t.warm.Close(grace) == nil
}

// signalStop closes the turn's cancelCh exactly once: the turn has been asked to end, so the session scan's wait inside
// Emit is bounded by the turn's own cancel rather than the cap.
func (t *codexWarmTurn) signalStop() { t.stopOnce.Do(func() { close(t.cancelCh) }) }

// emit queues an event, unless the stdout scan has been sealed (adapter.StdoutScan.Seal): the session's read seals the
// scan right before it emits the exit record, and an emission the seal drops can never queue behind that record,
// whatever a handler the cap cut loose goes on to do. An emission the gate runs holds the scan's lock while it queues,
// so it lands wholly before the exit record or not at all.
func (t *codexWarmTurn) emit(event adapter.Event) {
	if gate := t.scanGate.Load(); gate != nil {
		gate.Emit(func() { t.enqueue(event) })
		return
	}
	t.enqueue(event)
}

// emitExit queues the exit record itself: the seal exists to guard it, so it bypasses the gate.
func (t *codexWarmTurn) emitExit(event adapter.Event) {
	t.enqueue(event)
}

// enqueue assigns the event its source id and queues it.
func (t *codexWarmTurn) enqueue(event adapter.Event) {
	t.mu.Lock()
	if event.SourceEventID == "" {
		event.SourceEventID = fmt.Sprintf("%s:%04d", t.id, t.next)
		t.next++
	}
	t.mu.Unlock()
	t.events <- event
}
func (t *codexWarmTurn) finish(exit adapter.ExitInfo, err error) {
	t.once.Do(func() {
		t.mu.Lock()
		t.exit, t.err = exit, err
		t.mu.Unlock()
		t.emitExit(adapter.Event{Kind: adapter.EventProcessExit, Exit: &exit})
		close(t.events)
		close(t.done)
	})
}

func (t *codexWarmTurn) handleNotification(method string, raw json.RawMessage) {
	var identity struct {
		TurnID string `json:"turnId"`
		Turn   struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(raw, &identity) == nil {
		id := identity.TurnID
		if id == "" {
			id = identity.Turn.ID
		}
		t.mu.Lock()
		serverID := t.serverTurnID
		t.mu.Unlock()
		if id != "" && serverID != "" && id != serverID {
			return
		}
	}
	t.lastOutput.Store(time.Now().UnixNano())
	switch method {
	case "thread/compacted":
		t.contextUsed, t.contextWindow = nil, nil
		t.emit(adapter.Event{Kind: adapter.EventCompaction, Compaction: &adapter.Compaction{}})
	case "turn/started":
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: "turn.started"})
	case "item/started", "item/completed":
		var value struct {
			Item struct {
				ID    string `json:"id"`
				Type  string `json:"type"`
				Text  string `json:"text"`
				Phase string `json:"phase"`
			} `json:"item"`
		}
		if json.Unmarshal(raw, &value) != nil {
			t.conv.Unreadable(method)
			return
		}
		transcribeItem(t.conv, method, itemOf(raw), method == "item/completed")
		if value.Item.Type == "agentMessage" {
			if method == "item/completed" && value.Item.Text != "" {
				if value.Item.Phase == "final_answer" {
					t.candidate = []byte(value.Item.Text)
				} else {
					t.fallback = []byte(value.Item.Text)
				}
			}
			return
		}
		event := adapter.Event{Kind: adapter.EventActivity, Summary: strings.ReplaceAll(method, "/", ".")}
		// The warm allowlist decides what counts as a tool (a denylist here would count app-server item kinds such as userMessage or
		// planUpdate as open tools and suspend the idle deadline for the whole turn); toolDetail only names the call.
		switch value.Item.Type {
		case "commandExecution", "mcpToolCall", "fileChange", "webSearch", "dynamicToolCall":
			entry := adapter.ToolEvent{ID: value.Item.ID, Done: method == "item/completed"}
			if !entry.Done {
				if _, name, input, ok := toolDetail(itemOf(raw)); ok {
					entry.Name, entry.Command = adapter.ToolOverview(name, adapter.ToolArgsSummary(input))
				}
			}
			event.Tools = []adapter.ToolEvent{entry}
		}
		t.emit(event)
	default:
		// A notification this adapter does not read. The streamed pieces of an item (its deltas) come whole when the item completes.
		if !strings.Contains(strings.ToLower(method), "delta") && !quietNotifications[method] {
			t.conv.Event(method)
		}
	case "thread/tokenUsage/updated":
		var value struct {
			TokenUsage struct {
				Total              codexTokenUsage `json:"total"`
				Last               codexTokenUsage `json:"last"`
				ModelContextWindow json.RawMessage `json:"modelContextWindow"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(raw, &value) != nil {
			return
		}
		w := t.warm
		w.mu.Lock()
		t.total = value.TokenUsage.Total
		if t.firstResumed {
			if !t.hasUsage {
				// The resumed thread's total includes older turns. The first
				// update's last request establishes the pre-turn baseline.
				t.resumedBaseline = t.total.minus(value.TokenUsage.Last)
			}
			t.usage = t.total.minus(t.resumedBaseline)
		} else {
			t.usage = value.TokenUsage.Total.minus(w.lastTotal)
		}
		t.hasUsage = true
		w.mu.Unlock()
		if value.TokenUsage.Last.Input > 0 {
			used := value.TokenUsage.Last.Input
			var window *int64
			if n, ok := positiveJSONInt(value.TokenUsage.ModelContextWindow); ok {
				window = &n
			}
			t.contextUsed, t.contextWindow = &used, window
		}
	case "error":
		var value struct {
			WillRetry bool            `json:"willRetry"`
			Error     json.RawMessage `json:"error"`
		}
		if json.Unmarshal(raw, &value) != nil {
			return
		}
		if !value.WillRetry {
			t.errorText = adapter.SanitizeStderr(string(value.Error))
		}
		// An error the app-server will retry, or a reconnect notice, is a warning: the turn goes on.
		transcribeNotice(t.conv, raw, value.WillRetry)
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: "error"})
	case "turn/completed":
		var value struct {
			Turn struct {
				Status string          `json:"status"`
				Error  json.RawMessage `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(raw, &value) != nil {
			return
		}
		if value.Turn.Status == "completed" {
			candidate := t.candidate
			if len(candidate) == 0 {
				candidate = t.fallback
			}
			if len(candidate) > 0 {
				t.reportUsage(false)
				t.emit(adapter.Event{Kind: adapter.EventFinalAnswer, Answer: candidate})
				w := t.warm
				w.mu.Lock()
				if w.cur == t {
					w.cur = nil
					if t.hasUsage {
						w.lastTotal = t.total
					}
				}
				w.mu.Unlock()
				t.finish(adapter.ExitInfo{TerminalEvent: true, ExitCode: 0}, nil)
				return
			}
		}
		t.errorText = adapter.SanitizeStderr(string(value.Turn.Error))
		if len(value.Turn.Error) > 0 && string(value.Turn.Error) != "null" {
			transcribeFailure(t.conv, value.Turn.Error)
		}
		if t.errorText == "" || t.errorText == "null" {
			t.errorText = "Codex app-server turn ended without a final answer"
		}
		t.reportUsage(true)
		w := t.warm
		w.mu.Lock()
		if w.cur == t && t.hasUsage {
			w.lastTotal = t.total
		}
		w.mu.Unlock()
		if value.Turn.Status == "interrupted" {
			t.cancel.Store(true)
		}
		_ = t.warm.stdin.Close()
		time.AfterFunc(2*time.Second, t.warm.killGroup)
	}
}

func (t *codexWarmTurn) reportUsage(partial bool) {
	if t.usageReported || !t.hasUsage {
		return
	}
	t.usageReported = true
	input, output, cached, written := t.usage.Input, t.usage.Output, t.usage.Cached, t.usage.Written
	writeCount := int64(0)
	if written != nil {
		writeCount = *written
	}
	fresh := max(0, input-cached-writeCount)
	usage := &adapter.Usage{TokensIn: &fresh, TokensOut: &output, TokensCacheRead: &cached, TokensCacheWrite: written, Partial: partial}
	if t.contextUsed != nil {
		used := *t.contextUsed
		usage.ContextUsed = &used
	}
	if t.contextWindow != nil {
		window := *t.contextWindow
		usage.ContextWindow = &window
	}
	// The warm turn's delta is priced at the base rates too: which request crossed the model's long-prompt threshold is as
	// unknown here as it is on the cold path (the warm deltas and the cold totals must price one session the same way, or the
	// store subtracts long-tier deltas from a base-rate cumulative total and the session's totals fall below its own sum).
	if cost := pricing.EstimateAtBaseRate(t.model, &fresh, &output, &cached, written); cost != nil {
		usage.CostEstimate, usage.CostSource = cost, "estimated"
	}
	// The person's config.toml names the context Codex auto-compacts at (compaction.go); the card divides the bar by it.
	usage.CompactionThreshold = t.autoCompact
	usage.CompactionThresholdSource = t.autoCompactSource
	t.emit(adapter.Event{Kind: adapter.EventUsage, Usage: usage})
}
