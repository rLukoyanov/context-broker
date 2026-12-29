package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

const pullAdapterCols = `id, workspace_id, name, type, pool_id, url, path, method, headers,
	COALESCE(body, 'null'::jsonb), interval_seconds, timeout_seconds, tasks_path, source,
	field_map, defaults, enabled, revision, created_at, updated_at`

func scanPullAdapter(row pgx.Row) (*domain.PullAdapterRow, error) {
	var a domain.PullAdapterRow
	var headersRaw, bodyRaw, fieldMapRaw, defaultsRaw []byte
	err := row.Scan(
		&a.ID, &a.WorkspaceID, &a.Name, &a.Type, &a.PoolID, &a.URL, &a.Path, &a.Method, &headersRaw,
		&bodyRaw, &a.IntervalSeconds, &a.TimeoutSeconds, &a.TasksPath, &a.Source,
		&fieldMapRaw, &defaultsRaw, &a.Enabled, &a.Revision, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if len(headersRaw) > 0 {
		if err := json.Unmarshal(headersRaw, &a.Headers); err != nil {
			return nil, err
		}
	}
	if a.Headers == nil {
		a.Headers = map[string]string{}
	}
	if len(bodyRaw) > 0 && string(bodyRaw) != "null" {
		a.Body = append(json.RawMessage(nil), bodyRaw...)
	}
	if len(fieldMapRaw) > 0 {
		if err := json.Unmarshal(fieldMapRaw, &a.FieldMap); err != nil {
			return nil, err
		}
	}
	if a.FieldMap == nil {
		a.FieldMap = map[string]string{}
	}
	if len(defaultsRaw) > 0 {
		if err := json.Unmarshal(defaultsRaw, &a.Defaults); err != nil {
			return nil, err
		}
	}
	if a.Defaults == nil {
		a.Defaults = map[string]any{}
	}
	return &a, nil
}

func pullAdapterView(a *domain.PullAdapterRow) domain.PullAdapterView {
	headersSet := make([]string, 0, len(a.Headers))
	for name, value := range a.Headers {
		if strings.TrimSpace(name) != "" && value != "" {
			headersSet = append(headersSet, name)
		}
	}
	sort.Strings(headersSet)
	return domain.PullAdapterView{
		ID: a.ID, Name: a.Name, Type: a.Type, PoolID: a.PoolID, URL: a.URL, Path: a.Path, Method: a.Method,
		HeadersSet: headersSet, Body: a.Body, IntervalSeconds: a.IntervalSeconds, TimeoutSeconds: a.TimeoutSeconds,
		TasksPath: a.TasksPath, Source: a.Source, FieldMap: a.FieldMap, Defaults: a.Defaults,
		Enabled: a.Enabled, Revision: a.Revision, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}
}

func adapterNameConflict(name string) error {
	return apperr.Conflict("ADAPTER_NAME_CONFLICT", "Pull adapter with this name already exists", map[string]any{"name": name})
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func normalizeAdapterMaps(in domain.PullAdapterInput) (map[string]string, map[string]any) {
	fieldMap := in.FieldMap
	if fieldMap == nil {
		fieldMap = map[string]string{}
	}
	defaults := in.Defaults
	if defaults == nil {
		defaults = map[string]any{}
	}
	return fieldMap, defaults
}

func bodyParam(body json.RawMessage) any {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	return trimmed
}

// ListPullAdapters returns DB-managed pull adapters for a workspace (safe views,
// header values omitted).
func (s *Service) ListPullAdapters(ctx context.Context, workspaceID string) ([]domain.PullAdapterView, error) {
	rows, err := s.DB.Query(ctx, "SELECT "+pullAdapterCols+" FROM pull_adapters WHERE workspace_id=$1 ORDER BY name, id", workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.PullAdapterView{}
	for rows.Next() {
		a, err := scanPullAdapter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, pullAdapterView(a))
	}
	return out, rows.Err()
}

// GetPullAdapter returns one DB-managed pull adapter view.
func (s *Service) GetPullAdapter(ctx context.Context, workspaceID, id string) (*domain.PullAdapterView, error) {
	row, err := scanPullAdapter(s.DB.QueryRow(ctx, "SELECT "+pullAdapterCols+" FROM pull_adapters WHERE workspace_id=$1 AND id=$2", workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Pull adapter not found", map[string]any{"adapter_id": id})
	}
	if err != nil {
		return nil, err
	}
	v := pullAdapterView(row)
	return &v, nil
}

// CreatePullAdapter persists a new DB-managed pull adapter. The handler
// normalizes connector/type defaults before calling this method; the service
// checks that the target pool exists and the name is unique in the workspace.
func (s *Service) CreatePullAdapter(ctx context.Context, workspaceID string, in domain.PullAdapterInput) (*domain.PullAdapterView, error) {
	fieldMap, defaults := normalizeAdapterMaps(in)
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	headers := in.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	var view *domain.PullAdapterView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := getPool(ctx, tx, workspaceID, in.PoolID, false); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pull_adapters WHERE workspace_id=$1 AND name=$2)`, workspaceID, in.Name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return adapterNameConflict(in.Name)
		}
		now := s.now()
		row := tx.QueryRow(ctx, `INSERT INTO pull_adapters
			(id, workspace_id, name, type, pool_id, url, path, method, headers, body, interval_seconds, timeout_seconds, tasks_path, source, field_map, defaults, enabled, revision, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10::jsonb,$11,$12,$13,$14,$15::jsonb,$16::jsonb,$17,1,$18,$18)
			RETURNING `+pullAdapterCols,
			newID("adp"), workspaceID, in.Name, in.Type, in.PoolID, in.URL, in.Path, in.Method,
			string(mustJSON(headers)), bodyParam(in.Body), in.IntervalSeconds, in.TimeoutSeconds,
			in.TasksPath, in.Source, string(mustJSON(fieldMap)), string(mustJSON(defaults)), enabled, now)
		created, err := scanPullAdapter(row)
		if err != nil {
			if isUniqueViolation(err) {
				return adapterNameConflict(in.Name)
			}
			return err
		}
		v := pullAdapterView(created)
		view = &v
		return nil
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// UpdatePullAdapter replaces a stored adapter's configuration. Omitting headers
// (nil) preserves the current secret header values; passing an explicit map
// (including {}) replaces/clears them. Enabled nil preserves the current flag.
func (s *Service) UpdatePullAdapter(ctx context.Context, workspaceID, id string, in domain.PullAdapterInput) (*domain.PullAdapterView, error) {
	fieldMap, defaults := normalizeAdapterMaps(in)
	var view *domain.PullAdapterView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		current, err := scanPullAdapter(tx.QueryRow(ctx, "SELECT "+pullAdapterCols+" FROM pull_adapters WHERE workspace_id=$1 AND id=$2 FOR UPDATE", workspaceID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("Pull adapter not found", map[string]any{"adapter_id": id})
		}
		if err != nil {
			return err
		}
		if _, err := getPool(ctx, tx, workspaceID, in.PoolID, false); err != nil {
			return err
		}
		if in.Name != current.Name {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pull_adapters WHERE workspace_id=$1 AND name=$2 AND id<>$3)`, workspaceID, in.Name, id).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return adapterNameConflict(in.Name)
			}
		}
		headers := current.Headers
		if in.Headers != nil {
			headers = in.Headers
		}
		enabled := current.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		now := s.now()
		row := tx.QueryRow(ctx, `UPDATE pull_adapters SET
			name=$3, type=$4, pool_id=$5, url=$6, path=$7, method=$8, headers=$9::jsonb,
			body=$10::jsonb, interval_seconds=$11, timeout_seconds=$12, tasks_path=$13, source=$14,
			field_map=$15::jsonb, defaults=$16::jsonb, enabled=$17, revision=revision+1, updated_at=$18
			WHERE workspace_id=$1 AND id=$2
			RETURNING `+pullAdapterCols,
			workspaceID, id, in.Name, in.Type, in.PoolID, in.URL, in.Path, in.Method, string(mustJSON(headers)),
			bodyParam(in.Body), in.IntervalSeconds, in.TimeoutSeconds, in.TasksPath, in.Source,
			string(mustJSON(fieldMap)), string(mustJSON(defaults)), enabled, now)
		updated, err := scanPullAdapter(row)
		if err != nil {
			if isUniqueViolation(err) {
				return adapterNameConflict(in.Name)
			}
			return err
		}
		v := pullAdapterView(updated)
		view = &v
		return nil
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// DeletePullAdapter removes a stored adapter. The manager stops its poller on
// the next sync.
func (s *Service) DeletePullAdapter(ctx context.Context, workspaceID, id string) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM pull_adapters WHERE workspace_id=$1 AND id=$2`, workspaceID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.NotFound("Pull adapter not found", map[string]any{"adapter_id": id})
	}
	return nil
}

// ListPullAdaptersForManager returns raw adapter configs across all workspaces
// for the background poller manager (includes header values).
func (s *Service) ListPullAdaptersForManager(ctx context.Context) ([]domain.PullAdapterRow, error) {
	rows, err := s.DB.Query(ctx, "SELECT "+pullAdapterCols+" FROM pull_adapters ORDER BY workspace_id, name, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.PullAdapterRow{}
	for rows.Next() {
		a, err := scanPullAdapter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

var _ = time.Now
