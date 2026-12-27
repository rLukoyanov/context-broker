package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

// usageCostUSD converts token usage into USD using the configured prices.
func (s *Service) usageCostUSD(u domain.UsageInput) float64 {
	p := s.Cfg.Pricing
	cost := (float64(u.UncachedInputTokens)*p.InputPerMillionUSD +
		float64(u.CacheReadInputTokens)*p.CacheReadPerMillionUSD +
		float64(u.CacheWriteInputTokens)*p.CacheWritePerMillionUSD +
		float64(u.OutputTokens)*p.OutputPerMillionUSD) / 1_000_000
	return domain.RoundUSD(cost)
}

// insertUsageRecord writes one usage_records row and returns its USD cost.
func (s *Service) insertUsageRecord(ctx context.Context, q DBTX, workspaceID string, session *domain.SessionRow, leaseID, taskID *string, usage domain.UsageInput, source string) (float64, error) {
	cost := s.usageCostUSD(usage)
	provider := usage.Provider
	if provider == "" {
		provider = session.Agent.Provider
	}
	model := usage.Model
	if model == "" {
		model = session.Agent.Model
	}
	_, err := q.Exec(ctx, `INSERT INTO usage_records
		(workspace_id, session_id, lease_id, task_id, provider, model,
		 uncached_input_tokens, cache_read_input_tokens, cache_write_input_tokens, output_tokens,
		 cost_usd, source)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		workspaceID, session.ID, leaseID, taskID, provider, model,
		usage.UncachedInputTokens, usage.CacheReadInputTokens, usage.CacheWriteInputTokens, usage.OutputTokens,
		cost, source)
	return cost, err
}

func (s *Service) freeLeaseLocks(ctx context.Context, q DBTX, leaseID string) error {
	_, err := q.Exec(ctx, "DELETE FROM resource_locks WHERE lease_id = $1", leaseID)
	return err
}

// invalidateManifestForLease marks manifest entries for artifacts touched by the
// lease as unknown/cold. The agent may have changed files in write_scope or
// reported artifacts_touched, so cached context for those artifacts can no
// longer be trusted. When anything was invalidated the session manifest
// revision advances, forcing a fresh delta calculation on the next pull.
func (s *Service) invalidateManifestForLease(ctx context.Context, q DBTX, lease *domain.LeaseRow, writeScope []string, extraArtifactIDs, extraRefs []string) (bool, error) {
	extraIDs := map[string]bool{}
	for _, id := range extraArtifactIDs {
		if id != "" {
			extraIDs[id] = true
		}
	}
	extraRefSet := map[string]bool{}
	for _, ref := range extraRefs {
		if ref != "" {
			extraRefSet[ref] = true
		}
	}
	if len(writeScope) == 0 && len(extraIDs) == 0 && len(extraRefSet) == 0 {
		return false, nil
	}
	rows, err := q.Query(ctx, `SELECT e.artifact_id, a.ref
		  FROM session_manifest_entries e
		  JOIN artifacts a ON a.id = e.artifact_id
		 WHERE e.session_id = $1`, lease.SessionID)
	if err != nil {
		return false, err
	}
	var invalidated []string
	for rows.Next() {
		var artifactID, ref string
		if err := rows.Scan(&artifactID, &ref); err != nil {
			rows.Close()
			return false, err
		}
		matched := extraIDs[artifactID] || extraRefSet[ref]
		if !matched {
			for _, scope := range writeScope {
				if domain.ScopeCoversRef(scope, ref) {
					matched = true
					break
				}
			}
		}
		if matched {
			invalidated = append(invalidated, artifactID)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if len(invalidated) == 0 {
		return false, nil
	}
	if _, err := q.Exec(ctx, `UPDATE session_manifest_entries
		SET state='unknown', cache_state='cold', cache_confidence=0
		WHERE session_id=$1 AND artifact_id = ANY($2::text[])`, lease.SessionID, invalidated); err != nil {
		return false, err
	}
	if _, err := q.Exec(ctx, `UPDATE sessions
		SET manifest_revision = manifest_revision + 1,
		    manifest_observed_at = now(),
		    updated_at = now()
		WHERE workspace_id=$1 AND id=$2`, lease.WorkspaceID, lease.SessionID); err != nil {
		return false, err
	}
	return true, nil
}

// unblockDependents moves blocked tasks to ready once all of their dependencies
// are done. It is called when a task completes.
func (s *Service) unblockDependents(ctx context.Context, q DBTX, workspaceID, doneTaskID string) error {
	_, err := q.Exec(ctx, `UPDATE tasks t
		SET status='ready', updated_at=now(), revision=t.revision+1
		WHERE t.workspace_id=$1
		  AND t.status='blocked'
		  AND EXISTS (
		    SELECT 1 FROM task_dependencies d
		     WHERE d.task_id=t.id AND d.depends_on_task_id=$2
		  )
		  AND NOT EXISTS (
		    SELECT 1 FROM task_dependencies d
		    JOIN tasks dt ON dt.id=d.depends_on_task_id
		    WHERE d.task_id=t.id AND dt.status <> 'done'
		  )`, workspaceID, doneTaskID)
	return err
}

// closeExpiredLeaseInTx expires a lease that is past expires_at. Expiry counts
// as a failure for the task: it is requeued while failures remain, otherwise
// marked failed. Locks are released and manifest entries invalidated.
func (s *Service) closeExpiredLeaseInTx(ctx context.Context, q DBTX, lease *domain.LeaseRow, task *domain.TaskRow, now time.Time) (int, string, error) {
	if _, err := q.Exec(ctx, `UPDATE leases SET status='expired', close_reason='lease_expired', closed_at=$3
		WHERE id=$1 AND workspace_id=$2`, lease.ID, lease.WorkspaceID, now); err != nil {
		return 0, "", err
	}
	if err := s.freeLeaseLocks(ctx, q, lease.ID); err != nil {
		return 0, "", err
	}
	if _, err := s.invalidateManifestForLease(ctx, q, lease, task.WriteScope, nil, nil); err != nil {
		return 0, "", err
	}
	failures := task.Failures + 1
	taskStatus := domain.StatusReady
	if failures >= task.MaxFailures {
		taskStatus = domain.StatusFailed
	}
	_, err := q.Exec(ctx, `UPDATE tasks SET
		status=$3,
		failures=$4,
		avoid_session_id=NULL,
		failed_at = CASE WHEN $3='failed' THEN $5::timestamptz ELSE failed_at END,
		updated_at=$5,
		revision=revision+1
		WHERE id=$1 AND workspace_id=$2`, task.ID, lease.WorkspaceID, taskStatus, failures, now)
	return failures, taskStatus, err
}

// expireLeaseIfDue expires one specific lease if it is still active and past
// expires_at. Used lazily by lease operations before they reject a lease.
func (s *Service) expireLeaseIfDue(ctx context.Context, workspaceID, leaseID string) (bool, error) {
	expired := false
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		lease, err := getLease(ctx, tx, workspaceID, leaseID, true)
		if err != nil {
			if ae, ok := apperr.As(err); ok && ae.Status == 404 {
				return nil
			}
			return err
		}
		now := s.now()
		if lease.Status != "active" || lease.ExpiresAt.After(now) {
			return nil
		}
		task, err := getTask(ctx, tx, workspaceID, lease.TaskID, true)
		if err != nil {
			return err
		}
		if _, _, err := s.closeExpiredLeaseInTx(ctx, tx, lease, task, now); err != nil {
			return err
		}
		expired = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if expired {
		s.Notifier.Notify()
	}
	return expired, nil
}

// ExpireDueLeases is the background sweep: it expires active leases whose
// expires_at has passed, in batches of 50 using FOR UPDATE SKIP LOCKED so
// multiple sweeper instances can run safely.
func (s *Service) ExpireDueLeases(ctx context.Context) (int, error) {
	total := 0
	for batch := 0; batch < 20; batch++ {
		processed := 0
		err := s.WithTx(ctx, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id, workspace_id FROM leases
				WHERE status='active' AND expires_at <= now()
				ORDER BY expires_at
				LIMIT 50
				FOR UPDATE SKIP LOCKED`)
			if err != nil {
				return err
			}
			type dueRow struct{ id, workspaceID string }
			var due []dueRow
			for rows.Next() {
				var r dueRow
				if err := rows.Scan(&r.id, &r.workspaceID); err != nil {
					rows.Close()
					return err
				}
				due = append(due, r)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			for _, d := range due {
				lease, err := getLease(ctx, tx, d.workspaceID, d.id, true)
				if err != nil {
					return err
				}
				now := s.now()
				if lease.Status != "active" || lease.ExpiresAt.After(now) {
					continue
				}
				task, err := getTask(ctx, tx, d.workspaceID, lease.TaskID, true)
				if err != nil {
					return err
				}
				if _, _, err := s.closeExpiredLeaseInTx(ctx, tx, lease, task, now); err != nil {
					return err
				}
				processed++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += processed
		if processed < 50 {
			break
		}
	}
	if total > 0 {
		s.Notifier.Notify()
	}
	return total, nil
}

// revokeActiveLeaseInTx revokes an active lease when its session closes.
// Submitted leases are left alone for verification. A revocation counts as a
// release (not a failure), and fails the task once max_releases_per_task is exceeded.
func (s *Service) revokeActiveLeaseInTx(ctx context.Context, q DBTX, lease *domain.LeaseRow, task *domain.TaskRow, pool *domain.PoolRow, now time.Time, reason string) error {
	if _, err := q.Exec(ctx, `UPDATE leases SET status='revoked', close_reason=$3, closed_at=$4
		WHERE id=$1 AND workspace_id=$2`, lease.ID, lease.WorkspaceID, reason, now); err != nil {
		return err
	}
	if err := s.freeLeaseLocks(ctx, q, lease.ID); err != nil {
		return err
	}
	if _, err := s.invalidateManifestForLease(ctx, q, lease, task.WriteScope, nil, nil); err != nil {
		return err
	}
	releases := task.Releases + 1
	status := domain.StatusReady
	if releases > pool.MaxReleasesPerTask {
		status = domain.StatusFailed
	}
	_, err := q.Exec(ctx, `UPDATE tasks SET
		status=$3,
		releases=$4,
		avoid_session_id=NULL,
		failed_at = CASE WHEN $3='failed' THEN $5::timestamptz ELSE failed_at END,
		updated_at=$5,
		revision=revision+1
		WHERE id=$1 AND workspace_id=$2`, task.ID, lease.WorkspaceID, status, releases, now)
	return err
}

// leaseStateError maps a non-active lease status to the stable API error.
func leaseStateError(lease *domain.LeaseRow) *apperr.Error {
	if lease.Status == "expired" || (lease.Status == "failed" && lease.CloseReason != nil && *lease.CloseReason == "lease_expired") {
		return apperr.New("LEASE_EXPIRED", "Lease has expired", 409, map[string]any{"lease_id": lease.ID, "task_id": lease.TaskID}, false)
	}
	if lease.Status == "revoked" {
		return apperr.New("LEASE_REVOKED", "Lease was revoked", 409, map[string]any{"lease_id": lease.ID, "task_id": lease.TaskID}, false)
	}
	return apperr.New("LEASE_NOT_ACTIVE", fmt.Sprintf("Lease is not active (status=%s)", lease.Status), 409, map[string]any{
		"lease_id": lease.ID, "task_id": lease.TaskID, "lease_status": lease.Status,
	}, false)
}

var _ = errors.Is
var _ = pgconn.CommandTag{}
