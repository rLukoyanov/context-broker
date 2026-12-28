package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
)

const (
	idempotencyTTLSeconds  = 24 * 60 * 60
	nextTaskIdempotencyTTL = 5 * 60
)

type idemArgs struct {
	WorkspaceID string
	Scope       string
	Route       string
	Key         string
	RequestHash string
	TTLSeconds  int
}

// canonicalJSON serializes a value deterministically with sorted object keys.
func canonicalJSON(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case string:
		b, _ := json.Marshal(t)
		return string(b)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		b, _ := json.Marshal(t)
		return string(b)
	case json.Number:
		return t.String()
	case []any:
		parts := make([]string, len(t))
		for i, item := range t {
			parts[i] = canonicalJSON(item)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			kb, _ := json.Marshal(k)
			parts = append(parts, string(kb)+":"+canonicalJSON(t[k]))
		}
		return "{" + strings.Join(parts, ",") + "}"
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

// payloadHash hashes the canonical JSON of an arbitrary request payload.
func payloadHash(v any) string {
	b, _ := json.Marshal(v)
	var generic any
	_ = json.Unmarshal(b, &generic)
	sum := sha256.Sum256([]byte(canonicalJSON(generic)))
	return hex.EncodeToString(sum[:])
}

// RunIdempotent executes fn at most once per (workspace, scope, route, key)
// while the stored response is unexpired. A connection from the dedicated
// idempotency lock pool holds a session-level advisory lock keyed by the
// request so concurrent retries serialize around the first execution.
//
// The lock connection must not come from the main DB pool: fn() itself needs
// pool connections for its transactions, and with >= MaxConns concurrent
// idempotent requests every pooled connection could be held by a lock waiter
// while all lock holders wait for a transaction connection. The separate lock
// pool breaks that circular wait. Reusing a key with a different payload hash
// returns IDEMPOTENCY_CONFLICT.
func (s *Service) RunIdempotent(ctx context.Context, args idemArgs, fn func() (int, map[string]any, error)) (int, map[string]any, error) {
	if args.Key == "" {
		return fn()
	}
	lockPool, err := s.idempotencyPool()
	if err != nil {
		return 0, nil, err
	}
	lockConn, err := lockPool.Acquire(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer lockConn.Release()
	lockName := fmt.Sprintf("%s:%s:%s:%s", args.WorkspaceID, args.Scope, args.Route, args.Key)
	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1), hashtext($2))", "context-broker-idem", lockName); err != nil {
		return 0, nil, err
	}
	defer func() {
		unlockCtx := context.Background()
		_, _ = lockConn.Exec(unlockCtx, "SELECT pg_advisory_unlock(hashtext($1), hashtext($2))", "context-broker-idem", lockName)
	}()

	var existingHash string
	var existingStatus int
	var existingBody []byte
	err = lockConn.QueryRow(ctx, `SELECT request_hash, status_code, response_body
		FROM idempotency_keys
		WHERE workspace_id=$1 AND scope=$2 AND route=$3 AND idem_key=$4 AND expires_at > now()`,
		args.WorkspaceID, args.Scope, args.Route, args.Key).Scan(&existingHash, &existingStatus, &existingBody)
	if err == nil {
		if existingHash != args.RequestHash {
			return 0, nil, apperr.Conflict("IDEMPOTENCY_CONFLICT", "This idempotency key was already used with a different request", map[string]any{
				"scope": args.Scope, "route": args.Route, "key": args.Key,
			})
		}
		var body map[string]any
		if err := json.Unmarshal(existingBody, &body); err != nil {
			return 0, nil, err
		}
		return existingStatus, body, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, err
	}

	status, body, err := fn()
	if err != nil {
		return 0, nil, err
	}
	if status < 500 {
		bodyJSON, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		if _, err := lockConn.Exec(ctx, `INSERT INTO idempotency_keys
			(workspace_id, scope, route, idem_key, request_hash, status_code, response_body, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb, now() + ($8 * interval '1 second'))
			ON CONFLICT (workspace_id, scope, route, idem_key)
			DO UPDATE SET request_hash=EXCLUDED.request_hash,
			              status_code=EXCLUDED.status_code,
			              response_body=EXCLUDED.response_body,
			              expires_at=EXCLUDED.expires_at,
			              created_at=now()`,
			args.WorkspaceID, args.Scope, args.Route, args.Key, args.RequestHash, status, string(bodyJSON), args.TTLSeconds); err != nil {
			return 0, nil, err
		}
	}
	return status, body, nil
}
