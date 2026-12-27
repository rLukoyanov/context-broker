package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func assertLeaseOwner(auth *Auth, lease *domain.LeaseRow) error {
	if auth.Type == "session" && lease.SessionID != auth.SessionID {
		return apperr.Forbidden("You cannot access another session's lease", map[string]any{"lease_id": lease.ID})
	}
	return nil
}

// assertActiveOrThrow loads a lease and verifies it is active and unexpired.
// Lazily expired leases are swept in a separate transaction before the
// LEASE_EXPIRED error is returned, so status and error stay consistent.
func (s *Service) assertActiveOrThrow(ctx context.Context, auth *Auth, workspaceID, leaseID string) (*domain.LeaseRow, error) {
	lease, err := getLease(ctx, s.DB, workspaceID, leaseID, false)
	if err != nil {
		return nil, err
	}
	if err := assertLeaseOwner(auth, lease); err != nil {
		return nil, err
	}
	now := s.now()
	if lease.Status == "active" && !lease.ExpiresAt.After(now) {
		if _, err := s.expireLeaseIfDue(ctx, workspaceID, leaseID); err != nil {
			return nil, err
		}
		return nil, apperr.New("LEASE_EXPIRED", "Lease has expired", 409, map[string]any{"lease_id": leaseID, "task_id": lease.TaskID}, false)
	}
	if lease.Status != "active" {
		return nil, leaseStateError(lease)
	}
	return lease, nil
}

// expireInsideTxOrThrow expires a lease found expired while holding its row
// lock, commits that transition via the ambient transaction, and aborts the
// caller's operation with LEASE_EXPIRED.
func (s *Service) expireInsideTxOrThrow(ctx context.Context, tx pgx.Tx, lease *domain.LeaseRow, task *domain.TaskRow, now time.Time) error {
	if lease.Status != "active" || lease.ExpiresAt.After(now) {
		return leaseStateError(lease)
	}
	if _, _, err := s.closeExpiredLeaseInTx(ctx, tx, lease, task, now); err != nil {
		return err
	}
	return apperr.New("LEASE_EXPIRED", "Lease has expired", 409, map[string]any{"lease_id": lease.ID, "task_id": lease.TaskID}, false)
}

func idemScope(auth *Auth) string {
	if auth.Type == "session" {
		return auth.SessionID
	}
	return "admin"
}

func (s *Service) HeartbeatLease(ctx context.Context, auth *Auth, leaseID string, input domain.HeartbeatInput, requestIDOverride string) (int, map[string]any, error) {
	requestID := requestIDOverride
	if requestID == "" {
		requestID = input.RequestID
	}
	if err := assertIdempotencyKeySource(requestID); err != nil {
		return 0, nil, err
	}
	payloadInput := input
	payloadInput.RequestID = ""
	route := fmt.Sprintf("/leases/%s/heartbeat", leaseID)
	return s.RunIdempotent(ctx, idemArgs{
		WorkspaceID: auth.WorkspaceID, Scope: idemScope(auth), Route: route, Key: requestID,
		RequestHash: payloadHash(payloadInput), TTLSeconds: idempotencyTTLSeconds,
	}, func() (int, map[string]any, error) {
		initial, err := getLease(ctx, s.DB, auth.WorkspaceID, leaseID, false)
		if err != nil {
			return 0, nil, err
		}
		if err := assertLeaseOwner(auth, initial); err != nil {
			return 0, nil, err
		}
		if initial.Status == "active" && !initial.ExpiresAt.After(s.now()) {
			if _, err := s.expireLeaseIfDue(ctx, auth.WorkspaceID, leaseID); err != nil {
				return 0, nil, err
			}
			return 0, nil, apperr.New("LEASE_EXPIRED", "Lease has expired", 409, map[string]any{"lease_id": leaseID, "task_id": initial.TaskID}, false)
		}
		if initial.Status != "active" {
			return 0, nil, leaseStateError(initial)
		}
		var body map[string]any
		err = s.WithTx(ctx, func(tx pgx.Tx) error {
			lease, err := getLease(ctx, tx, auth.WorkspaceID, leaseID, true)
			if err != nil {
				return err
			}
			if err := assertLeaseOwner(auth, lease); err != nil {
				return err
			}
			if lease.FencingToken != input.FencingToken {
				return apperr.New("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, map[string]any{
					"lease_id": leaseID, "expected_fencing_token": lease.FencingToken,
				}, false)
			}
			task, err := getTask(ctx, tx, auth.WorkspaceID, lease.TaskID, true)
			if err != nil {
				return err
			}
			now := s.now()
			if lease.Status != "active" {
				return leaseStateError(lease)
			}
			if !lease.ExpiresAt.After(now) {
				return s.expireInsideTxOrThrow(ctx, tx, lease, task, now)
			}
			pool, err := getPool(ctx, tx, auth.WorkspaceID, task.PoolID, false)
			if err != nil {
				return err
			}
			extendSeconds := pool.LeaseTTLSeconds
			if input.ExtendSeconds != nil {
				extendSeconds = *input.ExtendSeconds
			}
			wanted := now.Add(time.Duration(extendSeconds) * time.Second)
			if wanted.After(lease.MaxExpiresAt) {
				wanted = lease.MaxExpiresAt
			}
			newExpires := lease.ExpiresAt
			if wanted.After(newExpires) {
				newExpires = wanted
			}
			if _, err := tx.Exec(ctx, "UPDATE leases SET expires_at=$3 WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, leaseID, newExpires); err != nil {
				return err
			}
			body = map[string]any{
				"lease_id":       lease.ID,
				"fencing_token":  lease.FencingToken,
				"status":         "active",
				"expires_at":     newExpires.UTC().Format(time.RFC3339Nano),
				"max_expires_at": lease.MaxExpiresAt.UTC().Format(time.RFC3339Nano),
			}
			return nil
		})
		if err != nil {
			return 0, nil, err
		}
		return 200, body, nil
	})
}

// CompleteLease submits the leased task as completed. In evidence mode all
// required evidence types must be present as passed checks; otherwise the
// call is rejected and the lease stays active. In external/manual mode the
// lease becomes submitted and the task waits for verification.
func (s *Service) CompleteLease(ctx context.Context, auth *Auth, leaseID string, input domain.CompleteTaskInput, requestIDOverride string) (int, map[string]any, error) {
	requestID := requestIDOverride
	if requestID == "" {
		requestID = input.RequestID
	}
	if err := assertIdempotencyKeySource(requestID); err != nil {
		return 0, nil, err
	}
	payloadInput := input
	payloadInput.RequestID = ""
	route := fmt.Sprintf("/leases/%s/complete", leaseID)
	return s.RunIdempotent(ctx, idemArgs{
		WorkspaceID: auth.WorkspaceID, Scope: idemScope(auth), Route: route, Key: requestID,
		RequestHash: payloadHash(payloadInput), TTLSeconds: idempotencyTTLSeconds,
	}, func() (int, map[string]any, error) {
		if _, err := s.assertActiveOrThrow(ctx, auth, auth.WorkspaceID, leaseID); err != nil {
			return 0, nil, err
		}
		var body map[string]any
		err := s.WithTx(ctx, func(tx pgx.Tx) error {
			lease, err := getLease(ctx, tx, auth.WorkspaceID, leaseID, true)
			if err != nil {
				return err
			}
			if err := assertLeaseOwner(auth, lease); err != nil {
				return err
			}
			if lease.FencingToken != input.FencingToken {
				return apperr.New("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, map[string]any{
					"lease_id": leaseID, "expected_fencing_token": lease.FencingToken,
				}, false)
			}
			task, err := getTask(ctx, tx, auth.WorkspaceID, lease.TaskID, true)
			if err != nil {
				return err
			}
			now := s.now()
			if lease.Status != "active" {
				return leaseStateError(lease)
			}
			if !lease.ExpiresAt.After(now) {
				return s.expireInsideTxOrThrow(ctx, tx, lease, task, now)
			}
			policy := task.Verification
			var checks []domain.VerificationCheck
			if input.Verification != nil && input.Verification.Checks != nil {
				checks = input.Verification.Checks
			}
			if policy.Mode == "evidence" {
				var missing []string
				for _, required := range policy.RequiredEvidence {
					found := false
					for _, c := range checks {
						if c.Type == required && c.Status == "passed" {
							found = true
							break
						}
					}
					if !found {
						missing = append(missing, required)
					}
				}
				var failedChecks []string
				for _, c := range checks {
					if c.Status != "passed" {
						failedChecks = append(failedChecks, c.Name)
					}
				}
				if len(missing) > 0 || len(failedChecks) > 0 {
					missing = nonNilStrings(missing)
					failedChecks = nonNilStrings(failedChecks)
					return apperr.Unprocessable("VERIFICATION_NOT_SATISFIED", "Required verification evidence is missing or failed", map[string]any{
						"missing_evidence": missing, "failed_checks": failedChecks,
					})
				}
			}
			session, err := getSession(ctx, tx, auth.WorkspaceID, lease.SessionID, false)
			if err != nil {
				return err
			}
			awaitingVerification := policy.Mode != "evidence"
			var verificationID *string
			if awaitingVerification {
				vid := newID("ver")
				verificationID = &vid
				if _, err := tx.Exec(ctx, "UPDATE leases SET status='submitted', close_reason='submitted' WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, lease.ID); err != nil {
					return err
				}
				evidence := map[string]any{
					"summary":           input.Summary,
					"checks":            nonNilChecks(checks),
					"artifacts_touched": nonNilTouched(input.ArtifactsTouched),
				}
				if _, err := tx.Exec(ctx, `INSERT INTO verifications (id, workspace_id, task_id, lease_id, mode, status, evidence, created_at, updated_at)
					VALUES ($1,$2,$3,$4,$5,'pending',$6::jsonb,$7,$7)`,
					vid, auth.WorkspaceID, task.ID, lease.ID, policy.Mode, string(mustJSON(evidence)), now); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE tasks SET status='verification_pending', avoid_session_id=NULL, updated_at=$3, revision=revision+1
					WHERE workspace_id=$1 AND id=$2`, auth.WorkspaceID, task.ID, now); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(ctx, "UPDATE leases SET status='completed', close_reason='completed', closed_at=$3 WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, lease.ID, now); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE tasks SET status='done', completed_at=$3, failed_at=NULL, avoid_session_id=NULL, updated_at=$3, revision=revision+1
					WHERE workspace_id=$1 AND id=$2`, auth.WorkspaceID, task.ID, now); err != nil {
					return err
				}
			}
			if err := s.freeLeaseLocks(ctx, tx, lease.ID); err != nil {
				return err
			}
			var extraIDs, extraRefs []string
			for _, a := range input.ArtifactsTouched {
				if a.ArtifactID != "" {
					extraIDs = append(extraIDs, a.ArtifactID)
				}
				if a.Ref != "" {
					extraRefs = append(extraRefs, a.Ref)
				}
			}
			if _, err := s.invalidateManifestForLease(ctx, tx, lease, task.WriteScope, extraIDs, extraRefs); err != nil {
				return err
			}
			if input.Usage != nil {
				lid := lease.ID
				tid := task.ID
				if _, err := s.insertUsageRecord(ctx, tx, auth.WorkspaceID, session, &lid, &tid, *input.Usage, "complete_task"); err != nil {
					return err
				}
			}
			if !awaitingVerification {
				if err := s.unblockDependents(ctx, tx, auth.WorkspaceID, task.ID); err != nil {
					return err
				}
			}
			leaseStatus := "completed"
			taskStatus := domain.StatusDone
			reasonCodes := []string{"EVIDENCE_SATISFIED"}
			if awaitingVerification {
				leaseStatus = "submitted"
				taskStatus = domain.StatusVerificationPending
				reasonCodes = []string{"AWAITING_EXTERNAL_VERIFICATION"}
			}
			body = map[string]any{
				"accepted":        true,
				"task_id":         task.ID,
				"lease_id":        lease.ID,
				"lease_status":    leaseStatus,
				"task_status":     taskStatus,
				"verification_id": verificationID,
				"reason_codes":    reasonCodes,
			}
			return nil
		})
		if err != nil {
			return 0, nil, err
		}
		s.Notifier.Notify()
		return 200, body, nil
	})
}

// FailLease marks the attempt failed. Mechanical failures can be retried by
// the same session; approach/context_lost failures set avoid_session_id so
// another session picks the retry first; blocked_external/user_cancelled/other
// requeue without avoiding the session. Max failures fails the task.
func (s *Service) FailLease(ctx context.Context, auth *Auth, leaseID string, input domain.FailTaskInput, requestIDOverride string) (int, map[string]any, error) {
	requestID := requestIDOverride
	if requestID == "" {
		requestID = input.RequestID
	}
	if err := assertIdempotencyKeySource(requestID); err != nil {
		return 0, nil, err
	}
	payloadInput := input
	payloadInput.RequestID = ""
	route := fmt.Sprintf("/leases/%s/fail", leaseID)
	return s.RunIdempotent(ctx, idemArgs{
		WorkspaceID: auth.WorkspaceID, Scope: idemScope(auth), Route: route, Key: requestID,
		RequestHash: payloadHash(payloadInput), TTLSeconds: idempotencyTTLSeconds,
	}, func() (int, map[string]any, error) {
		if _, err := s.assertActiveOrThrow(ctx, auth, auth.WorkspaceID, leaseID); err != nil {
			return 0, nil, err
		}
		var body map[string]any
		err := s.WithTx(ctx, func(tx pgx.Tx) error {
			lease, err := getLease(ctx, tx, auth.WorkspaceID, leaseID, true)
			if err != nil {
				return err
			}
			if err := assertLeaseOwner(auth, lease); err != nil {
				return err
			}
			if lease.FencingToken != input.FencingToken {
				return apperr.New("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, map[string]any{
					"lease_id": leaseID, "expected_fencing_token": lease.FencingToken,
				}, false)
			}
			task, err := getTask(ctx, tx, auth.WorkspaceID, lease.TaskID, true)
			if err != nil {
				return err
			}
			now := s.now()
			if lease.Status != "active" {
				return leaseStateError(lease)
			}
			if !lease.ExpiresAt.After(now) {
				return s.expireInsideTxOrThrow(ctx, tx, lease, task, now)
			}
			failures := task.Failures + 1
			retryRequested := input.RetryRequested == nil || *input.RetryRequested
			retryScheduled := retryRequested && failures < task.MaxFailures
			reasonCodes := []string{}
			if retryScheduled {
				switch input.FailureClass {
				case "mechanical":
					reasonCodes = append(reasonCodes, "RETRY_SAME_SESSION")
				case "approach", "context_lost":
					reasonCodes = append(reasonCodes, "RETRY_OTHER_SESSION")
				default:
					reasonCodes = append(reasonCodes, "RETRY_QUEUED")
				}
			} else if !retryRequested {
				reasonCodes = append(reasonCodes, "RETRY_NOT_REQUESTED")
			} else {
				reasonCodes = append(reasonCodes, "MAX_FAILURES_REACHED")
			}
			var avoid *string
			if retryScheduled && (input.FailureClass == "approach" || input.FailureClass == "context_lost") {
				sid := lease.SessionID
				avoid = &sid
			}
			closeReason := "failed:" + input.FailureClass
			if _, err := tx.Exec(ctx, "UPDATE leases SET status='failed', close_reason=$3, closed_at=$4 WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, lease.ID, closeReason, now); err != nil {
				return err
			}
			if err := s.freeLeaseLocks(ctx, tx, lease.ID); err != nil {
				return err
			}
			if _, err := s.invalidateManifestForLease(ctx, tx, lease, task.WriteScope, nil, nil); err != nil {
				return err
			}
			status := domain.StatusFailed
			if retryScheduled {
				status = domain.StatusReady
			}
			if _, err := tx.Exec(ctx, `UPDATE tasks SET
				status=$3,
				failures=$4,
				avoid_session_id=$5,
				failed_at = CASE WHEN $3='failed' THEN $6::timestamptz ELSE failed_at END,
				updated_at=$6,
				revision=revision+1
				WHERE workspace_id=$1 AND id=$2`, auth.WorkspaceID, task.ID, status, failures, avoid, now); err != nil {
				return err
			}
			body = map[string]any{
				"accepted":        true,
				"task_id":         task.ID,
				"lease_id":        lease.ID,
				"lease_status":    "failed",
				"task_status":     status,
				"failures":        failures,
				"retry_scheduled": retryScheduled,
				"reason_codes":    reasonCodes,
			}
			return nil
		})
		if err != nil {
			return 0, nil, err
		}
		s.Notifier.Notify()
		return 200, body, nil
	})
}

// ReleaseLease returns an active lease without counting it as a failure, but
// counts it as a release; exceeding max_releases_per_task fails the task.
func (s *Service) ReleaseLease(ctx context.Context, auth *Auth, leaseID string, input domain.ReleaseTaskInput, requestIDOverride string) (int, map[string]any, error) {
	requestID := requestIDOverride
	if requestID == "" {
		requestID = input.RequestID
	}
	if err := assertIdempotencyKeySource(requestID); err != nil {
		return 0, nil, err
	}
	payloadInput := input
	payloadInput.RequestID = ""
	route := fmt.Sprintf("/leases/%s/release", leaseID)
	return s.RunIdempotent(ctx, idemArgs{
		WorkspaceID: auth.WorkspaceID, Scope: idemScope(auth), Route: route, Key: requestID,
		RequestHash: payloadHash(payloadInput), TTLSeconds: idempotencyTTLSeconds,
	}, func() (int, map[string]any, error) {
		if _, err := s.assertActiveOrThrow(ctx, auth, auth.WorkspaceID, leaseID); err != nil {
			return 0, nil, err
		}
		var body map[string]any
		err := s.WithTx(ctx, func(tx pgx.Tx) error {
			lease, err := getLease(ctx, tx, auth.WorkspaceID, leaseID, true)
			if err != nil {
				return err
			}
			if err := assertLeaseOwner(auth, lease); err != nil {
				return err
			}
			if lease.FencingToken != input.FencingToken {
				return apperr.New("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, map[string]any{
					"lease_id": leaseID, "expected_fencing_token": lease.FencingToken,
				}, false)
			}
			task, err := getTask(ctx, tx, auth.WorkspaceID, lease.TaskID, true)
			if err != nil {
				return err
			}
			now := s.now()
			if lease.Status != "active" {
				return leaseStateError(lease)
			}
			if !lease.ExpiresAt.After(now) {
				return s.expireInsideTxOrThrow(ctx, tx, lease, task, now)
			}
			pool, err := getPool(ctx, tx, auth.WorkspaceID, task.PoolID, false)
			if err != nil {
				return err
			}
			releases := task.Releases + 1
			tooMany := releases > pool.MaxReleasesPerTask
			closeReason := "released:" + input.Reason
			if _, err := tx.Exec(ctx, "UPDATE leases SET status='released', close_reason=$3, closed_at=$4 WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, lease.ID, closeReason, now); err != nil {
				return err
			}
			if err := s.freeLeaseLocks(ctx, tx, lease.ID); err != nil {
				return err
			}
			if _, err := s.invalidateManifestForLease(ctx, tx, lease, task.WriteScope, nil, nil); err != nil {
				return err
			}
			status := domain.StatusReady
			if tooMany {
				status = domain.StatusFailed
			}
			if _, err := tx.Exec(ctx, `UPDATE tasks SET
				status=$3,
				releases=$4,
				avoid_session_id=NULL,
				failed_at = CASE WHEN $3='failed' THEN $5::timestamptz ELSE failed_at END,
				updated_at=$5,
				revision=revision+1
				WHERE workspace_id=$1 AND id=$2`, auth.WorkspaceID, task.ID, status, releases, now); err != nil {
				return err
			}
			reason := "RELEASED"
			if tooMany {
				reason = "TOO_MANY_RELEASES"
			}
			body = map[string]any{
				"accepted":     true,
				"task_id":      task.ID,
				"lease_id":     lease.ID,
				"lease_status": "released",
				"task_status":  status,
				"releases":     releases,
				"reason_codes": []string{reason},
			}
			return nil
		})
		if err != nil {
			return 0, nil, err
		}
		s.Notifier.Notify()
		return 200, body, nil
	})
}

// VerifyTask resolves a verification_pending task to passed (task done) or
// failed (requeue until max_failures, then failed). Admin only (enforced by HTTP).
func (s *Service) VerifyTask(ctx context.Context, workspaceID, taskID string, input domain.VerificationInput) (int, map[string]any, error) {
	if input.Status != "passed" && input.Status != "failed" {
		return 0, nil, apperr.Validation("status must be passed or failed", nil)
	}
	if input.Status == "passed" {
		for _, c := range input.Checks {
			if c.Status != "passed" {
				return 0, nil, apperr.Validation("passed verification cannot contain failed checks", nil)
			}
		}
	}
	var body map[string]any
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		task, err := getTask(ctx, tx, workspaceID, taskID, true)
		if err != nil {
			return err
		}
		if task.Status != domain.StatusVerificationPending {
			return apperr.Conflict("VERIFICATION_NOT_PENDING", fmt.Sprintf("Task is not awaiting verification (status=%s)", task.Status), map[string]any{
				"task_id": taskID, "status": task.Status,
			})
		}
		lease, err := scanLease(tx.QueryRow(ctx, `SELECT `+leaseCols+` FROM leases
			WHERE workspace_id=$1 AND task_id=$2 AND status='submitted'
			ORDER BY acquired_at DESC LIMIT 1 FOR UPDATE`, workspaceID, taskID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Conflict("VERIFICATION_NOT_PENDING", "No submitted lease is awaiting verification", map[string]any{"task_id": taskID})
		}
		if err != nil {
			return err
		}
		var verificationID string
		err = tx.QueryRow(ctx, `SELECT id FROM verifications
			WHERE workspace_id=$1 AND task_id=$2 AND lease_id=$3 AND status='pending'
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, workspaceID, taskID, lease.ID).Scan(&verificationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Conflict("VERIFICATION_NOT_PENDING", "No pending verification record found", map[string]any{"task_id": taskID, "lease_id": lease.ID})
		}
		if err != nil {
			return err
		}
		now := s.now()
		var summary any
		if input.Summary != nil {
			summary = *input.Summary
		}
		var reviewer any
		if input.Reviewer != nil {
			reviewer = *input.Reviewer
		}
		evidence := map[string]any{
			"summary":       summary,
			"evidence_refs": nonNilStrings(input.EvidenceRefs),
			"checks":        nonNilChecks(input.Checks),
			"reviewer":      reviewer,
		}
		if _, err := tx.Exec(ctx, `UPDATE verifications SET status=$3, evidence = evidence || $4::jsonb, reviewer=$5, updated_at=$6
			WHERE workspace_id=$1 AND id=$2`, workspaceID, verificationID, input.Status, string(mustJSON(evidence)), reviewer, now); err != nil {
			return err
		}
		if input.Status == "passed" {
			if _, err := tx.Exec(ctx, "UPDATE leases SET status='completed', close_reason='verified', closed_at=$3 WHERE workspace_id=$1 AND id=$2", workspaceID, lease.ID, now); err != nil {
				return err
			}
			if err := s.freeLeaseLocks(ctx, tx, lease.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE tasks SET status='done', completed_at=$3, failed_at=NULL, avoid_session_id=NULL, updated_at=$3, revision=revision+1
				WHERE workspace_id=$1 AND id=$2`, workspaceID, taskID, now); err != nil {
				return err
			}
			if err := s.unblockDependents(ctx, tx, workspaceID, taskID); err != nil {
				return err
			}
			body = map[string]any{
				"task_id": taskID, "status": "passed", "task_status": "done",
				"lease_id": lease.ID, "lease_status": "completed",
			}
			return nil
		}
		failures := task.Failures + 1
		taskStatus := domain.StatusReady
		if failures >= task.MaxFailures {
			taskStatus = domain.StatusFailed
		}
		if _, err := tx.Exec(ctx, "UPDATE leases SET status='failed', close_reason='verification_failed', closed_at=$3 WHERE workspace_id=$1 AND id=$2", workspaceID, lease.ID, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET
			status=$3, failures=$4, avoid_session_id=NULL,
			failed_at = CASE WHEN $3='failed' THEN $5::timestamptz ELSE failed_at END,
			updated_at=$5, revision=revision+1
			WHERE workspace_id=$1 AND id=$2`, workspaceID, taskID, taskStatus, failures, now); err != nil {
			return err
		}
		body = map[string]any{
			"task_id": taskID, "status": "failed", "task_status": taskStatus,
			"lease_id": lease.ID, "lease_status": "failed", "failures": failures,
			"reason_codes": []string{"VERIFICATION_FAILED"},
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	s.Notifier.Notify()
	return 200, body, nil
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilChecks(v []domain.VerificationCheck) []domain.VerificationCheck {
	if v == nil {
		return []domain.VerificationCheck{}
	}
	return v
}

func nonNilTouched(v []domain.ArtifactTouched) []domain.ArtifactTouched {
	if v == nil {
		return []domain.ArtifactTouched{}
	}
	return v
}
