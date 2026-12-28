package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

// DBTX is implemented by both *pgxpool.Pool and pgx.Tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const poolCols = `id, workspace_id, name, description, enabled, allowed_capabilities, allowed_models,
max_active_leases, per_session_max_leases, lease_ttl_seconds, lease_max_seconds, default_max_failures,
max_releases_per_task, default_verification, budget, sla, fairness_group, quota_weight, revision, created_at, updated_at`

const taskCols = `id, workspace_id, pool_id, title, goal, constraints, acceptance_criteria, status, priority,
value, deadline_at, capabilities, context_needs, write_scope, verification, max_failures, attempts_started,
failures, releases, fencing_seq, avoid_session_id, created_at, updated_at, completed_at, failed_at, cancelled_at, revision,
source, external_id, external_url, external_metadata`

const artifactCols = `id, workspace_id, ref, kind, current_version, size_tokens, acl, trust, metadata, revision, created_at, updated_at`

const artifactVersionCols = `artifact_id, version, size_tokens, content, content_uri, content_type, trust, created_at`

const sessionCols = `id, workspace_id, agent, pool_ids, acl_subjects, context_window_tokens, reserved_output_tokens,
telemetry_mode, frame, budget_limit_usd, budget_hard_limit, status, manifest_revision, manifest_source, manifest_used_tokens,
manifest_observed_at, token_hash, revision, created_at, updated_at, closed_at, scheduler_policy, assignment_source`

const manifestCols = `session_id, artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_turn, last_read_at`

const leaseCols = `id, workspace_id, task_id, session_id, attempt, fencing_token, status, acquired_at, expires_at,
max_expires_at, pinned_artifacts, wait_ms, close_reason, closed_at`

const decisionCols = `id, workspace_id, session_id, request_id, result, selected_task_id, lease_id, manifest_revision,
policy, fallback, reason_codes, candidates, created_at, policy_mode, recommendation`

func scanPool(row pgx.Row) (*domain.PoolRow, error) {
	var p domain.PoolRow
	err := row.Scan(
		&p.ID, &p.WorkspaceID, &p.Name, &p.Description, &p.Enabled, &p.AllowedCapabilities, &p.AllowedModels,
		&p.MaxActiveLeases, &p.PerSessionMaxLeases, &p.LeaseTTLSeconds, &p.LeaseMaxSeconds, &p.DefaultMaxFailures,
		&p.MaxReleasesPerTask, &p.DefaultVerification, &p.Budget, &p.SLA, &p.FairnessGroup, &p.QuotaWeight,
		&p.Revision, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func scanTask(row pgx.Row) (*domain.TaskRow, error) {
	var t domain.TaskRow
	err := row.Scan(
		&t.ID, &t.WorkspaceID, &t.PoolID, &t.Title, &t.Goal, &t.Constraints, &t.AcceptanceCriteria, &t.Status,
		&t.Priority, &t.Value, &t.DeadlineAt, &t.Capabilities, &t.ContextNeeds, &t.WriteScope, &t.Verification,
		&t.MaxFailures, &t.AttemptsStarted, &t.Failures, &t.Releases, &t.FencingSeq, &t.AvoidSessionID,
		&t.CreatedAt, &t.UpdatedAt, &t.CompletedAt, &t.FailedAt, &t.CancelledAt, &t.Revision,
		&t.Source, &t.ExternalID, &t.ExternalURL, &t.ExternalMetadata,
	)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func scanArtifact(row pgx.Row) (*domain.ArtifactRow, error) {
	var a domain.ArtifactRow
	err := row.Scan(
		&a.ID, &a.WorkspaceID, &a.Ref, &a.Kind, &a.CurrentVersion, &a.SizeTokens, &a.ACL, &a.Trust,
		&a.Metadata, &a.Revision, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func scanArtifactVersion(row pgx.Row) (*domain.ArtifactVersionRow, error) {
	var v domain.ArtifactVersionRow
	err := row.Scan(
		&v.ArtifactID, &v.Version, &v.SizeTokens, &v.Content, &v.ContentURI, &v.ContentType, &v.Trust, &v.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func scanSession(row pgx.Row) (*domain.SessionRow, error) {
	var s domain.SessionRow
	err := row.Scan(
		&s.ID, &s.WorkspaceID, &s.Agent, &s.PoolIDs, &s.ACLSubjects, &s.ContextWindowTokens, &s.ReservedOutputTokens,
		&s.TelemetryMode, &s.Frame, &s.BudgetLimitUSD, &s.BudgetHardLimit, &s.Status, &s.ManifestRevision,
		&s.ManifestSource, &s.ManifestUsedTokens, &s.ManifestObservedAt, &s.TokenHash, &s.Revision,
		&s.CreatedAt, &s.UpdatedAt, &s.ClosedAt, &s.SchedulerPolicy, &s.AssignmentSource,
	)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func scanManifestEntry(row pgx.Row) (*domain.ManifestEntryRow, error) {
	var m domain.ManifestEntryRow
	err := row.Scan(
		&m.SessionID, &m.ArtifactID, &m.Version, &m.State, &m.Position, &m.Tokens, &m.CacheState,
		&m.CacheConfidence, &m.LastTurn, &m.LastReadAt,
	)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func scanLease(row pgx.Row) (*domain.LeaseRow, error) {
	var l domain.LeaseRow
	err := row.Scan(
		&l.ID, &l.WorkspaceID, &l.TaskID, &l.SessionID, &l.Attempt, &l.FencingToken, &l.Status,
		&l.AcquiredAt, &l.ExpiresAt, &l.MaxExpiresAt, &l.PinnedArtifacts, &l.WaitMS, &l.CloseReason, &l.ClosedAt,
	)
	if err != nil {
		return nil, err
	}
	return &l, nil
}

func scanDecision(row pgx.Row) (*domain.DecisionRow, error) {
	var d domain.DecisionRow
	err := row.Scan(
		&d.ID, &d.WorkspaceID, &d.SessionID, &d.RequestID, &d.Result, &d.SelectedTaskID, &d.LeaseID,
		&d.ManifestRevision, &d.Policy, &d.Fallback, &d.ReasonCodes, &d.Candidates, &d.CreatedAt,
		&d.PolicyMode, &d.Recommendation,
	)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// Lookup helpers.

func getPool(ctx context.Context, q DBTX, workspaceID, id string, forUpdate bool) (*domain.PoolRow, error) {
	query := "SELECT " + poolCols + " FROM pools WHERE workspace_id=$1 AND id=$2"
	if forUpdate {
		query += " FOR UPDATE"
	}
	p, err := scanPool(q.QueryRow(ctx, query, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Pool not found", map[string]any{"pool_id": id})
	}
	return p, err
}

func getTask(ctx context.Context, q DBTX, workspaceID, id string, forUpdate bool) (*domain.TaskRow, error) {
	query := "SELECT " + taskCols + " FROM tasks WHERE workspace_id=$1 AND id=$2"
	if forUpdate {
		query += " FOR UPDATE"
	}
	t, err := scanTask(q.QueryRow(ctx, query, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Task not found", map[string]any{"task_id": id})
	}
	return t, err
}

func getArtifact(ctx context.Context, q DBTX, workspaceID, id string, forUpdate bool) (*domain.ArtifactRow, error) {
	query := "SELECT " + artifactCols + " FROM artifacts WHERE workspace_id=$1 AND id=$2"
	if forUpdate {
		query += " FOR UPDATE"
	}
	a, err := scanArtifact(q.QueryRow(ctx, query, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Artifact not found", map[string]any{"artifact_id": id})
	}
	return a, err
}

func getSession(ctx context.Context, q DBTX, workspaceID, id string, forUpdate bool) (*domain.SessionRow, error) {
	query := "SELECT " + sessionCols + " FROM sessions WHERE workspace_id=$1 AND id=$2"
	if forUpdate {
		query += " FOR UPDATE"
	}
	s, err := scanSession(q.QueryRow(ctx, query, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Session not found", map[string]any{"session_id": id})
	}
	return s, err
}

func getLease(ctx context.Context, q DBTX, workspaceID, id string, forUpdate bool) (*domain.LeaseRow, error) {
	query := "SELECT " + leaseCols + " FROM leases WHERE workspace_id=$1 AND id=$2"
	if forUpdate {
		query += " FOR UPDATE"
	}
	l, err := scanLease(q.QueryRow(ctx, query, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Lease not found", map[string]any{"lease_id": id})
	}
	return l, err
}

// enrichTasks fills dependencies and blocked_by for task views.
func enrichTasks(ctx context.Context, q DBTX, tasks []*domain.TaskRow) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]string, len(tasks))
	byID := make(map[string]*domain.TaskRow, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
		t.Dependencies = []string{}
		t.BlockedBy = []string{}
		byID[t.ID] = t
	}
	rows, err := q.Query(ctx, `
		SELECT d.task_id, d.depends_on_task_id, dt.status
		  FROM task_dependencies d
		  JOIN tasks dt ON dt.id = d.depends_on_task_id
		 WHERE d.task_id = ANY($1::text[])
		 ORDER BY d.depends_on_task_id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, depID, depStatus string
		if err := rows.Scan(&taskID, &depID, &depStatus); err != nil {
			return err
		}
		t := byID[taskID]
		if t == nil {
			continue
		}
		t.Dependencies = append(t.Dependencies, depID)
		if depStatus != domain.StatusDone {
			t.BlockedBy = append(t.BlockedBy, depID)
		}
	}
	return rows.Err()
}

func loadManifestEntries(ctx context.Context, q DBTX, sessionID string) ([]*domain.ManifestEntryRow, error) {
	rows, err := q.Query(ctx, "SELECT "+manifestCols+" FROM session_manifest_entries WHERE session_id=$1 ORDER BY artifact_id", sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.ManifestEntryRow
	for rows.Next() {
		e, err := scanManifestEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func getSessionSpent(ctx context.Context, q DBTX, workspaceID, sessionID string) (float64, error) {
	var spent float64
	err := q.QueryRow(ctx, `SELECT COALESCE(SUM(cost_usd), 0)::float8 FROM usage_records WHERE workspace_id=$1 AND session_id=$2`, workspaceID, sessionID).Scan(&spent)
	return spent, err
}

func activeLeaseIDs(ctx context.Context, q DBTX, workspaceID, sessionID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id FROM leases WHERE workspace_id=$1 AND session_id=$2 AND status='active' ORDER BY acquired_at, id`, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// normalizeStringSlice returns a non-nil deduplicated slice.
func normalizeStringSlice(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func toJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("marshal: %v", err))
	}
	return b
}

func timePtr(t time.Time) *time.Time { return &t }

func valueOrZero[T any](p *T) T {
	var z T
	if p == nil {
		return z
	}
	return *p
}
