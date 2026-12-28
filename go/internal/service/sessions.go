package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func parseOptionalDate(value *string) (*time.Time, error) {
	if value == nil || *value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *value)
	if err != nil {
		return nil, apperr.Validation("Invalid timestamp", nil)
	}
	u := t.UTC()
	return &u, nil
}

func (s *Service) assertArtifactsExist(ctx context.Context, q DBTX, workspaceID string, artifactIDs []string) error {
	ids := normalizeStringSlice(artifactIDs)
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, "SELECT id FROM artifacts WHERE workspace_id=$1 AND id = ANY($2::text[])", workspaceID, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		found[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(found) != len(ids) {
		missing := []string{}
		for _, id := range ids {
			if !found[id] {
				missing = append(missing, id)
			}
		}
		return apperr.Validation("Unknown artifact id in manifest", map[string]any{"missing": missing})
	}
	return nil
}

// replaceManifestEntries rewrites the session manifest. cacheConfidence is
// multiplied by factor: self-reported manifests get factor 0.5 because the
// broker trusts self-reported cache state less.
func (s *Service) replaceManifestEntries(ctx context.Context, q DBTX, sessionID string, entries []domain.ManifestEntryInput, factor float64) error {
	if _, err := q.Exec(ctx, "DELETE FROM session_manifest_entries WHERE session_id = $1", sessionID); err != nil {
		return err
	}
	for _, e := range entries {
		cacheState := "unknown"
		confidence := 0.0
		if e.Cache != nil {
			if e.Cache.State != nil && *e.Cache.State != "" {
				cacheState = *e.Cache.State
			}
			if e.Cache.Confidence != nil {
				confidence = *e.Cache.Confidence
			}
		}
		confidence *= factor
		position := "unknown"
		if e.Position != nil && *e.Position != "" {
			position = *e.Position
		}
		lastReadAt, err := parseOptionalDate(e.LastReadAt)
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO session_manifest_entries
			(session_id, artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_turn, last_read_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			sessionID, e.ArtifactID, e.Version, e.State, position, e.Tokens, cacheState, confidence, e.LastTurn, lastReadAt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) sessionView(ctx context.Context, q DBTX, row *domain.SessionRow) (*domain.SessionView, error) {
	spent, err := getSessionSpent(ctx, q, row.WorkspaceID, row.ID)
	if err != nil {
		return nil, err
	}
	active, err := activeLeaseIDs(ctx, q, row.WorkspaceID, row.ID)
	if err != nil {
		return nil, err
	}
	v := row.View(spent, active)
	return &v, nil
}

// CreateSession creates an active session bound to an eligible set of pools
// and returns the one-time plaintext session token.
func (s *Service) CreateSession(ctx context.Context, workspaceID string, in domain.SessionCreateInput) (map[string]any, error) {
	if in.ContextWindowTokens <= 0 {
		return nil, apperr.Validation("context_window_tokens must be positive", nil)
	}
	reserved := 0
	if in.ReservedOutputTokens != nil {
		reserved = *in.ReservedOutputTokens
	}
	if reserved >= in.ContextWindowTokens {
		return nil, apperr.Validation("reserved_output_tokens must be less than context_window_tokens", nil)
	}
	telemetry := "snapshot"
	if in.TelemetryMode != nil && *in.TelemetryMode != "" {
		telemetry = *in.TelemetryMode
	}
	switch telemetry {
	case "gateway", "hooks", "sdk", "snapshot", "tools", "self_report":
	default:
		return nil, apperr.Validation("invalid telemetry_mode: "+telemetry, nil)
	}
	requestedPolicy := "context"
	if in.SchedulerPolicy != nil && strings.TrimSpace(*in.SchedulerPolicy) != "" {
		requestedPolicy = strings.ToLower(strings.TrimSpace(*in.SchedulerPolicy))
	}
	switch requestedPolicy {
	case "context", "baseline", "shadow", "auto":
	default:
		return nil, apperr.Validation("invalid scheduler_policy: "+requestedPolicy, nil)
	}
	poolIDs := normalizeStringSlice(in.PoolIDs)
	if len(poolIDs) == 0 {
		return nil, apperr.Validation("pool_ids must contain at least one pool", nil)
	}
	aclSubjects := normalizeStringSlice(in.ACLSubjects)
	var frameRaw any
	if len(in.Frame) > 0 && strings.TrimSpace(string(in.Frame)) != "null" {
		frameRaw = string(in.Frame)
	}
	var limitUSD *float64
	hardLimit := true
	if in.Budget != nil {
		limitUSD = in.Budget.LimitUSD
		if in.Budget.LimitUSD != nil && *in.Budget.LimitUSD < 0 {
			return nil, apperr.Validation("budget.limit_usd must be >= 0", nil)
		}
		if in.Budget.HardLimit != nil {
			hardLimit = *in.Budget.HardLimit
		}
	}
	hasManifest := in.InitialManifest != nil
	now := s.now()
	id := newID("sess")
	token := newSessionToken()
	policy := requestedPolicy
	assignmentSource := "explicit"
	if policy == "auto" {
		exp := s.Cfg.Experiment
		if !exp.Enabled {
			return nil, apperr.Validation("scheduler_policy auto requires an enabled experiment (CB_EXPERIMENT_CONFIG)", nil)
		}
		if experimentBucket(id) < exp.TreatmentShare {
			policy = exp.TreatmentPolicy
			assignmentSource = "auto_treatment"
			status, err := s.EvaluateExperimentGuardrails(ctx, workspaceID)
			if err != nil {
				return nil, err
			}
			if allowed, _ := status["allowed"].(bool); !allowed {
				// Guardrail breach pauses treatment: new auto sessions stay in control.
				policy = exp.ControlPolicy
				assignmentSource = "auto_guardrail"
			}
		} else {
			policy = exp.ControlPolicy
			assignmentSource = "auto_control"
		}
	}
	manifestRevision := 0
	usedTokens := 0
	var observedAt *time.Time
	if hasManifest {
		manifestRevision = 1
		usedTokens = in.InitialManifest.UsedTokens
		observedAt = &now
	}
	var view *domain.SessionView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := s.assertSessionEligibleForPools(ctx, tx, workspaceID, in.Agent, poolIDs); err != nil {
			return err
		}
		if hasManifest {
			ids := make([]string, 0, len(in.InitialManifest.Entries))
			for _, e := range in.InitialManifest.Entries {
				ids = append(ids, e.ArtifactID)
			}
			if err := s.assertArtifactsExist(ctx, tx, workspaceID, ids); err != nil {
				return err
			}
		}
		row := tx.QueryRow(ctx, `INSERT INTO sessions (
			id, workspace_id, agent, pool_ids, acl_subjects, context_window_tokens, reserved_output_tokens,
			telemetry_mode, frame, budget_limit_usd, budget_hard_limit, status,
			manifest_revision, manifest_source, manifest_used_tokens, manifest_observed_at,
			token_hash, created_at, updated_at, scheduler_policy, assignment_source
		) VALUES ($1,$2,$3::jsonb,$4::jsonb,$5::jsonb,$6,$7,$8,$9::jsonb,$10,$11,'active',$12,'snapshot',$13,$14,$15,$16,$16,$17,$18)
		RETURNING `+sessionCols,
			id, workspaceID, string(mustJSON(in.Agent)), string(mustJSON(poolIDs)), string(mustJSON(aclSubjects)),
			in.ContextWindowTokens, reserved, telemetry, frameRaw, limitUSD, hardLimit,
			manifestRevision, usedTokens, observedAt, hashToken(token), now, policy, assignmentSource)
		sess, err := scanSession(row)
		if err != nil {
			return err
		}
		if hasManifest {
			if err := s.replaceManifestEntries(ctx, tx, id, in.InitialManifest.Entries, 1); err != nil {
				return err
			}
		}
		view, err = s.sessionView(ctx, tx, sess)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"session": view, "session_token": token}, nil
}

func (s *Service) GetSession(ctx context.Context, auth *Auth, sessionID string) (*domain.SessionView, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return nil, err
	}
	row, err := getSession(ctx, s.DB, auth.WorkspaceID, sessionID, false)
	if err != nil {
		return nil, err
	}
	return s.sessionView(ctx, s.DB, row)
}

// UpdateSession patches session settings (admin only) with optimistic concurrency.
func (s *Service) UpdateSession(ctx context.Context, auth *Auth, sessionID string, in domain.SessionPatchInput, expectedRevision int) (*domain.SessionView, error) {
	if err := RequireAdmin(auth); err != nil {
		return nil, err
	}
	var view *domain.SessionView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		current, err := getSession(ctx, tx, auth.WorkspaceID, sessionID, true)
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return apperr.New("REVISION_MISMATCH", "Session revision mismatch", 412, map[string]any{"current_revision": current.Revision}, false)
		}
		poolIDs := current.PoolIDs
		if in.PoolIDs != nil {
			poolIDs = normalizeStringSlice(*in.PoolIDs)
			if len(poolIDs) == 0 {
				return apperr.Validation("pool_ids must contain at least one pool", nil)
			}
			if _, err := s.assertSessionEligibleForPools(ctx, tx, auth.WorkspaceID, current.Agent, poolIDs); err != nil {
				return err
			}
		}
		frame := current.Frame
		if len(in.Frame) > 0 {
			var cnt int
			if err := tx.QueryRow(ctx, "SELECT COUNT(*) FROM leases WHERE session_id=$1", sessionID).Scan(&cnt); err != nil {
				return err
			}
			if cnt > 0 {
				return apperr.Conflict("FRAME_LOCKED", "frame can only be changed before the first lease", nil)
			}
			if strings.TrimSpace(string(in.Frame)) == "null" {
				frame = nil
			} else {
				frame = append([]byte(nil), in.Frame...)
			}
		}
		acl := current.ACLSubjects
		if in.ACLSubjects != nil {
			acl = normalizeStringSlice(*in.ACLSubjects)
		}
		limit := current.BudgetLimitUSD
		hard := current.BudgetHardLimit
		if in.Budget != nil {
			limit = in.Budget.LimitUSD
			if in.Budget.HardLimit != nil {
				hard = *in.Budget.HardLimit
			}
			if limit != nil && *limit < 0 {
				return apperr.Validation("budget.limit_usd must be >= 0", nil)
			}
		}
		var frameParam any
		if frame != nil {
			frameParam = string(frame)
		}
		row := tx.QueryRow(ctx, `UPDATE sessions SET
			pool_ids=$3::jsonb, acl_subjects=$4::jsonb, frame=$5::jsonb, budget_limit_usd=$6,
			budget_hard_limit=$7, revision=revision+1, updated_at=now()
			WHERE workspace_id=$1 AND id=$2 RETURNING `+sessionCols,
			auth.WorkspaceID, sessionID, string(mustJSON(poolIDs)), string(mustJSON(acl)), frameParam, limit, hard)
		updated, err := scanSession(row)
		if err != nil {
			return err
		}
		view, err = s.sessionView(ctx, tx, updated)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// CloseSession closes a session. If active leases exist, revocation must be
// explicitly requested; revocation releases tasks for other sessions.
func (s *Service) CloseSession(ctx context.Context, auth *Auth, sessionID string, in domain.SessionCloseInput) (*domain.SessionView, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return nil, err
	}
	var view *domain.SessionView
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		current, err := getSession(ctx, tx, auth.WorkspaceID, sessionID, true)
		if err != nil {
			return err
		}
		if current.Status == "closed" {
			view, err = s.sessionView(ctx, tx, current)
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+leaseCols+" FROM leases WHERE workspace_id=$1 AND session_id=$2 AND status='active' FOR UPDATE", auth.WorkspaceID, sessionID)
		if err != nil {
			return err
		}
		var active []*domain.LeaseRow
		for rows.Next() {
			l, err := scanLease(rows)
			if err != nil {
				rows.Close()
				return err
			}
			active = append(active, l)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		revoke := in.RevokeLeases != nil && *in.RevokeLeases
		if len(active) > 0 && !revoke {
			ids := make([]string, 0, len(active))
			for _, l := range active {
				ids = append(ids, l.ID)
			}
			return apperr.Conflict("SESSION_LEASE_ACTIVE", "Session has active leases; finish them or close with revoke_leases=true", map[string]any{"active_lease_ids": ids})
		}
		now := s.now()
		for _, l := range active {
			task, err := getTask(ctx, tx, auth.WorkspaceID, l.TaskID, true)
			if err != nil {
				return err
			}
			pool, err := getPool(ctx, tx, auth.WorkspaceID, task.PoolID, false)
			if err != nil {
				return err
			}
			if err := s.revokeActiveLeaseInTx(ctx, tx, l, task, pool, now, "session_closed"); err != nil {
				return err
			}
		}
		row := tx.QueryRow(ctx, `UPDATE sessions SET status='closed', closed_at=$3, updated_at=$3, revision=revision+1
			WHERE workspace_id=$1 AND id=$2 RETURNING `+sessionCols, auth.WorkspaceID, sessionID, now)
		updated, err := scanSession(row)
		if err != nil {
			return err
		}
		view, err = s.sessionView(ctx, tx, updated)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.Notifier.Notify()
	return view, nil
}

func (s *Service) GetManifest(ctx context.Context, auth *Auth, sessionID string) (*domain.ManifestView, error) {
	if err := AssertTelemetryAccess(auth, sessionID); err != nil {
		return nil, err
	}
	session, err := getSession(ctx, s.DB, auth.WorkspaceID, sessionID, false)
	if err != nil {
		return nil, err
	}
	entries, err := loadManifestEntries(ctx, s.DB, sessionID)
	if err != nil {
		return nil, err
	}
	v := domain.ManifestView{
		SessionID: session.ID, Revision: session.ManifestRevision, Source: session.ManifestSource,
		UsedTokens: session.ManifestUsedTokens, ObservedAt: session.ManifestObservedAt,
		Entries: make([]domain.ManifestEntryView, 0, len(entries)),
	}
	for _, e := range entries {
		v.Entries = append(v.Entries, e.View())
	}
	return &v, nil
}

// PutManifest replaces the session manifest if base_revision matches.
// Session tokens may not claim trusted gateway/hooks/sdk sources.
func (s *Service) PutManifest(ctx context.Context, auth *Auth, sessionID string, in domain.ManifestPutInput) (map[string]any, error) {
	if err := AssertTelemetryAccess(auth, sessionID); err != nil {
		return nil, err
	}
	source := "snapshot"
	if in.Source != nil && *in.Source != "" {
		source = *in.Source
	}
	switch source {
	case "gateway", "hooks", "sdk", "snapshot", "tools", "self_report":
	default:
		return nil, apperr.Validation("invalid manifest source: "+source, nil)
	}
	if auth.Type == "session" && (source == "gateway" || source == "hooks" || source == "sdk") {
		return nil, apperr.Forbidden("Session tokens cannot claim a gateway/hooks/sdk manifest source")
	}
	var revision int
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		session, err := getSession(ctx, tx, auth.WorkspaceID, sessionID, true)
		if err != nil {
			return err
		}
		if session.Status == "closed" {
			return apperr.Conflict("SESSION_CLOSED", "Session is closed", nil)
		}
		if in.BaseRevision != session.ManifestRevision {
			return apperr.Conflict("MANIFEST_REVISION_CONFLICT", "base_revision does not match the current manifest revision", map[string]any{"current_revision": session.ManifestRevision})
		}
		ids := make([]string, 0, len(in.Entries))
		for _, e := range in.Entries {
			ids = append(ids, e.ArtifactID)
		}
		if err := s.assertArtifactsExist(ctx, tx, auth.WorkspaceID, ids); err != nil {
			return err
		}
		factor := 1.0
		if source == "self_report" {
			factor = 0.5
		}
		if err := s.replaceManifestEntries(ctx, tx, sessionID, in.Entries, factor); err != nil {
			return err
		}
		now := s.now()
		observedAt := now
		if in.ObservedAt != nil && *in.ObservedAt != "" {
			t, err := parseDateString(*in.ObservedAt)
			if err != nil {
				return err
			}
			observedAt = t
		}
		return tx.QueryRow(ctx, `UPDATE sessions SET
			manifest_revision = manifest_revision + 1,
			manifest_source = $3,
			manifest_used_tokens = $4,
			manifest_observed_at = $5,
			updated_at = $6
			WHERE workspace_id=$1 AND id=$2 RETURNING manifest_revision`,
			auth.WorkspaceID, sessionID, source, in.UsedTokens, observedAt, now).Scan(&revision)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"manifest_revision": revision}, nil
}

// ApplyContextEvents applies telemetry/context events to a session manifest
// and usage ledger. Every batch advances manifest_revision.
func (s *Service) ApplyContextEvents(ctx context.Context, auth *Auth, sessionID string, in domain.ContextEventsInput, sourceOverride string) (map[string]any, error) {
	if err := AssertTelemetryAccess(auth, sessionID); err != nil {
		return nil, err
	}
	var out map[string]any
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		session, err := getSession(ctx, tx, auth.WorkspaceID, sessionID, true)
		if err != nil {
			return err
		}
		if session.Status == "closed" {
			return apperr.Conflict("SESSION_CLOSED", "Session is closed", nil)
		}
		now := s.now()
		manifestChanged := false
		resetUsed := false
		usageCost := 0.0
		for _, event := range in.Events {
			switch event.Type {
			case "artifacts_seen":
				for _, item := range event.Artifacts {
					a, err := getArtifact(ctx, tx, auth.WorkspaceID, item.ArtifactID, false)
					if err != nil {
						if ae, ok := apperr.As(err); ok && ae.Status == 404 {
							return apperr.Validation("Unknown artifact id in event", map[string]any{"artifact_id": item.ArtifactID})
						}
						return err
					}
					cacheState := "unknown"
					if item.CacheState != nil && *item.CacheState != "" {
						cacheState = *item.CacheState
					}
					confidence := 0.0
					if item.CacheState != nil {
						if auth.IsTrustedTelemetry() {
							confidence = 0.6
						} else {
							confidence = 0.4
						}
					}
					position := "unknown"
					if item.Position != nil && *item.Position != "" {
						position = *item.Position
					}
					tokens := a.SizeTokens
					if item.Tokens != nil {
						tokens = *item.Tokens
					}
					if _, err := tx.Exec(ctx, `INSERT INTO session_manifest_entries
						(session_id, artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_read_at)
						VALUES ($1,$2,$3,'in_context',$4,$5,$6,$7,$8)
						ON CONFLICT (session_id, artifact_id) DO UPDATE SET
							version = EXCLUDED.version, state = 'in_context', position = EXCLUDED.position,
							tokens = EXCLUDED.tokens, cache_state = EXCLUDED.cache_state,
							cache_confidence = EXCLUDED.cache_confidence, last_read_at = EXCLUDED.last_read_at`,
						sessionID, item.ArtifactID, item.Version, position, tokens, cacheState, confidence, now); err != nil {
						return err
					}
				}
				manifestChanged = true
			case "artifact_evicted":
				if _, err := tx.Exec(ctx, `UPDATE session_manifest_entries SET state='seen', cache_state='cold', cache_confidence=0
					WHERE session_id=$1 AND artifact_id = ANY($2::text[])`, sessionID, normalizeStringSlice(event.ArtifactIDs)); err != nil {
					return err
				}
				manifestChanged = true
			case "compaction":
				if event.RetainedArtifactIDs == nil {
					if _, err := tx.Exec(ctx, "UPDATE session_manifest_entries SET state='unknown', cache_state='cold', cache_confidence=0 WHERE session_id=$1", sessionID); err != nil {
						return err
					}
				} else {
					if _, err := tx.Exec(ctx, `UPDATE session_manifest_entries SET state='unknown', cache_state='cold', cache_confidence=0
						WHERE session_id=$1 AND NOT (artifact_id = ANY($2::text[]))`, sessionID, normalizeStringSlice(*event.RetainedArtifactIDs)); err != nil {
						return err
					}
				}
				manifestChanged = true
			case "artifact_written":
				// Internal event emitted by the hooks adapter after an edit/write
				// tool call: cached context for the written artifact is no longer
				// trustworthy, so its manifest entry becomes unknown/cold.
				for _, item := range event.Artifacts {
					tag, err := tx.Exec(ctx, `UPDATE session_manifest_entries
						SET state='unknown', cache_state='cold', cache_confidence=0
						WHERE session_id=$1 AND artifact_id=$2`, sessionID, item.ArtifactID)
					if err != nil {
						return err
					}
					if tag.RowsAffected() > 0 {
						manifestChanged = true
					}
				}
			case "reset":
				if _, err := tx.Exec(ctx, "UPDATE session_manifest_entries SET state='unknown', cache_state='cold', cache_confidence=0 WHERE session_id=$1", sessionID); err != nil {
					return err
				}
				resetUsed = true
				manifestChanged = true
			case "usage":
				if event.Usage == nil {
					return apperr.Validation("usage event requires usage", nil)
				}
				var leaseID, taskID *string
				if event.LeaseID != nil && *event.LeaseID != "" {
					lease, err := getLease(ctx, tx, auth.WorkspaceID, *event.LeaseID, false)
					if err != nil {
						if ae, ok := apperr.As(err); ok && ae.Status == 404 {
							return apperr.Validation("Unknown lease_id in usage event", map[string]any{"lease_id": *event.LeaseID})
						}
						return err
					}
					if lease.SessionID != sessionID {
						return apperr.Validation("lease_id belongs to another session", map[string]any{"lease_id": *event.LeaseID})
					}
					leaseID = &lease.ID
					taskID = &lease.TaskID
				}
				source := sourceOverride
				if source == "" {
					if auth.IsTrustedTelemetry() {
						source = "hooks"
					} else {
						source = "context_events"
					}
				}
				cost, err := s.insertUsageRecord(ctx, tx, auth.WorkspaceID, session, leaseID, taskID, *event.Usage, source)
				if err != nil {
					return err
				}
				usageCost += cost
			default:
				return apperr.Validation("unsupported event type: "+event.Type, nil)
			}
		}
		newSource := sourceOverride
		if newSource == "" {
			if auth.IsTrustedTelemetry() {
				newSource = "hooks"
			} else {
				newSource = "self_report"
			}
		}
		var revision int
		if err := tx.QueryRow(ctx, `UPDATE sessions SET
			manifest_revision = manifest_revision + 1,
			manifest_source = CASE WHEN $3 THEN $4 ELSE manifest_source END,
			manifest_used_tokens = CASE WHEN $5 THEN 0 ELSE manifest_used_tokens END,
			manifest_observed_at = $6,
			updated_at = $6
			WHERE workspace_id=$1 AND id=$2 RETURNING manifest_revision`,
			auth.WorkspaceID, sessionID, manifestChanged, newSource, resetUsed, now).Scan(&revision); err != nil {
			return err
		}
		spent, err := getSessionSpent(ctx, tx, auth.WorkspaceID, sessionID)
		if err != nil {
			return err
		}
		out = map[string]any{
			"accepted":           len(in.Events),
			"manifest_revision":  revision,
			"estimated_cost_usd": domain.RoundUSD(usageCost),
			"budget_spent_usd":   spent,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) manifestVersionForReport(ctx context.Context, q DBTX, workspaceID, artifactID, version string) (string, int, error) {
	var currentVersion string
	var tokens int
	err := q.QueryRow(ctx, "SELECT current_version, size_tokens FROM artifacts WHERE workspace_id=$1 AND id=$2", workspaceID, artifactID).Scan(&currentVersion, &tokens)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, apperr.Validation("Unknown artifact id in report", map[string]any{"artifact_id": artifactID})
	}
	if err != nil {
		return "", 0, err
	}
	if version != "" {
		return version, tokens, nil
	}
	return currentVersion, tokens, nil
}

// ReportUsage implements the MCP report_usage tool for a session token.
func (s *Service) ReportUsageForSession(ctx context.Context, auth *Auth, in domain.ReportUsageInput) (map[string]any, error) {
	if err := RequireSession(auth); err != nil {
		return nil, err
	}
	session, err := getSession(ctx, s.DB, auth.WorkspaceID, auth.SessionID, false)
	if err != nil {
		return nil, err
	}
	var events []domain.ContextEventInput
	if len(in.ArtifactsRead) > 0 {
		arts := make([]domain.ArtifactSeenInput, 0, len(in.ArtifactsRead))
		for _, item := range in.ArtifactsRead {
			version, sizeTokens, err := s.manifestVersionForReport(ctx, s.DB, auth.WorkspaceID, item.ArtifactID, item.Version)
			if err != nil {
				return nil, err
			}
			tok := sizeTokens
			if item.Tokens != nil {
				tok = *item.Tokens
			}
			arts = append(arts, domain.ArtifactSeenInput{ArtifactID: item.ArtifactID, Version: version, Tokens: &tok})
		}
		events = append(events, domain.ContextEventInput{Type: "artifacts_seen", Artifacts: arts})
	}
	if in.Compaction != nil {
		events = append(events, domain.ContextEventInput{Type: "compaction", RetainedArtifactIDs: in.Compaction.RetainedArtifactIDs})
	}
	if in.ContextReset != nil && *in.ContextReset {
		events = append(events, domain.ContextEventInput{Type: "reset"})
	}
	if in.Usage != nil {
		events = append(events, domain.ContextEventInput{Type: "usage", LeaseID: in.LeaseID, Usage: in.Usage})
	}
	if len(events) == 0 {
		return nil, apperr.Validation("At least one of usage, artifacts_read, compaction, or context_reset is required", nil)
	}
	sourceOverride := "self_report"
	if session.TelemetryMode == "tools" {
		sourceOverride = "tools"
	}
	result, err := s.ApplyContextEvents(ctx, auth, auth.SessionID, domain.ContextEventsInput{Events: events}, sourceOverride)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"accepted":           true,
		"manifest_revision":  result["manifest_revision"],
		"estimated_cost_usd": result["estimated_cost_usd"],
		"budget_spent_usd":   result["budget_spent_usd"],
	}, nil
}
