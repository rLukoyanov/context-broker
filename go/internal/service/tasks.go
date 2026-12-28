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

func (s *Service) computeWriteScope(ctx context.Context, q DBTX, workspaceID string, needs []domain.ContextNeed) ([]string, error) {
	refs := []string{}
	artifactIDs := []string{}
	for _, n := range needs {
		if n.Operation != "edit" && n.Operation != "create" && n.Operation != "delete" {
			continue
		}
		if n.Ref != "" {
			refs = append(refs, n.Ref)
		}
		if n.ArtifactID != "" {
			artifactIDs = append(artifactIDs, n.ArtifactID)
		}
	}
	if len(artifactIDs) > 0 {
		uniqueIDs := normalizeStringSlice(artifactIDs)
		rows, err := q.Query(ctx, "SELECT id, ref FROM artifacts WHERE workspace_id=$1 AND id = ANY($2::text[])", workspaceID, uniqueIDs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		byID := map[string]string{}
		for rows.Next() {
			var id, ref string
			if err := rows.Scan(&id, &ref); err != nil {
				return nil, err
			}
			byID[id] = ref
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, id := range uniqueIDs {
			if ref := byID[id]; ref != "" {
				refs = append(refs, ref)
			}
		}
	}
	return normalizeStringSlice(refs), nil
}

func validateDependencies(ctx context.Context, q DBTX, workspaceID string, taskID *string, dependencies []string) ([]string, error) {
	deps := normalizeStringSlice(dependencies)
	if len(deps) == 0 {
		return []string{}, nil
	}
	if taskID != nil {
		for _, d := range deps {
			if d == *taskID {
				return nil, apperr.Validation("A task cannot depend on itself", nil)
			}
		}
	}
	rows, err := q.Query(ctx, "SELECT id FROM tasks WHERE workspace_id=$1 AND id = ANY($2::text[])", workspaceID, deps)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		found[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(found) != len(deps) {
		missing := []string{}
		for _, d := range deps {
			if !found[d] {
				missing = append(missing, d)
			}
		}
		return nil, apperr.Validation("Unknown dependency task id", map[string]any{"missing": missing})
	}
	if taskID != nil {
		var one int
		err := q.QueryRow(ctx, `WITH RECURSIVE chain AS (
			SELECT depends_on_task_id AS id FROM task_dependencies WHERE task_id = ANY($2::text[])
			UNION
			SELECT d.depends_on_task_id FROM task_dependencies d JOIN chain c ON d.task_id = c.id
		) SELECT 1 FROM chain WHERE id=$1 LIMIT 1`, *taskID, deps).Scan(&one)
		if err == nil {
			return nil, apperr.Validation("Dependency cycle detected", map[string]any{"dependencies": deps})
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return deps, nil
}

func dependenciesSatisfied(ctx context.Context, q DBTX, workspaceID string, deps []string) (bool, error) {
	if len(deps) == 0 {
		return true, nil
	}
	var total, done int
	if err := q.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE status='done') FROM tasks WHERE workspace_id=$1 AND id = ANY($2::text[])`, workspaceID, deps).Scan(&total, &done); err != nil {
		return false, err
	}
	return total == len(deps) && done == len(deps), nil
}

func loadTaskDependencies(ctx context.Context, q DBTX, taskID string) ([]string, error) {
	rows, err := q.Query(ctx, "SELECT depends_on_task_id FROM task_dependencies WHERE task_id=$1 ORDER BY depends_on_task_id", taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deps := []string{}
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return nil, err
		}
		deps = append(deps, dep)
	}
	return deps, rows.Err()
}

func (s *Service) taskViews(ctx context.Context, q DBTX, tasks []*domain.TaskRow) ([]domain.TaskView, error) {
	if err := enrichTasks(ctx, q, tasks); err != nil {
		return nil, err
	}
	out := make([]domain.TaskView, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, t.View())
	}
	return out, nil
}

func (s *Service) CreateTask(ctx context.Context, workspaceID string, in domain.TaskCreateInput) (*domain.TaskView, error) {
	var view *domain.TaskView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		if strings.TrimSpace(in.PoolID) == "" || strings.TrimSpace(in.Title) == "" {
			return apperr.Validation("pool_id and title are required", nil)
		}
		if len(in.Title) > 500 {
			return apperr.Validation("title is too long", nil)
		}
		pool, err := getPool(ctx, tx, workspaceID, in.PoolID, false)
		if err != nil {
			return err
		}
		goal := in.Title
		if in.Goal != nil {
			goal = *in.Goal
		}
		if len(goal) > 10000 {
			return apperr.Validation("goal is too long", nil)
		}
		priority := parseIntPtr(in.Priority, 50)
		if priority < 0 || priority > 100 {
			return apperr.Validation("priority must be between 0 and 100", nil)
		}
		value := parseFloatPtr(in.Value, 1.0)
		if value < 0 || value > 1_000_000 {
			return apperr.Validation("value must be between 0 and 1000000", nil)
		}
		deadline, err := parseDatePtr(in.DeadlineAt)
		if err != nil {
			return err
		}
		deps, err := validateDependencies(ctx, tx, workspaceID, nil, in.Dependencies)
		if err != nil {
			return err
		}
		verification := pool.DefaultVerification
		if in.Verification != nil {
			verification = *in.Verification
		}
		verification, err = validateVerificationPolicy(verification)
		if err != nil {
			return err
		}
		needs, err := normalizeNeeds(in.ContextNeeds)
		if err != nil {
			return err
		}
		var writeScope []string
		if in.WriteScope != nil {
			writeScope = normalizeStringSlice(*in.WriteScope)
		} else {
			writeScope, err = s.computeWriteScope(ctx, tx, workspaceID, needs)
			if err != nil {
				return err
			}
		}
		maxFailures := parseIntPtr(in.MaxFailures, pool.DefaultMaxFailures)
		if err := validateRanges(1, 20, "max_failures", maxFailures); err != nil {
			return err
		}
		status := domain.StatusBlocked
		ready, err := dependenciesSatisfied(ctx, tx, workspaceID, deps)
		if err != nil {
			return err
		}
		if ready {
			status = domain.StatusReady
		}
		id := newID("task")
		row := tx.QueryRow(ctx, `INSERT INTO tasks (
			id, workspace_id, pool_id, title, goal, constraints, acceptance_criteria, status,
			priority, value, deadline_at, capabilities, context_needs, write_scope, verification,
			max_failures, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,now(),now())
		RETURNING `+taskCols,
			id, workspaceID, in.PoolID, in.Title, goal, normalizeStringSlice(in.Constraints), normalizeStringSlice(in.AcceptanceCriteria), status,
			priority, value, deadline, normalizeStringSlice(in.Capabilities), needs, writeScope, verification, maxFailures)
		task, err := scanTask(row)
		if err != nil {
			return err
		}
		for _, dep := range deps {
			if _, err := tx.Exec(ctx, "INSERT INTO task_dependencies (task_id, depends_on_task_id) VALUES ($1,$2)", id, dep); err != nil {
				return err
			}
		}
		views, err := s.taskViews(ctx, tx, []*domain.TaskRow{task})
		if err != nil {
			return err
		}
		view = &views[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	if in.AutoProfile != nil && *in.AutoProfile && len(in.ContextNeeds) == 0 {
		profiled, err := s.autoProfileTask(ctx, workspaceID, view.ID)
		if err != nil {
			return nil, err
		}
		if profiled != nil {
			view = profiled
		}
	}
	s.Notifier.Notify()
	return view, nil
}

func (s *Service) GetTask(ctx context.Context, workspaceID, taskID string) (*domain.TaskView, error) {
	t, err := getTask(ctx, s.DB, workspaceID, taskID, false)
	if err != nil {
		return nil, err
	}
	views, err := s.taskViews(ctx, s.DB, []*domain.TaskRow{t})
	if err != nil {
		return nil, err
	}
	return &views[0], nil
}

func (s *Service) ListTasks(ctx context.Context, workspaceID string, filters map[string]string, limit int, cursor string) (map[string]any, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	args := []any{workspaceID}
	clauses := []string{}
	if v := filters["pool_id"]; v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf("pool_id=$%d", len(args)))
	}
	if v := filters["status"]; v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf("status=$%d", len(args)))
	}
	if v := filters["capability"]; v != "" {
		b, _ := json.Marshal([]string{v})
		args = append(args, string(b))
		clauses = append(clauses, fmt.Sprintf("capabilities @> $%d::jsonb", len(args)))
	}
	if v := filters["source"]; v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf("source=$%d", len(args)))
	}
	if v := filters["external_id"]; v != "" {
		args = append(args, v)
		clauses = append(clauses, fmt.Sprintf("external_id=$%d", len(args)))
	}
	if cursor != "" {
		createdAt, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, err
		}
		args = append(args, createdAt, id)
		clauses = append(clauses, fmt.Sprintf("(created_at, id) < ($%d::timestamptz, $%d)", len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	where := ""
	if len(clauses) > 0 {
		where = " AND " + strings.Join(clauses, " AND ")
	}
	query := fmt.Sprintf("SELECT %s FROM tasks WHERE workspace_id=$1%s ORDER BY created_at DESC, id DESC LIMIT $%d", taskCols, where, len(args))
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*domain.TaskRow
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	items, err := s.taskViews(ctx, s.DB, all)
	if err != nil {
		return nil, err
	}
	var nextCursor any
	if hasMore && len(all) > 0 {
		last := all[len(all)-1]
		nextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return map[string]any{"items": items, "next_cursor": nextCursor}, nil
}

func (s *Service) PatchTask(ctx context.Context, workspaceID, taskID string, in domain.TaskPatchInput, expectedRevision int) (*domain.TaskView, error) {
	var view *domain.TaskView
	becameReady := false
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		current, err := getTask(ctx, tx, workspaceID, taskID, true)
		if err != nil {
			return err
		}
		if current.Status != domain.StatusBlocked && current.Status != domain.StatusReady {
			return apperr.Conflict("TASK_LEASED", "Only blocked or ready tasks can be patched; cancel the task and create a new one instead", map[string]any{"task_id": taskID, "status": current.Status})
		}
		if current.Revision != expectedRevision {
			return apperr.New("REVISION_MISMATCH", fmt.Sprintf("Task revision is %d, got If-Match %d", current.Revision, expectedRevision), 412, map[string]any{"current_revision": current.Revision}, false)
		}
		deps := current.Dependencies
		if in.Dependencies != nil {
			deps, err = validateDependencies(ctx, tx, workspaceID, &taskID, *in.Dependencies)
			if err != nil {
				return err
			}
		} else {
			deps, err = loadTaskDependencies(ctx, tx, taskID)
			if err != nil {
				return err
			}
			if _, err := validateDependencies(ctx, tx, workspaceID, &taskID, deps); err != nil {
				return err
			}
		}
		needs := current.ContextNeeds
		if in.ContextNeeds != nil {
			needs, err = normalizeNeeds(*in.ContextNeeds)
			if err != nil {
				return err
			}
		}
		writeScope := current.WriteScope
		if in.WriteScope != nil {
			writeScope = normalizeStringSlice(*in.WriteScope)
		} else if in.ContextNeeds != nil {
			writeScope, err = s.computeWriteScope(ctx, tx, workspaceID, needs)
			if err != nil {
				return err
			}
		}
		verification := current.Verification
		if in.Verification != nil {
			verification = *in.Verification
		}
		verification, err = validateVerificationPolicy(verification)
		if err != nil {
			return err
		}
		title := current.Title
		if in.Title != nil {
			if strings.TrimSpace(*in.Title) == "" || len(*in.Title) > 500 {
				return apperr.Validation("title must be 1..500 chars", nil)
			}
			title = *in.Title
		}
		goal := current.Goal
		if in.Goal != nil {
			goal = *in.Goal
		}
		constraints := current.Constraints
		if in.Constraints != nil {
			constraints = normalizeStringSlice(*in.Constraints)
		}
		acceptance := current.AcceptanceCriteria
		if in.AcceptanceCriteria != nil {
			acceptance = normalizeStringSlice(*in.AcceptanceCriteria)
		}
		priority := current.Priority
		if in.Priority != nil {
			priority = *in.Priority
		}
		if priority < 0 || priority > 100 {
			return apperr.Validation("priority must be between 0 and 100", nil)
		}
		value := current.Value
		if in.Value != nil {
			value = *in.Value
		}
		if value < 0 || value > 1_000_000 {
			return apperr.Validation("value must be between 0 and 1000000", nil)
		}
		deadline := current.DeadlineAt
		if len(in.DeadlineAt) > 0 {
			raw := strings.TrimSpace(string(in.DeadlineAt))
			if raw == "null" || raw == "" {
				deadline = nil
			} else {
				var sval string
				if err := json.Unmarshal(in.DeadlineAt, &sval); err != nil {
					return apperr.Validation("deadline_at must be a valid ISO 8601 timestamp", nil)
				}
				d, err := parseDateString(sval)
				if err != nil {
					return err
				}
				deadline = &d
			}
		}
		capabilities := current.Capabilities
		if in.Capabilities != nil {
			capabilities = normalizeStringSlice(*in.Capabilities)
		}
		maxFailures := current.MaxFailures
		if in.MaxFailures != nil {
			maxFailures = *in.MaxFailures
		}
		if err := validateRanges(1, 20, "max_failures", maxFailures); err != nil {
			return err
		}
		ready, err := dependenciesSatisfied(ctx, tx, workspaceID, deps)
		if err != nil {
			return err
		}
		status := domain.StatusBlocked
		if ready {
			status = domain.StatusReady
			if current.Status == domain.StatusBlocked {
				becameReady = true
			}
		}
		row := tx.QueryRow(ctx, `UPDATE tasks SET
			title=$3, goal=$4, constraints=$5, acceptance_criteria=$6, status=$7,
			priority=$8, value=$9, deadline_at=$10, capabilities=$11, context_needs=$12,
			write_scope=$13, verification=$14, max_failures=$15,
			revision = revision + 1, updated_at = now()
			WHERE workspace_id=$1 AND id=$2
			RETURNING `+taskCols,
			workspaceID, taskID, title, goal, constraints, acceptance, status, priority, value, deadline,
			capabilities, needs, writeScope, verification, maxFailures)
		updated, err := scanTask(row)
		if err != nil {
			return err
		}
		if in.Dependencies != nil {
			if _, err := tx.Exec(ctx, "DELETE FROM task_dependencies WHERE task_id=$1", taskID); err != nil {
				return err
			}
			for _, dep := range deps {
				if _, err := tx.Exec(ctx, "INSERT INTO task_dependencies (task_id, depends_on_task_id) VALUES ($1,$2)", taskID, dep); err != nil {
					return err
				}
			}
		}
		views, err := s.taskViews(ctx, tx, []*domain.TaskRow{updated})
		if err != nil {
			return err
		}
		view = &views[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	if becameReady {
		s.Notifier.Notify()
	}
	return view, nil
}

func (s *Service) CancelTask(ctx context.Context, workspaceID, taskID, reason string) (*domain.TaskView, error) {
	var view *domain.TaskView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		current, err := getTask(ctx, tx, workspaceID, taskID, true)
		if err != nil {
			return err
		}
		if current.Status == domain.StatusDone || current.Status == domain.StatusFailed || current.Status == domain.StatusCancelled {
			return apperr.Conflict("TASK_NOT_CANCELLABLE", "Task in status "+current.Status+" cannot be cancelled", map[string]any{"task_id": taskID, "status": current.Status})
		}
		rows, err := tx.Query(ctx, "SELECT "+leaseCols+" FROM leases WHERE workspace_id=$1 AND task_id=$2 AND status IN ('active','submitted') FOR UPDATE", workspaceID, taskID)
		if err != nil {
			return err
		}
		var leases []*domain.LeaseRow
		for rows.Next() {
			l, err := scanLease(rows)
			if err != nil {
				rows.Close()
				return err
			}
			leases = append(leases, l)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		now := s.now()
		closeReason := "task_cancelled"
		if reason != "" {
			closeReason = "task_cancelled:" + reason
		}
		for _, l := range leases {
			if _, err := tx.Exec(ctx, "UPDATE leases SET status='revoked', close_reason=$3, closed_at=$4 WHERE id=$1 AND workspace_id=$2", l.ID, workspaceID, closeReason, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM resource_locks WHERE lease_id=$1", l.ID); err != nil {
				return err
			}
			if _, err := s.invalidateManifestForLease(ctx, tx, l, current.WriteScope, nil, nil); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM resource_locks WHERE task_id=$1", taskID); err != nil {
			return err
		}
		row := tx.QueryRow(ctx, `UPDATE tasks SET status='cancelled', cancelled_at=$3, avoid_session_id=NULL, updated_at=$3, revision=revision+1
			WHERE workspace_id=$1 AND id=$2 RETURNING `+taskCols, workspaceID, taskID, now)
		updated, err := scanTask(row)
		if err != nil {
			return err
		}
		views, err := s.taskViews(ctx, tx, []*domain.TaskRow{updated})
		if err != nil {
			return err
		}
		view = &views[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.Notifier.Notify()
	return view, nil
}

// ensure time import stays used for helpers in this file
var _ = time.Time{}
