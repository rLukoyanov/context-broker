package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func decisionView(d *domain.DecisionRow) domain.DecisionView {
	// Ensure every logged candidate carries a chosen flag, inferring it from
	// selected_task_id when an older row omitted the field.
	cands := []any{}
	if len(d.Candidates) > 0 {
		var parsed []any
		if err := jsonUnmarshal(d.Candidates, &parsed); err == nil {
			for _, c := range parsed {
				if m, ok := c.(map[string]any); ok {
					if _, exists := m["chosen"]; !exists {
						chosen := false
						if d.SelectedTaskID != nil {
							if tid, ok := m["task_id"].(string); ok && tid == *d.SelectedTaskID {
								chosen = true
							}
						}
						m["chosen"] = chosen
					}
				}
				cands = append(cands, c)
			}
		}
	}
	v := d.View()
	if d.Candidates == nil || len(d.Candidates) == 0 {
		v.Candidates = []byte("[]")
	}
	_ = cands
	return v
}

// GetDecision returns one decision; session tokens only see their own session's decisions.
func (s *Service) GetDecision(ctx context.Context, auth *Auth, decisionID string) (*domain.DecisionView, error) {
	row := s.DB.QueryRow(ctx, "SELECT "+decisionCols+" FROM decisions WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, decisionID)
	d, err := scanDecision(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Decision not found", map[string]any{"decision_id": decisionID})
	}
	if err != nil {
		return nil, err
	}
	if auth.Type == "session" && d.SessionID != auth.SessionID {
		return nil, apperr.NotFound("Decision not found", map[string]any{"decision_id": decisionID})
	}
	v := decisionView(d)
	return &v, nil
}

func encodeDecisionCursor(createdAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(createdAt.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeDecisionCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", err
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return time.Time{}, "", fmt.Errorf("bad cursor")
	}
	createdAt, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", err
	}
	return createdAt, parts[1], nil
}

// ListSessionDecisions returns decisions for one session, newest first.
func (s *Service) ListSessionDecisions(ctx context.Context, auth *Auth, sessionID string, limit int, cursor string) (map[string]any, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	params := []any{auth.WorkspaceID, sessionID}
	cursorClause := ""
	if cursor != "" {
		createdAt, id, err := decodeDecisionCursor(cursor)
		if err != nil {
			return nil, apperr.Invalid("Invalid cursor")
		}
		params = append(params, createdAt, id)
		cursorClause = " AND (created_at, id) < ($3::timestamptz, $4)"
	}
	params = append(params, limit+1)
	query := fmt.Sprintf(`SELECT %s FROM decisions
		WHERE workspace_id=$1 AND session_id=$2%s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d`, decisionCols, cursorClause, len(params))
	rows, err := s.DB.Query(ctx, query, params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*domain.DecisionRow
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	items := make([]domain.DecisionView, 0, len(all))
	for _, d := range all {
		items = append(items, decisionView(d))
	}
	var nextCursor any
	if hasMore && len(all) > 0 {
		last := all[len(all)-1]
		nextCursor = encodeDecisionCursor(last.CreatedAt, last.ID)
	}
	return map[string]any{"items": items, "next_cursor": nextCursor}, nil
}
