import { config } from "../config.js";
import { notifier } from "../notifier.js";
import { withTransaction, type Queryable } from "../db.js";
import { notFound } from "../errors.js";
import { roundUsd, toNumber } from "../utils.js";
import type { UsageInput } from "../schemas.js";
import { scopeCoversRef } from "../domain/locks.js";
import {
  usageCostUsd,
  type LeaseRow,
  type PoolRow,
  type SessionRow,
  type TaskRow,
} from "../domain/model.js";

export async function loadLeaseRow(db: Queryable, workspaceId: string, leaseId: string, forUpdate = false): Promise<LeaseRow> {
  const result = await db.query<LeaseRow>(
    `SELECT * FROM leases WHERE workspace_id = $1 AND id = $2${forUpdate ? " FOR UPDATE" : ""}`,
    [workspaceId, leaseId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Lease not found", { lease_id: leaseId });
  return row;
}

export async function loadTaskRow(db: Queryable, workspaceId: string, taskId: string, forUpdate = false): Promise<TaskRow> {
  const result = await db.query<TaskRow>(
    `SELECT * FROM tasks WHERE workspace_id = $1 AND id = $2${forUpdate ? " FOR UPDATE" : ""}`,
    [workspaceId, taskId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Task not found", { task_id: taskId });
  return row;
}

export async function loadPoolRow(db: Queryable, workspaceId: string, poolId: string, forUpdate = false): Promise<PoolRow> {
  const result = await db.query<PoolRow>(
    `SELECT * FROM pools WHERE workspace_id = $1 AND id = $2${forUpdate ? " FOR UPDATE" : ""}`,
    [workspaceId, poolId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Pool not found", { pool_id: poolId });
  return row;
}

export async function loadSessionRow(db: Queryable, workspaceId: string, sessionId: string, forUpdate = false): Promise<SessionRow> {
  const result = await db.query<SessionRow>(
    `SELECT * FROM sessions WHERE workspace_id = $1 AND id = $2${forUpdate ? " FOR UPDATE" : ""}`,
    [workspaceId, sessionId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Session not found", { session_id: sessionId });
  return row;
}

export async function getSessionSpent(db: Queryable, workspaceId: string, sessionId: string): Promise<number> {
  const result = await db.query<{ spent: string | null }>(
    "SELECT COALESCE(SUM(cost_usd), 0) AS spent FROM usage_records WHERE workspace_id = $1 AND session_id = $2",
    [workspaceId, sessionId]
  );
  return roundUsd(toNumber(result.rows[0]?.spent, 0));
}

export async function activeLeaseIdsForSession(db: Queryable, workspaceId: string, sessionId: string): Promise<string[]> {
  const result = await db.query<{ id: string }>(
    "SELECT id FROM leases WHERE workspace_id = $1 AND session_id = $2 AND status = 'active' ORDER BY acquired_at, id",
    [workspaceId, sessionId]
  );
  return result.rows.map((r) => r.id);
}

export async function insertUsageRecord(
  db: Queryable,
  args: {
    workspaceId: string;
    session: SessionRow;
    leaseId?: string | null;
    taskId?: string | null;
    usage: UsageInput;
    source: string;
  }
): Promise<number> {
  const { workspaceId, session, leaseId, taskId, usage, source } = args;
  const cost = usageCostUsd(usage, config.pricing);
  await db.query(
    `INSERT INTO usage_records
       (workspace_id, session_id, lease_id, task_id, provider, model,
        uncached_input_tokens, cache_read_input_tokens, cache_write_input_tokens, output_tokens,
        cost_usd, source)
     VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
    [
      workspaceId,
      session.id,
      leaseId ?? null,
      taskId ?? null,
      usage.provider ?? session.agent.provider,
      usage.model ?? session.agent.model,
      usage.uncached_input_tokens ?? 0,
      usage.cache_read_input_tokens ?? 0,
      usage.cache_write_input_tokens ?? 0,
      usage.output_tokens ?? 0,
      cost,
      source,
    ]
  );
  return cost;
}

export async function freeLeaseLocks(db: Queryable, leaseId: string): Promise<void> {
  await db.query("DELETE FROM resource_locks WHERE lease_id = $1", [leaseId]);
}

/**
 * Marks manifest entries for artifacts touched by the lease as unknown/cold.
 * The agent may have changed files in write_scope or reported artifacts_touched.
 */
export async function invalidateManifestForLease(
  db: Queryable,
  args: {
    lease: LeaseRow;
    task: Pick<TaskRow, "write_scope">;
    extraArtifactIds?: string[];
    extraRefs?: string[];
  }
): Promise<boolean> {
  const { lease, task, extraArtifactIds = [], extraRefs = [] } = args;
  const scope = task.write_scope ?? [];
  const extraIds = new Set(extraArtifactIds);
  const extraRefsSet = new Set(extraRefs);
  if (scope.length === 0 && extraIds.size === 0 && extraRefsSet.size === 0) return false;

  const entries = await db.query<{ artifact_id: string; ref: string }>(
    `SELECT e.artifact_id, a.ref
       FROM session_manifest_entries e
       JOIN artifacts a ON a.id = e.artifact_id
      WHERE e.session_id = $1`,
    [lease.session_id]
  );
  const invalidated = entries.rows
    .filter((entry) => extraIds.has(entry.artifact_id) || extraRefsSet.has(entry.ref) || scope.some((s) => scopeCoversRef(s, entry.ref)))
    .map((entry) => entry.artifact_id);
  if (invalidated.length === 0) return false;

  await db.query(
    `UPDATE session_manifest_entries
        SET state = 'unknown', cache_state = 'cold', cache_confidence = 0
      WHERE session_id = $1 AND artifact_id = ANY($2::text[])`,
    [lease.session_id, invalidated]
  );
  await db.query(
    `UPDATE sessions
        SET manifest_revision = manifest_revision + 1,
            manifest_observed_at = now(),
            updated_at = now()
      WHERE workspace_id = $1 AND id = $2`,
    [lease.workspace_id, lease.session_id]
  );
  return true;
}

export async function unblockDependents(db: Queryable, workspaceId: string, doneTaskId: string): Promise<void> {
  await db.query(
    `UPDATE tasks t
        SET status = 'ready', updated_at = now(), revision = t.revision + 1
      WHERE t.workspace_id = $1
        AND t.status = 'blocked'
        AND EXISTS (
          SELECT 1 FROM task_dependencies d
           WHERE d.task_id = t.id AND d.depends_on_task_id = $2
        )
        AND NOT EXISTS (
          SELECT 1 FROM task_dependencies d
          JOIN tasks dt ON dt.id = d.depends_on_task_id
          WHERE d.task_id = t.id AND dt.status <> 'done'
        )`,
    [workspaceId, doneTaskId]
  );
}

export async function closeExpiredLeaseInTx(
  db: Queryable,
  lease: LeaseRow,
  task: TaskRow,
  now: Date
): Promise<{ failures: number; taskStatus: "ready" | "failed" }> {
  await db.query(
    `UPDATE leases SET status = 'expired', close_reason = 'lease_expired', closed_at = $3
      WHERE id = $1 AND workspace_id = $2`,
    [lease.id, lease.workspace_id, now]
  );
  await freeLeaseLocks(db, lease.id);
  await invalidateManifestForLease(db, { lease, task });
  const failures = task.failures + 1;
  const taskStatus: "ready" | "failed" = failures >= task.max_failures ? "failed" : "ready";
  await db.query(
    `UPDATE tasks SET
       status = $3,
       failures = $4,
       avoid_session_id = NULL,
       failed_at = CASE WHEN $3 = 'failed' THEN $5::timestamptz ELSE failed_at END,
       updated_at = $5,
       revision = revision + 1
     WHERE id = $1 AND workspace_id = $2`,
    [task.id, lease.workspace_id, taskStatus, failures, now]
  );
  return { failures, taskStatus };
}

/** Expires one specific lease if it is still active and due. Returns true if it expired now. */
export async function expireLeaseIfDue(workspaceId: string, leaseId: string): Promise<boolean> {
  let expired = false;
  await withTransaction(async (client) => {
    const lease = await loadLeaseRow(client, workspaceId, leaseId, true).catch(() => null);
    if (!lease) return;
    const now = new Date();
    if (lease.status !== "active" || new Date(lease.expires_at).getTime() > now.getTime()) return;
    const task = await loadTaskRow(client, lease.workspace_id, lease.task_id, true);
    await closeExpiredLeaseInTx(client, lease, task, now);
    expired = true;
  });
  if (expired) notifier.notify();
  return expired;
}

/** Background sweep: expires all active leases past expires_at. */
export async function expireDueLeases(): Promise<number> {
  let total = 0;
  for (let batch = 0; batch < 20; batch += 1) {
    const processed = await withTransaction(async (client) => {
      const due = await client.query<{ id: string; workspace_id: string }>(
        `SELECT id, workspace_id FROM leases
          WHERE status = 'active' AND expires_at <= now()
          ORDER BY expires_at
          LIMIT 50
          FOR UPDATE SKIP LOCKED`
      );
      let count = 0;
      for (const { id, workspace_id: workspaceId } of due.rows) {
        const lease = await loadLeaseRow(client, workspaceId, id, true);
        if (lease.status !== "active" || new Date(lease.expires_at).getTime() > Date.now()) continue;
        const task = await loadTaskRow(client, lease.workspace_id, lease.task_id, true);
        await closeExpiredLeaseInTx(client, lease, task, new Date());
        count += 1;
      }
      return count;
    });
    total += processed;
    if (processed < 50) break;
  }
  if (total > 0) notifier.notify();
  return total;
}

/** Revokes an active lease when its session closes. Submitted leases are left for verification. */
export async function revokeActiveLeaseInTx(
  db: Queryable,
  lease: LeaseRow,
  task: TaskRow,
  pool: PoolRow,
  now: Date,
  reason: string
): Promise<void> {
  await db.query(
    `UPDATE leases SET status = 'revoked', close_reason = $3, closed_at = $4
      WHERE id = $1 AND workspace_id = $2`,
    [lease.id, lease.workspace_id, reason, now]
  );
  await freeLeaseLocks(db, lease.id);
  await invalidateManifestForLease(db, { lease, task });
  const releases = task.releases + 1;
  const failed = releases > pool.max_releases_per_task;
  await db.query(
    `UPDATE tasks SET
       status = $3,
       releases = $4,
       avoid_session_id = NULL,
       failed_at = CASE WHEN $3 = 'failed' THEN $5::timestamptz ELSE failed_at END,
       updated_at = $5,
       revision = revision + 1
     WHERE id = $1 AND workspace_id = $2`,
    [task.id, lease.workspace_id, failed ? "failed" : "ready", releases, now]
  );
}


