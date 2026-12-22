package store

import (
	"context"
	"strings"
	"testing"
)

// seedScopeCommandJob inserts one run_command job of the agent in the given state, the work a bulk stop must not end silently.
func seedScopeCommandJob(t *testing.T, s *Store, agentID, projectID, roomID, jobID, state string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,log_path,created_at)
		VALUES (?,?,0,'mch_test',?,?,?,'go test ./...','.',3600,?,'/tmp/scope.log',?)`,
		jobID, agentID, projectID, roomID, "scope guard", state, timestamp()); err != nil {
		t.Fatal(err)
	}
}

func scopeAgentDesired(t *testing.T, s *Store, agentID string) string {
	t.Helper()
	var desired string
	if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, agentID).Scan(&desired); err != nil {
		t.Fatal(err)
	}
	return desired
}

func scopeJobState(t *testing.T, s *Store, jobID string) string {
	t.Helper()
	var state string
	if err := s.db.QueryRow(`SELECT state FROM command_job WHERE id=?`, jobID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// A bulk Stop of a scope whose agent still has an open run_command job is refused for that agent: its desired state and the
// jobs stay untouched, the refusal is returned as the agent's result error naming the open jobs and cancel_command, and it is
// persisted as the scope's failure so a reload shows why the agent still runs.
func TestBulkStopRefusesAgentWithOpenCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, state string }{
		{"running", "running"},
		{"queued", "queued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := scopeReviewFixture(t)
			seedScopeCommandJob(t, s, f.agent.ID, f.project.ID, f.room.ID, "j_"+tc.name, tc.state)
			out := applyScopeReview(t, s, "project", f.project.ID, "stop")
			if len(out.Results) != 1 || out.Results[0].Agent != nil {
				t.Fatalf("stop results: %+v", out.Results)
			}
			message := out.Results[0].Error
			if !strings.Contains(message, "j_"+tc.name) || !strings.Contains(message, tc.state) || !strings.Contains(message, "cancel_command") {
				t.Fatalf("refusal does not name the job and cancel_command: %q", message)
			}
			// The bulk routes have no cancel switch of their own, so the refusal must point at the singular
			// cancel_command command and must not leak the individual stop's cancel_commands wording.
			if strings.Contains(message, "cancel_commands") {
				t.Fatalf("bulk refusal names cancel_commands, which the bulk routes do not take: %q", message)
			}
			if !strings.Contains(message, "repeat the stop") {
				t.Fatalf("refusal does not direct the caller to repeat the stop: %q", message)
			}
			if len(out.Failures) != 1 || out.Failures[0].AgentID != f.agent.ID || out.Failures[0].Action != "stop" {
				t.Fatalf("scope failures: %+v", out.Failures)
			}
			if desired := scopeAgentDesired(t, s, f.agent.ID); desired != "active" {
				t.Fatalf("guarded agent stopped anyway: %s", desired)
			}
			if state := scopeJobState(t, s, "j_"+tc.name); state != tc.state {
				t.Fatalf("command job changed: %s", state)
			}
			state, err := s.ScopeControl(context.Background(), "project", f.project.ID)
			if err != nil {
				t.Fatal(err)
			}
			if state.Desired != "active" {
				t.Fatalf("scope moved while every agent was refused: %+v", state)
			}
		})
	}
}

// A guarded agent keeps the scope unheld, so a stop after the open commands end goes through like a first stop, and the
// following resume restores the agent.
func TestBulkStopRetriesAfterCommandsEnd(t *testing.T) {
	t.Parallel()
	s, f := scopeReviewFixture(t)
	seedScopeCommandJob(t, s, f.agent.ID, f.project.ID, f.room.ID, "j_retry", "queued")
	refused := applyScopeReview(t, s, "project", f.project.ID, "stop")
	if len(refused.Results) != 1 || refused.Results[0].Error == "" {
		t.Fatalf("first stop not refused: %+v", refused.Results)
	}
	if _, err := s.db.Exec(`UPDATE command_job SET state='done',error='' WHERE id='j_retry'`); err != nil {
		t.Fatal(err)
	}
	retried := applyScopeReview(t, s, "project", f.project.ID, "stop")
	if len(retried.Results) != 1 || retried.Results[0].Agent == nil || retried.Results[0].Agent.Desired != "stopped" {
		t.Fatalf("retry stop: %+v", retried.Results)
	}
	if len(retried.Failures) != 0 {
		t.Fatalf("retry left failures: %+v", retried.Failures)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	resumed := applyScopeReview(t, s, "project", f.project.ID, "resume")
	if len(resumed.Results) != 1 || resumed.Results[0].Agent == nil || resumed.Results[0].Agent.Desired != "active" {
		t.Fatalf("resume after guarded stop: %+v", resumed.Results)
	}
}

// A resume the server policy refuses keeps the scope's hold and records the refusal; a retry the policy allows starts the
// agent. This pins the existing hold-and-retry shape the guarded stop shares.
func TestBulkResumePolicyRefusalKeepsHoldForRetry(t *testing.T) {
	t.Parallel()
	s, f := scopeReviewFixture(t)
	applyScopeReview(t, s, "project", f.project.ID, "stop")
	if _, err := s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	state, err := s.ScopeControl(context.Background(), "project", f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var refused ScopeControl
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		refused, err = tx.ControlScopeAllowed("project", f.project.ID, "resume", "usr_scope", state.Rev, func(string, string) bool { return false })
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(refused.Results) != 1 || refused.Results[0].Error == "" || len(refused.Failures) != 1 {
		t.Fatalf("refused resume: %+v %+v", refused.Results, refused.Failures)
	}
	if desired := scopeAgentDesired(t, s, f.agent.ID); desired != "stopped" {
		t.Fatalf("refused resume moved the agent: %s", desired)
	}
	var allowed ScopeControl
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		allowed, err = tx.ControlScopeAllowed("project", f.project.ID, "resume", "usr_scope", refused.Rev, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(allowed.Results) != 1 || allowed.Results[0].Agent == nil || allowed.Results[0].Agent.Desired != "active" || len(allowed.Failures) != 0 {
		t.Fatalf("retry resume: %+v %+v", allowed.Results, allowed.Failures)
	}
}
