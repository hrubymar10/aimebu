package adapter

import (
	"context"
	"errors"
	"io"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

type Mode string

const (
	ModeNormal     Mode = "normal"
	ModeCorrection Mode = "correction"
	ModeDiagnostic Mode = "diagnostic"
)

type AgentSpec struct {
	ID         string `json:"id"`
	Tool       string `json:"tool"`
	Variant    string `json:"variant"`
	LauncherID string `json:"launcher_id,omitempty"`
	Model      string `json:"model"`
	Provider   string `json:"provider"`
	// RoleKey is the agent's current role key, carried so role-aware prompts and schemas follow a role change.
	RoleKey string `json:"role_key,omitempty"`
	// Effort is the agent's reasoning effort preference, carried so the launch
	// passes it to the harness (and records the turn's selection from it). nil
	// keeps the harness's own default behaviour. It is part of the warm
	// fingerprint through the arguments it adds, so a changed preference ends
	// the warm process rather than silently switching its level.
	Effort *string `json:"effort,omitempty"`
	// CommandGuardPatterns is the agent's project's command guard (internal/commandguard): anchored globs over the whole bash command the
	// harness must refuse and send through the aimebu run_command tool instead. The store sets it on normal turns only, so a correction or
	// diagnostic turn never carries it; empty means the project ships no pattern, and only the Pi turn's default bash timeout applies. It is
	// part of the warm fingerprint through the arguments and files it produces, so a changed setting reaches the next turn of a warm process.
	CommandGuardPatterns []string `json:"command_guard_patterns,omitempty"`
}

// CustomProvider is an OpenAI-compatible endpoint an OpenCode turn runs its model on. aimebu stores only the provider's id: the endpoint,
// its key variable and the token limits come from the machine's own OpenCode config, read live at the start of every turn (the supervisor
// fills this from that file), so the config stays the source of truth. KeyEnv is the NAME of the environment variable the key is read from
// on the machine that runs the turn; no key value is ever part of it. Models are the provider's models, each with the limits the config
// declares for it (0: the config declares none, and the fallback compaction point applies).
type CustomProvider struct {
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	NPM           string                `json:"npm"`
	BaseURL       string                `json:"base_url"`
	KeyEnv        string                `json:"key_env,omitempty"`
	ContextTokens int                   `json:"context_tokens,omitempty"`
	OutputTokens  int                   `json:"output_tokens,omitempty"`
	Models        []CustomProviderModel `json:"models"`
}

// CustomProviderModel is one model of a CustomProvider: its id at the endpoint, the label the config gives it and the token limits the
// config declares for it. A limit pair of 0s means the config declares none for this model.
type CustomProviderModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextTokens int    `json:"context_tokens,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
}

// TurnSpec is the complete, immutable input to one process-per-wake turn.
// NotesJSON and ContextJSON are wire-shaped JSON; the adapter must not decide
// room access or validate the final answer's target rooms.
// IsDispatcherRole reports whether the role key is the dispatcher role.
func IsDispatcherRole(roleKey string) bool { return answer.IsDispatcherRole(roleKey) }

type TurnSpec struct {
	TurnID               string
	Compaction           *CompactionSetting
	Agent                AgentSpec
	NativeSessionHandle  string
	NativeSessionStarted bool
	// NativeSessionCWD, when set, is the canonical working directory (symlinks resolved, path cleaned) the session was first started in
	// (the deliver's native_session_cwd): an adapter that resumes a native session compares it with the turn's checkout and may start
	// fresh instead. Empty — an older server, or a session from before the column — resumes as before.
	NativeSessionCWD string
	// ForkSession resumes NativeSessionHandle as a copy (Claude's --fork-session): the harness saves it under a new id, which the turn
	// reports in its native_session_started event.
	ForkSession bool
	// KeepAlive marks a turn that is not work: it keeps the harness's prompt cache warm and nothing else. The adapter asks the model to answer with
	// no messages, and the supervisor throws the answer away; no turn exists for it on the server. Never journaled. Only an adapter that is a
	// KeepAliver runs one.
	KeepAlive bool `json:"-"`
	// IsolateUserMCP keeps the person's own MCP servers and connectors out of a turn: it gets the aimebu toolbox and nothing else. Only the eval
	// runner sets it (docs/eval.md), so a model is measured on the prompt and not on whatever the machine it runs on has configured.
	IsolateUserMCP bool `json:"-"`
	CheckoutPath   string
	// LaunchPath, when set, is the folder the harness is started in instead of CheckoutPath: another spelling of the same directory, which a
	// Claude Code session was saved under. The supervisor sets it only after checking it resolves to CheckoutPath.
	LaunchPath string
	Mode       Mode
	// AgentIsLead says the turn's agent holds the lead capability (its role row's cap_is_lead), which the store knows and the
	// dispatch carries; the checkout guard exempts a lead, whose fast-forwards of master in the main checkout are its work.
	AgentIsLead bool
	// AgentIsReviewer says the turn's agent's role is the reviewer role or extends it; the checkout guard then refuses its ref moves in every
	// checkout but its own. A turn that does not say falls back to the role key in the context (IsReviewerRole).
	AgentIsReviewer bool
	// AgentOwnWorktree says the turn's agent's checkout is its own agent-worktree folder (the deliver's
	// agent_checkout_is_own_worktree): the guard's environment names it true, so the guard can tell a reviewer in a worktree of
	// its own from one that shares a checkout. A pointer, like the wire field: a newer server always names it (false included),
	// an older server names nothing, and an absent field leaves the guard's variable unset (its permissive fallback stands).
	AgentOwnWorktree *bool
	// ToolCatalogRev is the revision of the toolbox's tool catalogue the server serves for this turn (agenttools.CatalogRevision); empty from an
	// older server. The supervisor compares it with the one a warm process was started under: a harness lists its tools once, at launch.
	ToolCatalogRev string
	// JoinedRoomWorktrees are the ready worktree paths, on the agent's machine, of the rooms the agent belongs to now
	// (Delivery.JoinedRoomWorktrees): the OpenCode adapter allows external_directory under each of them.
	JoinedRoomWorktrees []string
	// MainCheckoutPath is the project's main checkout folder on the agent's machine (Delivery.MainCheckoutPath): the OpenCode
	// adapter never allows it for a non-lead.
	MainCheckoutPath      string
	NotesJSON             json.RawMessage
	ContextJSON           json.RawMessage
	AllowedTools          []string
	LauncherPath          string
	LauncherArgs          []string
	LauncherEnvRefs       map[string]string
	LauncherContainerized bool
	// LauncherSharesClaudeHome says the Docker launcher runs Claude in the host's Claude home (its claude_home_shared feature), so the
	// host's own config dir is the one the container uses. LauncherPathMaps are the launcher's host-to-container path prefixes.
	LauncherSharesClaudeHome bool
	LauncherPathMaps         []LauncherPathMap
	// LauncherReadableRoots are a containerized launcher's visible roots and path-map hosts as host paths, both as configured and
	// resolved through symlinks, deduplicated in order. A native turn has none: its checkout is the only adapter-visible root.
	LauncherReadableRoots []string
	// LauncherReportsContainer says the Docker launcher has turn_activity: asked to, it prints the ID of the container it starts the harness
	// in before it does. A warm process is then started with that request, and its session is an adapter.ContainerSession that knows the ID.
	LauncherReportsContainer bool
	// LauncherReportsSessionEnd says the launcher advertises session_end_report.
	// A matching stderr record or an ended probe confirms this warm session's end.
	LauncherReportsSessionEnd bool `json:"-"`
	// HarnessVersion is the version the supervisor last probed for the turn's harness (its launcher's, for a launcher), as the CLI printed it;
	// empty when it is not known. An adapter that keeps a table of what each version supports (Claude) passes only what this one does.
	HarnessVersion string `json:",omitempty"`
	// LauncherCodexHome is the running Docker container's CODEX_HOME, reported
	// by the cached launcher feature probe. Empty means warm Codex is unsafe.
	LauncherCodexHome   string
	VisibleCheckoutPath string
	AgentServerURL      string
	// Providers are the custom providers the turn's model needs (OpenCode only): the one provider its model id names, or none.
	Providers []CustomProvider
	// CompactSession asks the supervisor to run the adapter's explicit Compact operation on the agent's native session before the turn
	// starts (docs/contract.md, the deliver field compact_session): the store marks a continuation turn this way after the provider
	// refused the previous turn with 429 uncached_tokens_limit. Journaled with the spec, so a replayed turn compacts again; a compact
	// that fails starts the turn anyway.
	CompactSession bool `json:"compact_session,omitempty"`
	// AgentTools is how the turn reaches the bus: the agent's own key, never anyone else's. It is process-only like the capabilities below: it
	// is never journaled and no file holds it; an adapter hands the key to the harness through the harness's environment.
	AgentTools *AgentToolsAccess `json:"-"`
	// These are process-only capabilities for Pi Docker. They must never enter
	// the supervisor journal or its persisted turn spec.
	AttachmentBaseURL string `json:"-"`
	AttachmentBearer  string `json:"-"`
	// StderrSink, when set, receives everything the harness writes to stderr, as it is written (the per-agent output log). It is
	// supervisor-owned and process-only like the capabilities above: it is never journaled, and the adapter tees into it beside the tail
	// it keeps as exit evidence. A sink that fails changes nothing for the turn.
	StderrSink io.Writer `json:"-"`
	// ConversationSink, when set, receives the turn's conversation as the adapter parses it from the harness's event stream: the model's
	// text, each tool call with its input and each tool result (the per-agent conversation log). Supervisor-owned and process-only like
	// StderrSink, and never journaled. Adapters write to it through ConversationFor, which masks secrets and bounds each record.
	ConversationSink ConversationSink `json:"-"`
	// OnBackgroundResult, when set, is called (without blocking) when a live process answers, between turns, a query its harness ran on its own
	// because a background job of the agent's ended (Claude Code's `task-notification`): that answer belongs to no turn, so the supervisor has
	// the server give the agent a real turn. Supervisor-owned and process-only like StderrSink; only a warm adapter that can tell calls it.
	OnBackgroundResult func() `json:"-"`
}

// AgentToolsAccess is what a turn needs to reach the bus as one agent. The supervisor builds it per turn from the key it holds in memory.
type AgentToolsAccess struct {
	AgentID   string
	ServerURL string
	Key       string // the agent's own aak_ key
	// Command is the aimebu executable that runs the stdio bridge (`aimebu agent-tools`).
	Command string
	// Env is the rest of the bridge's environment (the telemetry variables, the insecure-TLS escape hatch); never the key.
	Env map[string]string
}

type EventKind string

const (
	EventActivity             EventKind = "activity"
	EventUsage                EventKind = "usage"
	EventCompaction           EventKind = "compaction"
	EventFinalAnswer          EventKind = "final_answer"
	EventProcessExit          EventKind = "process_exit"
	EventNativeSessionStarted EventKind = "native_session_started"
)

type Usage struct {
	// TokensIn is uncached input only. Prompt-cache reads and writes are separate
	// categories; total input is their sum with TokensIn when reported.
	TokensIn      *int64 `json:"tokens_in,omitempty"`
	TokensOut     *int64 `json:"tokens_out,omitempty"`
	ContextUsed   *int64 `json:"context_used,omitempty"`
	ContextWindow *int64 `json:"context_window,omitempty"`
	// CompactionThreshold is the context size the harness compacts at, read from the harness's own configuration when it names
	// one (nil when it does not, or the launch's config cannot be read): the context window is not the threshold, and a harness
	// that compacts well below its window (Claude Code, Codex) would otherwise be shown far from its next compaction.
	CompactionThreshold       *int64   `json:"compaction_threshold,omitempty"`
	CompactionThresholdSource string   `json:"compaction_threshold_source,omitempty"`
	CostEstimate              *float64 `json:"cost_estimate,omitempty"`
	// CostSource is "estimated" when the price list, rather than the harness,
	// supplied CostEstimate. An empty value means a harness-reported cost.
	CostSource string `json:"cost_source,omitempty"`
	// TokensCacheRead and TokensCacheWrite are the tokens served from and written to the prompt cache, where the harness reports them.
	TokensCacheRead  *int64 `json:"tokens_cache_read,omitempty"`
	TokensCacheWrite *int64 `json:"tokens_cache_write,omitempty"`
	// Model is the model the harness says it used, when it says; empty means the agent's configured model.
	Model string `json:"model,omitempty"`
	// CostCumulative says CostEstimate is the harness session's total so far (Claude reports it so, and a resumed session carries the
	// earlier spend), not this turn's: the store turns it into the turn's own cost by subtracting the session's previous total.
	CostCumulative bool `json:"cost_cumulative,omitempty"`
	// TokensCumulative says the token figures are the harness session's running totals (a cold resumed Codex turn reports the
	// thread's totals), not this turn's own: the store turns them into the turn's own usage by subtracting the session's previous
	// totals, and a session whose earlier totals the store never measured records none.
	TokensCumulative bool `json:"tokens_cumulative,omitempty"`
	// Partial marks what a turn spent before it ended without a final report (killed, crashed, cancelled): what was seen, not a total.
	Partial bool `json:"partial,omitempty"`
	// Background marks the spend of a result that is not the turn's answer (the Claude CLI's own query about a background task, which can
	// come before the CLI has read the turn's input). Its spend is recorded like any usage, but it proves nothing about the turn's input,
	// so it does not confirm the turn's context delivery.
	Background bool `json:"background,omitempty"`
}

type Compaction struct {
	PreTokens  int64 `json:"pre_tokens"`
	PostTokens int64 `json:"post_tokens"`
}

// Compactor is implemented by adapters that can compact an existing native session explicitly.
type Compactor interface {
	Compact(context.Context, TurnSpec) (Compaction, error)
}

// SupportsExplicitCompaction is the server-side capability gate for manual
// requests, per harness variant. OpenCode summarizes its native session from
// the host; the Docker variant runs the same requests through one driver in
// the agent's container, via the launcher's command mode (docs/adapter.md,
// "OpenCode in Docker"). Add a tool here when its adapter implements
// Compactor.
func SupportsExplicitCompaction(tool, variant string) bool {
	switch tool {
	case "pi", "claude":
		return true
	case "codex":
		return variant == "native" || variant == "docker"
	case "opencode":
		return variant == "native" || variant == "docker"
	}
	return false
}

// ExitInfo is execution evidence, not answer settlement. ExitCode 0 does not
// imply a terminal event or a committed final answer.
type ExitInfo struct {
	ExitCode      int    `json:"exit_code"`
	TerminalEvent bool   `json:"terminal_event"`
	CancelIntent  bool   `json:"cancel_intent"`
	StderrTail    string `json:"stderr_tail,omitempty"`
	ErrorEvent    string `json:"error_event,omitempty"`
	// ErrorSummary is what the harness said was wrong, as one readable sentence (Claude Code's result text of an is_error result), where
	// ErrorEvent is the raw event it came from. DefiniteFailure says the turn failed before it did anything: an explicit error result
	// with no tool run and no output, such as a failed sign-in. Nothing was done, so Retry is safe and a diagnostic or Resume has nothing
	// to find. Both are empty for a harness that does not say.
	ErrorSummary    string `json:"error_summary,omitempty"`
	DefiniteFailure bool   `json:"definite_failure,omitempty"`
	// StartFailure identifies a harness that never launched, which gives recovery a specific action and explanation.
	StartFailure bool `json:"start_failure,omitempty"`
	// ProcessAlive says the turn ended and its process did not: a warm process that was kept idle for the next turn. The exit then is the turn's end
	// (a "turn finished"), not the process's; the process's own end is reported when it happens.
	ProcessAlive bool `json:"process_alive,omitempty"`
	// LimitStall marks an exit the supervisor's own turn-limit watchdog caused (the idle deadline or the wall-clock cap), not a
	// harness failure or an owner cancel. The server then continues the turn once on its own instead of asking a person.
	LimitStall bool `json:"limit_stall,omitempty"`
	// Interrupted marks an exit whose harness process ended without an answer by a signal, a non-zero status, or silently (it was killed,
	// the session restarted, the container stopped) and said nothing about why: the turn was cut off, not answered badly. Set by the
	// supervisor, never guessed from evidence text; the server continues the turn once on its own.
	Interrupted bool `json:"interrupted,omitempty"`
	// ResourceExhausted is set by aimebu-supervisor from the harness's own launch or exit error, never from a tool's output.
	// ResourceNeverStarted means the harness process could not be launched (exec or spawn failed), so no harness code ran.
	ResourceExhausted    bool `json:"resource_exhausted,omitempty"`
	ResourceNeverStarted bool `json:"resource_never_started,omitempty"`
	// SessionRecreated says the harness continued with a new session after losing the native session it was asked to resume.
	SessionRecreated bool `json:"session_recreated,omitempty"`
	// WorkTree describes the turn's checkout when the turn-limit watchdog killed it ("tip ab31772 <subject>, tree clean", or "N dirty
	// files"), so the automatic continuation and the room's event say at once whether the killed turn had committed its work. Set by the
	// supervisor on a LimitStall exit; "" when the folder is not a git checkout or git did not answer.
	WorkTree string `json:"work_tree,omitempty"`
}

// ToolEvent marks a tool execution (shell command, MCP call, ...) beginning
// or ending inside a turn. The supervisor uses it to tell a silent but busy
// harness from a hung one, and to say what is in flight when a tool stays open
// too long; ID pairs a start with its end when the harness provides one. Name
// and Command describe the call on its start event: Name is the harness's tool
// name, and Command is the shell command line or, for another tool, a short
// summary of its arguments. Both are already truncated and redacted, so a
// report can carry them without leaking a credential.
type ToolEvent struct {
	ID      string `json:"id,omitempty"`
	Done    bool   `json:"done,omitempty"`
	Name    string `json:"name,omitempty"`
	Command string `json:"command,omitempty"`
}

type Event struct {
	Kind          EventKind   `json:"kind"`
	SourceEventID string      `json:"source_event_id"`
	Summary       string      `json:"summary,omitempty"`
	Usage         *Usage      `json:"usage,omitempty"`
	Compaction    *Compaction `json:"compaction,omitempty"`
	// Answer is the raw candidate from the tool's dedicated final-answer event.
	// Malformed JSON stays raw for the server's correction/held path.
	Answer              json.RawMessage `json:"answer,omitempty"`
	Exit                *ExitInfo       `json:"exit,omitempty"`
	NativeSessionHandle string          `json:"native_session_handle,omitempty"`
	// NativeSessionCWD, on a native_session_started event, is the canonical working directory the harness ran in at that turn; it rides
	// the journal payload and the replayed frame so the server can record it beside the handle.
	NativeSessionCWD string `json:"native_session_cwd,omitempty"`
	// NativeSessionRecreated, on a native_session_started event, says the harness recreated the session it was delivered (the stored
	// session directory was gone): the server records the fresh handle and directory in place of the lost ones instead of refusing the
	// differing handle. Only the adapter that decided the fresh start sets it.
	NativeSessionRecreated bool        `json:"native_session_recreated,omitempty"`
	Tools                  []ToolEvent `json:"tools,omitempty"`
	// Detail is diagnostic text about the event (what a harness's result said, output that came between two turns), redacted. It is kept
	// in the supervisor journal with the event and is not part of the frame sent to the server.
	Detail string `json:"detail,omitempty"`
}

type Turn interface {
	Events() <-chan Event
	Cancel() error
	Wait() (ExitInfo, error)
}

// ProcessIdentified is a turn whose harness process the supervisor can journal, so a later supervisor can tell that process from a later
// one that reuses its pid. The pid is the process the adapter started (for a containerized harness, its launcher) and the group is its
// own: every adapter starts its process with Setpgid, so the process leads its group and the group's id is the pid. A turn with no
// process (none yet, none at all) reports 0.
type ProcessIdentified interface {
	Turn
	ProcessIdentity() (pid, pgid int)
}

type Environment struct {
	Variant   string `json:"variant"`
	OS        string `json:"os"`
	Container bool   `json:"container"`
}

type Capabilities struct {
	SchemaFlag       bool `json:"schema_flag"`
	NoActionMode     bool `json:"no_action_mode"`
	ReadonlyVerified bool `json:"readonly_verified"`
	CompactionEvents bool `json:"compaction_events"`
	ContextWindow    bool `json:"context_window"`
	Cost             bool `json:"cost"`
	CancelConfirmed  bool `json:"cancel_confirmed"`
}

// KeepAliver is implemented by an adapter that can run a keep-alive turn (TurnSpec.KeepAlive): the same process arguments as a real turn (so the same
// cached prefix), and a user turn that only asks the model to reply with nothing.
type KeepAliver interface {
	KeepAliveTool() string
}

type Adapter interface {
	Start(context.Context, TurnSpec) (Turn, error)
	Catalog() []CatalogEntry
	Capabilities(version string, environment Environment) Capabilities
}

type CatalogEntry struct {
	Tool        string
	Version     string
	Environment Environment
}

var ErrNoScript = errors.New("no fake adapter script for turn")
var ErrTurnAlreadyStarted = errors.New("fake adapter turn already started")

// LauncherPathMap is one prefix a launcher's process sees at another path: Host is the canonical path on the supervisor, Visible the path
// inside the launcher's process.
type LauncherPathMap struct{ Host, Visible string }

// SilentExitMarker starts an ExitInfo.ErrorEvent that is not a failure the harness reported but our own precise reading of an exit 0
// without an answer. The supervisor still treats such a turn as interrupted (it is continued automatically) and uses the text after the
// marker as the reason.
const SilentExitMarker = "silent exit: "
