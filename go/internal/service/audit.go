package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

// AuditRecord is one admin mutation recorded in audit_log. Bodies are never
// stored: only method, route pattern, path, actor, status and request id.
type AuditRecord struct {
	ID             string    `json:"id"`
	WorkspaceID    string    `json:"workspace_id"`
	ActorType      string    `json:"actor_type"`
	ActorSessionID *string   `json:"actor_session_id"`
	Method         string    `json:"method"`
	Path           string    `json:"path"`
	Action         string    `json:"action"`
	Status         int       `json:"status"`
	RequestID      string    `json:"request_id"`
	CreatedAt      time.Time `json:"created_at"`
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// RecordAudit persists one audit entry. It is best-effort from the HTTP
// middleware's point of view but returns an error so callers can log it.
func (s *Service) RecordAudit(ctx context.Context, workspaceID, actorType, actorSessionID, method, path, action, requestID string, status int) error {
	var sessionArg any
	if strings.TrimSpace(actorSessionID) != "" {
		sessionArg = actorSessionID
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO audit_log
		(id, workspace_id, actor_type, actor_session_id, method, path, action, status, request_id, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		newID("audit"), workspaceID, truncateRunes(actorType, 32), sessionArg,
		truncateRunes(method, 16), truncateRunes(path, 2000), truncateRunes(action, 500),
		status, truncateRunes(requestID, 200), s.now())
	return err
}

// ListAuditLog returns admin mutation audit entries newest first, optionally
// filtered by action (route pattern) and actor_type.
func (s *Service) ListAuditLog(ctx context.Context, workspaceID string, filters map[string]string, limit int, cursor string) (map[string]any, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	action := strings.TrimSpace(filters["action"])
	actorType := strings.TrimSpace(filters["actor_type"])
	if len(action) > 500 {
		return nil, apperr.Validation("action must be at most 500 chars", nil)
	}
	if len(actorType) > 32 {
		return nil, apperr.Validation("actor_type must be at most 32 chars", nil)
	}
	where := "workspace_id=$1"
	args := []any{workspaceID}
	if action != "" {
		args = append(args, action)
		where += fmt.Sprintf(" AND action=$%d", len(args))
	}
	if actorType != "" {
		args = append(args, actorType)
		where += fmt.Sprintf(" AND actor_type=$%d", len(args))
	}
	if cursor != "" {
		createdAt, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, apperr.Invalid("Invalid cursor")
		}
		args = append(args, createdAt, id)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d::timestamptz, $%d)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	query := fmt.Sprintf(`SELECT id, workspace_id, actor_type, actor_session_id, method, path, action, status, request_id, created_at
		FROM audit_log WHERE %s ORDER BY created_at DESC, id DESC LIMIT $%d`, where, len(args))
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []AuditRecord
	for rows.Next() {
		var rec AuditRecord
		if err := rows.Scan(&rec.ID, &rec.WorkspaceID, &rec.ActorType, &rec.ActorSessionID, &rec.Method, &rec.Path, &rec.Action, &rec.Status, &rec.RequestID, &rec.CreatedAt); err != nil {
			return nil, err
		}
		all = append(all, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	items := make([]AuditRecord, 0, len(all))
	items = append(items, all...)
	var nextCursor any
	if hasMore && len(all) > 0 {
		last := all[len(all)-1]
		nextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return map[string]any{"items": items, "next_cursor": nextCursor}, nil
}

func validateRetentionDays(field string, days *int) error {
	if days == nil {
		return nil
	}
	if *days < 1 || *days > 3650 {
		return apperr.Validation(field+" must be between 1 and 3650", map[string]any{"field": field})
	}
	return nil
}

func retentionCountOrDelete(ctx context.Context, tx pgx.Tx, table string, workspaceID string, cutoff time.Time, dryRun bool) (int64, error) {
	if dryRun {
		var n int64
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE workspace_id=$1 AND created_at < $2`, table), workspaceID, cutoff).Scan(&n); err != nil {
			return 0, err
		}
		return n, nil
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE workspace_id=$1 AND created_at < $2`, table), workspaceID, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// RunRetention deletes (or, with dry_run, counts) decision log, usage and
// audit rows older than the configured thresholds, plus already-expired
// idempotency keys. Only rows in the caller's workspace are touched.
func (s *Service) RunRetention(ctx context.Context, workspaceID string, in domain.RetentionInput) (map[string]any, error) {
	if err := validateRetentionDays("decisions_older_than_days", in.DecisionsOlderThanDays); err != nil {
		return nil, err
	}
	if err := validateRetentionDays("usage_older_than_days", in.UsageOlderThanDays); err != nil {
		return nil, err
	}
	if err := validateRetentionDays("audit_older_than_days", in.AuditOlderThanDays); err != nil {
		return nil, err
	}
	purgeIdem := in.PurgeExpiredIdempotency == nil || *in.PurgeExpiredIdempotency
	now := s.now()
	deleted := map[string]int64{
		"decisions": 0, "usage_records": 0, "audit_log": 0, "idempotency_keys": 0,
	}
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		var err error
		if in.DecisionsOlderThanDays != nil {
			if deleted["decisions"], err = retentionCountOrDelete(ctx, tx, "decisions", workspaceID, now.AddDate(0, 0, -*in.DecisionsOlderThanDays), in.DryRun); err != nil {
				return err
			}
		}
		if in.UsageOlderThanDays != nil {
			if deleted["usage_records"], err = retentionCountOrDelete(ctx, tx, "usage_records", workspaceID, now.AddDate(0, 0, -*in.UsageOlderThanDays), in.DryRun); err != nil {
				return err
			}
		}
		if in.AuditOlderThanDays != nil {
			if deleted["audit_log"], err = retentionCountOrDelete(ctx, tx, "audit_log", workspaceID, now.AddDate(0, 0, -*in.AuditOlderThanDays), in.DryRun); err != nil {
				return err
			}
		}
		if purgeIdem {
			if in.DryRun {
				var n int64
				if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM idempotency_keys WHERE workspace_id=$1 AND expires_at < $2`, workspaceID, now).Scan(&n); err != nil {
					return err
				}
				deleted["idempotency_keys"] = n
			} else {
				tag, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE workspace_id=$1 AND expires_at < $2`, workspaceID, now)
				if err != nil {
					return err
				}
				deleted["idempotency_keys"] = tag.RowsAffected()
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"dry_run":     in.DryRun,
		"deleted":     deleted,
		"executed_at": now.UTC().Format(time.RFC3339Nano),
	}, nil
}
