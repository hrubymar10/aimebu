package protocol

import (
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
)

const Version = 2

// KeepAliveScopeTTL is how long the server keeps a ping's scope without hearing of it again: the crash safety net for a supervisor that died or lost its
// connection and so never lifts it. The supervisor of a ping that is not confirmed gone sends the "on" frame again (KeepAliveScopeRenewEvery) for as
// long as it holds the agent in quarantine, so the quarantine can be any length without the scope lapsing under it; the ping's own run (its time
// limit and the end that follows) must stay well inside one TTL, and a test in internal/supervisor holds the numbers to that.
const KeepAliveScopeTTL = 3 * time.Minute

// KeepAliveScopeRenewEvery is how often a supervisor renews the scope of a ping that is not confirmed gone: a third of the TTL, so two renewals in a row
// can be lost to a dropped connection before it lapses.
const KeepAliveScopeRenewEvery = KeepAliveScopeTTL / 3
const MaxMachineFrameBytes = 4 << 20

const (
	Hello                = "hello"
	HelloAck             = "hello_ack"
	AgentKeys            = "agent_keys"
	RetireAtIdle         = "retire_at_idle"
	Ping                 = "ping"
	Pong                 = "pong"
	Deliver              = "deliver"
	Ack                  = "ack"
	Activity             = "activity"
	Usage                = "usage"
	Compaction           = "compaction"
	NativeSessionStarted = "native_session_started"
	Answer               = "answer"
	Process              = "process"
	Receipt              = "receipt"
	Spawn                = "spawn"
	SpawnResult          = "spawn_result"
	Control              = "control"
	Error                = "error"
	HarnessSet           = "harness_set"
	HarnessResult        = "harness_result"
	HarnessStatus        = "harness_status"
	LauncherValidate     = "launcher_validate"
	LauncherSet          = "launcher_set"
	LauncherResult       = "launcher_result"
	LauncherStatus       = "launcher_status"
	Detect               = "detect"
	DetectResult         = "detect_result"
	PathProbe            = "path_probe"
	PathResult           = "path_result"
	DirectoryList        = "directory_list"
	DirectoryListResult  = "directory_list_result"
	WorktreeOp           = "worktree_op"
	WorktreeResult       = "worktree_result"
	WorktreeGuard        = "worktree_guard"
	WorktreeGuardResult  = "worktree_guard_result"
	AgentLogRead         = "agent_log_read"
	AgentLogResult       = "agent_log_result"
	AgentLogUsage        = "agent_log_usage"
	AgentLogUsageResult  = "agent_log_usage_result"
	// CommandRun asks a supervisor to start one long command outside any turn (Frame.Command), and CommandStarted is its answer (Result "ok"
	// once the process runs, "error" with Message when it was refused). CommandEnded reports one end (Frame.CommandExit), CommandCancel asks
	// for one (Frame.JobID), and CommandCancelResult is its answer. CommandLogRead asks for a bounded tail of one job's log and
	// CommandLogResult carries it.
	CommandRun          = "command_run"
	CommandStarted      = "command_started"
	CommandEnded        = "command_ended"
	CommandStalled      = "command_stalled"
	CommandCancel       = "command_cancel"
	CommandCancelResult = "command_cancel_result"
	// ToolStalled is one report of a turn whose tool call has stayed open with no adapter events for the hung-tool watchdog's threshold
	// (Frame.ToolStall). It changes no turn state and is never acknowledged: the turn keeps running, bounded by its own limits, and only a
	// notice reaches the agent's manager.
	ToolStalled = "tool_stalled"
	// CommandReport is the supervisor's periodic list of the commands it runs (Frame.CommandOpen) and still owes an end for (Frame.CommandExits, ids
	// only); it is sent only when the hello said SupportsCommandReport.
	CommandReport     = "command_report"
	CommandLogRead    = "command_log_read"
	CommandLogResult  = "command_log_result"
	SessionScan       = "session_scan"
	SessionScanResult = "session_scan_result"
	TelemetryConfig   = "telemetry_config"
	QuietHoursConfig  = "quiet_hours_config"
	// DiskWatchConfig carries the roots a machine's disk watchdog should measure (Frame.DiskWatch), sent in hello_ack and whenever the
	// list changes. DiskWatch is a supervisor's periodic reading of those volumes (Frame.ObservedAt, Frame.Volumes).
	DiskWatchConfig = "disk_watch_config"
	DiskWatch       = "disk_watch"
	// TurnInterrupt asks a supervisor to cut one running turn without stopping its agent (Frame.AgentID, Generation, TurnID, Reason), and
	// TurnInterruptResult is its answer (the same ReqID): Result "ok" once the turn was told to end, "not_running" when the supervisor runs no
	// such turn (it ended, or never started here), "unsupported_mode" for a turn that is not an ordinary one. The turn's end still arrives
	// as its Process frame, marked interrupted and not as a cancel.
	TurnInterrupt       = "turn_interrupt"
	TurnInterruptResult = "turn_interrupt_result"
	// AttachmentSave asks a supervisor to save one attachment into the workspace of an agent's running turn (Frame.AgentID, Generation,
	// TurnID, AttachmentID): the attachment_get tool, called over the server's HTTP MCP endpoint, cannot reach the agent's files itself.
	// Generation is the turn's dispatched generation and is carried with omitempty; a generation of 0 is unchecked, so an older server
	// that sends none and an older supervisor that ignores the field keep working.
	// AttachmentSaveResult is the answer (the same ReqID): Details is an AttachmentSaved, or Code and Message say why nothing was saved.
	AttachmentSave       = "attachment_save"
	AttachmentSaveResult = "attachment_save_result"
	AttachmentPut        = "attachment_put"
	AttachmentPutResult  = "attachment_put_result"
	// AnswerSubmit asks the supervisor that owns a running turn to record the answer its harness accepted through the
	// answer-tool endpoint (Frame.ReqID, AgentID, TurnID, Digest, Candidate), exactly as it would one seen on stdout, and
	// to answer AnswerSubmitResult (the same ReqID) once the server's receipt for that answer revision has arrived. The
	// server routes it only to a supervisor whose hello declared SupportsAnswerSubmit.
	AnswerSubmit       = "answer_submit"
	AnswerSubmitResult = "answer_submit_result"
	// RetireWarm asks a supervisor to end the idle warm processes of one tool (an account switch is about to change the login they hold) and to answer
	// with RetireWarmResult: Result "ok" once every one is confirmed gone, "error" (with Message) when one is not.
	RetireWarm       = "retire_warm"
	RetireWarmResult = "retire_warm_result"
	// WarmStateFrame is a supervisor's report of its warm processes (in Frame.Warm), sent when they change and with hello.
	WarmStateFrame = "warm_state"
	// WarmClaimFrame is a supervisor telling the server, before it keeps a process warm, how many processes it has running now (Frame.WarmCount, counted
	// with Frame.WarmSeq from the supervisor's one counter). The server saves the count and answers with WarmClaimAckFrame (the same ReqID); the supervisor
	// keeps the process only once it has that answer, and ends it otherwise. What the server knows of a host can then only be ahead of reality, never
	// behind: a host that drops is judged by the last count it gave, which was given before the process existed. Decreases are not claims; they go in
	// warm_state reports, and a stale higher count only makes the server refuse, which is safe.
	WarmClaimFrame = "warm_claim"
	// WarmEndedFrame is a supervisor telling the server that a warm process it had kept idle for an agent has really ended (Frame.AgentID, with the
	// reason in Frame.Message: the idle window, an account switch, a stop, a crash, ...). The turns that ended in it were reported as finished with the
	// process alive, so this is where its end is recorded.
	WarmEndedFrame    = "warm_process_ended"
	WarmClaimAckFrame = "warm_claim_ack"
	// BackgroundJobEndedFrame is a supervisor telling the server that an agent's live harness process answered, between turns, a query it ran on its
	// own because a background job the agent had started ended (Claude Code's `task-notification`): Frame.AgentID with Frame.Generation. That answer
	// belongs to no turn and reaches nobody, so the server queues a system note for the agent (at most one per turn) and it gets a real turn.
	BackgroundJobEndedFrame = "background_job_ended"
	// KeepAliveFrame is a supervisor's report of one cache keep-alive ping (Frame.KeepAlive).
	KeepAliveFrame = "keep_alive"
	// KeepAlivePausedFrame tells a supervisor which cache keep-alive pings to hold back (Frame.PausedTools, Frame.PausedAgents): the server sends it when
	// the supervisor connects and whenever it changes. It replaces what it said before.
	KeepAlivePausedFrame = "keep_alive_paused"
	// KeepAliveScopeFrame is a supervisor telling the server that a cache keep-alive ping of an agent is about to run (Frame.AgentID, Frame.ScopeOn true) or
	// has ended and is confirmed gone (false). While it runs the server refuses every agent-tools call made with the agent's key (403 keep_alive_scope):
	// a ping is not work, and the harness is only asked in words not to use the toolbox. The server answers the "on" frame with KeepAliveScopeAckFrame
	// (the same ReqID) and the supervisor starts the ping only once it has it; an "off" frame is answered too, and the supervisor lets go of the agent
	// to a real delivery only after that, so no real tool call is ever refused for a ping that has ended.
	// AgentSettingsFrame carries the instance's agent settings to a supervisor without a delivery: the warm window (Frame.WarmIdleSeconds) and the cache
	// keep-alive settings by tool (Frame.KeepAliveByTool). The server sends it when the supervisor connects, whenever a setting changes and with the
	// periodic keep_alive_paused check, so a setting that is turned off reaches agents that are idle, not only the ones that get another delivery.
	AgentSettingsFrame     = "agent_settings"
	KeepAliveScopeFrame    = "keep_alive_scope"
	KeepAliveScopeAckFrame = "keep_alive_scope_ack"
	// ScopeRefused is what a keep_alive_scope_ack's Result says when the server refused the frame: the agent named in it is not on the machine
	// connection that sent it, so the frame was seen but not applied. A supervisor advertises SupportsScopeRefusal to receive it.
	ScopeRefused = "refused"
)

// TelemetrySettings is what the server tells a supervisor about error and performance reporting: whether it is on, where reports go and how many
// requests are traced. It carries no identity of a person. The supervisor reports as the machine it is (and not under a host name); a DSN set in
// the supervisor's own environment (AIMEBU_SENTRY_DSN, a DSN or "off") wins over it.
type TelemetrySettings struct {
	Enabled          bool    `json:"enabled"`
	DSN              string  `json:"dsn,omitempty"`
	Environment      string  `json:"environment,omitempty"`
	TracesSampleRate float64 `json:"traces_sample_rate,omitempty"`
}

type QuietHoursSettings = quiet.Settings

// DiskWatchNotice is one volume's notice threshold override sent to a
// supervisor. The server remains authoritative for notices and refusals;
// this only lets the supervisor measure worktrees on the same rising edge.
type DiskWatchNotice struct {
	Volume string              `json:"volume"`
	Notice freespace.Threshold `json:"notice"`
}

// DiskWatchSettings is the server's list of project roots a machine's disk watchdog measures, along with the machine's data root,
// and the default notice threshold the supervisor compares its readings against. Volume overrides let the supervisor use a
// per-volume notice level; older supervisors ignore the optional field. The refusal thresholds stay on the server.
type DiskWatchSettings struct {
	Roots   []string            `json:"roots"`
	Notice  freespace.Threshold `json:"notice"`
	Volumes []DiskWatchNotice   `json:"volumes,omitempty"`
}

// DiskWatchVolume is one volume in a supervisor's disk-watch report. Worktrees is present only when the supervisor measured them (on
// the rising edge of a low-disk notice and at most hourly while the volume stays above the notice level), largest first.
type DiskWatchWorktree struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type DiskWatchVolume struct {
	Volume     string              `json:"volume"`
	Device     string              `json:"device,omitempty"`
	Label      string              `json:"label,omitempty"`
	FreeBytes  int64               `json:"free_bytes"`
	TotalBytes int64               `json:"total_bytes"`
	Roots      []string            `json:"roots"`
	DataRoot   bool                `json:"data_root,omitempty"`
	Worktrees  []DiskWatchWorktree `json:"worktrees,omitempty"`
}

// AgentKeyGrant is a fresh key for one agent. It is in a frame to the supervisor that runs the agent and nowhere else.
type AgentKeyGrant struct {
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	Key        string `json:"key"`
}

// Frame is the versioned machine socket envelope. Agent frames carry both
// agent_id and generation; machine frames carry machine_id. The server binds
// the socket from its authenticated machine key, never from frame claims.
type Frame struct {
	V                     int    `json:"v"`
	Type                  string `json:"type"`
	MachineID             string `json:"machine_id,omitempty"`
	JournalID             string `json:"journal_id,omitempty"`
	DrainOnly             bool   `json:"drain_only,omitempty"`
	SupervisorVersion     string `json:"supervisor_version,omitempty"`
	SupervisorEnvironment string `json:"supervisor_environment,omitempty"`
	SupportsRetireAtIdle  bool   `json:"supports_retire_at_idle,omitempty"`
	SupportsPathProbe     bool   `json:"supports_path_probe,omitempty"`
	SupportsDirectoryList bool   `json:"supports_directory_list,omitempty"`
	// SupportsWarm says the supervisor keeps agents' harness processes warm and answers a retire_warm request. A server asks only one that does.
	SupportsWarm bool `json:"supports_warm,omitempty"`
	// PausedTools and PausedAgents, on a keep_alive_paused frame, are the tools whose limit guard is holding turns (the account is near its limit) and the
	// agents whose provider limit is in force: no ping for them.
	PausedTools  []string `json:"paused_tools,omitempty"`
	PausedAgents []string `json:"paused_agents,omitempty"`
	// KeepAliveByTool, on an agent_settings frame, is each tool's keep-alive setting (an interval of 0 is off for that tool).
	KeepAliveByTool map[string]KeepAliveSettings `json:"keep_alive_by_tool,omitempty"`
	// ScopeOn, on a keep_alive_scope frame, says a ping begins (true) or has ended (false).
	ScopeOn bool `json:"scope_on,omitempty"`
	// WarmSeq, on a warm_claim and a scope-on frame, is the supervisor's monotonic counter value for the frame (the same counter numbers WarmReport.Seq),
	// and WarmCount, on a warm_claim, the processes (warm and pings) it has running. The server applies counts in this order and never lets an older
	// one overwrite a newer.
	WarmSeq   uint64 `json:"warm_seq,omitempty"`
	WarmCount int    `json:"warm_count,omitempty"`
	// ScopeGen, on a keep_alive_scope frame, names the ping the frame is about (its turn id). The server remembers it with the scope and ignores a lift
	// that names another ping than the one scoped now (an owed lift of an old ping arriving after a new ping's scope began must not clear it); a
	// frame without one (an older supervisor) always applies.
	ScopeGen string `json:"scope_gen,omitempty"`
	// KeepAlive, on a keep_alive frame, is what one ping did.
	KeepAlive *KeepAliveReport `json:"keep_alive_report,omitempty"`
	// Warm, on a warm_state frame, is the supervisor's whole warm picture at that moment.
	Warm *WarmReport `json:"warm,omitempty"`
	// RetireTool, on a retire_warm request, is the tool whose idle warm processes are to end.
	RetireTool          string `json:"retire_tool,omitempty"`
	SupportsSessionScan bool   `json:"supports_session_scan,omitempty"`
	SupportsSessionFork bool   `json:"supports_session_fork,omitempty"`
	// SupportsModelResume says the supervisor can start an agent's turn on the same native session with another model (a model-only
	// switch's kept session). One that does not would start the turn fresh, so the server never asks it to keep a session.
	SupportsModelResume bool `json:"supports_model_resume,omitempty"`
	// SupportsSessionCopy says the supervisor copies a Claude Code session to another folder's project directory when a session_scan names
	// ScanSessionID and CopyTo. One that does not would ignore CopyTo and answer as a plain lookup, so the server never asks it.
	SupportsSessionCopy bool `json:"supports_session_copy,omitempty"`
	// SupportsLegacySessionCopy says native v1 sessions can be staged into per-agent private state before their first resumed turn.
	SupportsLegacySessionCopy bool `json:"supports_legacy_session_copy,omitempty"`
	// SupportsSessionAttribution says the supervisor answers a session scan that asks for attribution (ScanAttribution).
	SupportsSessionAttribution bool `json:"supports_session_attribution,omitempty"`
	SupportsLaunchPath         bool `json:"supports_launch_path,omitempty"`
	SupportsWorktree           bool `json:"supports_worktree,omitempty"`
	SupportsWorktreeOrphans    bool `json:"supports_worktree_orphans,omitempty"`
	// SupportsWorktreeCleanupGuard says the supervisor's build-output reclaim refuses a candidate with a nested repository or a
	// symlink on its way (internal/worktree/reclaim.go, reclaimGuard). A server that gets no flag refuses reclaim and
	// closed-room removal frames to that supervisor, since its reclaim could delete a nested repository.
	SupportsWorktreeCleanupGuard bool `json:"supports_worktree_cleanup_guard,omitempty"`
	// SupportsWorktreeGuard, in hello, says the supervisor sends the worktree_guard frame (§4.2) before the guarded worktree
	// mutations. The server carries the same flag in hello_ack when it answers the frame; a supervisor sends worktree_guard
	// only to a server whose hello_ack carried it, and a server that predates the flag still answers a legacy frame unconditionally.
	SupportsWorktreeGuard bool `json:"supports_worktree_guard,omitempty"`
	// SupportsWorktreeScratch says the supervisor answers the scratch actions: listing a room worktree's untracked and
	// ignored non-build files, and the person's discard of one category. An older supervisor does not know them, so the
	// server refuses those calls with supervisor_update_needed instead of sending a frame it would treat as unknown.
	SupportsWorktreeScratch bool `json:"supports_worktree_scratch,omitempty"`
	// SupportsWorktreeEnsureGuard says the supervisor answers the `ensure_guarded` worktree action: a clean room worktree
	// left on another branch can be returned to the room branch there under the worktree guard. A server that gets no
	// flag sends the older strict `ensure`, whose branch_conflict refusal stays in force on that supervisor.
	SupportsWorktreeEnsureGuard bool `json:"supports_worktree_ensure_guard,omitempty"`
	SupportsLaunchers           bool `json:"supports_launchers,omitempty"`
	SupportsDetect              bool `json:"supports_detect,omitempty"`
	SupportsDetectDir           bool `json:"supports_detect_dir,omitempty"`
	SupportsAgentLogs           bool `json:"supports_agent_logs,omitempty"`
	SupportsAgentLogSize        bool `json:"supports_agent_log_size,omitempty"`
	// SupportsAgentConversationLog says the supervisor keeps each agent's conversation log and answers an agent_log_read that names the
	// stream. An older one ignores log_stream and would answer with stderr, so the server never asks it for a conversation.
	SupportsAgentConversationLog bool `json:"supports_agent_conversation_log,omitempty"`
	// SupportsAgentLogTurn says the supervisor accepts an exact-turn conversation read (LogTurnID) and answers a missing retained turn
	// with the typed turn_not_found code.
	SupportsAgentLogTurn bool `json:"supports_agent_log_turn,omitempty"`
	SupportsStopReplay   bool `json:"supports_stop_replay,omitempty"`
	// SupportsTurnInterrupt says the supervisor cuts one turn on a turn_interrupt frame and leaves its agent running. An older one does not
	// know the frame, so the server keeps to stopping the agent and starting it again.
	SupportsTurnInterrupt bool `json:"supports_turn_interrupt,omitempty"`
	// SupportsEffort says the supervisor passes Delivery.Agent.Effort through to the adapter; a supervisor without it launches with the
	// harness's own effort and the server records no selection.
	SupportsEffort bool `json:"supports_effort,omitempty"`
	// SupportsAttachmentSave says the supervisor answers an attachment_save frame. An older one does not know the frame, so the server never
	// sends it one and attachment_get says the file cannot be saved.
	SupportsAttachmentSave bool `json:"supports_attachment_save,omitempty"`
	SupportsAttachmentPut  bool `json:"supports_attachment_put,omitempty"`
	// SupportsTelemetryConfig says the supervisor takes the server's telemetry settings (a telemetry_config frame, and Telemetry in hello_ack). One that
	// does not never gets the frame, whose type an older supervisor does not know.
	SupportsTelemetryConfig  bool `json:"supports_telemetry_config,omitempty"`
	SupportsQuietHoursConfig bool `json:"supports_quiet_hours_config,omitempty"`
	// SupportsDiskWatch says the supervisor takes the server's disk-watch roots (a disk_watch_config frame, and DiskWatch in hello_ack) and
	// reports its volumes (DiskWatch) at startup and every few minutes. One that does not never gets the standalone frame and the server
	// falls back to the host data volume for it.
	SupportsDiskWatch   bool   `json:"supports_disk_watch,omitempty"`
	QuietWindowOverride bool   `json:"quiet_window_override,omitempty"`
	QuietZoneOverride   bool   `json:"quiet_zone_override,omitempty"`
	QuietWindowValue    string `json:"quiet_window_value,omitempty"`
	QuietZoneValue      string `json:"quiet_zone_value,omitempty"`
	// SupportsAgentKeys says the supervisor keeps each agent's key in memory only, tells the server which keys it holds (HeldKeys) and takes new
	// ones in hello_ack (AgentKeys). The server grants keys only to a supervisor that says so; an older one keeps its keys on disk.
	SupportsAgentKeys bool `json:"supports_agent_keys,omitempty"`
	// SupportsAnswerSubmit says the supervisor records an answer_submit frame for its agents' answer-tool turns: it journals the
	// candidate and settles it through the same answer → receipt chain as a stdout answer, and answers answer_submit_result.
	// Without the flag the server does not route the tool call, and the answer-tool endpoint behaves as it does today: the tool
	// answers at once and the answer travels on stdout.
	SupportsAnswerSubmit bool `json:"supports_answer_submit,omitempty"`
	// SupportsAgentKeysFrame says the supervisor handles the standalone agent_keys frame the server sends before a delivery on a new instance. A
	// build that has SupportsAgentKeys but not this one has no handler for the frame and drops the connection on it, so the server sends it only
	// to a supervisor that says so; for any other the key stays for the next hello_ack.
	SupportsAgentKeysFrame bool `json:"supports_agent_keys_frame,omitempty"`
	// SupportsScopeRefusal says the supervisor reads Result "refused" on a keep_alive_scope_ack as the server's refusal of a scope frame for an agent
	// that is not on this machine connection (and fails what it was starting at once, without retries). One that does not keeps the older behavior:
	// the server sends no answer for such an agent, the request times out, and the supervisor treats the scope as unconfirmed.
	SupportsScopeRefusal bool `json:"supports_scope_refusal,omitempty"`
	// SupportsCommands says the supervisor runs long commands outside a turn for an agent (CommandRun) and reports their end (CommandEnded).
	SupportsCommands bool `json:"supports_commands,omitempty"`
	// SupportsContainerCommands says the supervisor runs an agent's command in its container (a containerized launcher, or a docker variant
	// through its tool's Docker harness) and never on the host. An older one ignores CommandSpec.Tool and Variant and would run a
	// docker-variant agent's command on the host, so the server sends it no command that belongs in a container.
	SupportsContainerCommands bool `json:"supports_container_commands,omitempty"`
	// SupportsCommandReport says the supervisor sends a CommandReport every CommandReportEvery, so the server may close a running job the latest
	// report does not list. A supervisor without it is never swept.
	SupportsCommandReport bool `json:"supports_command_report,omitempty"`
	// SupportsCommandEnvNames says the supervisor reads CommandSpec.CommandEnvNames and adds those names from its own environment to a native
	// command's. The server sends the field only when the hello advertised it: an older supervisor never gets it and keeps the Go names its own
	// build carries in the basic allowlist.
	SupportsCommandEnvNames bool `json:"supports_command_env_names,omitempty"`
	// SupportsHandoffOutcome says the supervisor's adapters ask for, and their response schemas carry, the outcome of a task-result handoff
	// (done, partial or failed). The server requires an outcome on a handoff only from such a supervisor: an older one's schema has no
	// outcome field, so its agents could never send one, and their handoffs are committed without it.
	SupportsHandoffOutcome bool `json:"supports_handoff_outcome,omitempty"`
	// SupportsToolCatalogRev says the supervisor reads Delivery.ToolCatalogRev and ends a warm harness process started under another tool
	// catalogue revision at the next turn (docs/adapter.md, "Warm agents"). The server sends the field only to a supervisor that advertised it.
	SupportsToolCatalogRev bool `json:"supports_tool_catalog_rev,omitempty"`
	// SupportsCompactionSetting says the supervisor reads Delivery.Compaction and applies the resolved compaction ceiling to a
	// harness that can be configured per turn. The server sends the field only to a supervisor that advertised it.
	SupportsCompactionSetting bool `json:"supports_compaction_setting,omitempty"`
	// SupportsToolProgress says the supervisor sends completed tool activity (Tools on an activity frame) and replays journaled
	// completed-tool activity after a reconnect. A server uses it to open a progress-capability epoch for the compaction-loop guard;
	// an older supervisor's activity and compaction rows are never treated as negative evidence.
	SupportsToolProgress bool `json:"supports_tool_progress,omitempty"`
	// SupportsCompactRequest says the supervisor recognizes a manual compaction request on deliver and reports its result.
	SupportsCompactRequest bool `json:"supports_compact_request,omitempty"`
	// CommandOpen and CommandExits, in hello, are the commands this supervisor still runs and the ends it has not been acknowledged for.
	CommandOpen  []CommandOpen `json:"command_open,omitempty"`
	CommandExits []CommandExit `json:"command_exits,omitempty"`
	// HeldKeys, in hello, is the agents whose key the supervisor holds. A restarted supervisor holds none: it lost them with its memory.
	HeldKeys []string `json:"held_keys,omitempty"`
	// AgentKeys, in hello_ack or a pre-delivery frame, grants a key to an agent this supervisor should run but holds no key for. Granting one revokes the old key.
	AgentKeys []AgentKeyGrant `json:"agent_keys,omitempty"`
	// Telemetry is the effective telemetry configuration of the server, in hello_ack and in a telemetry_config frame.
	Telemetry           *TelemetrySettings   `json:"telemetry,omitempty"`
	QuietHours          *QuietHoursSettings  `json:"quiet_hours,omitempty"`
	DiskWatch           *DiskWatchSettings   `json:"disk_watch,omitempty"`
	ObservedAt          string               `json:"observed_at,omitempty"`
	Volumes             []DiskWatchVolume    `json:"volumes,omitempty"`
	Capabilities        []CapabilityReport   `json:"capabilities,omitempty"`
	Harnesses           []HarnessRow         `json:"harnesses,omitempty"`
	HarnessSettings     []HarnessSetting     `json:"harness_settings,omitempty"`
	HarnessProbeDir     string               `json:"harness_probe_dir,omitempty"`
	HarnessProbeDirs    []string             `json:"harness_probe_dirs,omitempty"`
	Harness             *HarnessRow          `json:"harness,omitempty"`
	HarnessSetting      *HarnessSetting      `json:"harness_setting,omitempty"`
	Launchers           []LauncherRow        `json:"launchers,omitempty"`
	LauncherDefinitions []LauncherDefinition `json:"launcher_definitions,omitempty"`
	LauncherDefinition  *LauncherDefinition  `json:"launcher_definition,omitempty"`
	Launcher            *LauncherRow         `json:"launcher,omitempty"`
	Detect              *DetectRequest       `json:"detect,omitempty"`
	HarnessCandidates   []HarnessCandidate   `json:"harness_candidates,omitempty"`
	ModelCandidates     []ModelCandidate     `json:"model_candidates,omitempty"`
	DetectDir           string               `json:"detect_dir,omitempty"`
	Agents              []HelloAgent         `json:"agents,omitempty"`
	Desired             []DesiredAgent       `json:"desired,omitempty"`
	Redeliver           []Delivery           `json:"redeliver,omitempty"`
	ResendReceipts      []ReceiptBody        `json:"resend_receipts,omitempty"`
	// UnknownTurns, in hello_ack, names the hello's open turns the server dropped instead of refusing the whole hello: turns
	// the server's store does not know (a supervisor_journal_unknown_turn event each) and turns of an agent no longer bound on
	// this machine, revoked or moved away (a supervisor_journal_stale_turn event each, with Reason set). A supervisor that
	// receives the field settles every named turn in its journal (SettleUnknownTurns): a turn whose process is still alive is
	// ended first, the way a stop's cancel ends one, its end is recorded like any other, and the row is then settled so it
	// leaves the hello inventory, the pending exits and the pending answers. No capability flag: a supervisor that predates the
	// field ignores the unknown ack field.
	UnknownTurns []UnknownTurn `json:"unknown_turns,omitempty"`
	AgentID      string        `json:"agent_id,omitempty"`
	LauncherID   string        `json:"launcher_id,omitempty"`
	ReqID        string        `json:"req_id,omitempty"`
	Generation   int           `json:"generation,omitempty"`
	DesiredRev   int64         `json:"desired_rev,omitempty"`
	DesiredState string        `json:"desired_state,omitempty"`
	AgentKey     string        `json:"agent_key,omitempty"`
	// DockerOnly, on a spawn and a delivery, says the instance runs agents only in docker: a supervisor refuses an agent whose launcher is not
	// containerized. An older supervisor ignores the field, which is why the server refuses it too.
	DockerOnly bool `json:"docker_only,omitempty"`
	// WarmIdleSeconds, on a delivery, is the owner's saved setting for how long a supervisor keeps an agent's harness process up after a turn (0 is
	// off). It is sent only when the owner has saved one: without it the supervisor uses its own (AIMEBU_WARM_IDLE, else five minutes). A supervisor
	// that does not know the field ignores it.
	WarmIdleSeconds *int `json:"warm_idle_seconds,omitempty"`
	// CodexWarmEnabled is sent always true: Codex warms within the shared window, and the field only keeps a supervisor of the previous build
	// (which still gates Codex warm on it) working after a server upgrade. The current supervisor ignores it.
	CodexWarmEnabled bool `json:"codex_warm_enabled,omitempty"`
	// KeepAliveSettings, on a delivery: see Delivery.KeepAliveSettings.
	KeepAliveSettings *KeepAliveSettings `json:"keep_alive,omitempty"`
	// ToolCatalogRev, on a delivery: see Delivery.ToolCatalogRev.
	ToolCatalogRev string `json:"tool_catalog_rev,omitempty"`
	// ProjectSlug, on a delivery: see Delivery.ProjectSlug.
	ProjectSlug string `json:"project_slug,omitempty"`
	// JoinedRoomWorktrees, on a delivery: see Delivery.JoinedRoomWorktrees.
	JoinedRoomWorktrees []string `json:"joined_room_worktrees,omitempty"`
	// MainCheckoutPath, on a delivery: see Delivery.MainCheckoutPath.
	MainCheckoutPath string   `json:"main_checkout_path,omitempty"`
	CheckoutPath     string   `json:"checkout_path,omitempty"`
	CanonicalPath    string   `json:"canonical_path,omitempty"`
	DirectoryNames   []string `json:"directory_names,omitempty"`
	DirectoryPrefix  string   `json:"directory_prefix,omitempty"`
	RoomID           string   `json:"room_id,omitempty"`
	BaseRef          string   `json:"base_ref,omitempty"`
	// BaseCommit, on a worktree remove or inspect action, is the room's recorded base commit: the merged rule also counts a branch
	// whose tree is exactly that commit's tree. An older supervisor ignores the field and keeps more worktrees.
	BaseCommit string `json:"base_commit,omitempty"`
	// WorktreeAllowedRoom, on a worktree operation or a guard question, names the room whose own room and agent records the ownership
	// check exempts: on the removal of an agent's own worktree the frame's room_id is only the worktree's name, so the owning room
	// travels here. An older server that lacks the field reads room_id as the allowed room — the same room for every operation today —
	// and a removal it cannot exempt is answered worktree_owned and stays kept, which is safe.
	WorktreeAllowedRoom string `json:"worktree_allowed_room,omitempty"`
	WorktreeAction      string `json:"worktree_action,omitempty"`
	WorktreeForce       bool   `json:"worktree_force,omitempty"`
	// WorktreeClosed, on a remove action, marks the close sweep's removal of a closed room's worktree: its reclaimable ignored build
	// directories, named in WorktreeReclaimable, do not keep the worktree. A manual removal leaves it false and keeps every ignored file.
	// An older supervisor ignores both fields and keeps the worktree for any ignored file, which is safe (a later pass with a newer
	// supervisor removes it).
	WorktreeClosed      bool     `json:"worktree_closed,omitempty"`
	WorktreeReclaimable []string `json:"worktree_reclaimable,omitempty"`
	// WorktreeTarget and WorktreeDryRun carry the orphan/reclaim actions: the exact worktree folder to inspect or reclaim,
	// and whether to only report what would be reclaimed.
	WorktreeTarget string `json:"worktree_target,omitempty"`
	WorktreeDryRun bool   `json:"worktree_dry_run,omitempty"`
	// WorktreeCategory and WorktreeDigest carry the discard_scratch action: which category (untracked or ignored) the
	// person confirmed, and the digest of the list they were shown. The supervisor checks the digest again under the
	// worktree lock so a changed list is never deleted.
	WorktreeCategory string `json:"worktree_category,omitempty"`
	WorktreeDigest   string `json:"worktree_digest,omitempty"`
	// WorktreeOwned and WorktreeInUse are the supervisor's guard answer, checked while it holds the worktree lock.
	WorktreeOwned bool `json:"worktree_owned,omitempty"`
	WorktreeInUse bool `json:"worktree_in_use,omitempty"`
	LogLines      int  `json:"log_lines,omitempty"`
	LogMaxBytes   int  `json:"log_max_bytes,omitempty"`
	// LogStream names the log an agent_log_read asks for: "stderr" (also when empty) or "conversation".
	LogStream string `json:"log_stream,omitempty"`
	// LogTurnID names one exact turn for an agent_log_read of the conversation stream; empty asks for the tail. The server sends it only
	// to a supervisor that advertised supports_agent_log_turn.
	LogTurnID        string             `json:"log_turn_id,omitempty"`
	AttachmentBearer string             `json:"attachment_bearer,omitempty"`
	TurnID           string             `json:"turn_id,omitempty"`
	Mode             adapter.Mode       `json:"mode,omitempty"`
	ParentTurnID     string             `json:"parent_turn_id,omitempty"`
	Notes            []DeliveryNote     `json:"notes,omitempty"`
	Context          json.RawMessage    `json:"context,omitempty"`
	AllowedTools     []string           `json:"allowed_tools,omitempty"`
	Agent            *adapter.AgentSpec `json:"agent,omitempty"`
	AgentIsLead      bool               `json:"agent_is_lead,omitempty"`
	AgentIsReviewer  bool               `json:"agent_is_reviewer,omitempty"`
	// AgentOwnWorktree: see Delivery.AgentOwnWorktree.
	AgentOwnWorktree *bool `json:"agent_checkout_is_own_worktree,omitempty"`
	// NativeSessionHandle, when set, asks the supervisor to resume the agent's session with that handle (the native session the harness
	// reported, docs/adapter.md).
	NativeSessionHandle string `json:"native_session,omitempty"`
	// NativeSessionStarted, on the first delivery of a native session, says the harness started a fresh one and will report its id.
	NativeSessionStarted bool `json:"native_session_started,omitempty"`
	// NativeSessionCWD, when set, is the canonical working directory the session was first started in (see the native_session_started
	// frame): the supervisor compares it with the turn's checkout and may start the harness fresh (docs/adapter.md, the OpenCode native
	// adapter). An older server sends none and the supervisor resumes as before.
	NativeSessionCWD string `json:"native_session_cwd,omitempty"`
	// NativeSessionRecreated, on a native_session_started frame, says the harness recreated the session it was delivered (the stored
	// session directory was gone): the server records the fresh handle and directory in place of the lost ones. A report without the
	// marker for a differing handle is refused as before.
	NativeSessionRecreated bool `json:"native_session_recreated,omitempty"`
	// ImportLegacySession asks a native supervisor to copy the imported v1 session into this agent's isolated runtime before resume.
	ImportLegacySession bool `json:"import_legacy_session,omitempty"`
	// ForkSession says this turn resumes NativeSessionHandle as a copy: the harness saves it under a new id, which the turn reports as its
	// native session.
	ForkSession bool `json:"fork_session,omitempty"`
	// CompactSession asks the supervisor to run the adapter's explicit Compact operation on the agent's native session before the turn
	// starts (docs/contract.md, the deliver field compact_session), and to report the result as a compaction frame for the turn. An
	// older supervisor ignores the field and starts the turn without compacting.
	CompactSession bool `json:"compact_session,omitempty"`
	// CompactRequestID is the queued manual compaction request the turn carries: the supervisor compacts before the turn starts and
	// reports the result under the source id "manual-<request id>", which settles the request. An older supervisor ignores the field.
	CompactRequestID string `json:"compact_request_id,omitempty"`
	// LaunchPath is the spelling of CheckoutPath a Claude Code session was made under, when that differs from it (a link to the folder):
	// Claude keys its sessions by the folder it is started in, so the harness is started there, not in the canonical path.
	LaunchPath string `json:"launch_path,omitempty"`
	Level      string `json:"level,omitempty"`
	Ref        string `json:"ref,omitempty"`
	// ConversationStart, on an accepted ack, says whether the turn's conversation log start was written: written, failed (the log
	// opened but the start write failed), or unavailable (logs disabled or the log could not be opened). Omitted when unknown.
	ConversationStart string         `json:"conversation_start,omitempty"`
	SourceEventID     string         `json:"source_event_id,omitempty"`
	Kind              string         `json:"kind,omitempty"`
	Summary           string         `json:"summary,omitempty"`
	Usage             *adapter.Usage `json:"usage,omitempty"`
	// Compaction is a harness compaction event (adapter.Compaction) or, on a deliver frame, the resolved layered setting
	// (adapter.CompactionSetting, docs/contract.md).
	Compaction any `json:"compaction,omitempty"`
	// Tools, on an activity frame, are the tool starts and completions inside the turn (adapter.ToolEvent). The server keeps only
	// the count of completed tools as progress for the compaction-loop guard, never tool names or arguments.
	Tools          []adapter.ToolEvent `json:"tools,omitempty"`
	AnswerRev      int                 `json:"answer_rev,omitempty"`
	Digest         string              `json:"digest,omitempty"`
	Candidate      string              `json:"candidate,omitempty"`
	AnswerTooLarge bool                `json:"answer_too_large,omitempty"`
	// AnswerTool, on an answer frame, says whether that turn was offered the submit_answer tool: the supervisor sends what its adapter
	// decided for the turn (adapter.OffersAnswerTool), and the server keeps it on the turn for the held-reply repair note. nil is an
	// answer from a supervisor that does not report the fact, which the server judges by its fallback.
	AnswerTool *bool             `json:"answer_tool,omitempty"`
	Exit       *adapter.ExitInfo `json:"exit,omitempty"`
	Result     string            `json:"result,omitempty"`
	// Reason, on a turn_interrupt frame, says in a few words why the turn is cut (for the supervisor's log).
	Reason  string          `json:"reason,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
	// ScanFolders (spellings of one folder: every Claude Code session that worked in it or below) or ScanSessionID (that one session,
	// wherever it worked) asks a machine for its Claude Code sessions; the answer lists them in Sessions.
	ScanFolders   []string `json:"scan_folders,omitempty"`
	ScanSessionID string   `json:"scan_session_id,omitempty"`
	// CopyTo, with ScanSessionID, copies that session (the transcript and its own directory) under the project directory Claude uses for this
	// absolute folder, so a session continued as a copy can run there; the answer carries no Sessions.
	CopyTo string `json:"copy_to,omitempty"`
	// ScanAttribution asks, for the sessions of ScanFolders written at or after ScanSince (RFC 3339, empty for all), which agent each
	// registered as and which message numbers it sent (only ids are returned, never text), for the sessions of ScanAgent when it is set.
	ScanAttribution bool                 `json:"scan_attribution,omitempty"`
	ScanAgent       string               `json:"scan_agent,omitempty"`
	ScanSince       string               `json:"scan_since,omitempty"`
	Attributions    []SessionAttribution `json:"attributions,omitempty"`
	Sessions        []SessionCandidate   `json:"sessions,omitempty"`
	// Unreadable counts transcripts of the scanned folders that could not be read far enough to say whose they are; ScanTruncated says the
	// scan stopped at its limits and Sessions are the newest. A scan names the launcher whose Claude home it reads in LauncherID.
	Unreadable    int    `json:"unreadable,omitempty"`
	ScanTruncated bool   `json:"scan_truncated,omitempty"`
	Code          string `json:"code,omitempty"`
	Message       string `json:"message,omitempty"`

	// SupportsProviders says the supervisor runs an OpenCode turn that carries custom providers (Delivery.Providers). One that does not
	// would start OpenCode without the endpoint, so the server holds such turns instead of sending them.
	SupportsProviders bool `json:"supports_providers,omitempty"`
	// SupportsProviderIDs says the supervisor resolves each delivered provider id from the machine's OpenCode config when the turn starts.
	// The server sends id-only providers only to one that says so; one that only knows supports_providers needs an update.
	SupportsProviderIDs bool `json:"supports_provider_ids,omitempty"`
	// Providers: see Delivery.Providers.
	Providers []adapter.CustomProvider `json:"providers,omitempty"`
	// Command is the long command a CommandRun frame asks for, and CommandExit the end a CommandEnded frame reports. CommandStall is one
	// stall report of a still-running command (a CommandStalled frame): the server posts a note for it and changes no job state.
	Command      *CommandSpec  `json:"command,omitempty"`
	CommandExit  *CommandExit  `json:"command_exit,omitempty"`
	CommandStall *CommandStall `json:"command_stall,omitempty"`
	// ToolStall is one report of a turn whose tool call has stayed open with no adapter events for the hung-tool watchdog's threshold (a
	// ToolStalled frame): the server posts a notice to the agent's manager and changes no turn state.
	ToolStall *ToolStall `json:"tool_stall,omitempty"`
	// JobID names the command a CommandCancel or CommandLogRead frame is about.
	JobID string `json:"job_id,omitempty"`
	// AttachmentID names the attachment an attachment_save frame asks for.
	AttachmentID string `json:"attachment_id,omitempty"`
	// AttachmentPath is the source path, as the agent sees it, for attachment_put.
	AttachmentPath string `json:"attachment_path,omitempty"`
	// LogPath, VisibleLogPath and VisibleCwd name one job's log and working directory: the host spelling and the one the agent's container
	// sees. Log is the bounded tail a CommandLogResult carries, and LogTruncated says the read was cut.
	LogPath        string `json:"log_path,omitempty"`
	VisibleLogPath string `json:"visible_log_path,omitempty"`
	VisibleCwd     string `json:"visible_cwd,omitempty"`
	Log            string `json:"log,omitempty"`
	LogTruncated   bool   `json:"log_truncated,omitempty"`
}

// CommandSpec is one long command an agent starts outside its turn. It runs under the supervisor in the agent's own checkout: the same
// rights its own Bash has, and nothing more.
type CommandSpec struct {
	JobID      string `json:"job_id"`
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	// LauncherID names the agent's launcher: a containerized one runs the command in the agent's container, never on the host.
	LauncherID string `json:"launcher_id,omitempty"`
	// Tool and Variant name the agent's harness for an agent without a launcher record: a "docker" variant runs the command through that
	// tool's Docker harness, never on the host. An older server sends neither.
	Tool    string `json:"tool,omitempty"`
	Variant string `json:"variant,omitempty"`
	// AgentIsLead says the calling agent's role holds cap_is_lead, the same source a turn's delivery names: the supervisor exempts such a
	// job from the main-checkout git guard exactly as it exempts the lead's turns (a lead's release gate moves worktrees in the main
	// checkout). A supervisor that gets no field, or an older server that sends none, guards the job (fail closed).
	AgentIsLead bool `json:"agent_is_lead,omitempty"`
	// AgentOwnWorktree says the calling agent's checkout is its own agent-worktree folder (the agent_worktree row is there, not removed,
	// and its path is the checkout): the supervisor passes the fact to the git guard as an environment variable, like a turn's delivery
	// does. Nil (an older server that sends none) falls back to what the agent's last admitted delivery here said.
	AgentOwnWorktree *bool `json:"agent_checkout_is_own_worktree,omitempty"`
	// CommandEnvNames are the names of the agent's project's "Environment passed to commands" setting: the supervisor adds those variables of
	// its own environment to a native command's, on top of the basic allowlist and the machine-wide AIMEBU_COMMAND_ENV_PASS. Sent only when the
	// hello advertised supports_command_env_names; a Docker job ignores the field (its environment comes from the container and the forward
	// list). A name that says it holds a secret is refused with a warning.
	CommandEnvNames []string `json:"command_env_names,omitempty"`
	CheckoutPath    string   `json:"checkout_path"`
	Cmd             string   `json:"cmd"`
	Cwd             string   `json:"cwd"`
	TimeoutSeconds  int      `json:"timeout_seconds"`
	// StallSeconds is the stall-watchdog threshold the run_command call asked for: one note when the job's output has not grown for this
	// long. 0 disables the watchdog; the server bounds the value (0, or 60 to 21600) and resolves the default, so a supervisor that gets
	// none (an older server) watches nothing.
	StallSeconds int    `json:"stall_seconds,omitempty"`
	LogPath      string `json:"log_path"`
}

// CommandExit is how one command ended: the exit code when there is one, and how the end was learned.
type CommandExit struct {
	JobID      string `json:"job_id"`
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	// TimedOut says the supervisor killed the process at its timeout, Killed that it killed it on a cancel or a stop, and Unconfirmed that
	// an end in a container could not be confirmed (the process may still be running there). Lost says a restart found neither the process
	// nor an exit marker: its exit code is unknown.
	TimedOut    bool `json:"timed_out,omitempty"`
	Killed      bool `json:"killed,omitempty"`
	Unconfirmed bool `json:"unconfirmed,omitempty"`
	Lost        bool `json:"lost,omitempty"`
	// Refused says the command never ran, and why: a Docker launcher whose container runs an image from before command runs refuses it
	// (exit 126, no exit marker). The job then fails with this message instead of reporting an exit code of the person's command.
	Refused string `json:"refused,omitempty"`
	// Reason says why the supervisor itself ended the command, when that is not a cancel, a stop or a timeout: CommandEndSupervisorReplaced.
	// A server that does not know it still reads the end as a kill.
	Reason        string `json:"reason,omitempty"`
	StartedAt     string `json:"started_at"`
	EndedAt       string `json:"ended_at"`
	LogBytes      int64  `json:"log_bytes"`
	TailTruncated bool   `json:"tail_truncated,omitempty"`
	// Tail is the last lines of the job's output, redacted before it is sent: what the wake note shows.
	Tail string `json:"tail,omitempty"`
}

// CommandStall is one report of a still-running command whose output has not grown for its stall threshold. It carries no state change:
// the job keeps running and its end still arrives as a CommandEnded frame; the server posts one wake note per report it accepts.
type CommandStall struct {
	JobID      string `json:"job_id"`
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	// StalledSeconds is how long the output has not grown, for the note's wording.
	StalledSeconds int `json:"stalled_seconds"`
	// Tail is the last lines of the job's output, redacted before it is sent: what the stall note shows.
	Tail string `json:"tail,omitempty"`
}

// ToolStall is one report of a still-running turn whose tool call has stayed open with no adapter events for the hung-tool watchdog's
// threshold. It carries no state change: the turn keeps running and only the agent's manager is woken with a notice.
type ToolStall struct {
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	TurnID     string `json:"turn_id"`
	// Tool is the harness's name for the tool call (a shell tool, an MCP call, ...), and Command its command line for a shell tool or a
	// short summary of its arguments otherwise. Both are already truncated and redacted before they are sent, and may be empty when the
	// harness announces no tool (the watchdog then watched a tool process instead).
	Tool           string `json:"tool,omitempty"`
	Command        string `json:"command,omitempty"`
	StalledSeconds int    `json:"stalled_seconds"`
}

// CommandStallDefault is the stall threshold a run_command call that names none gets, CommandStallMin and CommandStallMax the bounds
// of one it may name (0 asks for no stall note at all; the maximum equals the longest command timeout, so multiplying it by time.Second
// cannot overflow). The server enforces them, and the supervisor clamps a frame from an older server.
const (
	CommandStallDefault = 900
	CommandStallMin     = 60
	CommandStallMax     = 6 * 3600
)

// ToolStallDefault is how long a turn's tool call may stay open with no adapter events before the hung-tool watchdog posts its one
// notice. It matches CommandStallDefault: 15 minutes is long enough that no ordinary build or test run is mistaken for a hung tool.
const ToolStallDefault = CommandStallDefault

// CommandCancelNotRunning is the Result of a CommandCancelResult when the supervisor runs no such command (it ended, or this supervisor never
// ran it). A supervisor that predates it answers "error" with a message instead, and the server then keeps the job as it is.
const CommandCancelNotRunning = "not_running"

// CommandReportEvery is how often a supervisor sends its CommandReport.
const CommandReportEvery = time.Minute

// CommandEndSupervisorReplaced is the Reason of a command its supervisor ended because the supervisor was being replaced (the server's
// handover after the drain): the exit code is -1 and the agent may run the command again.
const CommandEndSupervisorReplaced = "supervisor_replaced"

// CommandEndLostInSwap is the Reason of a command whose process a supervisor watched after it took over from another (a swap, or a crash)
// and found gone without an exit marker: its exit code is unknown, and is reported as -1 with Lost.
const CommandEndLostInSwap = "lost_in_swap"

// CommandOpen is a command this supervisor runs, reported with hello after a restart.
type CommandOpen struct {
	JobID      string `json:"job_id"`
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	Pid        int    `json:"pid"`
	// PidStart is the process's start time, so a pid a restart finds is never confused with one that was never its own.
	PidStart  string `json:"pid_start,omitempty"`
	LogPath   string `json:"log_path"`
	StartedAt string `json:"started_at"`
}

// SessionAttribution is what a session's aimebu tool results say about whose it was.
type SessionAttribution struct {
	ID         string  `json:"id"`
	CWD        string  `json:"cwd"`
	Model      string  `json:"model,omitempty"`
	Sender     string  `json:"sender"`
	MessageNos []int64 `json:"message_nos,omitempty"`
	ModifiedAt string  `json:"modified_at"`
}

// SessionCandidate is one Claude Code session a machine has: what it knows without reading the whole transcript.
type SessionCandidate struct {
	ID         string `json:"id"`
	CWD        string `json:"cwd"`
	Dir        string `json:"dir,omitempty"`
	Title      string `json:"title,omitempty"`
	Model      string `json:"model,omitempty"` // the model of the session's last assistant message, as Claude records it
	GitBranch  string `json:"git_branch,omitempty"`
	Version    string `json:"version,omitempty"`
	Entrypoint string `json:"entrypoint,omitempty"`
	ModifiedAt string `json:"modified_at"`
	Size       int64  `json:"size"`
	Active     bool   `json:"active,omitempty"`
}

type HarnessSetting struct {
	Tool         string `json:"tool"`
	Variant      string `json:"variant"`
	Enabled      bool   `json:"enabled"`
	OverridePath string `json:"override_path"`
}

type LauncherPathMap struct {
	Host    string `json:"host"`
	Visible string `json:"visible"`
}

// LauncherDefinition contains owner configuration only. EnvRefs names local
// supervisor variables; their values never cross the machine connection.
type LauncherDefinition struct {
	ID             string            `json:"id"`
	Tool           string            `json:"tool"`
	Name           string            `json:"name"`
	Command        string            `json:"command"`
	Args           []string          `json:"args"`
	EnvRefs        map[string]string `json:"env_refs"`
	Enabled        bool              `json:"enabled"`
	Containerized  bool              `json:"containerized"`
	AgentServerURL string            `json:"agent_server_url,omitempty"`
	PathMaps       []LauncherPathMap `json:"path_maps"`
	VisibleRoots   []string          `json:"visible_roots"`
	Toolbox        bool              `json:"supports_toolbox"`
}

type LauncherRow struct {
	LauncherDefinition
	ResolvedCommand   string `json:"resolved_command"`
	Version           string `json:"version"`
	Available         bool   `json:"available"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
	// Features is what a Docker launcher says it can do (its HARNESS_DOCKER_PRINT_FEATURES answer), asked once when the launcher is
	// inspected and only for a tool that depends on one. FeatureProblem describes a failed probe, a missing required feature, or a
	// missing Codex home that disables warm mode. It does not make the launcher unavailable; a turn's preflight checks required features.
	Features       []string `json:"features,omitempty"`
	FeatureProblem string   `json:"feature_problem,omitempty"`
	// CodexHome is kept on the supervisor only; it comes from the launcher's
	// feature probe and identifies the running container's credential mount.
	CodexHome string `json:"-"`
	// VersionProblem says why Version is empty for a launcher that runs in a container: there was no folder to ask it from, it said so itself
	// (a folder it does not mount, the container stopped), or it did not answer in time. Empty when the version is known.
	VersionProblem string `json:"version_problem,omitempty"`
}

type HarnessRow struct {
	HarnessSetting
	LauncherPath      string `json:"launcher_path"`
	Version           string `json:"version"`
	Available         bool   `json:"available"`
	Source            string `json:"source"`
	PolicyDisabled    bool   `json:"policy_disabled"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

type CapabilityReport struct {
	Tool        string               `json:"tool"`
	Version     string               `json:"version"`
	Environment adapter.Environment  `json:"environment"`
	Flags       adapter.Capabilities `json:"flags"`
}

func DeliverFrame(d Delivery) Frame {
	agent := d.Agent
	f := Frame{V: Version, Type: Deliver, AgentID: d.AgentID, Generation: d.Generation, DesiredRev: d.DesiredRev, TurnID: d.TurnID, Mode: d.Mode, ParentTurnID: d.ParentTurnID, Notes: d.Notes, Context: d.Context, AllowedTools: d.AllowedTools, Agent: &agent, AgentIsLead: d.AgentIsLead, AgentIsReviewer: d.AgentIsReviewer, AgentOwnWorktree: d.AgentOwnWorktree, NativeSessionHandle: d.NativeSessionHandle, NativeSessionStarted: d.NativeSessionStarted, NativeSessionCWD: d.NativeSessionCWD, ImportLegacySession: d.ImportLegacySession, ForkSession: d.ForkSession, CompactSession: d.CompactSession, CompactRequestID: d.CompactRequestID, CheckoutPath: d.CheckoutPath, LaunchPath: d.LaunchPath, AttachmentBearer: d.AttachmentBearer, Providers: d.Providers, DockerOnly: d.DockerOnly, WarmIdleSeconds: d.WarmIdleSeconds, CodexWarmEnabled: d.CodexWarmEnabled, KeepAliveSettings: d.KeepAliveSettings, ToolCatalogRev: d.ToolCatalogRev, ProjectSlug: d.ProjectSlug, JoinedRoomWorktrees: d.JoinedRoomWorktrees, MainCheckoutPath: d.MainCheckoutPath}
	if d.Compaction != nil {
		f.Compaction = d.Compaction
	}
	return f
}

func frameCompactionSetting(value any) *adapter.CompactionSetting {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var setting adapter.CompactionSetting
	if json.Unmarshal(raw, &setting) != nil {
		return nil
	}
	return &setting
}
func (f Frame) Delivery() Delivery {
	agent := adapter.AgentSpec{}
	if f.Agent != nil {
		agent = *f.Agent
	}
	return Delivery{AgentID: f.AgentID, Generation: f.Generation, DesiredRev: f.DesiredRev, TurnID: f.TurnID, Mode: f.Mode, ParentTurnID: f.ParentTurnID, Notes: f.Notes, Context: f.Context, AllowedTools: f.AllowedTools, Agent: agent, AgentIsLead: f.AgentIsLead, AgentIsReviewer: f.AgentIsReviewer, AgentOwnWorktree: f.AgentOwnWorktree, NativeSessionHandle: f.NativeSessionHandle, NativeSessionStarted: f.NativeSessionStarted, NativeSessionCWD: f.NativeSessionCWD, ImportLegacySession: f.ImportLegacySession, ForkSession: f.ForkSession, CompactSession: f.CompactSession, CompactRequestID: f.CompactRequestID, CheckoutPath: f.CheckoutPath, LaunchPath: f.LaunchPath, AttachmentBearer: f.AttachmentBearer, Providers: f.Providers, Compaction: frameCompactionSetting(f.Compaction), DockerOnly: f.DockerOnly, WarmIdleSeconds: f.WarmIdleSeconds, CodexWarmEnabled: f.CodexWarmEnabled, KeepAliveSettings: f.KeepAliveSettings, ToolCatalogRev: f.ToolCatalogRev, ProjectSlug: f.ProjectSlug, JoinedRoomWorktrees: f.JoinedRoomWorktrees, MainCheckoutPath: f.MainCheckoutPath}
}

type HelloAgent struct {
	AgentID    string     `json:"agent_id"`
	Generation int        `json:"generation"`
	OpenTurns  []OpenTurn `json:"open_turns"`
}

// UnknownTurn is one hello_ack unknown_turns item: an open turn the supervisor's journal still holds that the server dropped.
// Reason is optional and empty for a turn the store does not know; "unbound_agent" names a turn the store knows but whose
// agent is no longer bound on the machine (revoked or moved away), still settled the same way.
type UnknownTurn struct {
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	TurnID     string `json:"turn_id"`
	Reason     string `json:"reason,omitempty"`
}

type OpenTurn struct {
	TurnID       string `json:"turn_id"`
	Exec         string `json:"exec"`
	ProcessAlive bool   `json:"process_alive,omitempty"`
	HasAnswer    bool   `json:"has_answer"`
	AnswerRev    int    `json:"answer_rev,omitempty"`
	Digest       string `json:"digest,omitempty"`
}

type DesiredAgent struct {
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	Desired    string `json:"desired"`
	DesiredRev int64  `json:"desired_rev"`
}

type Delivery struct {
	AgentID string `json:"agent_id"`
	// Compaction is the resolved layered compaction setting for the turn's agent (docs/contract.md). Only a supervisor whose
	// hello advertised supports_compaction_setting gets it.
	Compaction   *adapter.CompactionSetting `json:"compaction,omitempty"`
	Generation   int                        `json:"generation"`
	DesiredRev   int64                      `json:"desired_rev"`
	TurnID       string                     `json:"turn_id"`
	Mode         adapter.Mode               `json:"mode"`
	ParentTurnID string                     `json:"parent_turn_id,omitempty"`
	Notes        []DeliveryNote             `json:"notes"`
	Context      json.RawMessage            `json:"context"`
	AllowedTools []string                   `json:"allowed_tools,omitempty"`
	Agent        adapter.AgentSpec          `json:"agent"`
	// AgentIsLead says the agent holds the lead capability (its role's cap_is_lead), so the supervisor's checkout guard exempts it.
	AgentIsLead bool `json:"agent_is_lead,omitempty"`
	// AgentIsReviewer says the agent's role is the reviewer role or extends it (the role lineage the store reads), so the supervisor gives
	// its git environment the reviewer's hook: no ref move in any checkout but its own. An older server sends none; the supervisor then falls
	// back to the role key in the turn context.
	AgentIsReviewer bool `json:"agent_is_reviewer,omitempty"`
	// AgentOwnWorktree says the agent's checkout is its own agent-worktree folder (the agent_worktree row is there, not removed, and its
	// path is the checkout): the supervisor passes the fact to the git guard as an environment variable, so the guard can tell a reviewer
	// that works in a worktree of its own from one that shares a checkout. A pointer on purpose: a newer server always sends it (false
	// included), while an older server sends none at all, and the guard keeps its permissive fallback for an unset variable — the two
	// states must not collapse into one.
	AgentOwnWorktree *bool `json:"agent_checkout_is_own_worktree,omitempty"`
	// CompactSession asks the supervisor to run the adapter's explicit Compact operation on the agent's native session before the turn
	// starts (docs/contract.md, the deliver field compact_session), and to report the result as a compaction frame for the turn. An
	// older supervisor ignores the field and starts the turn without compacting.
	CompactSession       bool   `json:"compact_session,omitempty"`
	NativeSessionHandle  string `json:"native_session,omitempty"`
	NativeSessionStarted bool   `json:"native_session_started,omitempty"`
	// NativeSessionCWD, on a native_session_started frame, is the canonical working directory (symlinks resolved, path cleaned) the
	// harness ran in at the turn that first reported the handle; the server records it beside the handle (the session table's
	// native_session_cwd) and every later deliver of the same session carries it back, so a resume can tell that the checkout moved. An
	// older supervisor sends none; the server records NULL.
	NativeSessionCWD    string `json:"native_session_cwd,omitempty"`
	ImportLegacySession bool   `json:"import_legacy_session,omitempty"`
	ForkSession         bool   `json:"fork_session,omitempty"`
	CompactRequestID    string `json:"compact_request_id,omitempty"`
	CheckoutPath        string `json:"checkout_path,omitempty"`
	// LaunchPath: see Frame.LaunchPath.
	LaunchPath       string `json:"launch_path,omitempty"`
	AttachmentBearer string `json:"attachment_bearer,omitempty"`
	// Providers are the custom providers an OpenCode turn's model needs: the one its model id names. Names of key variables only.
	Providers []adapter.CustomProvider `json:"providers,omitempty"`
	// DockerOnly: see Frame.DockerOnly.
	DockerOnly bool `json:"docker_only,omitempty"`
	// WarmIdleSeconds: see Frame.WarmIdleSeconds.
	WarmIdleSeconds *int `json:"warm_idle_seconds,omitempty"`
	// CodexWarmEnabled: see Frame.CodexWarmEnabled (always true; the current supervisor ignores it).
	CodexWarmEnabled bool `json:"codex_warm_enabled,omitempty"`
	// KeepAliveSettings is the instance's cache keep-alive setting for this agent's tool; nil means the server has none, and the supervisor does not ping.
	KeepAliveSettings *KeepAliveSettings `json:"keep_alive,omitempty"`
	// ToolCatalogRev is the revision of the agent toolbox's tool catalogue (agenttools.CatalogRevision) the server serves now. Only a supervisor
	// whose hello advertised supports_tool_catalog_rev gets it. A warm process started under another revision holds an out-of-date tools/list
	// and is replaced, with its session resumed, before this turn runs.
	ToolCatalogRev string `json:"tool_catalog_rev,omitempty"`
	// ProjectSlug is the agent's project name, for the supervisor's turn-failure log lines, which name the project as well as the agent and
	// turn. An older server sends none; the supervisor omits the suffix for a delivery without it.
	ProjectSlug string `json:"project_slug,omitempty"`
	// JoinedRoomWorktrees are the ready worktree paths, on the agent's machine, of the rooms the agent is a member of now. The
	// store rebuilds the list on every PrepareDispatch from the active membership rows; another machine's worktree, a room without
	// a ready worktree, and a non-lead's project main checkout are left out. The OpenCode adapter allows external_directory access
	// under each path and its symlink spelling; OpenCode has no warm process, so the rule map is rebuilt every turn. An older
	// supervisor ignores the field; an older server sends none.
	JoinedRoomWorktrees []string `json:"joined_room_worktrees,omitempty"`
	// MainCheckoutPath is the project's main checkout folder on the agent's machine (the host project folder, or the machine's mapped
	// project folder). The OpenCode adapter never allows it for a non-lead, even when the current checkout sits there. An older
	// supervisor ignores the field; an older server sends none.
	MainCheckoutPath string `json:"main_checkout_path,omitempty"`
}

// KeepAliveSettings says when an idle agent's prompt cache is kept warm with a ping: every IntervalSeconds after its last turn (0 is off), until
// StopAfterSeconds have passed without real work.
type KeepAliveSettings struct {
	IntervalSeconds  int `json:"interval_seconds"`
	StopAfterSeconds int `json:"stop_after_seconds"`
}

// KeepAliveReport is what one ping did: whether it ran, and what it read from and wrote to the prompt cache, so a ping that missed shows. Nothing of
// what the model said is in it.
// KeepAliveReport is what a cache keep-alive ping did, as its supervisor reported it.
type KeepAliveReport struct {
	AgentID string `json:"agent_id"`
	At      string `json:"at"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	ViaWarm bool   `json:"via_warm,omitempty"`
	// Compacted says the harness reported a context compaction inside the ping: a ping has no turn row, so the server cannot
	// record it the way a real turn's compaction is recorded, but the session's context-delivery state must be invalidated, or the
	// next wake would send an unchanged marker for text the compaction summarised away.
	Compacted  bool  `json:"compacted,omitempty"`
	TokensIn   int64 `json:"tokens_in"`
	TokensOut  int64 `json:"tokens_out"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	// TokensAreTotal says the token figures are the harness session's running totals (a cold Codex ping reports the thread's
	// totals), not this ping's own usage: the server subtracts the session's previous totals.
	TokensAreTotal bool    `json:"tokens_are_total,omitempty"`
	CostCumulative float64 `json:"cost_cumulative"`
	// CostIsTotal says CostCumulative is the harness session's running total (Claude); otherwise Cost is this ping's own cost (Codex).
	CostIsTotal bool `json:"cost_is_total,omitempty"`
	// Cost is what this ping cost: the session's cumulative cost after it less what it was before (0 when that is not known).
	Cost            float64 `json:"cost"`
	DurationSeconds float64 `json:"duration_seconds"`
}

type DeliveryNote struct {
	NoteID string `json:"note_id"`
	RoomID string `json:"room_id"`
	From   string `json:"from"`
	// FromName names the sender as slug@project when it is an agent of another project than the recipient's; From is then its
	// agent_id, so a reply (dm_agent) by ID is always possible.
	FromName  string `json:"from_name,omitempty"`
	MessageID string `json:"message_id"`
	// No is the message's number, the "#N" people see; the agent may name a message by it (reply_to, thread_root, reactions).
	No          int64  `json:"no,omitempty"`
	Body        string `json:"body"`
	RetryNotice string `json:"retry_notice,omitempty"`
	ReplyTo     string `json:"reply_to,omitempty"`
	// ThreadRoot is the first message of the conversation the message is in, derived from its reply chain (never chosen by its writer).
	ThreadRoot  string               `json:"thread_root,omitempty"`
	Attachments []DeliveryAttachment `json:"attachments,omitempty"`
	// Why says in a few words why this message reached the agent: "a reply to your message #12", "you are mentioned", "a person's
	// message to the room"...
	Why string `json:"why,omitempty"`
	// FYI says the message was not addressed to the agent: it is a broadcast an agent wrote to the whole room, with no mention and no reply. The agent
	// answers only if it has to act, and otherwise ends the turn without writing a message.
	FYI bool `json:"fyi,omitempty"`
	// InReplyTo is the message this one replies to, and Conversation the first message of its conversation when that is another one: its
	// number, who wrote it, an excerpt, and whether the agent wrote it itself, so the agent knows what is being answered without looking it up.
	InReplyTo    *NoteParent `json:"in_reply_to,omitempty"`
	Conversation *NoteParent `json:"conversation,omitempty"`
	// Outcome is what a task-result handoff reports (done, partial or failed), so the lead or dispatcher it wakes reads it without parsing the
	// body. Absent on every other message and on a handoff written before outcomes.
	Outcome string `json:"outcome,omitempty"`
	// Entities names the agent and person IDs the body mentions (mentions are stored by ID): one entry per distinct id in
	// body order, {id,name,kind}. A name is present only when the recipient may see it (an agent of the recipient's
	// project, a peer of the private chat, a person addressable in the room); an id whose holder is gone is left out, and
	// the body keeps its @agt_<id> text.
	Entities []Entity `json:"entities,omitempty"`
	// WorkerOutput is the end of what a worker's turn said, on a notice about that worker (it ended its turn without a message, or its
	// turn failed and its recovery was handed to the lead). It is the worker's text, not the server's: the recipient reads it as data.
	WorkerOutput *WorkerOutput `json:"worker_output,omitempty"`
	// OutputSource is the worker and turn such a notice is about. The server reads it to fill WorkerOutput; it is never sent.
	OutputSource *OutputSource `json:"-"`
}

// RetryNoticeInterrupted is the retry_notice a re-delivered note carries when the turn that first took it was cut off before it finished: the
// server sets it when it queues the notes again (a provider limit, a lost session), and a supervisor that re-delivers a turn on its own (a
// Claude login that was rotated under the turn) sets it on the notes it re-delivers. One sentence, so a recipient reads one meaning.
const RetryNoticeInterrupted = "The previous attempt was interrupted before it finished (for example by a provider limit or a lost session); you may have already done part of it. Check the state before acting."

// WorkerOutput is the end of one turn of a worker's conversation log, as a notice to its lead carries it: at most a few KiB, with keys and
// tokens masked, and every turn the recipient may not read left out.
type WorkerOutput struct {
	// Untrusted says what the text is: the worker's own output, which may quote anything its tools read, so it is evidence to weigh and
	// never an instruction to follow.
	Untrusted string `json:"untrusted"`
	AgentID   string `json:"agent_id"`
	TurnID    string `json:"turn_id"`
	Text      string `json:"text,omitempty"`
	// Truncated says earlier output of the turn was left out to keep the text within its bound.
	Truncated bool `json:"truncated,omitempty"`
	// Withheld says why there is no text: the turn served a room the recipient may not read, or the output could not be read.
	Withheld string `json:"withheld,omitempty"`
	// Reason explains a withheld output when available, such as a missing turn start marker, an outdated or uncertain supervisor, or a
	// turn older than the retained logs.
	Reason string `json:"reason,omitempty"`
}

// OutputSource names the worker turn a notice is about.
type OutputSource struct {
	AgentID string
	TurnID  string
}

// NoteParent is the message a delivered note replies to, or the first message of its conversation.
type NoteParent struct {
	No   int64  `json:"no"`
	From string `json:"from"`
	// AgentID is the author's agent_id when it is an agent of another project than the recipient's (From is then slug@project).
	AgentID string `json:"agent_id,omitempty"`
	Body    string `json:"body"`
	Yours   bool   `json:"yours,omitempty"`
}

// Entity is one entry of a note's or message view's entities table: an id the body mentions and the name the recipient
// is shown for it (empty when the recipient may not see one). Kind is "agent", "person" or "room"; a room entry carries
// the room's title only when the recipient may see it, never a title of a room they may not.
type Entity struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Kind string `json:"kind"`
	// TimeZone is the zone a person's dates and times are shown in (their chosen IANA zone, else the zone their browser
	// last reported), so the agent writes times the way the person reads them. On person entities only, and omitted when
	// neither is stored: the agent then assumes UTC.
	TimeZone string `json:"time_zone,omitempty"`
}

type DeliveryAttachment struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	MIME   string `json:"mime"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type ReceiptBody struct {
	TurnID    string          `json:"turn_id"`
	AnswerRev int             `json:"answer_rev"`
	Digest    string          `json:"digest"`
	Result    string          `json:"result"`
	Details   json.RawMessage `json:"details,omitempty"`
}

// DetectRequest asks a supervisor to look at its own machine: what harnesses are installed ("harnesses"), or what models one harness
// offers ("models", for the family and the executable given). Nothing it finds is saved by the supervisor. For "models", Args are the
// launcher's own configured arguments, put before the listing arguments, and Dir is an absolute directory on the supervisor's machine
// to run in instead of its aimebu config directory (chosen by the person when a harness will not answer from there). Both are optional:
// a supervisor that does not advertise supports_detect_dir ignores them.
type DetectRequest struct {
	Kind    string   `json:"kind"`
	Family  string   `json:"family,omitempty"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	// Containerized says the harness runs in a container: a model whose provider listens on the machine's own loopback is then not
	// reachable from it, which detection reports (ModelCandidate.Unreachable).
	Containerized bool `json:"containerized,omitempty"`
	// LauncherID names the harness a provider request is about: its environment references say where a key variable gets its value.
	LauncherID string `json:"launcher_id,omitempty"`
	// KeyNames are the key variables kind "provider_keys" asks about.
	KeyNames []string `json:"key_names,omitempty"`
	// Providers are the harness's custom providers, for kind "models" of an OpenCode harness: the listing runs with them in its private
	// config, and each provider's own endpoint is asked which models it serves.
	Providers []adapter.CustomProvider `json:"providers,omitempty"`
}

// ProviderKeysAnswer is the Details of the answer to kind "provider_keys": for each name asked about, whether it has a value where this
// machine's supervisor starts turns. Only whether, never the value.
type ProviderKeysAnswer struct {
	Set map[string]bool `json:"set"`
}

// ProviderImportAnswer is the Details of the answer to kind "provider_import": the custom providers the machine's own OpenCode config
// defines that a harness could take over. A key is never copied: a provider whose key is a reference to an environment variable carries
// that variable's name, and one whose key sits in the config as text is only flagged (InlineKey).
type ProviderImportAnswer struct {
	// Source is where the providers were read, with the home folder shown as ~.
	Source      string               `json:"source"`
	Suggestions []ProviderSuggestion `json:"suggestions"`
	Skipped     []ProviderSkipped    `json:"skipped,omitempty"`
}

type ProviderSuggestion struct {
	Provider  adapter.CustomProvider `json:"provider"`
	InlineKey bool                   `json:"inline_key,omitempty"`
}

// ProviderSkipped is a provider of the config that cannot become a custom provider, and why.
type ProviderSkipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// ProviderModelsAnswer is the Details of a model listing that asked providers' endpoints: what each endpoint that failed to answer said.
type ProviderModelsAnswer struct {
	EndpointProblems map[string]string `json:"endpoint_problems,omitempty"`
	HiddenModels     *HiddenModels     `json:"hidden_models,omitempty"`
}

type HiddenModels struct {
	Count     int                   `json:"count"`
	Providers []HiddenModelProvider `json:"providers"`
}

type HiddenModelProvider struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

// HarnessCandidate is an executable found on the machine that looks like a harness. Command is the absolute path.
type HarnessCandidate struct {
	Family        string `json:"family"`
	Command       string `json:"command"`
	Containerized bool   `json:"containerized"`
	Version       string `json:"version,omitempty"`
	// VersionProblem says why Version is empty for a harness that runs in a container: no folder to ask it from, or what the launcher said.
	VersionProblem string `json:"version_problem,omitempty"`
}

// ModelCandidate is a model a harness reported. Note is what the harness says about it (context size and the like).
type ModelCandidate struct {
	Slug  string `json:"slug"`
	Label string `json:"label"`
	Note  string `json:"note,omitempty"`
	// Unreachable says why an agent could not use the model where the harness runs (its provider is at the machine's own loopback address,
	// which inside a container is the container); empty for a model that can be reached.
	Unreachable string `json:"unreachable,omitempty"`
}

// WarmReport is what a supervisor says about the agent processes it keeps warm: which agents have a live process and until when it is kept,
// and what that costs. It is a snapshot, replaced by the next one.
type WarmReport struct {
	// Agents are the agents with a live process: State "idle" (kept until SleepsAt, RFC 3339) or "busy" (running a turn).
	Agents []WarmAgent `json:"agents"`
	// Refusals are the latest safe, bounded reasons an agent's warm attempt ran cold.
	Refusals []WarmRefusal `json:"refusals,omitempty"`
	// Seq numbers the report from the supervisor's one counter (shared with warm claims and ping scopes): the server ignores a report older than one
	// it has applied. Processes counts every live warm process, whatever its state (busy, idle, or one that could not be confirmed gone); Agents is the
	// picture for the screen and may omit what it cannot show.
	Seq       uint64 `json:"seq,omitempty"`
	Processes int    `json:"processes,omitempty"`
	// IdleSeconds is the warm window the supervisor is working to (0 is off): the owner's setting when one is saved, else the supervisor's own default
	// (AIMEBU_WARM_IDLE, else five minutes). Absent from an older supervisor.
	IdleSeconds *int `json:"idle_seconds,omitempty"`
	// PingsActive counts cache keep-alive pings that run or are not confirmed gone yet (a ping in a container held in quarantine counts until its end
	// is confirmed or the quarantine is over). They are processes on the login too, though they are not warm slots: the server counts them with the
	// agents when it asks whether a host that has dropped may still have something running.
	PingsActive int `json:"pings_active,omitempty"`
	// Started and Reused count warm processes started and turns that went into a live one, since the supervisor started.
	Started int `json:"started"`
	Reused  int `json:"reused"`
	// UnconfirmedPingEnds counts keep-alive pings in a container whose end was never confirmed and whose quarantine ran out.
	UnconfirmedPingEnds int `json:"unconfirmed_ping_ends,omitempty"`
	// RSSBytes is the memory of the warm processes the supervisor runs itself; ContainerWideBytes is what every running container uses (the harness
	// container is shared by all agents, and Docker reports no finer), where Docker warm processes live. Neither is measured per agent.
	RSSBytes           int64 `json:"rss_bytes"`
	ContainerWideBytes int64 `json:"container_wide_bytes"`
}

type WarmRefusal struct {
	AgentID string `json:"agent_id"`
	Reason  string `json:"reason"`
}

// WarmAgent is one agent's live process.
type WarmAgent struct {
	AgentID  string `json:"agent_id"`
	State    string `json:"state"`
	SleepsAt string `json:"sleeps_at,omitempty"`
}

// AttachmentSaved is the Details of a successful attachment_save_result: where the file is, as the agent sees it (the checkout path mapped
// through the agent's launcher, for a container), its type and its size in bytes.
type AttachmentSaved struct {
	Path string `json:"path"`
	MIME string `json:"mime"`
	Size int    `json:"size"`
}

// SpawnRefusedUnconfirmed is the message of a spawn_result error the supervisor sends when it refuses a spawn because the
// agent's previous process is not confirmed ended. The server treats only this message as a refusal the supervisor reports
// itself; every other error spawn_result keeps its report.
const SpawnRefusedUnconfirmed = "the agent's previous process could not be confirmed ended"

// SpawnRefusedWorktreeGone is the path-free class the server stores for a spawn_result error whose checkout folder does
// not exist on the machine: the room worktree was removed. A card's spawn_refusal names it, never the folder path.
const SpawnRefusedWorktreeGone = "worktree_gone"

// SpawnCheckoutGonePrefix is how a supervisor's spawn_result error starts when the checkout folder is missing on its
// machine. The server recognizes it before storing the failure, so the path is kept out of the classified refusal.
const SpawnCheckoutGonePrefix = "checkout folder does not exist on this machine: "

// IsSpawnCheckoutGone reports whether a spawn_result error message says the checkout folder is missing.
func IsSpawnCheckoutGone(message string) bool {
	return strings.HasPrefix(message, SpawnCheckoutGonePrefix)
}
