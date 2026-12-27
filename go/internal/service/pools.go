package service

import (
	"context"
	"encoding/base64"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func (s *Service) CreatePool(ctx context.Context, workspaceID string, in domain.PoolCreateInput) (*domain.PoolView, error) {
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 200 {
		return nil, apperr.Validation("name is required (max 200 chars)", nil)
	}
	desc := ""
	if in.Description != nil {
		desc = *in.Description
	}
	if len(desc) > 2000 {
		return nil, apperr.Validation("description is too long", nil)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	verification := domain.VerificationPolicy{Mode: "evidence", RequiredEvidence: []string{"tests"}}
	if in.DefaultVerification != nil {
		verification = *in.DefaultVerification
	}
	verification, err := validateVerificationPolicy(verification)
	if err != nil {
		return nil, err
	}
	budget := domain.Budget{Currency: "USD"}
	if in.Budget != nil {
		if in.Budget.Currency != "" {
			budget.Currency = in.Budget.Currency
		}
		budget.MonthlyLimitUSD = in.Budget.MonthlyLimitUSD
		if budget.MonthlyLimitUSD != nil && *budget.MonthlyLimitUSD < 0 {
			return nil, apperr.Validation("monthly_limit_usd must be >= 0", nil)
		}
	}
	sla := domain.SLA{TargetWaitSeconds: 600, AgingBoostPerMinute: 0.05}
	if in.SLA != nil {
		if in.SLA.TargetWaitSeconds != nil {
			sla.TargetWaitSeconds = *in.SLA.TargetWaitSeconds
		}
		if in.SLA.AgingBoostPerMinute != nil {
			sla.AgingBoostPerMinute = *in.SLA.AgingBoostPerMinute
		}
	}
	if sla.TargetWaitSeconds < 1 {
		return nil, apperr.Validation("sla.target_wait_seconds must be >= 1", nil)
	}
	if sla.AgingBoostPerMinute < 0 {
		return nil, apperr.Validation("sla.aging_boost_per_minute must be >= 0", nil)
	}
	maxActive := parseIntPtr(in.MaxActiveLeases, 8)
	perSession := parseIntPtr(in.PerSessionMaxLeases, 1)
	ttl := parseIntPtr(in.LeaseTTLSeconds, 900)
	maxSeconds := parseIntPtr(in.LeaseMaxSeconds, 3600)
	defaultMaxFailures := parseIntPtr(in.DefaultMaxFailures, 3)
	maxReleases := parseIntPtr(in.MaxReleasesPerTask, 3)
	quotaWeight := parseFloatPtr(in.QuotaWeight, 1)
	if err := validateRanges(1, 1000, "max_active_leases", maxActive); err != nil {
		return nil, err
	}
	if err := validateRanges(1, 100, "per_session_max_leases", perSession); err != nil {
		return nil, err
	}
	if err := validateRanges(1, 86400, "lease_ttl_seconds", ttl); err != nil {
		return nil, err
	}
	if err := validateRanges(1, 604800, "lease_max_seconds", maxSeconds); err != nil {
		return nil, err
	}
	if maxSeconds < ttl {
		return nil, apperr.Validation("lease_max_seconds must be greater than or equal to lease_ttl_seconds", nil)
	}
	if err := validateRanges(1, 20, "default_max_failures", defaultMaxFailures); err != nil {
		return nil, err
	}
	if err := validateRanges(0, 20, "max_releases_per_task", maxReleases); err != nil {
		return nil, err
	}
	if quotaWeight < 0 {
		return nil, apperr.Validation("quota_weight must be >= 0", nil)
	}
	caps := normalizeStringSlice(in.AllowedCapabilities)
	models := normalizeStringSlice(in.AllowedModels)

	id := newID("pool")
	row := s.DB.QueryRow(ctx, `INSERT INTO pools (
		id, workspace_id, name, description, enabled, allowed_capabilities, allowed_models,
		max_active_leases, per_session_max_leases, lease_ttl_seconds, lease_max_seconds,
		default_max_failures, max_releases_per_task, default_verification, budget, sla,
		fairness_group, quota_weight
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
	RETURNING `+poolCols,
		id, workspaceID, in.Name, desc, enabled, caps, models, maxActive, perSession, ttl, maxSeconds,
		defaultMaxFailures, maxReleases, verification, budget, sla, in.FairnessGroup, quotaWeight)
	pool, err := scanPool(row)
	if err != nil {
		return nil, err
	}
	v := pool.View()
	return &v, nil
}

func encodeCursor(createdAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(createdAt.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(cursor string) (string, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", apperr.Invalid("invalid cursor")
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", apperr.Invalid("invalid cursor")
	}
	return parts[0], parts[1], nil
}

func (s *Service) ListPools(ctx context.Context, workspaceID string, limit int, cursor string) (map[string]any, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	args := []any{workspaceID}
	cursorClause := ""
	if cursor != "" {
		createdAt, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, err
		}
		args = append(args, createdAt, id)
		cursorClause = " AND (created_at, id) < ($2::timestamptz, $3)"
	}
	args = append(args, limit+1)
	query := fmt.Sprintf("SELECT %s FROM pools WHERE workspace_id=$1%s ORDER BY created_at DESC, id DESC LIMIT $%d", poolCols, cursorClause, len(args))
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type pair struct {
		view domain.PoolView
		row  *domain.PoolRow
	}
	var all []pair
	for rows.Next() {
		p, err := scanPool(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, pair{view: p.View(), row: p})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	items := make([]domain.PoolView, 0, len(all))
	var nextCursor any
	for _, item := range all {
		items = append(items, item.view)
	}
	if hasMore && len(all) > 0 {
		last := all[len(all)-1].row
		nextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return map[string]any{"items": items, "next_cursor": nextCursor}, nil
}

func (s *Service) GetPool(ctx context.Context, workspaceID, poolID string) (*domain.PoolView, error) {
	p, err := getPool(ctx, s.DB, workspaceID, poolID, false)
	if err != nil {
		return nil, err
	}
	v := p.View()
	return &v, nil
}

func (s *Service) UpdatePool(ctx context.Context, workspaceID, poolID string, patch domain.PoolPatchInput, expectedRevision int) (*domain.PoolView, error) {
	var view *domain.PoolView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		current, err := getPool(ctx, tx, workspaceID, poolID, true)
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return apperr.New("REVISION_MISMATCH", fmt.Sprintf("Pool revision is %d, got If-Match %d", current.Revision, expectedRevision), 412, map[string]any{"current_revision": current.Revision}, false)
		}
		merged := *current
		if patch.Name != nil {
			if strings.TrimSpace(*patch.Name) == "" || len(*patch.Name) > 200 {
				return apperr.Validation("name must be 1..200 chars", nil)
			}
			merged.Name = *patch.Name
		}
		if patch.Description != nil {
			if len(*patch.Description) > 2000 {
				return apperr.Validation("description is too long", nil)
			}
			merged.Description = *patch.Description
		}
		if patch.Enabled != nil {
			merged.Enabled = *patch.Enabled
		}
		if patch.AllowedCapabilities != nil {
			merged.AllowedCapabilities = normalizeStringSlice(*patch.AllowedCapabilities)
		}
		if patch.AllowedModels != nil {
			merged.AllowedModels = normalizeStringSlice(*patch.AllowedModels)
		}
		if patch.MaxActiveLeases != nil {
			merged.MaxActiveLeases = *patch.MaxActiveLeases
		}
		if patch.PerSessionMaxLeases != nil {
			merged.PerSessionMaxLeases = *patch.PerSessionMaxLeases
		}
		if patch.LeaseTTLSeconds != nil {
			merged.LeaseTTLSeconds = *patch.LeaseTTLSeconds
		}
		if patch.LeaseMaxSeconds != nil {
			merged.LeaseMaxSeconds = *patch.LeaseMaxSeconds
		}
		if patch.DefaultMaxFailures != nil {
			merged.DefaultMaxFailures = *patch.DefaultMaxFailures
		}
		if patch.MaxReleasesPerTask != nil {
			merged.MaxReleasesPerTask = *patch.MaxReleasesPerTask
		}
		if patch.DefaultVerification != nil {
			merged.DefaultVerification = *patch.DefaultVerification
		}
		if patch.Budget != nil {
			merged.Budget.Currency = patch.Budget.Currency
			if merged.Budget.Currency == "" {
				merged.Budget.Currency = "USD"
			}
			merged.Budget.MonthlyLimitUSD = patch.Budget.MonthlyLimitUSD
		}
		if patch.SLA != nil {
			if patch.SLA.TargetWaitSeconds != nil {
				merged.SLA.TargetWaitSeconds = *patch.SLA.TargetWaitSeconds
			}
			if patch.SLA.AgingBoostPerMinute != nil {
				merged.SLA.AgingBoostPerMinute = *patch.SLA.AgingBoostPerMinute
			}
		}
		if patch.FairnessGroup != nil {
			merged.FairnessGroup = patch.FairnessGroup
		}
		if patch.QuotaWeight != nil {
			merged.QuotaWeight = *patch.QuotaWeight
		}
		verification, err := validateVerificationPolicy(merged.DefaultVerification)
		if err != nil {
			return err
		}
		merged.DefaultVerification = verification
		if merged.Budget.MonthlyLimitUSD != nil && *merged.Budget.MonthlyLimitUSD < 0 {
			return apperr.Validation("monthly_limit_usd must be >= 0", nil)
		}
		if merged.LeaseMaxSeconds < merged.LeaseTTLSeconds {
			return apperr.Validation("lease_max_seconds must be greater than or equal to lease_ttl_seconds", nil)
		}
		if err := validateRanges(1, 1000, "max_active_leases", merged.MaxActiveLeases); err != nil {
			return err
		}
		if err := validateRanges(1, 100, "per_session_max_leases", merged.PerSessionMaxLeases); err != nil {
			return err
		}
		if err := validateRanges(1, 86400, "lease_ttl_seconds", merged.LeaseTTLSeconds); err != nil {
			return err
		}
		if err := validateRanges(1, 604800, "lease_max_seconds", merged.LeaseMaxSeconds); err != nil {
			return err
		}
		if err := validateRanges(1, 20, "default_max_failures", merged.DefaultMaxFailures); err != nil {
			return err
		}
		if err := validateRanges(0, 20, "max_releases_per_task", merged.MaxReleasesPerTask); err != nil {
			return err
		}
		if merged.QuotaWeight < 0 {
			return apperr.Validation("quota_weight must be >= 0", nil)
		}
		row := tx.QueryRow(ctx, `UPDATE pools SET
			name=$3, description=$4, enabled=$5, allowed_capabilities=$6, allowed_models=$7,
			max_active_leases=$8, per_session_max_leases=$9, lease_ttl_seconds=$10, lease_max_seconds=$11,
			default_max_failures=$12, max_releases_per_task=$13, default_verification=$14,
			budget=$15, sla=$16, fairness_group=$17, quota_weight=$18,
			revision = revision + 1, updated_at = now()
			WHERE workspace_id=$1 AND id=$2
			RETURNING `+poolCols,
			workspaceID, poolID, merged.Name, merged.Description, merged.Enabled, merged.AllowedCapabilities, merged.AllowedModels,
			merged.MaxActiveLeases, merged.PerSessionMaxLeases, merged.LeaseTTLSeconds, merged.LeaseMaxSeconds,
			merged.DefaultMaxFailures, merged.MaxReleasesPerTask, merged.DefaultVerification, merged.Budget, merged.SLA,
			merged.FairnessGroup, merged.QuotaWeight)
		updated, err := scanPool(row)
		if err != nil {
			return err
		}
		v := updated.View()
		view = &v
		return nil
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

func modelMatchesPool(pool *domain.PoolRow, provider, model string) bool {
	if len(pool.AllowedModels) == 0 {
		return true
	}
	full := provider + "/" + model
	for _, pattern := range pool.AllowedModels {
		if pattern == "*" {
			return true
		}
		if !strings.Contains(pattern, "*") {
			if pattern == full {
				return true
			}
			continue
		}
		if ok, _ := path.Match(pattern, full); ok {
			return true
		}
	}
	return false
}

func poolSessionEligible(pool *domain.PoolRow, agent domain.SessionAgent) bool {
	caps := make(map[string]bool, len(agent.Capabilities))
	for _, c := range agent.Capabilities {
		caps[c] = true
	}
	for _, c := range pool.AllowedCapabilities {
		if !caps[c] {
			return false
		}
	}
	return modelMatchesPool(pool, agent.Provider, agent.Model)
}

func (s *Service) assertSessionEligibleForPools(ctx context.Context, q DBTX, workspaceID string, agent domain.SessionAgent, poolIDs []string) ([]*domain.PoolRow, error) {
	rows, err := q.Query(ctx, "SELECT "+poolCols+" FROM pools WHERE workspace_id=$1 AND id = ANY($2::text[]) ORDER BY id", workspaceID, poolIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]*domain.PoolRow{}
	for rows.Next() {
		p, err := scanPool(rows)
		if err != nil {
			return nil, err
		}
		byID[p.ID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*domain.PoolRow, 0, len(poolIDs))
	for _, poolID := range poolIDs {
		p := byID[poolID]
		if p == nil {
			return nil, apperr.NotFound("Pool not found", map[string]any{"pool_id": poolID})
		}
		if !poolSessionEligible(p, agent) {
			return nil, apperr.Unprocessable("POOL_NOT_ELIGIBLE", "Session is not eligible for pool "+poolID, map[string]any{"pool_id": poolID})
		}
		out = append(out, p)
	}
	return out, nil
}

func sessionEligibleForPool(pool *domain.PoolRow, agent domain.SessionAgent) bool {
	return poolSessionEligible(pool, agent)
}
