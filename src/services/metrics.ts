import { pool } from "../db.js";
import { validationError } from "../errors.js";
import { roundUsd, toInt, toNumber } from "../utils.js";
import type { TaskRow } from "../domain/model.js";

function p95(values: number[]): number | null {
  const clean = values.filter((v) => Number.isFinite(v)).sort((a, b) => a - b);
  if (clean.length === 0) return null;
  const index = Math.min(clean.length - 1, Math.ceil(0.95 * clean.length) - 1);
  return clean[index]!;
}

type UsageAgg = {
  task_id: string;
  uncached_input_tokens: string;
  cache_read_input_tokens: string;
  cache_write_input_tokens: string;
  output_tokens: string;
  cost_usd: string;
};

export async function getMetricsSummary(
  workspaceId: string,
  query: { from: string; to: string; pool_id?: string; verification_assurance?: string }
) {
  const from = new Date(query.from);
  const to = new Date(query.to);
  if (Number.isNaN(from.getTime()) || Number.isNaN(to.getTime()) || from >= to) {
    throw validationError("from and to must be valid timestamps with from < to");
  }
  const params: unknown[] = [workspaceId, from, to];
  let poolClause = "";
  if (query.pool_id) {
    params.push(query.pool_id);
    poolClause = ` AND pool_id = $${params.length}`;
  }
  const doneRows = await pool.query<TaskRow>(
    `SELECT * FROM tasks
      WHERE workspace_id = $1 AND status = 'done'
        AND completed_at >= $2 AND completed_at < $3${poolClause}`,
    params
  );
  const assurance = query.verification_assurance;
  if (assurance && !["evidence", "external", "manual"].includes(assurance)) {
    throw validationError("verification_assurance must be evidence, external, or manual");
  }
  const doneTasks = assurance ? doneRows.rows.filter((t) => t.verification.mode === assurance) : doneRows.rows;

  const failedRes = await pool.query<{ count: string }>(
    `SELECT COUNT(*)::text AS count FROM tasks
      WHERE workspace_id = $1 AND status = 'failed'
        AND failed_at >= $2 AND failed_at < $3${poolClause}`,
    params
  );
  const failedCount = toInt(failedRes.rows[0]?.count, 0);
  const verifiedTasks = doneTasks.length;
  const taskIds = doneTasks.map((t) => t.id);

  const usageByTask = new Map<string, { uncached: number; cacheRead: number; cacheWrite: number; output: number; cost: number }>();
  if (taskIds.length > 0) {
    const usageRes = await pool.query<UsageAgg>(
      `SELECT task_id,
              COALESCE(SUM(uncached_input_tokens), 0)::text AS uncached_input_tokens,
              COALESCE(SUM(cache_read_input_tokens), 0)::text AS cache_read_input_tokens,
              COALESCE(SUM(cache_write_input_tokens), 0)::text AS cache_write_input_tokens,
              COALESCE(SUM(output_tokens), 0)::text AS output_tokens,
              COALESCE(SUM(cost_usd), 0)::text AS cost_usd
         FROM usage_records
        WHERE workspace_id = $1 AND task_id = ANY($2::text[])
        GROUP BY task_id`,
      [workspaceId, taskIds]
    );
    for (const row of usageRes.rows) {
      usageByTask.set(row.task_id, {
        uncached: toInt(row.uncached_input_tokens, 0),
        cacheRead: toInt(row.cache_read_input_tokens, 0),
        cacheWrite: toInt(row.cache_write_input_tokens, 0),
        output: toInt(row.output_tokens, 0),
        cost: toNumber(row.cost_usd, 0),
      });
    }
  }

  const waitRes = taskIds.length
    ? await pool.query<{ task_id: string; wait_ms: number | null }>(
        "SELECT task_id, wait_ms FROM leases WHERE workspace_id = $1 AND task_id = ANY($2::text[])",
        [workspaceId, taskIds]
      )
    : { rows: [] as Array<{ task_id: string; wait_ms: number | null }> };
  const waitsByTask = new Map<string, number[]>();
  const allWaits: number[] = [];
  for (const row of waitRes.rows) {
    if (row.wait_ms === null) continue;
    allWaits.push(row.wait_ms);
    const list = waitsByTask.get(row.task_id) ?? [];
    list.push(row.wait_ms);
    waitsByTask.set(row.task_id, list);
  }

  let totalCost = 0;
  let totalTokens = 0;
  let uncached = 0;
  let cacheRead = 0;
  let cacheWrite = 0;
  let output = 0;
  const byAssuranceMap = new Map<string, { count: number; cost: number }>();
  for (const task of doneTasks) {
    const usage = usageByTask.get(task.id) ?? { uncached: 0, cacheRead: 0, cacheWrite: 0, output: 0, cost: 0 };
    totalCost += usage.cost;
    uncached += usage.uncached;
    cacheRead += usage.cacheRead;
    cacheWrite += usage.cacheWrite;
    output += usage.output;
    totalTokens += usage.uncached + usage.cacheRead + usage.cacheWrite + usage.output;
    const group = byAssuranceMap.get(task.verification.mode) ?? { count: 0, cost: 0 };
    group.count += 1;
    group.cost += usage.cost;
    byAssuranceMap.set(task.verification.mode, group);
  }

  const poolIds = [...new Set(doneTasks.map((t) => t.pool_id))];
  const poolRows = poolIds.length
    ? await pool.query<{ id: string; fairness_group: string | null }>(
        "SELECT id, fairness_group FROM pools WHERE workspace_id = $1 AND id = ANY($2::text[])",
        [workspaceId, poolIds]
      )
    : { rows: [] as Array<{ id: string; fairness_group: string | null }> };
  const fairnessById = new Map(poolRows.rows.map((p) => [p.id, p.fairness_group]));
  const fairnessMap = new Map<string, { count: number; waits: number[] }>();
  for (const task of doneTasks) {
    const key = fairnessById.get(task.pool_id) ?? "unassigned";
    const entry = fairnessMap.get(key) ?? { count: 0, waits: [] };
    entry.count += 1;
    entry.waits.push(...(waitsByTask.get(task.id) ?? []));
    fairnessMap.set(key, entry);
  }

  const reworked = doneTasks.filter((t) => t.attempts_started > 1).length;
  const totalTerminal = verifiedTasks + failedCount;
  const p95WaitMs = p95(allWaits);

  return {
    from: from.toISOString(),
    to: to.toISOString(),
    verified_tasks: verifiedTasks,
    total_cost_usd: roundUsd(totalCost),
    cost_per_verified_task_usd: verifiedTasks > 0 ? roundUsd(totalCost / verifiedTasks) : null,
    pass_rate: totalTerminal > 0 ? Math.round((verifiedTasks / totalTerminal) * 10_000) / 10_000 : null,
    rework_rate: verifiedTasks > 0 ? Math.round((reworked / verifiedTasks) * 10_000) / 10_000 : null,
    p95_wait_seconds: p95WaitMs === null ? null : Math.round((p95WaitMs / 1000) * 1000) / 1000,
    tokens: {
      uncached_input: uncached,
      cache_read: cacheRead,
      cache_write: cacheWrite,
      output,
    },
    tokens_per_verified_task: verifiedTasks > 0 ? Math.round(totalTokens / verifiedTasks) : null,
    stale_context_incidents: 0,
    conflict_incidents: 0,
    by_assurance: [...byAssuranceMap.entries()].map(([level, group]) => ({
      assurance: level,
      verified_tasks: group.count,
      cost_per_verified_task_usd: group.count > 0 ? roundUsd(group.cost / group.count) : null,
    })),
    fairness_groups: [...fairnessMap.entries()].map(([group, value]) => {
      const groupP95 = p95(value.waits);
      return {
        fairness_group: group,
        verified_tasks: value.count,
        p95_wait_seconds: groupP95 === null ? null : Math.round((groupP95 / 1000) * 1000) / 1000,
      };
    }),
  };
}
