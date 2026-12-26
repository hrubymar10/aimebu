package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

var ErrCommandInvalid = errors.New("invalid command")
var ErrCommandLimit = errors.New("command limit")

const (
	// CommandMaxPerAgent is how many commands one agent may have queued or running at once. A long command runs outside its turn, so more of
	// them at once is just contention on one checkout.
	CommandMaxPerAgent = 2
	// CommandTimeoutDefault is the timeout a command gets when its caller names none, and CommandTimeoutMax the longest one that may ask for.
	CommandTimeoutDefault = 3600
	CommandTimeoutMax     = 6 * 3600
	// CommandMaxCmdBytes bounds one command line; CommandMaxTailBytes bounds the tail a wake note carries (the whole output stays on disk).
	CommandMaxCmdBytes  = 8 << 10
	CommandMaxTailBytes = 8 << 10
	// CommandUnconfirmedWindow is how long a job may wait for its machine to confirm its start before the server infers anything: the run
	// request's 30-second timeout and a margin. CommandUnconfirmedMax is the longest an unconfirmed job holds one of its agent's slots,
	// whatever the machine's connection does.
	CommandUnconfirmedWindow = 60 * time.Second
	CommandUnconfirmedMax    = 10 * time.Minute
)

// An end the server infers, rather than one the machine reported, is recorded with one of these errors and the row's inferred flag set.
// The machine's own evidence (a late start, a reported end) still corrects it, so an inference never hides what really happened.
const (
	commandNeverStarted = "the machine never started this command"
	// CommandCancelledBeforeStart is the error of a job cancelled before its machine confirmed its start: the server closed the row
	// itself (a cancel_command of a queued job, or a stop with cancel_commands), and the machine's own evidence may still replace it.
	CommandCancelledBeforeStart = "cancelled before the machine confirmed its start"
)

// CommandJob is one long command an agent started outside its turn. It runs under the supervisor in the agent's own checkout, and its
// completion wakes the agent with a note.
type CommandJob struct {
	ID         string `json:"id"`
	AgentID    string `json:"agent_id"`
	Generation int    `json:"generation"`
	MachineID  string `json:"machine_id"`
	// JournalID names the supervisor instance that holds the job: set when the job is created (the machine's last accepted journal when
	// the caller names none). It is never shown to an agent.
	JournalID      string `json:"-"`
	ProjectID      string `json:"project_id"`
	RoomID         string `json:"room_id"`
	Label          string `json:"label,omitempty"`
	Cmd            string `json:"cmd"`
	Cwd            string `json:"cwd"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	State          string `json:"state"`
	ExitCode       *int   `json:"exit_code,omitempty"`
	LogPath        string `json:"log_path"`
	VisibleLogPath string `json:"visible_log_path,omitempty"`
	VisibleCwd     string `json:"visible_cwd,omitempty"`
	LogBytes       int64  `json:"log_bytes,omitempty"`
	TailTruncated  bool   `json:"tail_truncated,omitempty"`
	Error          string `json:"error,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	EndedAt        string `json:"ended_at,omitempty"`
	CreatedAt      string `json:"created_at"`
	// CheckoutPath is where the agent works; the job's log is written beneath it, in the git-excluded runtime state the agent can open.
	CheckoutPath string `json:"-"`
	// Inferred says the server recorded this job's end on its own inference, not on the machine's report: only an inferred end gives
	// way to the machine's evidence. Not shown to an agent.
	Inferred bool `json:"-"`
	// NoteMessageID is the completion note the end woke the agent with, kept so a replacement of an inferred lost can rewrite that
	// one note in place instead of posting a second one. Not shown to an agent.
	NoteMessageID string `json:"-"`
}

// RunningCommand is a long command (run_command) still running, as the room views show it to a person: enough to say what is
// running and for how long, and how far behind the shared test lock it stands.
type RunningCommand struct {
	ID string `json:"id"`
	// AgentID is empty on an agent card (the card's own agent runs it) and set on a room's or member list.
	AgentID string `json:"agent_id,omitempty"`
	Label   string `json:"label,omitempty"`
	Cmd     string `json:"cmd,omitempty"`
	// StartedAt is empty until the machine confirmed the start.
	StartedAt string `json:"started_at,omitempty"`
	// Queue is the position scripts/test-lock.sh reports while it waits (the server parses the tail of the command's log),
	// zero when the command is not waiting on the lock or the server cannot read its log.
	Queue int `json:"queue,omitempty"`
	// MachineID and Host say where the command runs, for the server's log reader (the tail it parses for Queue): a command
	// on the host can be read directly; a remote one needs a machine request. Not part of any answer.
	MachineID string `json:"-"`
	Host      bool   `json:"-"`
}

const commandColumns = `id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,
	state,exit_code,log_path,visible_log_path,visible_cwd,log_bytes,tail_truncated,COALESCE(error,''),COALESCE(started_at,''),COALESCE(ended_at,''),created_at,COALESCE(journal_id,''),inferred,COALESCE(note_message_id,'')`

func scanCommand(row interface{ Scan(...any) error }) (CommandJob, error) {
	var job CommandJob
	var exitCode sql.NullInt64
	err := row.Scan(&job.ID, &job.AgentID, &job.Generation, &job.MachineID, &job.ProjectID, &job.RoomID,
		&job.Label, &job.Cmd, &job.Cwd, &job.TimeoutSeconds, &job.State, &exitCode, &job.LogPath,
		&job.VisibleLogPath, &job.VisibleCwd, &job.LogBytes, &job.TailTruncated, &job.Error, &job.StartedAt, &job.EndedAt, &job.CreatedAt, &job.JournalID,
		&job.Inferred, &job.NoteMessageID)
	if err != nil {
		return CommandJob{}, err
	}
	if exitCode.Valid {
		code := int(exitCode.Int64)
		job.ExitCode = &code
	}
	return job, nil
}

// validateCommand normalizes and bounds one command request.
func validateCommand(job CommandJob) (CommandJob, error) {
	job.Label = strings.TrimSpace(job.Label)
	job.Cmd = strings.TrimSpace(job.Cmd)
	job.Cwd = strings.TrimSpace(job.Cwd)
	if job.Cmd == "" || len(job.Cmd) > CommandMaxCmdBytes {
		return CommandJob{}, fmt.Errorf("%w: cmd is required and at most %d bytes", ErrCommandInvalid, CommandMaxCmdBytes)
	}
	if utf8.RuneCountInString(job.Label) > 80 {
		return CommandJob{}, fmt.Errorf("%w: label is at most 80 characters", ErrCommandInvalid)
	}
	if job.Cwd == "" {
		job.Cwd = "."
	}
	if strings.Contains(job.Cwd, "\x00") || (!filepathIsAbsolute(job.Cwd) && !CommandCwdInside(job.Cwd)) {
		return CommandJob{}, fmt.Errorf("%w: cwd must stay inside the agent's checkout", ErrCommandInvalid)
	}
	if !filepathIsAbsolute(job.Cwd) {
		job.Cwd = path.Clean(job.Cwd)
	}
	if job.TimeoutSeconds == 0 {
		job.TimeoutSeconds = CommandTimeoutDefault
	}
	if job.TimeoutSeconds < 1 || job.TimeoutSeconds > CommandTimeoutMax {
		return CommandJob{}, fmt.Errorf("%w: timeout_seconds is between 1 and %d", ErrCommandInvalid, CommandTimeoutMax)
	}
	return job, nil
}

// CommandCwdInside says whether a command's cwd, relative to the agent's checkout, stays inside it: not absolute, and not "..", "./.." or
// "a/../.." once cleaned.
func CommandCwdInside(cwd string) bool {
	if cwd == "" {
		return true
	}
	if filepathIsAbsolute(cwd) || strings.Contains(cwd, "\x00") {
		return false
	}
	clean := path.Clean(cwd)
	return clean != ".." && !strings.HasPrefix(clean, "../")
}

// filepathIsAbsolute is filepath.IsAbsolute without importing the package here: a Windows drive path is absolute too.
func filepathIsAbsolute(path string) bool {
	return strings.HasPrefix(path, "/") || (len(path) > 1 && path[1] == ':')
}

// commandLogPath is where one job's log lives: beneath the agent's checkout, in the runtime state no commit carries.
func commandLogPath(checkout, jobID string) string {
	return strings.TrimRight(checkout, "/") + "/" + path.Join(runtimeignore.RuntimeComponents("commands")...) + "/" + jobID + ".log"
}

// CreateCommandJob stores a new job for the caller. The request key makes a retried tool call return the job it already made.
// CommandJobRequestReplay returns the stored job of an Idempotency-Key before the server checks disk admission, so a keyed retry
// of an already created command returns its result instead of a new refusal. A different digest is ErrConflict.
func (s *Store) CommandJobRequestReplay(ctx context.Context, actorKind, actorID, key, digest string) (CommandJob, bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return CommandJob{}, false, err
	}
	var storedDigest, result string
	err := s.db.QueryRowContext(ctx, `SELECT request_digest,result_json FROM request_key WHERE actor_kind=? AND actor_id=? AND kind='command_run' AND key=?`,
		actorKind, actorID, key).Scan(&storedDigest, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return CommandJob{}, false, nil
	}
	if err != nil {
		return CommandJob{}, false, err
	}
	if storedDigest != digest {
		return CommandJob{}, false, ErrConflict
	}
	var job CommandJob
	if err := json.Unmarshal([]byte(result), &job); err != nil {
		return CommandJob{}, false, err
	}
	return job, true, nil
}

func (s *Store) CreateCommandJob(ctx context.Context, job CommandJob, request RequestKey) (CommandJob, bool, error) {
	var created CommandJob
	reused := false
	result, wasReused, err := s.WithRequestKey(ctx, request, func(tx *Tx) (string, error) {
		item, err := tx.CreateCommandJob(job)
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(item)
		if err != nil {
			return "", err
		}
		created = item
		return string(data), nil
	})
	if err != nil {
		return CommandJob{}, false, err
	}
	reused = wasReused
	if reused {
		if err := json.Unmarshal([]byte(result), &created); err != nil {
			return CommandJob{}, true, err
		}
	}
	return created, reused, nil
}

// CommandRoomScope checks the destination before the server asks a machine to
// run a command. CreateCommandJob repeats the check in its write transaction.
func (s *Store) CommandRoomScope(ctx context.Context, projectID, roomID string) error {
	var roomProject, roomKind string
	if err := s.db.QueryRowContext(ctx, `SELECT project_id,kind FROM room WHERE id=?`, roomID).Scan(&roomProject, &roomKind); err != nil {
		return err
	}
	if roomKind == "dm" && roomProject == AgentDMProjectID {
		var foreign int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM room_member m WHERE m.room_id=? AND m.left_at IS NULL AND (
			(m.member_kind='agent' AND EXISTS (SELECT 1 FROM agent a WHERE a.id=m.member_id AND a.project_id<>?))
		 OR (m.member_kind='user' AND NOT EXISTS (SELECT 1 FROM membership mb WHERE mb.user_id=m.member_id AND mb.project_id=?)
			 AND m.member_id<>`+firstUserSQL+`))`, roomID, projectID, projectID).Scan(&foreign); err != nil {
			return err
		}
		if foreign > 0 {
			return fmt.Errorf("%w: run commands from a room of your own project (the room_id you passed, or the room this turn was woken in, is a chat that includes another project's agent)", ErrScopeMismatch)
		}
		return nil
	}
	if roomProject != projectID {
		return fmt.Errorf("%w: that room is in another project: run commands from a room of your own project or one of your project's chats", ErrScopeMismatch)
	}
	return nil
}

// CreateCommandJob inserts the job row after checking the per-agent cap. The log path is the caller's (the supervisor writes there).
func (tx *Tx) CreateCommandJob(job CommandJob) (CommandJob, error) {
	job, err := validateCommand(job)
	if err != nil {
		return CommandJob{}, err
	}
	var running int
	if err := tx.tx.QueryRowContext(tx.ctx,
		`SELECT COUNT(*) FROM command_job WHERE agent_id=? AND state IN ('queued','running')`, job.AgentID).Scan(&running); err != nil {
		return CommandJob{}, err
	}
	if running >= CommandMaxPerAgent {
		return CommandJob{}, fmt.Errorf("%w: %d commands already queued or running", ErrCommandLimit, running)
	}
	var desired, roomLifecycle, roomProject, roomKind string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired,r.lifecycle,r.project_id,r.kind FROM agent a JOIN room r ON r.id=?
		WHERE a.id=?`, job.RoomID, job.AgentID).Scan(&desired, &roomLifecycle, &roomProject, &roomKind); err != nil {
		return CommandJob{}, err
	}
	// The command runs in the agent's own checkout, so the room only decides where the completion note goes: a room of the agent's project, or a
	// chat between agents every one of which belongs to that project (its people are members of it, or the instance owner, who may read every
	// project anyway). A chat with an agent of another project is refused: the note carries this checkout's output tail, and it would land in a
	// room another project's agent reads.
	if roomKind == "dm" && roomProject == AgentDMProjectID {
		var foreign int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member m WHERE m.room_id=? AND m.left_at IS NULL AND (
			(m.member_kind='agent' AND EXISTS (SELECT 1 FROM agent a WHERE a.id=m.member_id AND a.project_id<>?))
		 OR (m.member_kind='user' AND NOT EXISTS (SELECT 1 FROM membership mb WHERE mb.user_id=m.member_id AND mb.project_id=?)
			 AND m.member_id<>`+firstUserSQL+`))`,
			job.RoomID, job.ProjectID, job.ProjectID).Scan(&foreign); err != nil {
			return CommandJob{}, err
		}
		if foreign > 0 {
			return CommandJob{}, fmt.Errorf("%w: run commands from a room of your own project (the room_id you passed, or the room this turn was woken in, is a chat that includes another project's agent)", ErrScopeMismatch)
		}
		roomProject = job.ProjectID
	}
	if roomProject != job.ProjectID {
		return CommandJob{}, fmt.Errorf("%w: that room is in another project: run commands from a room of your own project or one of your project's chats", ErrScopeMismatch)
	}
	if desired == "stopped" {
		return CommandJob{}, fmt.Errorf("%w: stopped agent cannot start commands", ErrCommandInvalid)
	}
	var member int
	if err := tx.tx.QueryRowContext(tx.ctx,
		`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`,
		job.RoomID, job.AgentID).Scan(&member); err != nil {
		return CommandJob{}, err
	}
	if member == 0 {
		return CommandJob{}, fmt.Errorf("%w: the agent is not a member of that room", ErrScopeMismatch)
	}
	if roomLifecycle != "open" {
		return CommandJob{}, fmt.Errorf("%w: room is closed", ErrCommandInvalid)
	}
	job.ID, err = newID("cmd")
	if err != nil {
		return CommandJob{}, err
	}
	if job.LogPath == "" {
		if job.CheckoutPath == "" {
			return CommandJob{}, fmt.Errorf("%w: the agent's checkout is required", ErrCommandInvalid)
		}
		job.LogPath = commandLogPath(job.CheckoutPath, job.ID)
	}
	job.State = "queued"
	job.CreatedAt = timestamp()
	if job.JournalID == "" {
		// The caller names the instance it sends the run request to; without one, the machine's last accepted journal is the one there is.
		var accepted sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT journal_id FROM machine WHERE id=?`, job.MachineID).Scan(&accepted); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return CommandJob{}, err
		}
		job.JournalID = accepted.String
	}
	_, err = tx.Exec(`INSERT INTO command_job
		(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,
		 log_path,visible_log_path,log_bytes,tail_truncated,error,started_at,ended_at,created_at,journal_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, job.ID, job.AgentID, job.Generation, job.MachineID,
		job.ProjectID, job.RoomID, job.Label, job.Cmd, job.Cwd, job.TimeoutSeconds, job.State,
		job.LogPath, job.VisibleLogPath, job.LogBytes, job.TailTruncated, nullableString(job.Error),
		nullableString(job.StartedAt), nullableString(job.EndedAt), job.CreatedAt, nullableString(job.JournalID))
	if err != nil {
		return CommandJob{}, err
	}
	if _, err := tx.AppendEvent(Event{Kind: "command_started", ProjectID: job.ProjectID, RoomID: job.RoomID,
		AgentID: job.AgentID, PayloadJSON: payloadJSON(map[string]string{"job_id": job.ID, "label": job.Label})}); err != nil {
		return CommandJob{}, err
	}
	return job, nil
}

// RunningTurnRoom is the room the agent's current turn runs in: where a command it starts is reported when it ends. A tool call comes from
// a turn, and one agent has at most one.
func (s *Store) RunningTurnRoom(ctx context.Context, agentID string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	var roomID string
	err := s.db.QueryRowContext(ctx, `SELECT room_id FROM turn WHERE agent_id=? AND exec IN ('pending','running') ORDER BY id DESC LIMIT 1`,
		agentID).Scan(&roomID)
	return roomID, err
}

// RunningTurnID identifies the caller's current turn for transient tool state.
func (s *Store) RunningTurnID(ctx context.Context, agentID string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	var turnID string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM turn WHERE agent_id=? AND exec IN ('pending','running') ORDER BY id DESC LIMIT 1`,
		agentID).Scan(&turnID)
	return turnID, err
}

// RecordCommandStarted marks a job as running on its machine, with the spellings of its log and working directory the agent can open. A
// job that already ended (a fast command's end can arrive before its start is recorded) keeps its end and only gains those spellings: the
// current row is returned either way, and sql.ErrNoRows means there is no such job.
func (s *Store) RecordCommandStarted(ctx context.Context, id, journalID, startedAt, visibleLogPath, visibleCwd string) (CommandJob, error) {
	var job CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		// Only the instance the job names can report its start: a start from another one would make the job running while the instance that
		// really holds it is the only one whose reports are accepted.
		var owner sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT journal_id FROM command_job WHERE id=?`, id).Scan(&owner); err != nil {
			return err
		}
		if owner.String != "" && owner.String != journalID {
			return ErrForbidden
		}
		// A job inferred never started that the machine says it did start is running after all: the inference is withdrawn, so its row
		// no longer reads inferred.
		if _, err := tx.Exec(`UPDATE command_job SET state='running',started_at=COALESCE(started_at,?),visible_log_path=?,
			visible_cwd=?,error=NULL,ended_at=NULL,inferred=0 WHERE id=? AND (state='queued' OR (state='failed' AND inferred=1))`,
			startedAt, visibleLogPath, visibleCwd, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE command_job SET started_at=COALESCE(started_at,?),
			visible_log_path=CASE WHEN visible_log_path='' THEN ? ELSE visible_log_path END,
			visible_cwd=CASE WHEN visible_cwd='' THEN ? ELSE visible_cwd END WHERE id=?`, startedAt, visibleLogPath, visibleCwd, id); err != nil {
			return err
		}
		var err error
		job, err = scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
		return err
	})
	return job, err
}

// FailCommandStart records that a job never ran: the machine refused it, or the request never reached it. The tool call itself says why,
// so nothing wakes. Only a job whose start is unconfirmed (queued) can fail; sql.ErrNoRows means it is past that.
func (s *Store) FailCommandStart(ctx context.Context, id, message string) (CommandJob, error) {
	var job CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE command_job SET state='failed',error=?,ended_at=? WHERE id=? AND state='queued'`,
			message, timestamp(), id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		job, err = scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
		if err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "command_finished", ProjectID: job.ProjectID, RoomID: job.RoomID,
			AgentID: job.AgentID, PayloadJSON: payloadJSON(map[string]string{"job_id": job.ID, "label": job.Label,
				"state": "failed", "error": message, "not_woken": "start_failed"})})
		return err
	})
	return job, err
}

// CancelCommand records the end of a job cancelled before its machine confirmed its start: its caller already sees the state in the tool
// result, so nothing wakes. The machine may have started it all the same, so the end is an inferred one: the caller also sends the machine a
// cancel, a late start kills it, and a real end the machine reports replaces this one.
func (s *Store) CancelCommand(ctx context.Context, id string) (CommandJob, error) {
	var job CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		job, err = tx.CancelCommand(id)
		return err
	})
	return job, err
}

// CancelCommand cancels, inside the caller's transaction, a job whose machine never confirmed its start. A running job is returned
// unchanged: only its machine's report ends it.
func (tx *Tx) CancelCommand(id string) (CommandJob, error) {
	job, err := scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
	if err != nil {
		return CommandJob{}, err
	}
	if job.State != "queued" {
		return job, nil
	}
	endedAt := timestamp()
	if _, err := tx.Exec(`UPDATE command_job SET state='cancelled',error=?,ended_at=?,inferred=1 WHERE id=?`,
		CommandCancelledBeforeStart, endedAt, id); err != nil {
		return CommandJob{}, err
	}
	job.State, job.Error, job.EndedAt, job.Inferred = "cancelled", CommandCancelledBeforeStart, endedAt, true
	_, err = tx.AppendEvent(Event{Kind: "command_finished", ProjectID: job.ProjectID, RoomID: job.RoomID,
		AgentID: job.AgentID, PayloadJSON: payloadJSON(map[string]string{"job_id": job.ID, "label": job.Label,
			"state": "cancelled", "not_woken": "cancelled_before_start"})})
	return job, err
}

// CommandJobs lists one agent's own jobs, newest first.
func (s *Store) CommandJobs(ctx context.Context, agentID string) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE agent_id=? ORDER BY created_at DESC,id DESC LIMIT 100`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []CommandJob{}
	for rows.Next() {
		job, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// PersonOpenAgentCommands lists the open run_command jobs of one agent for a person. It answers them only when the person has room
// access to the agent — a member of its project who is its owner or operator, or has a seat in one of its non-chat rooms, or a person
// with a footing in one of its chats between agents (the rule of UserRoomAccess, over every room the agent is still in). An unknown
// agent answers ErrForbidden, like one the person may not see, so the answer does not tell a stranger which agent ids exist.
func (s *Store) PersonOpenAgentCommands(ctx context.Context, agentID, userID string) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	var jobs []CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		var exists int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent WHERE id=?`, agentID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrForbidden
		}
		var allowed int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room r JOIN room_member rm ON rm.room_id=r.id
			AND rm.member_kind='agent' AND rm.member_id=? AND rm.left_at IS NULL
			WHERE (r.project_id<>`+agentDMProjectSQL+` AND r.kind<>'dm'
				AND EXISTS (SELECT 1 FROM membership pm WHERE pm.project_id=r.project_id AND pm.user_id=?)
				AND (r.restricted=0 OR EXISTS (SELECT 1 FROM membership oversight WHERE oversight.project_id=r.project_id
					AND oversight.user_id=? AND oversight.role IN ('owner','operator'))
				OR EXISTS (SELECT 1 FROM room_member um WHERE um.room_id=r.id AND um.member_kind='user' AND um.member_id=? AND um.left_at IS NULL)))
			OR (r.project_id=`+agentDMProjectSQL+`
				AND EXISTS (SELECT 1 FROM room_member um WHERE um.room_id=r.id AND um.member_kind='user' AND um.member_id=? AND um.left_at IS NULL)
				AND `+agentDMEligibleSQL+")", agentID, userID, userID, userID, userID, userID).Scan(&allowed); err != nil {
			return err
		}
		if allowed == 0 {
			return ErrForbidden
		}
		var err error
		jobs, err = tx.OpenAgentCommands(agentID)
		return err
	})
	return jobs, err
}

// AgentCommandsOpenError refuses a stop of an agent that still has open run_command jobs: the jobs it names would be ended with it,
// so the stop goes through only when the caller asks for that explicitly (cancel_commands).
type AgentCommandsOpenError struct {
	Jobs []CommandJob
}

// jobNames lists the open jobs as "id (label, state)" for every refusal message that names them.
func (e *AgentCommandsOpenError) jobNames() string {
	names := make([]string, 0, len(e.Jobs))
	for _, job := range e.Jobs {
		name := job.ID + " (" + job.State + ")"
		if job.Label != "" {
			name = job.ID + " (" + job.Label + ", " + job.State + ")"
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

func (e *AgentCommandsOpenError) Error() string {
	return fmt.Sprintf("the agent still has %d open run_command job(s): %s; stopping it would end them, so repeat the stop with cancel_commands to end them too",
		len(e.Jobs), e.jobNames())
}

// OpenAgentCommands lists the run_command jobs of one agent the server still counts as queued or running, oldest first: the jobs a
// stop of that agent would end.
func (s *Store) OpenAgentCommands(ctx context.Context, agentID string) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE agent_id=? AND state IN ('queued','running') ORDER BY created_at,id`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCommandRows(rows)
}

// OpenAgentCommands (on a Tx) lists the run_command jobs of one agent the server still counts as queued or running, oldest first: the
// jobs a stop of that agent would end. It runs inside the caller's transaction, so the check and the stop it guards see one state.
func (tx *Tx) OpenAgentCommands(agentID string) ([]CommandJob, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE agent_id=? AND state IN ('queued','running') ORDER BY created_at,id`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCommandRows(rows)
}

func scanCommandRows(rows *sql.Rows) ([]CommandJob, error) {
	var jobs []CommandJob
	for rows.Next() {
		job, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// CancelAgentQueuedCommands cancels, inside the caller's transaction, every queued job of an agent whose stop was accepted with
// cancel_commands: a start that was never confirmed cannot be killed by the machine (it knows no job yet), so the server closes the row
// itself, the way CancelCommand does — including `inferred=1`, because the machine may have started the command all the same, so the
// caller also sends its machine a cancel and a real end the machine reports replaces this row. The reason is the caller's: an agent
// stop writes `agent_stopped`, the cancel path's callers write CommandCancelledBeforeStart, and only the cancelled-before-start rows
// read inferred=1 from the migration 228 backfill, so every reason this writes must stay inferable. A late start is still killed: the
// machine's answer to a job the store already ended fails the row only if it was still open, and the running jobs the machine does know
// are killed by the stop control as usual.
func (tx *Tx) CancelAgentQueuedCommands(agentID, reason string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,project_id,room_id,label FROM command_job WHERE agent_id=? AND state='queued' ORDER BY created_at,id`, agentID)
	if err != nil {
		return err
	}
	type queued struct{ id, projectID, roomID, label string }
	jobs := []queued{}
	for rows.Next() {
		var job queued
		if err := rows.Scan(&job.id, &job.projectID, &job.roomID, &job.label); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, job)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if _, err := tx.Exec(`UPDATE command_job SET state='cancelled',error=?,ended_at=?,inferred=1 WHERE id=? AND state='queued'`,
			reason, timestamp(), job.id); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "command_finished", ProjectID: job.projectID, RoomID: job.roomID,
			PayloadJSON: payloadJSON(map[string]string{"job_id": job.id, "label": job.label, "state": "cancelled",
				"reason": "agent_stopped", "not_woken": "agent_stopped"})}); err != nil {
			return err
		}
	}
	return nil
}

// OpenCommandJobs lists the jobs of one machine the server still counts as queued or running: what a hung supervisor may be running.
func (s *Store) OpenCommandJobs(ctx context.Context, machineID string) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE machine_id=? AND state IN ('queued','running')`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []CommandJob
	for rows.Next() {
		job, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// OpenCommandJobsForInstance lists the open jobs one supervisor instance (a journal) holds on a machine.
func (s *Store) OpenCommandJobsForInstance(ctx context.Context, machineID, journalID string) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE machine_id=? AND journal_id=? AND state IN ('queued','running')`, machineID, journalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []CommandJob
	for rows.Next() {
		job, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// CommandJobByID reads one job. sql.ErrNoRows means there is none (or it is another agent's).
func (s *Store) CommandJobByID(ctx context.Context, agentID, id string) (CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return CommandJob{}, err
	}
	return scanCommand(s.db.QueryRowContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=? AND agent_id=?`, id, agentID))
}

// CommandJobByAnyAgent reads one job whatever the caller, for the machine's reports.
func (s *Store) CommandJobByAnyAgent(ctx context.Context, id string) (CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return CommandJob{}, err
	}
	return scanCommand(s.db.QueryRowContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
}

// CommandJobByAnyAgent reads one job inside the caller's transaction, whatever the caller: the machine's reports and a keyed cancel's
// outcome are read and stored atomically.
func (tx *Tx) CommandJobByAnyAgent(id string) (CommandJob, error) {
	return scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
}

// CommandResult is what the supervisor reports when a job ends.
type CommandResult struct {
	State         string // done | cancelled | cancelled_unconfirmed | timed_out | lost | failed
	ExitCode      *int
	StartedAt     string // when the machine started it, for a job whose start was never recorded
	EndedAt       string
	LogBytes      int64
	TailTruncated bool
	Tail          string // already redacted by the supervisor
	Error         string
	// Reported says the machine itself reported this end: it replaces an end the server only inferred.
	Reported bool
	// CancelKill says the reported end was a kill by a cancel_command (cancelled or cancelled_unconfirmed, not a timeout, a
	// supervisor replacement or a refused start): only such an end posts a pending cancel attribution's notice.
	CancelKill bool
	// Inferred says the server recorded this end on its own inference, not on the machine's report: only an inferred end gives way to
	// the machine's evidence. Not shown to an agent.
	Inferred bool `json:"-"`
	// NoteMessageID is the completion note the end woke the agent with, kept so a replacement of an inferred lost can rewrite that one
	// note in place instead of posting a second one. Not shown to an agent.
	NoteMessageID string `json:"-"`
}

// RecordCommandCancel stores, inside the caller's transaction, the caller of a cancel_command the supervisor answered ok for another
// agent's running job. One pending cancel is kept per job and the first writer wins; a job no longer running gets no row.
func (tx *Tx) RecordCommandCancel(jobID, actorID, actorSlug string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO command_cancel(job_id,actor_id,actor_slug,created_at)
		SELECT id,?,?,? FROM command_job WHERE id=? AND state='running'`, actorID, actorSlug, timestamp(), jobID)
	return err
}

// CommandCancelNotice is the room notice naming who cancelled another agent's command. The job's own agent gets none.
func CommandCancelNotice(job CommandJob, actorID, actorSlug string) (string, bool) {
	if actorID == "" || actorID == job.AgentID {
		return "", false
	}
	label := job.Label
	if label == "" {
		label = job.Cmd
	}
	return fmt.Sprintf("Command %s (job %s) of agent %s was cancelled by %s (%s).", label, job.ID, job.AgentID, actorSlug, actorID), true
}

// FinishCommand records the end of a job and wakes its agent with a note in the room the command was started from. A job whose agent is
// stopped or gone, or whose room is closed or left, gets no note: its result stays in list_commands and the event says why nothing woke.
func (s *Store) FinishCommand(ctx context.Context, id string, result CommandResult) (CommandJob, error) {
	var job CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		job, err = tx.FinishCommand(id, result)
		return err
	})
	return job, err
}

// FinishCommand records a job's end inside the caller's transaction, so a keyed cancel can store its outcome with the end.
func (tx *Tx) FinishCommand(id string, result CommandResult) (CommandJob, error) {
	return finishCommand(tx, id, result)
}

func finishCommand(tx *Tx, id string, result CommandResult) (CommandJob, error) {
	job, err := scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
	if err != nil {
		return CommandJob{}, err
	}
	terminal := job.State == "done" || job.State == "cancelled" || job.State == "cancelled_unconfirmed" || job.State == "timed_out" ||
		job.State == "lost" || job.State == "failed"
	if terminal && !(job.Inferred && result.Reported) {
		return job, nil // a replayed report of an end already recorded changes nothing, and a real end is never replaced
	}
	// What the row said before this end: an inferred end woke the agent with a note that misstates what happened (a lost whose exit is
	// unknown, a never-started that really ran), and the real end must not leave that note standing beside a second one — it rewrites
	// the one note in place instead. An inferred end that posted no note (a cancelled-before-start, a refused start) falls through to
	// the normal path and wakes with a fresh note, as before.
	amendNoteID := ""
	if job.Inferred {
		amendNoteID = job.NoteMessageID
	}
	if result.State == "" {
		result.State = "done"
	}
	if result.EndedAt == "" {
		result.EndedAt = timestamp()
	}
	if _, err := tx.Exec(`UPDATE command_job SET state=?,exit_code=?,ended_at=?,log_bytes=?,tail_truncated=?,error=?,inferred=?,
		started_at=COALESCE(started_at,?) WHERE id=?`, result.State, nullableExitCode(result.ExitCode), result.EndedAt, result.LogBytes,
		result.TailTruncated, nullableString(result.Error), result.Inferred, nullableString(result.StartedAt), id); err != nil {
		return CommandJob{}, err
	}
	if job.StartedAt == "" {
		job.StartedAt = result.StartedAt
	}
	job.State, job.EndedAt, job.LogBytes = result.State, result.EndedAt, result.LogBytes
	job.ExitCode, job.TailTruncated, job.Error = result.ExitCode, result.TailTruncated, result.Error
	if err := tx.consumeCommandCancel(job, result); err != nil {
		return CommandJob{}, err
	}

	notWoken, err := tx.commandWakeGuard(job)
	if err != nil {
		return CommandJob{}, err
	}
	payload := map[string]string{"job_id": job.ID, "label": job.Label, "state": job.State}
	if job.ExitCode != nil {
		payload["exit_code"] = fmt.Sprint(*job.ExitCode)
	}
	if job.State == "done" {
		payload["completed"] = "true"
	}
	if notWoken != "" {
		payload["not_woken"] = notWoken
		if amendNoteID != "" {
			// The note the inference woke nobody with still stands in the room: keep it truthful under the real end.
			if err := tx.amendCommandNote(amendNoteID, job, result); err != nil {
				return CommandJob{}, err
			}
		}
		if _, err := tx.AppendEvent(Event{Kind: "command_finished", ProjectID: job.ProjectID, RoomID: job.RoomID,
			AgentID: job.AgentID, PayloadJSON: payloadJSON(payload)}); err != nil {
			return CommandJob{}, err
		}
		return job, nil
	}
	if amendNoteID != "" {
		// The inferred lost already woke the agent once with a note that said its exit was unknown: the real end rewrites that note to
		// the real outcome and appends the truthful event, waking nobody again — exactly one wake for the job.
		if err := tx.amendCommandNote(amendNoteID, job, result); err != nil {
			return CommandJob{}, err
		}
		var noteNo int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT no FROM message WHERE id=?`, amendNoteID).Scan(&noteNo); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return CommandJob{}, err
		}
		if noteNo != 0 {
			payload["message_no"] = fmt.Sprint(noteNo)
		}
		if _, err := tx.AppendEvent(Event{Kind: "command_finished", ProjectID: job.ProjectID, RoomID: job.RoomID,
			AgentID: job.AgentID, PayloadJSON: payloadJSON(payload)}); err != nil {
			return CommandJob{}, err
		}
		return job, nil
	}
	message, err := tx.InsertMessage(Message{RoomID: job.RoomID, AuthorKind: "system", AuthorID: "system",
		Body: commandNoteBody(job, result.Tail)})
	if err != nil {
		return CommandJob{}, err
	}
	if _, err := tx.InsertNote(Note{AgentID: job.AgentID, MessageID: message.ID, RoomID: job.RoomID,
		WakeReason: "command_finished"}); err != nil {
		return CommandJob{}, err
	}
	if _, err := tx.Exec(`UPDATE command_job SET note_message_id=? WHERE id=?`, message.ID, id); err != nil {
		return CommandJob{}, err
	}
	job.NoteMessageID = message.ID
	payload["message_no"] = fmt.Sprint(message.No)
	if _, err := tx.AppendEvent(Event{Kind: "command_finished", ProjectID: job.ProjectID, RoomID: job.RoomID,
		AgentID: job.AgentID, PayloadJSON: payloadJSON(payload)}); err != nil {
		return CommandJob{}, err
	}
	return job, nil
}

// amendCommandNote rewrites one command completion note in place, the way an answer settle rewrites its own system notice: the body
// becomes the real end's note and edited_at records the correction.
func (tx *Tx) amendCommandNote(noteID string, job CommandJob, result CommandResult) error {
	_, err := tx.Exec(`UPDATE message SET body=?,edited_at=? WHERE id=? AND room_id=? AND author_kind='system'`,
		commandNoteBody(job, result.Tail), timestamp(), noteID, job.RoomID)
	return err
}

// consumeCommandCancel removes any pending cancel attribution for the job in the same transaction as its end. The notice is posted
// only when that end is a cancel kill, never for a natural end or a lost/timed-out/failed one.
func (tx *Tx) consumeCommandCancel(job CommandJob, result CommandResult) error {
	var actorID, actorSlug string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT actor_id,actor_slug FROM command_cancel WHERE job_id=?`, job.ID).Scan(&actorID, &actorSlug)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM command_cancel WHERE job_id=?`, job.ID); err != nil {
		return err
	}
	if !result.CancelKill || (result.State != "cancelled" && result.State != "cancelled_unconfirmed") {
		return nil
	}
	body, ok := CommandCancelNotice(job, actorID, actorSlug)
	if !ok {
		return nil
	}
	return tx.PostSystemNotice(job.RoomID, body)
}

func nullableExitCode(code *int) any {
	if code == nil {
		return nil
	}
	return *code
}

// commandWakeGuard says why a command's wake note would reach nobody in the room the command was started from: the agent's desired state,
// the room's lifecycle and the agent's membership there. Empty when the note can be posted in the room.
func (tx *Tx) commandWakeGuard(job CommandJob) (string, error) {
	var roomLifecycle, desired string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.lifecycle,a.desired FROM room r JOIN agent a ON a.id=?
		WHERE r.id=?`, job.AgentID, job.RoomID).Scan(&roomLifecycle, &desired); err != nil {
		return "", err
	}
	switch {
	case desired == "stopped":
		return "agent_stopped", nil
	case roomLifecycle != "open":
		return "room_closed", nil
	}
	var member int
	if err := tx.tx.QueryRowContext(tx.ctx,
		`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`,
		job.RoomID, job.AgentID).Scan(&member); err != nil {
		return "", err
	}
	if member == 0 {
		return "not_member", nil
	}
	return "", nil
}

// commandStalledWakeReason wakes a command's owner (or, when it is gone, its manager) with a stall note.
const commandStalledWakeReason = "command_stalled"

// CommandStalled writes the system message and the wake note for one stall report of a running command: the owner learns that the
// output has stopped growing. It changes no job state — the end still arrives as a command_finished note — and the once-per-episode
// rule is the supervisor's, so each accepted report posts its note. A job that already ended gets nothing, and a note that would reach
// nobody falls to the owner's manager (the agent that spawned it, else an active lead) when the owner is stopped or has left the room;
// a closed room, or a manager with no seat, gets an event only.
func (s *Store) CommandStalled(ctx context.Context, jobID string, stalledSeconds int, tail string) (CommandJob, error) {
	var job CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		job, err = commandStalled(tx, jobID, stalledSeconds, tail)
		return err
	})
	return job, err
}

func commandStalled(tx *Tx, jobID string, stalledSeconds int, tail string) (CommandJob, error) {
	job, err := scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, jobID))
	if err != nil {
		return CommandJob{}, err
	}
	if job.State != "queued" && job.State != "running" {
		return job, nil // the end reached the agent already; a stall report that crossed it on the wire notes nothing
	}
	notWoken, err := tx.commandWakeGuard(job)
	if err != nil {
		return CommandJob{}, err
	}
	target, room, viaManager := job.AgentID, job.RoomID, false
	switch notWoken {
	case "agent_stopped", "not_member":
		// The owner is gone from its seat: the manager gets the note instead, in a seat that reaches it. The stall is not
		// tied to one turn's assignment, so no consumed-note evidence is read and the durable owner decides.
		managerID, err := tx.workerIdleManager(job.AgentID, job.ProjectID, "")
		if err != nil {
			return CommandJob{}, err
		}
		if managerID == "" {
			break
		}
		managerRoom, err := tx.idleNoticeRoom(job.ProjectID, job.RoomID, managerID)
		if err != nil {
			return CommandJob{}, err
		}
		if managerRoom == "" {
			break
		}
		target, room, viaManager, notWoken = managerID, managerRoom, true, ""
	}
	payload := map[string]string{"job_id": job.ID, "label": job.Label, "stalled_seconds": fmt.Sprint(stalledSeconds)}
	if viaManager {
		payload["manager_id"] = target
	}
	if notWoken != "" {
		payload["not_woken"] = notWoken
		if _, err := tx.AppendEvent(Event{Kind: "command_stalled", ProjectID: job.ProjectID, RoomID: job.RoomID,
			AgentID: job.AgentID, PayloadJSON: payloadJSON(payload)}); err != nil {
			return CommandJob{}, err
		}
		return job, nil
	}
	message, err := tx.InsertMessage(Message{RoomID: room, AuthorKind: "system", AuthorID: "system",
		Body: commandStallNoteBody(job, stalledSeconds, tail)})
	if err != nil {
		return CommandJob{}, err
	}
	if _, err := tx.InsertNote(Note{AgentID: target, MessageID: message.ID, RoomID: room,
		WakeReason: commandStalledWakeReason}); err != nil {
		return CommandJob{}, err
	}
	payload["message_no"] = fmt.Sprint(message.No)
	if _, err := tx.AppendEvent(Event{Kind: "command_stalled", ProjectID: job.ProjectID, RoomID: room,
		AgentID: job.AgentID, PayloadJSON: payloadJSON(payload)}); err != nil {
		return CommandJob{}, err
	}
	return job, nil
}

// toolStalledWakeReason wakes the agent's manager with a hung-tool note.
const toolStalledWakeReason = "tool_stalled"

// ToolStalled writes the system message and the wake note for one hung-tool report of a running turn: the agent's manager learns that a
// tool call has stayed open with no events. It changes no turn state — the turn keeps running — and the once-per-episode rule is the
// supervisor's, so each accepted report posts its note. A turn that already ended gets nothing. The manager is resolved as for the
// idle-worker notice (workerIdleManager: the fresh assigner of that turn, else the durable owner, else an active lead); the note lands
// in the worker's room when the manager is seated there, else in one of the manager's own open rooms (idleNoticeRoom), and with no seat
// at all the report writes an event only.
func (s *Store) ToolStalled(ctx context.Context, agentID, turnID, tool, command string, stalledSeconds int) (Turn, error) {
	var turn Turn
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		turn, err = toolStalled(tx, agentID, turnID, tool, command, stalledSeconds)
		return err
	})
	return turn, err
}

func toolStalled(tx *Tx, agentID, turnID, tool, command string, stalledSeconds int) (Turn, error) {
	var turn Turn
	var projectID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.id,t.agent_id,t.generation,t.room_id,t.exec,a.project_id
		FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).
		Scan(&turn.ID, &turn.AgentID, &turn.Generation, &turn.RoomID, &turn.Exec, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return Turn{}, nil // the turn ended and was swept: a report that crossed it on the wire notes nothing
	}
	if err != nil {
		return Turn{}, err
	}
	if turn.AgentID != agentID {
		return Turn{}, ErrForbidden
	}
	if turn.Exec != "pending" && turn.Exec != "running" {
		return turn, nil // the turn ended before the report arrived
	}
	managerID, err := tx.workerIdleManager(agentID, projectID, turnID)
	if err != nil {
		return Turn{}, err
	}
	room := ""
	if managerID != "" {
		room, err = tx.idleNoticeRoom(projectID, turn.RoomID, managerID)
		if err != nil {
			return Turn{}, err
		}
	}
	if managerID == "" || room == "" {
		// The manager is gone or seated nowhere the notice could reach: fall through to an active lead a seat can reach, as the idle
		// notice does.
		managerID, room, err = tx.idleNoticeLead(projectID, agentID)
		if err != nil {
			return Turn{}, err
		}
	}
	tool = adapter.RedactSecrets(tool)
	command = adapter.RedactSecrets(command)
	payload := map[string]string{"agent_id": agentID, "turn_id": turnID, "tool": tool, "command": command,
		"stalled_seconds": fmt.Sprint(stalledSeconds)}
	if managerID == "" || room == "" {
		payload["not_woken"] = "no_manager_seat"
		if _, err := tx.AppendEvent(Event{Kind: "tool_stalled", ProjectID: projectID, RoomID: turn.RoomID, AgentID: agentID,
			TurnID: turnID, PayloadJSON: payloadJSON(payload)}); err != nil {
			return Turn{}, err
		}
		return turn, nil
	}
	message, err := tx.InsertMessage(Message{RoomID: room, AuthorKind: "system", AuthorID: "system",
		Body: toolStallNoteBody(agentID, tool, command, stalledSeconds)})
	if err != nil {
		return Turn{}, err
	}
	if _, err := tx.InsertNote(Note{AgentID: managerID, MessageID: message.ID, RoomID: room, WakeReason: toolStalledWakeReason}); err != nil {
		return Turn{}, err
	}
	payload["manager_id"] = managerID
	payload["message_no"] = fmt.Sprint(message.No)
	if _, err := tx.AppendEvent(Event{Kind: "tool_stalled", ProjectID: projectID, RoomID: room, AgentID: agentID,
		TurnID: turnID, PayloadJSON: payloadJSON(payload)}); err != nil {
		return Turn{}, err
	}
	return turn, nil
}

// toolStallNoteBody is the hung-tool note: whose turn, the tool and its command line, how long it has been silent, and that the turn is
// still running. It names no action that would kill the turn, because the report is a notice and the turn's own limits still bound it.
func toolStallNoteBody(agentID, tool, command string, stalledSeconds int) string {
	minutes := stalledSeconds / 60
	if minutes < 1 {
		minutes = 1
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The turn of @%s has had a tool call open with no events for %d min; it may be hung.\n", agentID, minutes)
	if tool != "" {
		fmt.Fprintf(&b, "tool: %s\n", tool)
	}
	if command != "" {
		// One line, so a command that carries newlines cannot forge more of the notice.
		fmt.Fprintf(&b, "command: %s\n", strings.Join(strings.Fields(command), " "))
	}
	b.WriteString("The turn keeps running: this is a notice only, and its limit still bounds it.")
	return b.String()
}

// commandTailFence is the code fence for a note's output tail: one backtick longer than the longest run of backticks in the tail, and at
// least three, so a tail that carries a fenced block of its own — a log quoting a diff, a make recipe — cannot close the note's block
// early (CommonMark's fence rule: a closing fence must be at least as long as the opening one, so the opening fence has to be longer than
// every backtick run the tail may put on a line of its own).
func commandTailFence(tail string) string {
	longest, run := 0, 0
	for _, r := range tail {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	if longest < 2 {
		longest = 2
	}
	return strings.Repeat("`", longest+1)
}

// commandStallNoteBody is the stall note itself: the job, how long the output has been silent, the last lines of what it printed, where
// the whole log is, and what the owner can do about it. The tail arrives redacted; the note shows at most its last ten lines.
func commandStallNoteBody(job CommandJob, stalledSeconds int, tail string) string {
	minutes := stalledSeconds / 60
	if minutes < 1 {
		minutes = 1
	}
	label := job.Label
	if label == "" {
		label = job.Cmd
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Command %s (job %s): output has not changed for %d min; it may be stuck.\n", label, job.ID, minutes)
	fmt.Fprintf(&b, "cmd: %s\ncwd: %s\n", job.Cmd, job.Cwd)
	if tail = commandStallTailLines(tail); tail != "" {
		b.WriteString("last lines of output:\n" + commandTailFence(tail) + "text\n")
		b.WriteString(tail)
		b.WriteString("\n" + commandTailFence(tail) + "\n")
	}
	fmt.Fprintf(&b, "full log: %s", job.LogPath)
	if job.VisibleLogPath != "" && job.VisibleLogPath != job.LogPath {
		fmt.Fprintf(&b, " (here: %s)", job.VisibleLogPath)
	}
	b.WriteString("\nYou can cancel it (cancel_command) or keep waiting: its end wakes you as usual, and a second note comes only if the output grows and stalls again.")
	return b.String()
}

// commandStallTailLines keeps the last ten lines of a stall note's tail.
func commandStallTailLines(tail string) string {
	tail = strings.TrimRight(tail, "\n")
	if tail == "" {
		return ""
	}
	lines := strings.Split(tail, "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	return strings.Join(lines, "\n")
}

// commandNoteBody is the wake note itself: what ran, how it ended, the last lines of its output, where the whole log is, and the
// report-now sentence that turns a finished command into the report it owes. The tail is
// already redacted and bounded; anything longer lives in the log.
func commandNoteBody(job CommandJob, tail string) string {
	ending := "finished"
	switch job.State {
	case "cancelled":
		ending = "was cancelled"
	case "cancelled_unconfirmed":
		ending = "was cancelled, but the end could not be confirmed (the process may still be running)"
	case "timed_out":
		ending = "timed out and was killed"
	case "lost":
		ending = "was lost (its supervisor no longer knows it): its exit code is unknown"
	case "failed":
		ending = "was never started"
	}
	outcome := ""
	if job.ExitCode != nil {
		outcome = fmt.Sprintf(" (exit %d", *job.ExitCode)
	} else {
		outcome = " ("
	}
	if started, err := time.Parse(timestampLayout, job.StartedAt); err == nil {
		if ended, err := time.Parse(timestampLayout, job.EndedAt); err == nil && ended.After(started) {
			outcome += fmt.Sprintf(", %s", commandDuration(ended.Sub(started)))
		}
	}
	outcome += ")"
	var b strings.Builder
	label := job.Label
	if label == "" {
		label = job.Cmd
	}
	fmt.Fprintf(&b, "Command %s: %s%s\ncmd: %s\ncwd: %s\n", label, ending, outcome, job.Cmd, job.Cwd)
	if job.Error != "" {
		fmt.Fprintf(&b, "error: %s\n", job.Error)
	}
	if tail != "" {
		tail = strings.TrimRight(tail, "\n")
		b.WriteString("last lines of output:\n" + commandTailFence(tail) + "text\n")
		b.WriteString(tail)
		b.WriteString("\n" + commandTailFence(tail) + "\n")
	}
	fmt.Fprintf(&b, "full log: %s", job.LogPath)
	if job.VisibleLogPath != "" && job.VisibleLogPath != job.LogPath {
		fmt.Fprintf(&b, " (here: %s)", job.VisibleLogPath)
	}
	if job.TailTruncated {
		b.WriteString("\n(the output was too large: the log holds the truncated tail)")
	}
	b.WriteString("\nIf this finishes work you were asked for, report it now (handoff with outcome); start another command only if more is needed.")
	return b.String()
}

// commandDuration spells a duration the way the note reads it: "12m04s".
func commandDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60
	if hours > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", hours, minutes, seconds)
	}
	return fmt.Sprintf("%dm%02ds", minutes, seconds)
}

// ReconcileMachineCommands settles one machine's unfinished jobs against what its supervisor said in hello: the commands it still runs
// (open) and the ends it has not been acknowledged for (exits, replayed right after). A job whose start was never confirmed but which the
// machine runs becomes running; a job the machine knows nothing of can no longer be reported, so it ends now (failed when it never started,
// lost when its end was never reported) and its agent is woken. It returns the jobs the machine runs that were cancelled before their start
// was confirmed: the caller kills them. journalID names the supervisor instance that said hello: only its jobs (and
// those without an owner) are settled.
func (s *Store) ReconcileMachineCommands(ctx context.Context, machineID, journalID string, open []protocol.CommandOpen, exits []protocol.CommandExit) ([]CommandJob, error) {
	openByID := make(map[string]protocol.CommandOpen, len(open))
	for _, item := range open {
		openByID[item.JobID] = item
	}
	ended := make(map[string]bool, len(exits))
	for _, exit := range exits {
		ended[exit.JobID] = true
	}
	var kill []CommandJob
	cutoff := time.Now().UTC().Add(-CommandUnconfirmedWindow).Format(timestampLayout)
	err := s.Tx(ctx, func(tx *Tx) error {
		kill = nil
		scope, args := ` AND (journal_id=? OR journal_id IS NULL)`, []any{machineID, journalID}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE machine_id=?`+scope+` AND state IN ('queued','running')`, args...)
		if err != nil {
			return err
		}
		var unfinished []CommandJob
		for rows.Next() {
			job, err := scanCommand(rows)
			if err != nil {
				rows.Close()
				return err
			}
			unfinished = append(unfinished, job)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		known := map[string]bool{}
		for _, job := range unfinished {
			known[job.ID] = true
			if ended[job.ID] {
				continue // its end is replayed right after hello
			}
			if item, running := openByID[job.ID]; running {
				if job.State == "queued" {
					if _, err := tx.Exec(`UPDATE command_job SET state='running',started_at=COALESCE(started_at,?) WHERE id=?`,
						nullableString(item.StartedAt), job.ID); err != nil {
						return err
					}
				}
				continue
			}
			if job.State == "queued" && job.CreatedAt > cutoff {
				// Its run request may still be in flight on the connection this hello replaces: the sweep decides once the window has passed.
				continue
			}
			result := CommandResult{State: "lost", Error: "the machine's supervisor no longer knows this command, so its end will never be reported", Inferred: true}
			if job.State == "queued" {
				result = CommandResult{State: "failed", Error: commandNeverStarted, Inferred: true}
			}
			if _, err := finishCommand(tx, job.ID, result); err != nil {
				return err
			}
		}
		for id := range openByID {
			if known[id] {
				continue
			}
			job, err := scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=? AND machine_id=?`+scope, append([]any{id}, args...)...))
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			switch {
			case job.State == "cancelled":
				kill = append(kill, job)
			case job.State == "failed" && job.Inferred:
				// Inferred never started, yet the machine runs it: it is running after all, and its end will be reported. The inference
				// is withdrawn, so its row no longer reads inferred.
				if _, err := tx.Exec(`UPDATE command_job SET state='running',error=NULL,ended_at=NULL,inferred=0,
					started_at=COALESCE(started_at,?) WHERE id=?`, nullableString(openByID[id].StartedAt), id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return kill, err
}

// UnconfirmedCommands lists the jobs still waiting for their machine to confirm their start that were created before the cutoff.
func (s *Store) UnconfirmedCommands(ctx context.Context, before time.Time) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE state='queued' AND created_at<? ORDER BY created_at,id LIMIT 200`,
		before.UTC().Format(timestampLayout))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []CommandJob{}
	for rows.Next() {
		job, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// RunningCommandsBefore lists the jobs the server holds as running that were created before the cutoff, oldest first.
func (s *Store) RunningCommandsBefore(ctx context.Context, before time.Time) ([]CommandJob, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+commandColumns+` FROM command_job WHERE state='running' AND created_at<? ORDER BY created_at,id LIMIT 500`,
		before.UTC().Format(timestampLayout))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []CommandJob{}
	for rows.Next() {
		job, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// FailUnconfirmedCommand ends a job whose start its machine never confirmed and, by the server's evidence, never will: it is failed and its
// agent woken. The end is an inferred one, so a late start or a reported end from the machine still corrects it.
func (s *Store) FailUnconfirmedCommand(ctx context.Context, id string) (CommandJob, error) {
	var job CommandJob
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		job, err = scanCommand(tx.tx.QueryRowContext(tx.ctx, `SELECT `+commandColumns+` FROM command_job WHERE id=?`, id))
		if err != nil || job.State != "queued" {
			return err
		}
		job, err = finishCommand(tx, id, CommandResult{State: "failed", Error: commandNeverStarted, Inferred: true})
		return err
	})
	return job, err
}

// RunningCommandsByRoom lists, for each room named that has any, the long commands (run_command) with state running in it, newest
// first, with each command's agent's machine and whether that machine is the host (machine_id empty and host false when the agent
// is unknown, which the server reads as "not the host", so it never reads such a command's log). The room list, the agent lists and
// the member lists show a running command as work; the host flag is what lets the server read a log on the machine it runs on.
func (s *Store) RunningCommandsByRoom(ctx context.Context, roomIDs []string) (map[string][]RunningCommand, error) {
	out := map[string][]RunningCommand{}
	if len(roomIDs) == 0 {
		return out, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT c.room_id,c.agent_id,c.id,COALESCE(c.label,''),c.cmd,COALESCE(c.started_at,''),COALESCE(a.machine_id,''),COALESCE(machine.is_host,0)
		FROM command_job c JOIN agent a ON a.id=c.agent_id LEFT JOIN machine ON machine.id=a.machine_id
		WHERE c.state='running' AND c.room_id IN (`+strings.Repeat("?,", len(roomIDs)-1)+`?) ORDER BY c.started_at DESC,c.id`, toAnySlice(roomIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var command RunningCommand
		var roomID string
		if err := rows.Scan(&roomID, &command.AgentID, &command.ID, &command.Label, &command.Cmd, &command.StartedAt, &command.MachineID, &command.Host); err != nil {
			return nil, err
		}
		out[roomID] = append(out[roomID], command)
	}
	return out, rows.Err()
}

// PostSystemNotice adds a system message to a room that wakes nobody (it carries no mention), for a note people and agents read in the
// room's history. A room that is not open gets none.
func (s *Store) PostSystemNotice(ctx context.Context, roomID, body string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		return tx.PostSystemNotice(roomID, body)
	})
}

// PostSystemNotice adds a system message to an open room inside the caller's transaction.
func (tx *Tx) PostSystemNotice(roomID, body string) error {
	var lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, roomID).Scan(&lifecycle); err != nil {
		return err
	}
	if lifecycle != "open" {
		return nil
	}
	_, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body})
	return err
}

// ensureCommandInferredColumns adds command_job.inferred and command_job.note_message_id (migration 228): inferred says the server, not
// the machine, recorded the job's end, so only an inferred end gives way to the machine's evidence; note_message_id keeps the completion
// note the end woke the agent with, so a replacement of an inferred lost rewrites that one note in place. The backfill marks the
// never-started `failed` and the cancelled-before-start `cancelled` ends by their error text; older `lost` rows cannot be told apart and
// stay final. Replaying the migration cannot add a column an earlier run already added.
func ensureCommandInferredColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, decl string }{
		{"inferred", "INTEGER NOT NULL DEFAULT 0"},
		{"note_message_id", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('command_job') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE command_job ADD COLUMN `+column.name+` `+column.decl); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE command_job SET inferred=1
		WHERE (state='failed' AND error='the machine never started this command')
		   OR (state='cancelled' AND error='cancelled before the machine confirmed its start')`)
	return err
}
