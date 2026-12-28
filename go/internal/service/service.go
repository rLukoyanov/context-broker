package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
	"github.com/context-broker/context-broker/internal/domain"
	"github.com/context-broker/context-broker/internal/notify"
)

type Service struct {
	DB       *pgxpool.Pool
	Cfg      config.Config
	Notifier *notify.Notifier

	// Idempotency advisory locks are held on connections from a dedicated
	// pool, never from DB. Holding DB connections while fn() needs a DB
	// connection caused pool-exhaustion deadlocks under concurrent requests.
	lockOnce sync.Once
	lockPool *pgxpool.Pool
	lockErr  error
}

const idempotencyLockPoolMaxConns = 32

// idempotencyPool lazily creates the dedicated connection pool used to hold
// session-level advisory locks for idempotent runtime operations.
func (s *Service) idempotencyPool() (*pgxpool.Pool, error) {
	s.lockOnce.Do(func() {
		if strings.TrimSpace(s.Cfg.DatabaseURL) == "" {
			s.lockErr = fmt.Errorf("database url is required for the idempotency lock pool")
			return
		}
		cfg, err := pgxpool.ParseConfig(s.Cfg.DatabaseURL)
		if err != nil {
			s.lockErr = fmt.Errorf("parse database url: %w", err)
			return
		}
		cfg.MaxConns = idempotencyLockPoolMaxConns
		pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			s.lockErr = err
			return
		}
		s.lockPool = pool
	})
	return s.lockPool, s.lockErr
}

// Close releases auxiliary resources owned by the service (the idempotency
// lock pool). The main DB pool is owned by the caller and must be closed
// separately.
func (s *Service) Close() {
	if s.lockPool != nil {
		s.lockPool.Close()
	}
}

func New(db *pgxpool.Pool, cfg config.Config, n *notify.Notifier) *Service {
	if n == nil {
		n = notify.New()
	}
	return &Service{DB: db, Cfg: cfg, Notifier: n}
}

func newID(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("random: %v", err))
	}
	return prefix + "_" + hex.EncodeToString(b)
}

func newSessionToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("random: %v", err))
	}
	return "cb_sess_" + base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Service) now() time.Time { return time.Now().UTC() }

func (s *Service) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return db.WithTx(ctx, s.DB, fn)
}

func (s *Service) FindSessionByToken(ctx context.Context, token string) (*domain.SessionRow, error) {
	hash := hashToken(token)
	row := s.DB.QueryRow(ctx, "SELECT "+sessionCols+" FROM sessions WHERE token_hash=$1", hash)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New("UNAUTHENTICATED", "Invalid bearer token", 401, nil, false)
	}
	if err != nil {
		return nil, err
	}
	return sess, nil
}

func normalizeNeed(need domain.ContextNeed) (domain.ContextNeed, error) {
	if need.ArtifactID == "" && need.Ref == "" {
		return need, apperr.Validation("artifact_id or ref is required", nil)
	}
	if need.Necessity == "" {
		need.Necessity = "must"
	}
	switch need.Necessity {
	case "must", "should", "may":
	default:
		return need, apperr.Validation("invalid necessity: "+need.Necessity, nil)
	}
	if need.Operation == "" {
		need.Operation = "read"
	}
	switch need.Operation {
	case "read", "edit", "create", "delete", "test":
	default:
		return need, apperr.Validation("invalid operation: "+need.Operation, nil)
	}
	if need.Weight < 0 || need.Weight > 10 {
		return need, apperr.Validation("weight must be between 0 and 10", nil)
	}
	if need.Confidence < 0 || need.Confidence > 1 {
		return need, apperr.Validation("confidence must be between 0 and 1", nil)
	}
	return need, nil
}

func normalizeNeeds(needs []domain.ContextNeed) ([]domain.ContextNeed, error) {
	out := make([]domain.ContextNeed, 0, len(needs))
	for _, n := range needs {
		nn, err := normalizeNeed(n)
		if err != nil {
			return nil, err
		}
		out = append(out, nn)
	}
	return out, nil
}

func validateVerificationPolicy(v domain.VerificationPolicy) (domain.VerificationPolicy, error) {
	if v.Mode == "" {
		v.Mode = "evidence"
	}
	switch v.Mode {
	case "evidence", "external", "manual":
	default:
		return v, apperr.Validation("invalid verification mode: "+v.Mode, nil)
	}
	if v.RequiredEvidence == nil {
		v.RequiredEvidence = []string{}
	}
	v.RequiredEvidence = normalizeStringSlice(v.RequiredEvidence)
	if v.Mode == "evidence" && len(v.RequiredEvidence) == 0 {
		return v, apperr.Validation("required_evidence must contain at least one item when mode=evidence", map[string]any{"path": "required_evidence"})
	}
	return v, nil
}

func parseDatePtr(value *string) (*time.Time, error) {
	if value == nil || *value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *value)
	if err != nil {
		return nil, apperr.Validation("deadline_at must be a valid ISO 8601 timestamp", nil)
	}
	utc := t.UTC()
	return &utc, nil
}

func parseDateString(value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, apperr.Validation("invalid timestamp", nil)
	}
	return t.UTC(), nil
}

func parseIntPtr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func parseFloatPtr(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

func validateRanges(min, max int, name string, value int) error {
	if value < min || value > max {
		return apperr.Validation(fmt.Sprintf("%s must be between %d and %d", name, min, max), nil)
	}
	return nil
}

func trimLower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
