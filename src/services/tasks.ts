import { notifier } from "../notifier.js";
import { pool, withTransaction, type Queryable } from "../db.js";
import { conflict, notFound, validationError, AppError } from "../errors.js";
import { decodeCursor, encodeCursor, newId, toNumber, uniqueStrings } from "../utils.js";
import type { ContextNeedInput, TaskCreateInput, TaskPatchInput } from "../schemas.js";
import {
  serializeTask,
  type TaskRow,
} from "../domain/model.js";
import { freeLeaseLocks, invalidateManifestForLease, loadPoolRow } from "./lease-core.js";

function parseDeadline(value: string | null | undefined): Date | null {
  if (value === null || value === undefined) return null;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) throw validationError("deadline_at must be a valid ISO 8601 timestamp");
  return date;
}

export async function computeWriteScope(db: Queryable, workspaceId: string, needs: ContextNeedInput[] | unknown[]): Promise<string[]> {
  const typed = needs as ContextNeedInput[];
  const refs: string[] = [];
  const artifactIds: string[] = [];
  for (const need of typed) {
    if (!["edit", "create", "delete"].includes(need.operation)) continue;
    if (need.ref) refs.push(need.ref);
    if (need.artifact_id) artifactIds.push(need.artifact_id);
  }
  if (artifactIds.length > 0) {
    const result = await db.query<{ id: string; ref: string }>(
      "SELECT id, ref FROM artifacts WHERE workspace_id = $1 AND id = ANY($2::text[])",
      [workspaceId, [...new Set(artifactIds)]]
    );
    const byId = new Map(result.rows.map((r) => [r.id, r.ref]));
    for (const id of artifactIds) {
      const ref = byId.get(id);
      if (ref) refs.push(ref);
    }
  }
  return uniqueStrings(refs);
}

async function validateDependencies(db: Queryable, workspaceId: string, taskId: string | null, dependencies: string[]): Promise<string[]> {
  const deps = uniqueStrings(dependencies);
  if (deps.length === 0) return [];
  if (taskId && deps.includes(taskId)) throw validationError("A task cannot depend on itself");
  const found = await db.query<{ id: string }>(
    "SELECT id FROM tasks WHERE workspace_id = $1 AND id = ANY($2::text[])",
    [workspaceId, deps]
  );
  if (found.rows.length !== deps.length) {
    const existing = new Set(found.rows.map((r) => r.id));
    throw validationError("Unknown dependency task id", { missing: deps.filter((d) => !existing.has(d)) });
  }
  if (taskId) {
    const cycle = await db.query(
      `WITH RECURSIVE chain AS (
         SELECT depends_on_task_id AS id
           FROM task_dependencies
          WHERE task_id = ANY($2::text[])
         UNION
         SELECT d.depends_on_task_id
           FROM task_dependencies d
           JOIN chain c ON d.task_id = c.id
       )
       SELECT 1 FROM chain WHERE id = $1 LIMIT 1`,
      [taskId, deps]
    );
    if (cycle.rowCount && cycle.rowCount > 0) {
      throw validationError("Dependency cycle detected", { dependencies: deps });
    }
  }
  return deps;
}

async function dependenciesSatisfied(db: Queryable, workspaceId: string, deps: string[]): Promise<boolean> {
  if (deps.length === 0) return true;
  const result = await db.query<{ total: string; done: string }>(
    `SELECT COUNT(*)::text AS total, COUNT(*) FILTER (WHERE status = 'done')::text AS done
       FROM tasks WHERE workspace_id = $1 AND id = ANY($2::text[])`,
    [workspaceId, deps]
  );
  const row = result.rows[0];
  return Boolean(row && Number(row.total) === deps.length && Number(row.done) === deps.length);
}

async function loadDependencyMap(db: Queryable, taskIds: string[]): Promise<{
  all: Map<string, string[]>;
  blocked: Map<string, string[]>;
}> {
  const all = new Map<string, string[]>();
  const blocked = new Map<string, string[]>();
  if (taskIds.length === 0) return { all, blocked };
  const rows = await db.query<{ task_id: string; dep_id: string; dep_status: string }>(
    `SELECT d.task_id, d.depends_on_task_id AS dep_id, dt.status AS dep_status
       FROM task_dependencies d
       JOIN tasks dt ON dt.id = d.depends_on_task_id
      WHERE d.task_id = ANY($1::text[])
      ORDER BY d.depends_on_task_id`,
    [taskIds]
  );
  for (const row of rows.rows) {
    const list = all.get(row.task_id) ?? [];
    list.push(row.dep_id);
    all.set(row.task_id, list);
    if (row.dep_status !== "done") {
      const b = blocked.get(row.task_id) ?? [];
      b.push(row.dep_id);
      blocked.set(row.task_id, b);
    }
  }
  return { all, blocked };
}

export async function serializeTasks(db: Queryable, rows: TaskRow[]) {
  const maps = await loadDependencyMap(db, rows.map((r) => r.id));
  return rows.map((row) => {
    const out = serializeTask({ ...row, blocked_by: maps.blocked.get(row.id) ?? [] });
    out.dependencies = maps.all.get(row.id) ?? [];
    return out;
  });
}

async function getTaskRow(db: Queryable, workspaceId: string, taskId: string, forUpdate = false): Promise<TaskRow> {
  const result = await db.query<TaskRow>(
    `SELECT * FROM tasks WHERE workspace_id = $1 AND id = $2${forUpdate ? " FOR UPDATE" : ""}`,
    [workspaceId, taskId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Task not found", { task_id: taskId });
  return row;
}

export async function createTask(workspaceId: string, input: TaskCreateInput) {
  const result = await withTransaction(async (client) => {
    const poolRow = await loadPoolRow(client, workspaceId, input.pool_id);
    const deps = await validateDependencies(client, workspaceId, null, input.dependencies);
    const verification = input.verification ?? poolRow.default_verification;
    if (verification.mode === "evidence" && verification.required_evidence.length === 0) {
      throw validationError("required_evidence must contain at least one item when mode=evidence");
    }
    const writeScope = input.write_scope !== undefined ? uniqueStrings(input.write_scope) : await computeWriteScope(client, workspaceId, input.context_needs);
    const status = (await dependenciesSatisfied(client, workspaceId, deps)) ? "ready" : "blocked";
    const id = newId("task");
    const now = new Date();
    const deadline = parseDeadline(input.deadline_at);
    const inserted = await client.query<TaskRow>(
      `INSERT INTO tasks (
         id, workspace_id, pool_id, title, goal, constraints, acceptance_criteria, status,
         priority, value, deadline_at, capabilities, context_needs, write_scope, verification,
         max_failures, created_at, updated_at
       ) VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7::jsonb,$8,$9,$10,$11,$12::jsonb,$13::jsonb,$14::jsonb,$15::jsonb,$16,$17,$17)
       RETURNING *`,
      [
        id,
        workspaceId,
        input.pool_id,
        input.title,
        input.goal ?? input.title,
        JSON.stringify(input.constraints),
        JSON.stringify(input.acceptance_criteria),
        status,
        input.priority,
        input.value,
        deadline,
        JSON.stringify(input.capabilities),
        JSON.stringify(input.context_needs),
        JSON.stringify(writeScope),
        JSON.stringify(verification),
        input.max_failures ?? poolRow.default_max_failures,
        now,
      ]
    );
    for (const dep of deps) {
      await client.query("INSERT INTO task_dependencies (task_id, depends_on_task_id) VALUES ($1, $2)", [id, dep]);
    }
    const [serialized] = await serializeTasks(client, [inserted.rows[0]!]);
    return serialized!;
  });
  notifier.notify();
  return result;
}

export async function getTask(workspaceId: string, taskId: string) {
  const row = await getTaskRow(pool, workspaceId, taskId);
  const [serialized] = await serializeTasks(pool, [row]);
  return serialized!;
}

export async function listTasks(
  workspaceId: string,
  filters: { pool_id?: string; status?: string; capability?: string; limit: number; cursor?: string }
) {
  const params: unknown[] = [workspaceId];
  const clauses: string[] = [];
  if (filters.pool_id) {
    params.push(filters.pool_id);
    clauses.push(`pool_id = $${params.length}`);
  }
  if (filters.status) {
    params.push(filters.status);
    clauses.push(`status = $${params.length}`);
  }
  if (filters.capability) {
    params.push(JSON.stringify([filters.capability]));
    clauses.push(`capabilities @> $${params.length}::jsonb`);
  }
  if (filters.cursor) {
    let decoded: { createdAt: string; id: string };
    try {
      decoded = decodeCursor(filters.cursor);
    } catch {
      throw new AppError("INVALID_REQUEST", "Invalid cursor", 400);
    }
    params.push(decoded.createdAt, decoded.id);
    clauses.push(`(created_at, id) < ($${params.length - 1}::timestamptz, $${params.length})`);
  }
  params.push(filters.limit + 1);
  const where = clauses.length ? ` AND ${clauses.join(" AND ")}` : "";
  const result = await pool.query<TaskRow>(
    `SELECT * FROM tasks WHERE workspace_id = $1${where} ORDER BY created_at DESC, id DESC LIMIT $${params.length}`,
    params
  );
  const hasMore = result.rows.length > filters.limit;
  const rows = result.rows.slice(0, filters.limit);
  const items = await serializeTasks(pool, rows);
  return {
    items,
    next_cursor: hasMore && rows.length ? encodeCursor(rows[rows.length - 1]!.created_at, rows[rows.length - 1]!.id) : null,
  };
}

export async function patchTask(workspaceId: string, taskId: string, patch: TaskPatchInput, expectedRevision: number) {
  let becameReady = false;
  const result = await withTransaction(async (client) => {
    const current = await getTaskRow(client, workspaceId, taskId, true);
    if (current.status !== "blocked" && current.status !== "ready") {
      throw conflict("TASK_LEASED", "Only blocked or ready tasks can be patched; cancel the task and create a new one instead", {
        task_id: taskId,
        status: current.status,
      });
    }
    if (current.revision !== expectedRevision) {
      throw new AppError("REVISION_MISMATCH", `Task revision is ${current.revision}, got If-Match ${expectedRevision}`, 412, {
        current_revision: current.revision,
      });
    }
    const deps = patch.dependencies !== undefined
      ? await validateDependencies(client, workspaceId, taskId, patch.dependencies)
      : (await loadDependencyMap(client, [taskId])).all.get(taskId) ?? [];
    if (patch.dependencies === undefined) await validateDependencies(client, workspaceId, taskId, deps);
    const contextNeeds = patch.context_needs ?? current.context_needs;
    const writeScope = patch.write_scope !== undefined
      ? uniqueStrings(patch.write_scope)
      : patch.context_needs !== undefined
        ? await computeWriteScope(client, workspaceId, contextNeeds)
        : current.write_scope;
    const verification = patch.verification ?? current.verification;
    if (verification.mode === "evidence" && verification.required_evidence.length === 0) {
      throw validationError("required_evidence must contain at least one item when mode=evidence");
    }
    const status = (await dependenciesSatisfied(client, workspaceId, deps)) ? "ready" : "blocked";
    if (status === "ready" && current.status === "blocked") becameReady = true;
    const deadline = patch.deadline_at !== undefined ? parseDeadline(patch.deadline_at) : current.deadline_at;
    const updated = await client.query<TaskRow>(
      `UPDATE tasks SET
         title=$3, goal=$4, constraints=$5::jsonb, acceptance_criteria=$6::jsonb, status=$7,
         priority=$8, value=$9, deadline_at=$10, capabilities=$11::jsonb, context_needs=$12::jsonb,
         write_scope=$13::jsonb, verification=$14::jsonb, max_failures=$15,
         revision = revision + 1, updated_at = now()
       WHERE workspace_id=$1 AND id=$2
       RETURNING *`,
      [
        workspaceId,
        taskId,
        patch.title ?? current.title,
        patch.goal ?? current.goal,
        JSON.stringify(patch.constraints ?? current.constraints),
        JSON.stringify(patch.acceptance_criteria ?? current.acceptance_criteria),
        status,
        patch.priority ?? current.priority,
        patch.value ?? toNumber(current.value, 1),
        deadline,
        JSON.stringify(patch.capabilities ?? current.capabilities),
        JSON.stringify(contextNeeds),
        JSON.stringify(writeScope),
        JSON.stringify(verification),
        patch.max_failures ?? current.max_failures,
      ]
    );
    if (patch.dependencies !== undefined) {
      await client.query("DELETE FROM task_dependencies WHERE task_id = $1", [taskId]);
      for (const dep of deps) {
        await client.query("INSERT INTO task_dependencies (task_id, depends_on_task_id) VALUES ($1, $2)", [taskId, dep]);
      }
    }
    const [serialized] = await serializeTasks(client, [updated.rows[0]!]);
    return serialized!;
  });
  if (becameReady) notifier.notify();
  return result;
}

export async function cancelTask(workspaceId: string, taskId: string, reason?: string) {
  const result = await withTransaction(async (client) => {
    const current = await getTaskRow(client, workspaceId, taskId, true);
    if (["done", "failed", "cancelled"].includes(current.status)) {
      throw conflict("TASK_NOT_CANCELLABLE", `Task in status ${current.status} cannot be cancelled`, { task_id: taskId, status: current.status });
    }
    const leases = await client.query(
      "SELECT * FROM leases WHERE workspace_id = $1 AND task_id = $2 AND status IN ('active', 'submitted') FOR UPDATE",
      [workspaceId, taskId]
    );
    const now = new Date();
    for (const lease of leases.rows as Array<import("../domain/model.js").LeaseRow>) {
      await client.query(
        "UPDATE leases SET status = 'revoked', close_reason = $3, closed_at = $4 WHERE id = $1 AND workspace_id = $2",
        [lease.id, workspaceId, reason ? `task_cancelled:${reason}` : "task_cancelled", now]
      );
      await freeLeaseLocks(client, lease.id);
      await invalidateManifestForLease(client, { lease, task: current });
    }
    await client.query("DELETE FROM resource_locks WHERE task_id = $1", [taskId]);
    const updated = await client.query<TaskRow>(
      `UPDATE tasks SET status='cancelled', cancelled_at=$3, avoid_session_id=NULL, updated_at=$3, revision=revision+1
        WHERE workspace_id=$1 AND id=$2 RETURNING *`,
      [workspaceId, taskId, now]
    );
    const [serialized] = await serializeTasks(client, [updated.rows[0]!]);
    return serialized!;
  });
  notifier.notify();
  return result;
}
