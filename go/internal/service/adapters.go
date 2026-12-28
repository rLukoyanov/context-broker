package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

const defaultAdapterSource = "http"

// validateAdapterSource normalizes and validates an adapter identity. Sources
// are short stable names such as "http", "github" or "linear-issues"; they
// participate in the external task identity together with external_id.
func validateAdapterSource(source string) (string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return defaultAdapterSource, nil
	}
	if len([]rune(source)) > 100 {
		return "", apperr.Validation("source must be at most 100 chars", map[string]any{"path": "source"})
	}
	for _, r := range source {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == ':' {
			continue
		}
		return "", apperr.Validation("source may only contain letters, digits, '_', '-', '.', ':'", map[string]any{"path": "source"})
	}
	return source, nil
}

type externalTaskPrepared struct {
	pool         *domain.PoolRow
	goal         string
	priority     int
	value        float64
	deadline     *time.Time
	deps         []string
	verification domain.VerificationPolicy
	needs        []domain.ContextNeed
	writeScope   []string
	maxFailures  int
	status       string
}

// prepareExternalTask validates and resolves an adapter task payload into
// concrete row values. taskID is non-nil when updating an existing task (for
// self-dependency and cycle checks). The rules deliberately mirror CreateTask
// so adapter tasks behave exactly like control-plane tasks.
func (s *Service) prepareExternalTask(ctx context.Context, tx pgx.Tx, workspaceID string, in domain.ExternalTaskInput, taskID *string) (*externalTaskPrepared, error) {
	if strings.TrimSpace(in.PoolID) == "" || strings.TrimSpace(in.Title) == "" {
		return nil, apperr.Validation("pool_id and title are required", nil)
	}
	if len([]rune(in.Title)) > 500 {
		return nil, apperr.Validation("title is too long", nil)
	}
	pool, err := getPool(ctx, tx, workspaceID, in.PoolID, false)
	if err != nil {
		return nil, err
	}
	goal := in.Title
	if in.Goal != nil {
		goal = *in.Goal
	}
	if len([]rune(goal)) > 10000 {
		return nil, apperr.Validation("goal is too long", nil)
	}
	priority := parseIntPtr(in.Priority, 50)
	if priority < 0 || priority > 100 {
		return nil, apperr.Validation("priority must be between 0 and 100", nil)
	}
	value := parseFloatPtr(in.Value, 1.0)
	if value < 0 || value > 1_000_000 {
		return nil, apperr.Validation("value must be between 0 and 1000000", nil)
	}
	deadline, err := parseDatePtr(in.DeadlineAt)
	if err != nil {
		return nil, err
	}
	deps, err := validateDependencies(ctx, tx, workspaceID, taskID, in.Dependencies)
	if err != nil {
		return nil, err
	}
	verification := pool.DefaultVerification
	if in.Verification != nil {
		verification = *in.Verification
	}
	verification, err = validateVerificationPolicy(verification)
	if err != nil {
		return nil, err
	}
	needs, err := normalizeNeeds(in.ContextNeeds)
	if err != nil {
		return nil, err
	}
	var writeScope []string
	if in.WriteScope != nil {
		writeScope = normalizeStringSlice(*in.WriteScope)
	} else {
		writeScope, err = s.computeWriteScope(ctx, tx, workspaceID, needs)
		if err != nil {
			return nil, err
		}
	}
	maxFailures := parseIntPtr(in.MaxFailures, pool.DefaultMaxFailures)
	if err := validateRanges(1, 20, "max_failures", maxFailures); err != nil {
		return nil, err
	}
	ready, err := dependenciesSatisfied(ctx, tx, workspaceID, deps)
	if err != nil {
		return nil, err
	}
	status := domain.StatusBlocked
	if ready {
		status = domain.StatusReady
	}
	return &externalTaskPrepared{
		pool: pool, goal: goal, priority: priority, value: value, deadline: deadline, deps: deps,
		verification: verification, needs: needs, writeScope: writeScope, maxFailures: maxFailures, status: status,
	}, nil
}

// UpsertExternalTask creates or updates a task supplied by an adapter.
//
// Identity is (source, external_id). With an empty external_id every call
// creates a new task. Existing tasks are only updated while they are still
// queued (status blocked or ready); tasks that are leased, awaiting
// verification, done, failed or cancelled are returned unchanged so an
// external sync can never rewrite work that is already in flight or finished.
//
// The returned action is "created", "updated" or "unchanged".
func (s *Service) UpsertExternalTask(ctx context.Context, workspaceID string, in domain.ExternalTaskInput) (*domain.TaskView, string, error) {
	source, err := validateAdapterSource(in.Source)
	if err != nil {
		return nil, "", err
	}
	externalID := strings.TrimSpace(in.ExternalID)
	if len([]rune(externalID)) > 500 {
		return nil, "", apperr.Validation("external_id must be at most 500 chars", map[string]any{"path": "external_id"})
	}
	externalURL := strings.TrimSpace(in.ExternalURL)
	if len([]rune(externalURL)) > 2000 {
		return nil, "", apperr.Validation("external_url must be at most 2000 chars", map[string]any{"path": "external_url"})
	}
	metadata := in.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadataJSON := string(mustJSON(metadata))
	var externalIDParam, externalURLParam any
	if externalID != "" {
		externalIDParam = externalID
	}
	if externalURL != "" {
		externalURLParam = externalURL
	}

	action := "created"
	notify := false
	var view *domain.TaskView

	err = s.WithTx(ctx, func(tx pgx.Tx) error {
		var existing *domain.TaskRow
		if externalID != "" {
			row, err := scanTask(tx.QueryRow(ctx, "SELECT "+taskCols+" FROM tasks WHERE workspace_id=$1 AND source=$2 AND external_id=$3 FOR UPDATE", workspaceID, source, externalID))
			if err == nil {
				existing = row
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}

		if existing != nil {
			if existing.Status != domain.StatusBlocked && existing.Status != domain.StatusReady {
				views, err := s.taskViews(ctx, tx, []*domain.TaskRow{existing})
				if err != nil {
					return err
				}
				view = &views[0]
				action = "unchanged"
				return nil
			}
			prep, err := s.prepareExternalTask(ctx, tx, workspaceID, in, &existing.ID)
			if err != nil {
				return err
			}
			// Pollers re-read the same feed every interval; skip writes (and
			// revision bumps) when the external item did not actually change.
			existingDeps, err := loadTaskDependencies(ctx, tx, existing.ID)
			if err != nil {
				return err
			}
			if in.AutoProfile != nil && *in.AutoProfile && len(in.ContextNeeds) == 0 {
				// Preserve previously auto-profiled needs when checking whether
				// the external payload changed; they are recomputed after an
				// actual update.
				if existing.ContextNeeds != nil {
					prep.needs = existing.ContextNeeds
				} else {
					prep.needs = []domain.ContextNeed{}
				}
			}
			if externalTaskUnchanged(existing, existingDeps, in, prep, externalURL, metadataJSON) {
				views, err := s.taskViews(ctx, tx, []*domain.TaskRow{existing})
				if err != nil {
					return err
				}
				view = &views[0]
				action = "unchanged"
				return nil
			}
			updated, err := scanTask(tx.QueryRow(ctx, `UPDATE tasks SET
				pool_id=$3, title=$4, goal=$5, constraints=$6, acceptance_criteria=$7, status=$8,
				priority=$9, value=$10, deadline_at=$11, capabilities=$12, context_needs=$13,
				write_scope=$14, verification=$15, max_failures=$16,
				external_id=$17, external_url=$18, external_metadata=$19::jsonb,
				updated_at=now(), revision=revision+1
				WHERE workspace_id=$1 AND id=$2
				RETURNING `+taskCols,
				workspaceID, existing.ID, in.PoolID, in.Title, prep.goal, normalizeStringSlice(in.Constraints),
				normalizeStringSlice(in.AcceptanceCriteria), prep.status, prep.priority, prep.value, prep.deadline,
				normalizeStringSlice(in.Capabilities), prep.needs, prep.writeScope, prep.verification, prep.maxFailures,
				externalIDParam, externalURLParam, metadataJSON))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM task_dependencies WHERE task_id=$1", existing.ID); err != nil {
				return err
			}
			for _, dep := range prep.deps {
				if _, err := tx.Exec(ctx, "INSERT INTO task_dependencies (task_id, depends_on_task_id) VALUES ($1,$2)", existing.ID, dep); err != nil {
					return err
				}
			}
			if existing.Status == domain.StatusBlocked && prep.status == domain.StatusReady {
				notify = true
			}
			views, err := s.taskViews(ctx, tx, []*domain.TaskRow{updated})
			if err != nil {
				return err
			}
			view = &views[0]
			action = "updated"
			return nil
		}

		prep, err := s.prepareExternalTask(ctx, tx, workspaceID, in, nil)
		if err != nil {
			return err
		}
		id := newID("task")
		created, err := scanTask(tx.QueryRow(ctx, `INSERT INTO tasks (
			id, workspace_id, pool_id, title, goal, constraints, acceptance_criteria, status,
			priority, value, deadline_at, capabilities, context_needs, write_scope, verification,
			max_failures, created_at, updated_at, source, external_id, external_url, external_metadata
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,now(),now(),$17,$18,$19,$20::jsonb)
		RETURNING `+taskCols,
			id, workspaceID, in.PoolID, in.Title, prep.goal, normalizeStringSlice(in.Constraints),
			normalizeStringSlice(in.AcceptanceCriteria), prep.status, prep.priority, prep.value, prep.deadline,
			normalizeStringSlice(in.Capabilities), prep.needs, prep.writeScope, prep.verification, prep.maxFailures,
			source, externalIDParam, externalURLParam, metadataJSON))
		if err != nil {
			return err
		}
		for _, dep := range prep.deps {
			if _, err := tx.Exec(ctx, "INSERT INTO task_dependencies (task_id, depends_on_task_id) VALUES ($1,$2)", id, dep); err != nil {
				return err
			}
		}
		views, err := s.taskViews(ctx, tx, []*domain.TaskRow{created})
		if err != nil {
			return err
		}
		view = &views[0]
		notify = true
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	if in.AutoProfile != nil && *in.AutoProfile && len(in.ContextNeeds) == 0 && action != "unchanged" {
		profiled, err := s.autoProfileTask(ctx, workspaceID, view.ID)
		if err != nil {
			return nil, "", err
		}
		if profiled != nil {
			view = profiled
			notify = true
		}
	}
	if notify {
		s.Notifier.Notify()
	}
	return view, action, nil
}

// CancelExternalTask cancels the task identified by (source, external_id).
// It is used by adapters when an external system closes an item.
func (s *Service) CancelExternalTask(ctx context.Context, workspaceID, source, externalID, reason string) (*domain.TaskView, error) {
	src, err := validateAdapterSource(source)
	if err != nil {
		return nil, err
	}
	externalID = strings.TrimSpace(externalID)
	if externalID == "" {
		return nil, apperr.Validation("external_id is required", nil)
	}
	var taskID string
	err = s.DB.QueryRow(ctx, "SELECT id FROM tasks WHERE workspace_id=$1 AND source=$2 AND external_id=$3", workspaceID, src, externalID).Scan(&taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("External task not found", map[string]any{"source": src, "external_id": externalID})
	}
	if err != nil {
		return nil, err
	}
	return s.CancelTask(ctx, workspaceID, taskID, reason)
}

// externalTaskUnchanged reports whether an update would be a no-op for a
// queued task. Keeping unchanged updates as no-ops is what makes repeated HTTP
// polling idempotent without revision churn or spurious scheduler wakeups.
func externalTaskUnchanged(existing *domain.TaskRow, existingDeps []string, in domain.ExternalTaskInput, prep *externalTaskPrepared, externalURL, metadataJSON string) bool {
	if existing.PoolID != in.PoolID || existing.Title != in.Title || existing.Goal != prep.goal ||
		existing.Status != prep.status || existing.Priority != prep.priority || existing.Value != prep.value ||
		existing.MaxFailures != prep.maxFailures {
		return false
	}
	if !timePtrEqual(existing.DeadlineAt, prep.deadline) {
		return false
	}
	if !stringSlicesOrderedEqual(existing.Constraints, normalizeStringSlice(in.Constraints)) ||
		!stringSlicesOrderedEqual(existing.AcceptanceCriteria, normalizeStringSlice(in.AcceptanceCriteria)) ||
		!stringSlicesOrderedEqual(existing.Capabilities, normalizeStringSlice(in.Capabilities)) ||
		!stringSlicesOrderedEqual(existing.WriteScope, prep.writeScope) {
		return false
	}
	existingNeeds := existing.ContextNeeds
	if existingNeeds == nil {
		existingNeeds = []domain.ContextNeed{}
	}
	needs := prep.needs
	if needs == nil {
		needs = []domain.ContextNeed{}
	}
	if !reflect.DeepEqual(existingNeeds, needs) {
		return false
	}
	if !reflect.DeepEqual(existing.Verification, prep.verification) {
		return false
	}
	if !stringSlicesUnorderedEqual(existingDeps, prep.deps) {
		return false
	}
	if !ptrStringEqual(existing.ExternalURL, externalURL) {
		return false
	}
	return canonicalJSONValue(existing.ExternalMetadata) == canonicalJSONValue([]byte(metadataJSON))
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func ptrStringEqual(a *string, b string) bool {
	if a == nil {
		return b == ""
	}
	return *a == b
}

func stringSlicesOrderedEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func stringSlicesUnorderedEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]string(nil), a...)
	bb := append([]string(nil), b...)
	sort.Strings(aa)
	sort.Strings(bb)
	return stringSlicesOrderedEqual(aa, bb)
}

func canonicalJSONValue(raw []byte) string {
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return string(raw)
	}
	return canonicalJSON(generic)
}
