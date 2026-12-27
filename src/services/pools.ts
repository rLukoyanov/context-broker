import { pool, withTransaction, type Queryable } from "../db.js";
import { notFound, unprocessable, validationError, AppError } from "../errors.js";
import { decodeCursor, encodeCursor, newId, toNumber } from "../utils.js";
import type { PoolCreateInput, PoolPatchInput } from "../schemas.js";
import { serializePool, type PoolRow } from "../domain/model.js";

const DEFAULT_VERIFICATION = { mode: "evidence" as const, required_evidence: ["tests"] };
const DEFAULT_SLA = { target_wait_seconds: 600, aging_boost_per_minute: 0.05 };

export async function getPoolRow(db: Queryable, workspaceId: string, poolId: string, forUpdate = false): Promise<PoolRow> {
  const result = await db.query<PoolRow>(
    `SELECT * FROM pools WHERE workspace_id = $1 AND id = $2${forUpdate ? " FOR UPDATE" : ""}`,
    [workspaceId, poolId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Pool not found", { pool_id: poolId });
  return row;
}

export async function createPool(workspaceId: string, input: PoolCreateInput) {
  const id = newId("pool");
  const defaultVerification = input.default_verification ?? DEFAULT_VERIFICATION;
  const budget = {
    currency: input.budget?.currency ?? "USD",
    monthly_limit_usd: input.budget?.monthly_limit_usd ?? null,
  };
  const sla = {
    target_wait_seconds: input.sla?.target_wait_seconds ?? DEFAULT_SLA.target_wait_seconds,
    aging_boost_per_minute: input.sla?.aging_boost_per_minute ?? DEFAULT_SLA.aging_boost_per_minute,
  };
  if (input.lease_max_seconds < input.lease_ttl_seconds) {
    throw validationError("lease_max_seconds must be greater than or equal to lease_ttl_seconds");
  }
  const result = await pool.query<PoolRow>(
    `INSERT INTO pools (
       id, workspace_id, name, description, enabled, allowed_capabilities, allowed_models,
       max_active_leases, per_session_max_leases, lease_ttl_seconds, lease_max_seconds,
       default_max_failures, max_releases_per_task, default_verification, budget, sla,
       fairness_group, quota_weight
     ) VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7::jsonb,$8,$9,$10,$11,$12,$13,$14::jsonb,$15::jsonb,$16::jsonb,$17,$18)
     RETURNING *`,
    [
      id,
      workspaceId,
      input.name,
      input.description,
      input.enabled,
      JSON.stringify(input.allowed_capabilities),
      JSON.stringify(input.allowed_models),
      input.max_active_leases,
      input.per_session_max_leases,
      input.lease_ttl_seconds,
      input.lease_max_seconds,
      input.default_max_failures,
      input.max_releases_per_task,
      JSON.stringify(defaultVerification),
      JSON.stringify(budget),
      JSON.stringify(sla),
      input.fairness_group ?? null,
      input.quota_weight,
    ]
  );
  return serializePool(result.rows[0]!);
}

export async function listPools(workspaceId: string, args: { limit: number; cursor?: string }) {
  const params: unknown[] = [workspaceId];
  let cursorClause = "";
  if (args.cursor) {
    let decoded: { createdAt: string; id: string };
    try {
      decoded = decodeCursor(args.cursor);
    } catch {
      throw new AppError("INVALID_REQUEST", "Invalid cursor", 400);
    }
    params.push(decoded.createdAt, decoded.id);
    cursorClause = ` AND (created_at, id) < ($2::timestamptz, $3)`;
  }
  params.push(args.limit + 1);
  const result = await pool.query<PoolRow>(
    `SELECT * FROM pools WHERE workspace_id = $1${cursorClause} ORDER BY created_at DESC, id DESC LIMIT $${params.length}`,
    params
  );
  const hasMore = result.rows.length > args.limit;
  const rows = result.rows.slice(0, args.limit);
  return {
    items: rows.map(serializePool),
    next_cursor: hasMore && rows.length ? encodeCursor(rows[rows.length - 1]!.created_at, rows[rows.length - 1]!.id) : null,
  };
}

export async function getPool(workspaceId: string, poolId: string) {
  return serializePool(await getPoolRow(pool, workspaceId, poolId));
}

export async function updatePool(workspaceId: string, poolId: string, patch: PoolPatchInput, expectedRevision: number) {
  return withTransaction(async (client) => {
    const current = await getPoolRow(client, workspaceId, poolId, true);
    if (current.revision !== expectedRevision) {
      throw new AppError("REVISION_MISMATCH", `Pool revision is ${current.revision}, got If-Match ${expectedRevision}`, 412, {
        current_revision: current.revision,
      });
    }
    const merged = {
      name: patch.name ?? current.name,
      description: patch.description ?? current.description,
      enabled: patch.enabled ?? current.enabled,
      allowed_capabilities: patch.allowed_capabilities ?? current.allowed_capabilities,
      allowed_models: patch.allowed_models ?? current.allowed_models,
      max_active_leases: patch.max_active_leases ?? current.max_active_leases,
      per_session_max_leases: patch.per_session_max_leases ?? current.per_session_max_leases,
      lease_ttl_seconds: patch.lease_ttl_seconds ?? current.lease_ttl_seconds,
      lease_max_seconds: patch.lease_max_seconds ?? current.lease_max_seconds,
      default_max_failures: patch.default_max_failures ?? current.default_max_failures,
      max_releases_per_task: patch.max_releases_per_task ?? current.max_releases_per_task,
      default_verification: patch.default_verification ?? current.default_verification,
      budget: {
        currency: patch.budget?.currency ?? (current.budget as { currency?: string })?.currency ?? "USD",
        monthly_limit_usd:
          patch.budget && "monthly_limit_usd" in patch.budget
            ? patch.budget.monthly_limit_usd ?? null
            : (current.budget as { monthly_limit_usd?: number | null })?.monthly_limit_usd ?? null,
      },
      sla: {
        target_wait_seconds: patch.sla?.target_wait_seconds ?? toNumber((current.sla as { target_wait_seconds?: number })?.target_wait_seconds, 600),
        aging_boost_per_minute:
          patch.sla?.aging_boost_per_minute ?? toNumber((current.sla as { aging_boost_per_minute?: number })?.aging_boost_per_minute, 0.05),
      },
      fairness_group: patch.fairness_group !== undefined ? patch.fairness_group : current.fairness_group,
      quota_weight: patch.quota_weight ?? toNumber(current.quota_weight, 1),
    };
    if (merged.lease_max_seconds < merged.lease_ttl_seconds) {
      throw validationError("lease_max_seconds must be greater than or equal to lease_ttl_seconds");
    }
    const result = await client.query<PoolRow>(
      `UPDATE pools SET
         name=$3, description=$4, enabled=$5, allowed_capabilities=$6::jsonb, allowed_models=$7::jsonb,
         max_active_leases=$8, per_session_max_leases=$9, lease_ttl_seconds=$10, lease_max_seconds=$11,
         default_max_failures=$12, max_releases_per_task=$13, default_verification=$14::jsonb,
         budget=$15::jsonb, sla=$16::jsonb, fairness_group=$17, quota_weight=$18,
         revision = revision + 1, updated_at = now()
       WHERE workspace_id=$1 AND id=$2
       RETURNING *`,
      [
        workspaceId,
        poolId,
        merged.name,
        merged.description,
        merged.enabled,
        JSON.stringify(merged.allowed_capabilities),
        JSON.stringify(merged.allowed_models),
        merged.max_active_leases,
        merged.per_session_max_leases,
        merged.lease_ttl_seconds,
        merged.lease_max_seconds,
        merged.default_max_failures,
        merged.max_releases_per_task,
        JSON.stringify(merged.default_verification),
        JSON.stringify(merged.budget),
        JSON.stringify(merged.sla),
        merged.fairness_group,
        merged.quota_weight,
      ]
    );
    return serializePool(result.rows[0]!);
  });
}

export function poolSessionEligible(pool: PoolRow, agent: { capabilities: string[]; provider: string; model: string }): boolean {
  const caps = new Set(agent.capabilities);
  if (!pool.allowed_capabilities.every((c) => caps.has(c))) return false;
  return modelMatchesPool(pool, agent.provider, agent.model);
}

function modelMatchesPool(pool: PoolRow, provider: string, model: string): boolean {
  const patterns = pool.allowed_models ?? [];
  if (patterns.length === 0) return true;
  const full = `${provider}/${model}`;
  return patterns.some((pattern) => {
    if (pattern === "*") return true;
    if (!pattern.includes("*")) return pattern === full;
    const escaped = pattern.replace(/[.+?^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*");
    return new RegExp(`^${escaped}$`).test(full);
  });
}

export async function assertSessionEligibleForPools(db: Queryable, workspaceId: string, agent: { capabilities: string[]; provider: string; model: string }, poolIds: string[]): Promise<PoolRow[]> {
  const result = await db.query<PoolRow>(
    "SELECT * FROM pools WHERE workspace_id = $1 AND id = ANY($2::text[]) ORDER BY id",
    [workspaceId, poolIds]
  );
  const byId = new Map(result.rows.map((p) => [p.id, p]));
  for (const poolId of poolIds) {
    const pool = byId.get(poolId);
    if (!pool) throw notFound("Pool not found", { pool_id: poolId });
    if (!poolSessionEligible(pool, agent)) {
      throw unprocessable("POOL_NOT_ELIGIBLE", `Session is not eligible for pool ${poolId}`, { pool_id: poolId });
    }
  }
  return poolIds.map((id) => byId.get(id)!);
}
