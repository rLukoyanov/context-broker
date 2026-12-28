package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func rawFrameOrNil(raw json.RawMessage) any {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	return json.RawMessage(raw)
}

func loadHandoffManifest(ctx context.Context, q DBTX, sessionID string) ([]map[string]any, error) {
	rows, err := q.Query(ctx, `SELECT e.artifact_id, a.ref, a.current_version, e.version, e.state, e.position,
		e.tokens, e.cache_state, e.cache_confidence
		FROM session_manifest_entries e JOIN artifacts a ON a.id = e.artifact_id
		WHERE e.session_id=$1 ORDER BY e.artifact_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var artifactID, ref, currentVersion, version, state, position, cacheState string
		var tokens int
		var confidence float64
		if err := rows.Scan(&artifactID, &ref, &currentVersion, &version, &state, &position, &tokens, &cacheState, &confidence); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"artifact_id": artifactID, "ref": ref, "current_version": currentVersion, "version": version,
			"state": state, "position": position, "tokens": tokens,
			"cache_state": cacheState, "cache_confidence": confidence,
		})
	}
	return out, rows.Err()
}

func loadHandoffCompletedTasks(ctx context.Context, q DBTX, workspaceID, sessionID string, limit int) ([]map[string]any, error) {
	rows, err := q.Query(ctx, `SELECT t.id, t.title, t.status, t.pool_id, t.completed_at
		FROM tasks t
		JOIN LATERAL (
			SELECT l.session_id FROM leases l
			WHERE l.task_id = t.id AND l.status = 'completed'
			ORDER BY l.acquired_at DESC LIMIT 1
		) last ON true
		WHERE t.workspace_id=$1 AND t.status='done' AND last.session_id=$2
		ORDER BY t.completed_at DESC NULLS LAST, t.id DESC LIMIT $3`, workspaceID, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, title, status, poolID string
		var completedAt *time.Time
		if err := rows.Scan(&id, &title, &status, &poolID, &completedAt); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"task_id": id, "title": title, "status": status, "pool_id": poolID, "completed_at": completedAt,
		})
	}
	return out, rows.Err()
}

// CreateHandoff builds a compact handoff package for a session and (by
// default) creates a replacement session and retires the source session.
//
// The package deliberately carries references and versions, not artifact
// contents: frame, manifest entries with artifact versions and cache state,
// recent completed tasks, budget/spent, operator notes and evidence refs.
// A replacement session starts with a fresh manifest unless carry_manifest is
// true; carried entries get confidence * 0.5 because the new session has not
// actually read them yet.
//
// Active leases block retirement unless revoke_leases=true; revoked tasks
// return to the ready queue like session close.
func (s *Service) CreateHandoff(ctx context.Context, auth *Auth, sessionID string, in domain.HandoffInput) (map[string]any, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(in.Reason)
	if len([]rune(reason)) > 1000 {
		return nil, apperr.Validation("reason must be at most 1000 chars", nil)
	}
	notes := strings.TrimSpace(in.Notes)
	if len([]rune(notes)) > 4000 {
		return nil, apperr.Validation("notes must be at most 4000 chars", nil)
	}
	evidenceRefs := normalizeStringSlice(in.EvidenceRefs)
	if len(evidenceRefs) > 50 {
		return nil, apperr.Validation("evidence_refs must contain at most 50 items", nil)
	}
	for _, ref := range evidenceRefs {
		if len([]rune(ref)) > 1000 {
			return nil, apperr.Validation("evidence_refs items must be at most 1000 chars", nil)
		}
	}
	if in.ContextWindowTokens != nil && (*in.ContextWindowTokens < 1000 || *in.ContextWindowTokens > 10_000_000) {
		return nil, apperr.Validation("context_window_tokens must be between 1000 and 10000000", nil)
	}
	if in.ReservedOutputTokens != nil && *in.ReservedOutputTokens < 0 {
		return nil, apperr.Validation("reserved_output_tokens must be >= 0", nil)
	}
	retireSource := in.RetireSource == nil || *in.RetireSource
	createSession := in.CreateSession == nil || *in.CreateSession

	var out map[string]any
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		src, err := getSession(ctx, tx, auth.WorkspaceID, sessionID, true)
		if err != nil {
			return err
		}
		if src.Status == "closed" {
			return apperr.Conflict("SESSION_CLOSED", "Session is closed", map[string]any{"session_id": sessionID})
		}

		// Active leases block retire/handoff unless explicitly revoked.
		leaseRows, err := tx.Query(ctx, "SELECT "+leaseCols+" FROM leases WHERE workspace_id=$1 AND session_id=$2 AND status='active' FOR UPDATE", auth.WorkspaceID, sessionID)
		if err != nil {
			return err
		}
		var activeLeases []*domain.LeaseRow
		for leaseRows.Next() {
			l, err := scanLease(leaseRows)
			if err != nil {
				leaseRows.Close()
				return err
			}
			activeLeases = append(activeLeases, l)
		}
		err = leaseRows.Err()
		leaseRows.Close()
		if err != nil {
			return err
		}
		if len(activeLeases) > 0 && !in.RevokeLeases {
			ids := make([]string, 0, len(activeLeases))
			for _, l := range activeLeases {
				ids = append(ids, l.ID)
			}
			return apperr.Conflict("SESSION_LEASE_ACTIVE", "Session has active leases; finish them or handoff with revoke_leases=true", map[string]any{"active_lease_ids": ids})
		}
		now := s.now()
		revoked := 0
		for _, l := range activeLeases {
			task, err := getTask(ctx, tx, auth.WorkspaceID, l.TaskID, true)
			if err != nil {
				return err
			}
			pool, err := getPool(ctx, tx, auth.WorkspaceID, task.PoolID, false)
			if err != nil {
				return err
			}
			if err := s.revokeActiveLeaseInTx(ctx, tx, l, task, pool, now, "session_handoff"); err != nil {
				return err
			}
			revoked++
		}
		// Re-read source after possible revocations/manifest invalidation.
		src, err = getSession(ctx, tx, auth.WorkspaceID, sessionID, true)
		if err != nil {
			return err
		}

		manifestEntries, err := loadHandoffManifest(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		completedTasks, err := loadHandoffCompletedTasks(ctx, tx, auth.WorkspaceID, sessionID, 10)
		if err != nil {
			return err
		}
		spent, err := getSessionSpent(ctx, tx, auth.WorkspaceID, sessionID)
		if err != nil {
			return err
		}
		handoffID := newID("handoff")
		srcPolicy := normalizeSessionPolicy(src.SchedulerPolicy)
		pkg := map[string]any{
			"id": handoffID, "from_session_id": sessionID, "to_session_id": nil,
			"reason": reason, "notes": notes, "evidence_refs": evidenceRefs, "created_at": now,
			"summary": fmt.Sprintf("Session %s handoff: %s", sessionID, reason),
			"frame":   rawFrameOrNil(src.Frame), "agent": src.Agent,
			"pool_ids": src.PoolIDs, "acl_subjects": src.ACLSubjects, "scheduler_policy": srcPolicy,
			"budget": map[string]any{"limit_usd": src.BudgetLimitUSD, "spent_usd": domain.RoundUSD(spent), "hard_limit": src.BudgetHardLimit},
			"manifest": map[string]any{
				"revision": src.ManifestRevision, "source": src.ManifestSource,
				"used_tokens": src.ManifestUsedTokens, "entries": manifestEntries,
			},
			"completed_tasks":       completedTasks,
			"active_leases_revoked": revoked,
		}

		var newSessionView *domain.SessionView
		var newSessionTok string
		var toSessionID *string
		if createSession {
			windowTokens := src.ContextWindowTokens
			if in.ContextWindowTokens != nil {
				windowTokens = *in.ContextWindowTokens
			}
			reserved := src.ReservedOutputTokens
			if in.ReservedOutputTokens != nil {
				reserved = *in.ReservedOutputTokens
			}
			if reserved >= windowTokens {
				return apperr.Validation("reserved_output_tokens must be less than context_window_tokens", nil)
			}
			nid := newID("sess")
			newSessionTok = newSessionToken()
			rev, used := 0, 0
			var observedAt *time.Time
			if in.CarryManifest {
				rev = 1
				used = src.ManifestUsedTokens
				observedAt = &now
			}
			var frameParam any
			if len(src.Frame) > 0 && strings.TrimSpace(string(src.Frame)) != "null" {
				frameParam = string(src.Frame)
			}
			row := tx.QueryRow(ctx, `INSERT INTO sessions (
				id, workspace_id, agent, pool_ids, acl_subjects, context_window_tokens, reserved_output_tokens,
				telemetry_mode, frame, budget_limit_usd, budget_hard_limit, status,
				manifest_revision, manifest_source, manifest_used_tokens, manifest_observed_at,
				token_hash, created_at, updated_at, scheduler_policy, assignment_source
			) VALUES ($1,$2,$3::jsonb,$4::jsonb,$5::jsonb,$6,$7,$8,$9::jsonb,$10,$11,'active',$12,'snapshot',$13,$14,$15,$16,$16,$17,'handoff')
			RETURNING `+sessionCols,
				nid, auth.WorkspaceID, string(mustJSON(src.Agent)), string(mustJSON(src.PoolIDs)), string(mustJSON(src.ACLSubjects)),
				windowTokens, reserved, src.TelemetryMode, frameParam, src.BudgetLimitUSD, src.BudgetHardLimit,
				rev, used, observedAt, hashToken(newSessionTok), now, srcPolicy)
			newRow, err := scanSession(row)
			if err != nil {
				return err
			}
			if in.CarryManifest && rev > 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO session_manifest_entries
					(session_id, artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_turn, last_read_at)
					SELECT $1, artifact_id, version, state, position, tokens, cache_state, cache_confidence * 0.5, last_turn, last_read_at
					FROM session_manifest_entries WHERE session_id=$2`, nid, sessionID); err != nil {
					return err
				}
			}
			newSessionView, err = s.sessionView(ctx, tx, newRow)
			if err != nil {
				return err
			}
			toSessionID = &nid
			pkg["to_session_id"] = nid
		}

		var sourceView *domain.SessionView
		if retireSource {
			row := tx.QueryRow(ctx, `UPDATE sessions SET status='closed', closed_at=$3, updated_at=$3, revision=revision+1
				WHERE workspace_id=$1 AND id=$2 RETURNING `+sessionCols, auth.WorkspaceID, sessionID, now)
			updated, err := scanSession(row)
			if err != nil {
				return err
			}
			src = updated
		}
		sourceView, err = s.sessionView(ctx, tx, src)
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `INSERT INTO session_handoffs
			(id, workspace_id, from_session_id, to_session_id, reason, package, created_at)
			VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`,
			handoffID, auth.WorkspaceID, sessionID, toSessionID, reason, string(mustJSON(pkg)), now); err != nil {
			return err
		}
		var newSessionOut any
		if newSessionView != nil {
			newSessionOut = map[string]any{"session": newSessionView, "session_token": newSessionTok}
		}
		out = map[string]any{"handoff": pkg, "source_session": sourceView, "new_session": newSessionOut}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.Notifier.Notify()
	return out, nil
}

// GetHandoff returns a stored handoff package. Admin can read any; a session
// token can read handoffs where it is the source or replacement session.
func (s *Service) GetHandoff(ctx context.Context, auth *Auth, handoffID string) (map[string]any, error) {
	var id, fromSession, reason string
	var toSession *string
	var pkg []byte
	var createdAt time.Time
	err := s.DB.QueryRow(ctx, `SELECT id, from_session_id, to_session_id, reason, package, created_at
		FROM session_handoffs WHERE workspace_id=$1 AND id=$2`, auth.WorkspaceID, handoffID).
		Scan(&id, &fromSession, &toSession, &reason, &pkg, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Handoff not found", map[string]any{"handoff_id": handoffID})
	}
	if err != nil {
		return nil, err
	}
	if auth.Type == "session" && auth.SessionID != fromSession && (toSession == nil || auth.SessionID != *toSession) {
		return nil, apperr.NotFound("Handoff not found", map[string]any{"handoff_id": handoffID})
	}
	var packageObj any
	if err := json.Unmarshal(pkg, &packageObj); err != nil {
		return nil, err
	}
	return map[string]any{
		"id": id, "from_session_id": fromSession, "to_session_id": toSession,
		"reason": reason, "created_at": createdAt, "package": packageObj,
	}, nil
}
