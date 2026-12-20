package store

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strconv"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

type ProjectRecoverySettings struct {
	AutoResumeAfterCleanDiagnostic bool `json:"auto_resume_after_clean_diagnostic"`
	// WorktreeMode is "auto" (task rooms get their own Git worktree when the project folder is a Git root) or "off".
	WorktreeMode string `json:"worktree_mode"`
	// HomeLeadOnly limits spawning into the project's home room to roles with the lead capability (default on).
	HomeLeadOnly  bool `json:"home_lead_only"`
	MaxLiveAgents int  `json:"max_live_agents"`
	// DispatcherWorkerQuota limits how many live non-core agents one dispatcher's track may hold; 0 means unlimited.
	DispatcherWorkerQuota         int    `json:"dispatcher_worker_quota"`
	ReviewerAgents                string `json:"reviewer_agents"`
	ReviewerAgentsEnabled         bool   `json:"reviewer_agents_enabled"`
	ReviewerAgentsGlobalEnabled   bool   `json:"reviewer_agents_global_enabled"`
	WorkerRecoveryToLead          bool   `json:"worker_recovery_to_lead"`
	WorkerRecoveryEscalateMinutes int    `json:"worker_recovery_escalate_minutes"`
	// WorkerIdleNoticeMinutes is how long an idle worker waits for its idle notice; see SweepIdleWorkers.
	WorkerIdleNoticeMinutes int `json:"worker_idle_notice_minutes"`
	// CommitGuardPatterns is the project's own commit-guard list: one regular expression per line, `#` comments allowed (internal/commitguard).
	CommitGuardPatterns string `json:"commit_guard_patterns"`
	// CommandGuardPatterns is the project's command guard: one anchored glob per line, `#` comments allowed (internal/commandguard). A
	// matching bash command is refused in each turn's harness, so it has to run through the aimebu run_command tool instead. Empty by
	// default: nothing ships enabled.
	CommandGuardPatterns string `json:"command_guard_patterns"`
	// CommandEnvNames is the project's "Environment passed to commands" setting: the comma-separated variable names an agent's run_command job
	// is additionally given from the supervisor's own environment (internal/adapter.ParseCommandEnvNames; validated on save, migration 179
	// seeded it with the Go toolchain names).
	CommandEnvNames string `json:"command_env_names"`
	// UsageSkipThreshold is the percent of a session or weekly usage window at or above which the role spawn pool's default
	// pick passes a provider over (1-100, default 90); see Server.providerUsagePrelimit.
	UsageSkipThreshold int `json:"usage_skip_threshold"`
	// ReclaimableBuildDirs is the project's "reclaimable build dirs" setting: comma-separated directory names whose ignored contents the
	// close sweep deletes with a closed room's worktree (internal/worktree). Any other ignored file keeps the worktree.
	ReclaimableBuildDirs string `json:"reclaimable_build_dirs"`
}

// ProjectSettingsUpdate is a partial update of the project settings; a nil field is left as it is.
type ProjectSettingsUpdate struct {
	AutoResumeAfterCleanDiagnostic *bool
	WorktreeMode                   *string
	HomeLeadOnly                   *bool
	MaxLiveAgents                  *int
	DispatcherWorkerQuota          *int
	ReviewerAgents                 *string
	WorkerRecoveryToLead           *bool
	WorkerRecoveryEscalateMinutes  *int
	WorkerIdleNoticeMinutes        *int
	CommitGuardPatterns            *string
	CommandGuardPatterns           *string
	CommandEnvNames                *string
	UsageSkipThreshold             *int
	ReclaimableBuildDirs           *string
}

// ProjectCommitGuardPatterns is the project's commit-guard pattern text, empty when it has none or no settings row.
func (s *Store) ProjectCommitGuardPatterns(ctx context.Context, projectID string) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT commit_guard_patterns FROM settings_project WHERE project_id=?`, projectID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return text, err
}

// ProjectCommandGuardPatterns is the project's command-guard patterns as a turn carries them, in the order the person wrote them: empty when
// it has no settings row or no pattern. The save path validates the whole text and refuses a line the dialect cannot parse, but a line that
// reached the table anyway (a row an older build saved, or a hand edit) only costs its own line: the read skips it with a warning and keeps
// the rest, so one bad comma cannot switch the whole guard off.
func (s *Store) ProjectCommandGuardPatterns(ctx context.Context, projectID string) ([]string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT command_guard_patterns FROM settings_project WHERE project_id=?`, projectID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return lenientGuardPatterns(projectID, text)
}

// commandGuardPatterns is ProjectCommandGuardPatterns inside a dispatch transaction: the patterns the turn's harness carries.
func (tx *Tx) commandGuardPatterns(projectID string) ([]string, error) {
	var text string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT command_guard_patterns FROM settings_project WHERE project_id=?`, projectID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return lenientGuardPatterns(projectID, text)
}

// lenientGuardPatterns parses a stored command-guard setting the lenient way and logs each line the dialect had to skip: the log names the
// line number so a person can find the row, and carries no pattern text, like the rest of the guard's logs.
func lenientGuardPatterns(projectID, text string) ([]string, error) {
	patterns, skipped, err := commandguard.ParseSettingLenient(text)
	if err != nil {
		return nil, err
	}
	for _, line := range skipped {
		log.Printf("project %s: command guard pattern line %d dropped (a pattern may not contain a comma)", projectID, line)
	}
	return patterns, nil
}

// ProjectCommandEnvNames is the project's "Environment passed to commands" list as it reaches a command frame: the names the setting names,
// validated when it was saved. A row that no longer parses (edited by hand) contributes nothing rather than failing every command of the
// project: the setting only adds names, and the supervisor refuses a secret-looking one on arrival anyway.
func (s *Store) ProjectCommandEnvNames(ctx context.Context, projectID string) ([]string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT command_env_names FROM settings_project WHERE project_id=?`, projectID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names, _ := adapter.ParseCommandEnvNames(text)
	return names, nil
}

// ProjectReclaimableBuildDirs is the project's "Reclaimable build dirs" list as the close sweep uses it: the directory names whose
// ignored contents do not keep a closed room's worktree. A project with no settings row gets the default list. A stored text that no
// longer parses (edited by hand) contributes no names rather than failing the sweep, and an empty list means every ignored file keeps the
// worktree, which is the safe answer.
func (s *Store) ProjectReclaimableBuildDirs(ctx context.Context, projectID string) ([]string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT reclaimable_build_dirs FROM settings_project WHERE project_id=?`, projectID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return append([]string(nil), worktree.DefaultReclaimableBuildDirs...), nil
	}
	if err != nil {
		return nil, err
	}
	dirs, _ := worktree.ParseReclaimableBuildDirs(text)
	return dirs, nil
}

// RoomCheckoutMode is where a task room's agents work once that has been decided: "worktree", "project_folder", or "" before the first spawn.
func (s *Store) RoomCheckoutMode(ctx context.Context, roomID string) (string, error) {
	var mode string
	err := s.db.QueryRowContext(ctx, `SELECT checkout_mode FROM room WHERE id=?`, roomID).Scan(&mode)
	return mode, err
}

// DecideRoomCheckout records the room's checkout mode if none has been decided and returns the mode in force, which is the earlier
// decision when there was one. With force, an explicit request for a worktree replaces a decision of "project_folder".
func (s *Store) DecideRoomCheckout(ctx context.Context, roomID, mode string, force bool) (string, error) {
	if mode != "project_folder" && mode != "worktree" {
		return "", ErrInvalidTransition
	}
	query := `UPDATE room SET checkout_mode=? WHERE id=? AND checkout_mode=''`
	if force {
		query = `UPDATE room SET checkout_mode=? WHERE id=? AND checkout_mode<>'worktree'`
	}
	if _, err := s.db.ExecContext(ctx, query, mode, roomID); err != nil {
		return "", err
	}
	return s.RoomCheckoutMode(ctx, roomID)
}

// AutoWorktreeApplies says whether a task room gets its worktree by default: the project's mode is "auto" and the room was created at
// or after the moment automatic worktrees took effect, so turning the setting on never splits a room that already works in the project
// folder. A project without a settings row is "auto" from its start.
func (s *Store) AutoWorktreeApplies(ctx context.Context, roomID string) (bool, error) {
	var mode, since, created string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(s.worktree_mode,'auto'),COALESCE(s.worktree_auto_since,''),r.created_at
		FROM room r LEFT JOIN settings_project s ON s.project_id=r.project_id WHERE r.id=?`, roomID).Scan(&mode, &since, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return mode == "auto" && created >= since, err
}

func (s *Store) GetProjectRecoverySettings(ctx context.Context, projectID, userID string) (ProjectRecoverySettings, error) {
	if err := s.ProjectAccess(ctx, userID, projectID); err != nil {
		return ProjectRecoverySettings{}, err
	}
	var settings ProjectRecoverySettings
	err := s.db.QueryRowContext(ctx, `SELECT auto_resume_after_clean_diagnostic,worktree_mode,home_lead_only,max_live_agents,dispatcher_worker_quota,reviewer_agents,worker_recovery_to_lead,worker_recovery_escalate_minutes,worker_idle_notice_minutes,commit_guard_patterns,command_guard_patterns,command_env_names,usage_skip_threshold,reclaimable_build_dirs FROM settings_project WHERE project_id=?`, projectID).
		Scan(&settings.AutoResumeAfterCleanDiagnostic, &settings.WorktreeMode, &settings.HomeLeadOnly, &settings.MaxLiveAgents, &settings.DispatcherWorkerQuota, &settings.ReviewerAgents, &settings.WorkerRecoveryToLead, &settings.WorkerRecoveryEscalateMinutes, &settings.WorkerIdleNoticeMinutes, &settings.CommitGuardPatterns, &settings.CommandGuardPatterns, &settings.CommandEnvNames, &settings.UsageSkipThreshold, &settings.ReclaimableBuildDirs)
	if err == nil {
		err = s.fillReviewerSettings(ctx, &settings)
	}
	return settings, err
}

// SetProjectRecoverySettings stores the project settings that were sent; a nil field is left as it is.
func (s *Store) SetProjectRecoverySettings(ctx context.Context, projectID, userID string, update ProjectSettingsUpdate) (ProjectRecoverySettings, error) {
	autoResume, worktreeMode := update.AutoResumeAfterCleanDiagnostic, update.WorktreeMode
	if worktreeMode != nil && *worktreeMode != "auto" && *worktreeMode != "off" {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.MaxLiveAgents != nil && (*update.MaxLiveAgents < 1 || *update.MaxLiveAgents > 100) {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.DispatcherWorkerQuota != nil && (*update.DispatcherWorkerQuota < 0 || *update.DispatcherWorkerQuota > 100) {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.ReviewerAgents != nil && !validReviewerOverride(*update.ReviewerAgents) {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.WorkerRecoveryEscalateMinutes != nil && (*update.WorkerRecoveryEscalateMinutes < 1 || *update.WorkerRecoveryEscalateMinutes > 1440) {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.WorkerIdleNoticeMinutes != nil && (*update.WorkerIdleNoticeMinutes < 1 || *update.WorkerIdleNoticeMinutes > 1440) {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.CommitGuardPatterns != nil {
		if _, err := commitguard.ParseSetting(*update.CommitGuardPatterns); err != nil {
			return ProjectRecoverySettings{}, ErrInvalidTransition
		}
	}
	if update.CommandGuardPatterns != nil {
		if _, err := commandguard.ParseSetting(*update.CommandGuardPatterns); err != nil {
			return ProjectRecoverySettings{}, ErrInvalidTransition
		}
	}
	if update.CommandEnvNames != nil {
		if _, err := adapter.ParseCommandEnvNames(*update.CommandEnvNames); err != nil {
			return ProjectRecoverySettings{}, ErrInvalidTransition
		}
	}
	if update.UsageSkipThreshold != nil && (*update.UsageSkipThreshold < 1 || *update.UsageSkipThreshold > 100) {
		return ProjectRecoverySettings{}, ErrInvalidTransition
	}
	if update.ReclaimableBuildDirs != nil {
		if _, err := worktree.ParseReclaimableBuildDirs(*update.ReclaimableBuildDirs); err != nil {
			return ProjectRecoverySettings{}, ErrInvalidTransition
		}
	}
	var settings ProjectRecoverySettings
	err := s.Tx(ctx, func(tx *Tx) error {
		var role string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT role FROM membership WHERE project_id=? AND user_id=?`, projectID, userID).Scan(&role); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrForbidden
			}
			return err
		}
		if role != "owner" && role != "operator" {
			return ErrForbidden
		}
		if autoResume != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET auto_resume_after_clean_diagnostic=? WHERE project_id=?`, *autoResume, projectID); err != nil {
				return err
			}
		}
		if update.HomeLeadOnly != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET home_lead_only=? WHERE project_id=?`, *update.HomeLeadOnly, projectID); err != nil {
				return err
			}
		}
		if update.MaxLiveAgents != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET max_live_agents=? WHERE project_id=?`, *update.MaxLiveAgents, projectID); err != nil {
				return err
			}
		}
		if update.DispatcherWorkerQuota != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET dispatcher_worker_quota=? WHERE project_id=?`, *update.DispatcherWorkerQuota, projectID); err != nil {
				return err
			}
		}
		if update.ReviewerAgents != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET reviewer_agents=? WHERE project_id=?`, *update.ReviewerAgents, projectID); err != nil {
				return err
			}
		}
		if update.WorkerRecoveryToLead != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET worker_recovery_to_lead=? WHERE project_id=?`, *update.WorkerRecoveryToLead, projectID); err != nil {
				return err
			}
		}
		if update.WorkerRecoveryEscalateMinutes != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET worker_recovery_escalate_minutes=? WHERE project_id=?`, *update.WorkerRecoveryEscalateMinutes, projectID); err != nil {
				return err
			}
		}
		if update.WorkerIdleNoticeMinutes != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET worker_idle_notice_minutes=? WHERE project_id=?`, *update.WorkerIdleNoticeMinutes, projectID); err != nil {
				return err
			}
		}
		if update.CommitGuardPatterns != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET commit_guard_patterns=? WHERE project_id=?`, *update.CommitGuardPatterns, projectID); err != nil {
				return err
			}
		}
		if update.CommandGuardPatterns != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET command_guard_patterns=? WHERE project_id=?`, *update.CommandGuardPatterns, projectID); err != nil {
				return err
			}
		}
		if update.CommandEnvNames != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET command_env_names=? WHERE project_id=?`, *update.CommandEnvNames, projectID); err != nil {
				return err
			}
		}
		if update.UsageSkipThreshold != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET usage_skip_threshold=? WHERE project_id=?`, *update.UsageSkipThreshold, projectID); err != nil {
				return err
			}
		}
		if update.ReclaimableBuildDirs != nil {
			if _, err := tx.Exec(`UPDATE settings_project SET reclaimable_build_dirs=? WHERE project_id=?`, *update.ReclaimableBuildDirs, projectID); err != nil {
				return err
			}
		}
		if worktreeMode != nil {
			var current string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT worktree_mode FROM settings_project WHERE project_id=?`, projectID).Scan(&current); err != nil {
				return err
			}
			if current != *worktreeMode {
				// Switching on starts the clock: only rooms created from now on get automatic worktrees.
				if _, err := tx.Exec(`UPDATE settings_project SET worktree_mode=?,worktree_auto_since=? WHERE project_id=?`, *worktreeMode, timestamp(), projectID); err != nil {
					return err
				}
			}
		}
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT auto_resume_after_clean_diagnostic,worktree_mode,home_lead_only,max_live_agents,dispatcher_worker_quota,reviewer_agents,worker_recovery_to_lead,worker_recovery_escalate_minutes,worker_idle_notice_minutes,commit_guard_patterns,command_guard_patterns,command_env_names,usage_skip_threshold,reclaimable_build_dirs FROM settings_project WHERE project_id=?`, projectID).
			Scan(&settings.AutoResumeAfterCleanDiagnostic, &settings.WorktreeMode, &settings.HomeLeadOnly, &settings.MaxLiveAgents, &settings.DispatcherWorkerQuota, &settings.ReviewerAgents, &settings.WorkerRecoveryToLead, &settings.WorkerRecoveryEscalateMinutes, &settings.WorkerIdleNoticeMinutes, &settings.CommitGuardPatterns, &settings.CommandGuardPatterns, &settings.CommandEnvNames, &settings.UsageSkipThreshold, &settings.ReclaimableBuildDirs); err != nil {
			return err
		}
		if err := tx.fillReviewerSettings(&settings); err != nil {
			return err
		}
		_, err := tx.AppendEvent(Event{Kind: "project_settings_updated", ProjectID: projectID,
			PayloadJSON: payloadJSON(map[string]string{"auto_resume_after_clean_diagnostic": strconv.FormatBool(settings.AutoResumeAfterCleanDiagnostic), "worktree_mode": settings.WorktreeMode, "home_lead_only": strconv.FormatBool(settings.HomeLeadOnly), "max_live_agents": strconv.Itoa(settings.MaxLiveAgents), "dispatcher_worker_quota": strconv.Itoa(settings.DispatcherWorkerQuota), "reviewer_agents": settings.ReviewerAgents, "worker_recovery_to_lead": strconv.FormatBool(settings.WorkerRecoveryToLead), "worker_recovery_escalate_minutes": strconv.Itoa(settings.WorkerRecoveryEscalateMinutes), "worker_idle_notice_minutes": strconv.Itoa(settings.WorkerIdleNoticeMinutes), "command_env_names": settings.CommandEnvNames, "usage_skip_threshold": strconv.Itoa(settings.UsageSkipThreshold), "reclaimable_build_dirs": settings.ReclaimableBuildDirs})})
		return err
	})
	return settings, err
}

// ProjectUsageSkipThreshold reads the project's prelimit spawn threshold (the percent of a session or weekly usage window at
// or above which the role spawn pool's default pick passes the provider over): 90 when the project has no settings row.
func (s *Store) ProjectUsageSkipThreshold(ctx context.Context, projectID string) (int, error) {
	var threshold int
	err := s.db.QueryRowContext(ctx, `SELECT usage_skip_threshold FROM settings_project WHERE project_id=?`, projectID).Scan(&threshold)
	if errors.Is(err, sql.ErrNoRows) {
		return 90, nil
	}
	return threshold, err
}

// ensureUsageSkipThresholdColumn adds the prelimit spawn threshold of settings_project the same way (see migration 173),
// so replaying the migration cannot meet a column an earlier run already added.
func ensureUsageSkipThresholdColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='usage_skip_threshold'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN usage_skip_threshold INTEGER NOT NULL DEFAULT 90
  CHECK (usage_skip_threshold BETWEEN 1 AND 100)`)
	return err
}

// ensureReclaimableBuildDirsColumn adds the project's reclaimable build dirs column the same way (see migration 188), so replaying the
// migration cannot meet a column an earlier run already added. The default is the same list internal/worktree ships.
func ensureReclaimableBuildDirsColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='reclaimable_build_dirs'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN reclaimable_build_dirs TEXT NOT NULL DEFAULT '`+worktree.ReclaimableBuildDirsText(worktree.DefaultReclaimableBuildDirs)+`'`)
	return err
}

// ensureDispatcherWorkerQuotaColumn adds settings_project.dispatcher_worker_quota (migration 215), the optional
// per-dispatcher worker quota; 0 means unlimited. Replaying the migration cannot add a column an earlier run already added.
func ensureDispatcherWorkerQuotaColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='dispatcher_worker_quota'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN dispatcher_worker_quota INTEGER NOT NULL DEFAULT 0
  CHECK (dispatcher_worker_quota >= 0)`)
	return err
}
