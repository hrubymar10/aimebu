package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

type AgentRuntime struct {
	ID            string
	ProjectID     string
	ProjectSlug   string
	MachineID     string
	Generation    int
	Desired       string
	DesiredRev    int64
	Observed      string
	RecoveryBlock bool
	Revoked       bool
	Tool          string
	Variant       string
	LauncherID    string
	RoleKey       string
}

// IsDispatcher reports whether the agent's current role is the dispatcher role.
func (a AgentRuntime) IsDispatcher() bool { return answer.IsDispatcherRole(a.RoleKey) }

func (s *Store) AgentRuntimeByID(ctx context.Context, id string) (AgentRuntime, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AgentRuntime{}, err
	}
	var agent AgentRuntime
	var revoked sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT a.id,a.project_id,p.name,a.machine_id,a.generation,a.desired,a.desired_rev,a.observed,a.recovery_block,a.revoked_at,a.tool,a.variant,COALESCE(a.launcher_id,''),r.role_key FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id WHERE a.id=?`, id).Scan(&agent.ID, &agent.ProjectID, &agent.ProjectSlug, &agent.MachineID, &agent.Generation, &agent.Desired, &agent.DesiredRev, &agent.Observed, &agent.RecoveryBlock, &revoked, &agent.Tool, &agent.Variant, &agent.LauncherID, &agent.RoleKey)
	agent.Revoked = revoked.Valid
	return agent, err
}

// AgentOnMachine reports whether the agent exists and runs on machineID. It
// reads from the read-only pool, so a membership check does not wait behind a
// transaction holding the single writer connection; a missing agent is not on
// the machine.
func (s *Store) AgentOnMachine(ctx context.Context, id, machineID string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var got string
	err := s.readDB.QueryRowContext(ctx, `SELECT machine_id FROM agent WHERE id=?`, id).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return got == machineID, nil
}

func (s *Store) AgentsForMachine(ctx context.Context, machineID string) ([]AgentRuntime, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,project_id,machine_id,generation,desired,desired_rev,observed,recovery_block,revoked_at FROM agent WHERE machine_id=? ORDER BY id`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	agents := []AgentRuntime{}
	for rows.Next() {
		var agent AgentRuntime
		var revoked sql.NullString
		if err := rows.Scan(&agent.ID, &agent.ProjectID, &agent.MachineID, &agent.Generation, &agent.Desired, &agent.DesiredRev, &agent.Observed, &agent.RecoveryBlock, &revoked); err != nil {
			return nil, err
		}
		agent.Revoked = revoked.Valid
		agents = append(agents, agent)
	}
	return agents, rows.Err()
}

// PendingStopControlsForMachine includes stops that have not been applied by
// the machine, even when the server already considers the agent quiescent.
// A disconnected supervisor can still have a process running in that case.
func (s *Store) PendingStopControlsForMachine(ctx context.Context, machineID string) ([]AgentRuntime, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.project_id,a.machine_id,a.generation,a.desired,a.desired_rev,a.observed,a.recovery_block,a.revoked_at
		FROM agent a WHERE a.machine_id=? AND a.revoked_at IS NULL AND a.desired='stopped'
		AND (a.observed!='stopped' OR NOT EXISTS (
			SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind='agent_control_applied'
			AND CAST(json_extract(e.payload_json,'$.desired_rev') AS INTEGER)=a.desired_rev))
		ORDER BY a.id`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	controls := []AgentRuntime{}
	for rows.Next() {
		var agent AgentRuntime
		var revoked sql.NullString
		if err := rows.Scan(&agent.ID, &agent.ProjectID, &agent.MachineID, &agent.Generation, &agent.Desired, &agent.DesiredRev, &agent.Observed, &agent.RecoveryBlock, &revoked); err != nil {
			return nil, err
		}
		controls = append(controls, agent)
	}
	return controls, rows.Err()
}

// machineTouchInterval is how stale the stored last_seen of a machine may get
// before a ping writes it again. The server and its supervisors exchange pings
// every 15 s and every one used to commit a write transaction for a timestamp
// that is only displayed and read with minute-scale cutoffs; writing at most
// once a minute keeps both uses honest while an idle server stops committing.
const machineTouchInterval = time.Minute

// TouchMachine records that the machine answered a ping. The server calls it
// from the connection's periodic liveness flush, never from frame handling, so
// a busy writer cannot delay heartbeat replies or the frames behind them. The
// stored timestamp is only refreshed when it is machineTouchInterval old, so a
// mostly idle server writes it about once a minute per machine; a value fresher
// than that already says the machine is alive.
func (s *Store) TouchMachine(ctx context.Context, id string) error {
	cutoff := time.Now().UTC().Add(-machineTouchInterval).Format(timestampLayout)
	var fresh int
	if err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM machine WHERE id=? AND revoked_at IS NULL AND last_seen>?)`, id, cutoff).Scan(&fresh); err == nil && fresh == 1 {
		return nil
	}
	// A failed read falls through to the write: staleness is then unknown, and
	// one redundant write costs less than a machine looking gone.
	return s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=? AND revoked_at IS NULL`, timestamp(), id)
		return err
	})
}

func (s *Store) RecordMachineHello(ctx context.Context, id, version string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=?,supervisor_version=? WHERE id=? AND revoked_at IS NULL`, timestamp(), version, id)
		return err
	})
}

// TurnBinding verifies journal evidence before an old generation may submit
// its final answer after a supervisor reconnect.
func (s *Store) TurnBinding(ctx context.Context, turnID string) (agentID string, generation int, err error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", 0, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT agent_id,generation FROM turn WHERE id=?`, turnID).Scan(&agentID, &generation)
	return
}

// TurnOwner identifies the supervisor instance that accepted a turn.
func (s *Store) TurnOwner(ctx context.Context, turnID string) (string, error) {
	var owner sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT journal_id FROM turn WHERE id=?`, turnID).Scan(&owner)
	return owner.String, err
}

// TurnAnswerTarget reads everything the answer-submit endpoint must check before it routes a harness's answer to the owning
// supervisor: the agent that owns the turn, its mode, whether it is still running, the supervisor instance that owns it, and
// the generation the turn was dispatched for — the endpoint refuses a turn whose agent has since been switched or restarted
// (a stale generation), the same refusal a misplaced answer frame meets.
func (s *Store) TurnAnswerTarget(ctx context.Context, turnID string) (agentID, mode, exec, journalID string, generation int, err error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", "", "", "", 0, err
	}
	var owner sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT agent_id,mode,exec,COALESCE(journal_id,''),generation FROM turn WHERE id=?`, turnID).Scan(&agentID, &mode, &exec, &owner, &generation)
	return agentID, mode, exec, owner.String, generation, err
}

// AgentOpenTurnOwner is the journal holding an agent's dispatched open turn.
func (s *Store) AgentOpenTurnOwner(ctx context.Context, agentID string) (string, error) {
	var owner sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT journal_id FROM turn WHERE agent_id=? AND exec IN ('pending','running') AND journal_id IS NOT NULL LIMIT 1`, agentID).Scan(&owner)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return owner.String, err
}

func (s *Store) TurnMode(ctx context.Context, turnID string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	var mode string
	err := s.db.QueryRowContext(ctx, `SELECT mode FROM turn WHERE id=?`, turnID).Scan(&mode)
	return mode, err
}

func (s *Store) CorrectionTurn(ctx context.Context, parentID string) (Turn, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Turn{}, err
	}
	var turn Turn
	err := s.db.QueryRowContext(ctx, `SELECT id,agent_id,session_id,generation,room_id,parent_turn_id,attempt,mode,exec FROM turn WHERE parent_turn_id=? AND mode='correction'`, parentID).
		Scan(&turn.ID, &turn.AgentID, &turn.SessionID, &turn.Generation, &turn.RoomID, &turn.ParentTurnID, &turn.Attempt, &turn.Mode, &turn.Exec)
	return turn, err
}
