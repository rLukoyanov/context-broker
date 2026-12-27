import { pool } from "./db.js";
import { AppError, conflict } from "./errors.js";
import { canonicalJson, sha256Hex } from "./utils.js";

export async function runIdempotent<T>(args: {
  workspaceId: string;
  scope: string;
  route: string;
  key: string | null | undefined;
  requestHash: string;
  ttlSeconds: number;
  fn: () => Promise<{ status: number; body: T }>;
}): Promise<{ status: number; body: T }> {
  const { workspaceId, scope, route, key, requestHash, ttlSeconds, fn } = args;
  if (!key) return fn();

  const lockClient = await pool.connect();
  const lockName = `${workspaceId}:${scope}:${route}:${key}`;
  try {
    await lockClient.query("SELECT pg_advisory_lock(hashtext($1), hashtext($2))", ["context-broker-idem", lockName]);

    const existing = await lockClient.query<{
      request_hash: string;
      status_code: number;
      response_body: unknown;
    }>(
      `SELECT request_hash, status_code, response_body
         FROM idempotency_keys
        WHERE workspace_id = $1 AND scope = $2 AND route = $3 AND idem_key = $4 AND expires_at > now()`,
      [workspaceId, scope, route, key]
    );
    const row = existing.rows[0];
    if (row) {
      if (row.request_hash !== requestHash) {
        throw conflict("IDEMPOTENCY_CONFLICT", "This idempotency key was already used with a different request", {
          scope,
          route,
          key,
        });
      }
      return { status: row.status_code, body: row.response_body as T };
    }

    const result = await fn();
    if (result.status < 500) {
      await lockClient.query(
        `INSERT INTO idempotency_keys
           (workspace_id, scope, route, idem_key, request_hash, status_code, response_body, expires_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, now() + ($8 * interval '1 second'))
         ON CONFLICT (workspace_id, scope, route, idem_key)
         DO UPDATE SET request_hash = EXCLUDED.request_hash,
                       status_code = EXCLUDED.status_code,
                       response_body = EXCLUDED.response_body,
                       expires_at = EXCLUDED.expires_at,
                       created_at = now()`,
        [workspaceId, scope, route, key, requestHash, result.status, JSON.stringify(result.body), ttlSeconds]
      );
    }
    return result;
  } finally {
    try {
      await lockClient.query("SELECT pg_advisory_unlock(hashtext($1), hashtext($2))", ["context-broker-idem", lockName]);
    } catch {
      // Best effort; releasing the connection also releases session-level advisory locks.
    }
    lockClient.release();
  }
}

export function payloadHash(value: unknown): string {
  return sha256Hex(canonicalJson(value));
}

export const IDEMPOTENCY_TTL_SECONDS = 24 * 60 * 60;
export const NEXT_TASK_IDEMPOTENCY_TTL_SECONDS = 5 * 60;

export function assertIdempotencyKeySource(key: string | undefined): void {
  if (key && key.length > 200) {
    throw new AppError("INVALID_REQUEST", "Idempotency key is too long (max 200 characters)", 400);
  }
}
