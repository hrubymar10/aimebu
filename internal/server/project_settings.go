package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

func (s *Server) projectRecoverySettings(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("project")
	if r.Method == http.MethodGet {
		settings, err := s.Store.GetProjectRecoverySettings(r.Context(), projectID, userID(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, settings)
		return
	}
	var req struct {
		AutoResumeAfterCleanDiagnostic *bool   `json:"auto_resume_after_clean_diagnostic"`
		WorktreeMode                   *string `json:"worktree_mode"`
		HomeLeadOnly                   *bool   `json:"home_lead_only"`
		MaxLiveAgents                  *int    `json:"max_live_agents"`
		DispatcherWorkerQuota          *int    `json:"dispatcher_worker_quota"`
		ReviewerAgents                 *string `json:"reviewer_agents"`
		WorkerRecoveryToLead           *bool   `json:"worker_recovery_to_lead"`
		WorkerRecoveryEscalateMinutes  *int    `json:"worker_recovery_escalate_minutes"`
		WorkerIdleNoticeMinutes        *int    `json:"worker_idle_notice_minutes"`
		CommitGuardPatterns            *string `json:"commit_guard_patterns"`
		CommandGuardPatterns           *string `json:"command_guard_patterns"`
		CommandEnvNames                *string `json:"command_env_names"`
		UsageSkipThreshold             *int    `json:"usage_skip_threshold"`
		ReclaimableBuildDirs           *string `json:"reclaimable_build_dirs"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.AutoResumeAfterCleanDiagnostic == nil && req.WorktreeMode == nil && req.HomeLeadOnly == nil && req.MaxLiveAgents == nil && req.DispatcherWorkerQuota == nil && req.ReviewerAgents == nil && req.WorkerRecoveryToLead == nil && req.WorkerRecoveryEscalateMinutes == nil && req.WorkerIdleNoticeMinutes == nil && req.CommitGuardPatterns == nil && req.CommandGuardPatterns == nil && req.CommandEnvNames == nil && req.UsageSkipThreshold == nil && req.ReclaimableBuildDirs == nil {
		apiError(w, 400, "invalid_request", "a project setting is required")
		return
	}
	if req.WorktreeMode != nil && *req.WorktreeMode != "auto" && *req.WorktreeMode != "off" {
		apiError(w, 400, "invalid_request", "worktree_mode must be auto or off")
		return
	}
	if req.MaxLiveAgents != nil && (*req.MaxLiveAgents < 1 || *req.MaxLiveAgents > 100) {
		apiError(w, 400, "invalid_request", "max_live_agents must be between 1 and 100")
		return
	}
	if req.DispatcherWorkerQuota != nil && (*req.DispatcherWorkerQuota < 0 || *req.DispatcherWorkerQuota > 100) {
		apiError(w, 400, "invalid_request", "dispatcher_worker_quota must be between 0 and 100")
		return
	}
	if req.ReviewerAgents != nil && *req.ReviewerAgents != "inherit" && *req.ReviewerAgents != "on" && *req.ReviewerAgents != "off" {
		apiError(w, 400, "invalid_request", "reviewer_agents must be inherit, on or off")
		return
	}
	if req.WorkerRecoveryEscalateMinutes != nil && (*req.WorkerRecoveryEscalateMinutes < 1 || *req.WorkerRecoveryEscalateMinutes > 1440) {
		apiError(w, 400, "invalid_request", "worker_recovery_escalate_minutes must be between 1 and 1440")
		return
	}
	if req.WorkerIdleNoticeMinutes != nil && (*req.WorkerIdleNoticeMinutes < 1 || *req.WorkerIdleNoticeMinutes > 1440) {
		apiError(w, 400, "invalid_request", "worker_idle_notice_minutes must be between 1 and 1440")
		return
	}
	if req.CommitGuardPatterns != nil {
		if _, err := commitguard.ParseSetting(*req.CommitGuardPatterns); err != nil {
			var lineErr *commitguard.LineError
			switch {
			case errors.As(err, &lineErr):
				apiError(w, 400, "invalid_request", "commit_guard_patterns: "+lineErr.Error())
			default:
				apiError(w, 400, "invalid_request", "commit_guard_patterns must be at most "+strconv.Itoa(commitguard.MaxSettingBytes>>10)+" KiB")
			}
			return
		}
	}
	if req.CommandGuardPatterns != nil {
		if _, err := commandguard.ParseSetting(*req.CommandGuardPatterns); err != nil {
			if errors.Is(err, commandguard.ErrSettingTooLarge) {
				apiError(w, 400, "invalid_request", "command_guard_patterns must be at most "+strconv.Itoa(commandguard.MaxSettingBytes>>10)+" KiB")
			} else {
				apiError(w, 400, "invalid_request", "command_guard_patterns: "+err.Error())
			}
			return
		}
	}
	if req.CommandEnvNames != nil {
		if _, err := adapter.ParseCommandEnvNames(*req.CommandEnvNames); err != nil {
			apiError(w, 400, "invalid_request", "command_env_names: "+err.Error())
			return
		}
	}
	if req.UsageSkipThreshold != nil && (*req.UsageSkipThreshold < 1 || *req.UsageSkipThreshold > 100) {
		apiError(w, 400, "invalid_request", "usage_skip_threshold must be between 1 and 100")
		return
	}
	if req.ReclaimableBuildDirs != nil {
		if _, err := worktree.ParseReclaimableBuildDirs(*req.ReclaimableBuildDirs); err != nil {
			apiError(w, 400, "invalid_request", "reclaimable_build_dirs: "+err.Error())
			return
		}
	}
	settings, err := s.Store.SetProjectRecoverySettings(r.Context(), projectID, userID(r), store.ProjectSettingsUpdate{AutoResumeAfterCleanDiagnostic: req.AutoResumeAfterCleanDiagnostic, WorktreeMode: req.WorktreeMode, HomeLeadOnly: req.HomeLeadOnly, MaxLiveAgents: req.MaxLiveAgents, DispatcherWorkerQuota: req.DispatcherWorkerQuota, ReviewerAgents: req.ReviewerAgents, WorkerRecoveryToLead: req.WorkerRecoveryToLead, WorkerRecoveryEscalateMinutes: req.WorkerRecoveryEscalateMinutes, WorkerIdleNoticeMinutes: req.WorkerIdleNoticeMinutes, CommitGuardPatterns: req.CommitGuardPatterns, CommandGuardPatterns: req.CommandGuardPatterns, CommandEnvNames: req.CommandEnvNames, UsageSkipThreshold: req.UsageSkipThreshold, ReclaimableBuildDirs: req.ReclaimableBuildDirs})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, settings)
}
