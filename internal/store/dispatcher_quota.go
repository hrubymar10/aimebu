package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// checkDispatcherWorkerQuota enforces settings_project.dispatcher_worker_quota for one dispatcher in the caller's
// transaction. It counts the same live, non-core agents as max_live_agents (the live predicate and flowCoreRole),
// limited to agents owned by the dispatcher, so an agent the lead or a person spawned never counts. A quota of 0 is
// unlimited; only a dispatcher role carries a quota.
func (tx *Tx) checkDispatcherWorkerQuota(projectID, ownerID, excludeID, flowKey string) error {
	if ownerID == "" {
		return nil
	}
	var roleKey, slug string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,a.slug FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, ownerID, projectID).Scan(&roleKey, &slug)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if roleKey != "dispatcher" {
		return nil
	}
	quota, err := tx.dispatcherWorkerQuota(projectID)
	if err != nil {
		return err
	}
	if quota <= 0 {
		return nil
	}
	skip := map[string]bool{}
	if excludeID != "" {
		skip[excludeID] = true
	}
	workers, err := tx.liveMeteredAgentsForOwner(projectID, ownerID, flowKey, skip)
	if err != nil {
		return err
	}
	if workers >= quota {
		return &SpawnLimitError{Kind: "dispatcher_quota", DispatcherID: ownerID, Dispatcher: slug, Workers: workers, Quota: quota}
	}
	return nil
}

// checkDispatcherWorkerQuotaForMove enforces the target dispatcher's quota for a track move: the target's live
// non-core agents after adding the moving track's live agents must not exceed the quota.
func (tx *Tx) checkDispatcherWorkerQuotaForMove(projectID, targetDispatcherID string, movingLive int, movingIDs map[string]bool, flowKey string) error {
	var roleKey, slug string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,a.slug FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, targetDispatcherID, projectID).Scan(&roleKey, &slug)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if roleKey != "dispatcher" {
		return nil
	}
	quota, err := tx.dispatcherWorkerQuota(projectID)
	if err != nil {
		return err
	}
	// Moving only stopped workers adds no live worker to the target's track; a target
	// already over its quota is not this move's doing.
	if quota <= 0 || movingLive == 0 {
		return nil
	}
	current, err := tx.liveMeteredAgentsForOwner(projectID, targetDispatcherID, flowKey, movingIDs)
	if err != nil {
		return err
	}
	after := current + movingLive
	if after > quota {
		return &SpawnLimitError{Kind: "dispatcher_quota", DispatcherID: targetDispatcherID, Dispatcher: slug, Workers: after, Quota: quota, WouldExceed: true}
	}
	return nil
}

func (tx *Tx) dispatcherWorkerQuota(projectID string) (int, error) {
	var quota int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE((SELECT dispatcher_worker_quota FROM settings_project WHERE project_id=?),0)`, projectID).Scan(&quota)
	return quota, err
}

// liveMeteredAgentsForOwner counts the live non-core agents owned by ownerID using the same predicate as
// meteredLiveAgents, skipping any id in skip.
func (tx *Tx) liveMeteredAgentsForOwner(projectID, ownerID, flowKey string, skip map[string]bool) (int, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,r.role_key,r.cap_is_lead,r.cardinality FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.assigner_agent_id=? AND a.revoked_at IS NULL
		AND (a.desired!='stopped' OR a.observed!='stopped')`, projectID, ownerID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id, roleKey, cardinality string
		var lead bool
		if err := rows.Scan(&id, &roleKey, &lead, &cardinality); err != nil {
			return 0, err
		}
		if skip[id] || flowCoreRole(flowKey, roleKey, lead, cardinality) {
			continue
		}
		count++
	}
	return count, rows.Err()
}

func dispatcherQuotaMessage(e *SpawnLimitError) string {
	if e.WouldExceed {
		return fmt.Sprintf("moving this track would exceed dispatcher %s's worker quota (%d live worker%s after the move, quota %d); raise dispatcher_worker_quota in the project settings or move a worker to another track", e.Dispatcher, e.Workers, spawnPlural(e.Workers), e.Quota)
	}
	return fmt.Sprintf("dispatcher %s has reached its worker quota (%d live worker%s, quota %d); raise dispatcher_worker_quota in the project settings or move a worker to another track", e.Dispatcher, e.Workers, spawnPlural(e.Workers), e.Quota)
}
