import { config } from "../config.js";
import { pool, withTransaction, SCHEDULER_LOCK_KEY, type Queryable } from "../db.js";
import { notifier } from "../notifier.js";
import { AppError, conflict, forbidden, validationError } from "../errors.js";
import { assertSessionAccess, type AuthContext } from "../auth.js";
import {
  NEXT_TASK_IDEMPOTENCY_TTL_SECONDS,
  assertIdempotencyKeySource,
  payloadHash,
  runIdempotent,
} from "../idempotency.js";
import { newId, roundUsd, toNumber } from "../utils.js";
import type { NextTaskInput, PeekNextInput } from "../schemas.js";
import {
  buildTaskPacket,
  serializeLease,
  type ArtifactRow,
  type LeaseRow,
  type ManifestEntryRow,
  type PoolRow,
  type SessionRow,
  type TaskRow,
} from "../domain/model.js";
import { writeScopeConflicts } from "../domain/locks.js";
import {
  buildContextDelta,
  scoreTask,
  type ArtifactLite,
  type DeltaResult,
  type ManifestEntryLite,
  type ScoreResult,
} from "../domain/scoring.js";
import { getSessionSpent, loadLeaseRow, loadSessionRow } from "./lease-core.js";
import { poolSessionEligible } from "./pools.js";

type BudgetStatus = { limit_usd: number | null; spent_usd: number; hard_limit: boolean };

type EvaluatedCandidate = {
  task: TaskRow;
  pool: PoolRow;
  delta: DeltaResult;
  score: ScoreResult;
  avoided: boolean;
};

type NoTask = {
  kind: "no_task";
  reasonCodes: string[];
  waitable: boolean;
  budget: BudgetStatus;
  manifestRevision: number;
};

type Candidates = {
  kind: "candidates";
  ordered: EvaluatedCandidate[];
  nonAvoided: EvaluatedCandidate[];
  avoided: EvaluatedCandidate[];
  budget: BudgetStatus;
  manifestRevision: number;
};

type Evaluation = NoTask | Candidates;

function budgetFrom(session: SessionRow, spent: number): BudgetStatus {
  return {
    limit_usd: session.budget_limit_usd === null ? null : toNumber(session.budget_limit_usd, 0),
    spent_usd: roundUsd(spent),
    hard_limit: session.budget_hard_limit,
  };
}

function emptyBudget(session: SessionRow, spent: number): BudgetStatus {
  return budgetFrom(session, spent);
}

async function loadManifest(db: Queryable, sessionId: string): Promise<ManifestEntryRow[]> {
  const result = await db.query<ManifestEntryRow>(
    "SELECT * FROM session_manifest_entries WHERE session_id = $1 ORDER BY artifact_id",
    [sessionId]
  );
  return result.rows;
}

function estimateDeltaCost(newTokens: number): number {
  const pricing = config.pricing;
  return roundUsd((newTokens * pricing.inputPerMillionUsd + newTokens * config.expectedTurns * pricing.cacheReadPerMillionUsd) / 1_000_000);
}

function sortCandidates(a: EvaluatedCandidate, b: EvaluatedCandidate): number {
  if (b.score.score !== a.score.score) return b.score.score - a.score.score;
  if (b.task.priority !== a.task.priority) return b.task.priority - a.task.priority;
  const ad = a.task.deadline_at ? new Date(a.task.deadline_at).getTime() : Number.POSITIVE_INFINITY;
  const bd = b.task.deadline_at ? new Date(b.task.deadline_at).getTime() : Number.POSITIVE_INFINITY;
  if (ad !== bd) return ad - bd;
  const ac = new Date(a.task.created_at).getTime();
  const bc = new Date(b.task.created_at).getTime();
  if (ac !== bc) return ac - bc;
  return a.task.id.localeCompare(b.task.id);
}

/**
 * Evaluates pools, budget, candidates and scores. Must be called inside a transaction.
 * Throws for hard errors (seat limit, closed session) and returns no_task for soft reasons.
 */
async function evaluate(
  client: Queryable,
  session: SessionRow,
  requestedPoolIdsInput: string[] | undefined,
  now: Date
): Promise<Evaluation> {
  const workspaceId = session.workspace_id;
  const sessionId = session.id;
  if (session.status !== "active") {
    throw conflict("SESSION_CLOSED", "Session is not active", { session_id: sessionId, status: session.status });
  }

  const sessionPoolIds = session.pool_ids ?? [];
  const requested = requestedPoolIdsInput ?? sessionPoolIds;
  if (new Set(requested).size === 0) {
    throw validationError("At least one pool must be requested");
  }
  for (const poolId of requested) {
    if (!sessionPoolIds.includes(poolId)) {
      throw forbidden("Requested pool is not available to this session", { pool_id: poolId });
    }
  }

  const poolRowsResult = await client.query<PoolRow>(
    "SELECT * FROM pools WHERE workspace_id = $1 AND id = ANY($2::text[])",
    [workspaceId, [...new Set(requested)]]
  );
  const poolById = new Map(poolRowsResult.rows.map((p) => [p.id, p]));
  for (const poolId of requested) {
    if (!poolById.has(poolId)) throw forbidden("Requested pool is not available", { pool_id: poolId });
  }

  const spent = await getSessionSpent(client, workspaceId, sessionId);
  const budget = emptyBudget(session, spent);
  const manifestRevision = session.manifest_revision;

  const activeSessionLeases = await client.query<{ id: string; pool_id: string }>(
    `SELECT l.id, t.pool_id
       FROM leases l JOIN tasks t ON t.id = l.task_id
      WHERE l.workspace_id = $1 AND l.session_id = $2 AND l.status = 'active'
      ORDER BY l.acquired_at, l.id`,
    [workspaceId, sessionId]
  );
  const activeLeaseIds = activeSessionLeases.rows.map((r) => r.id);
  const sessionActiveByPool = new Map<string, number>();
  for (const row of activeSessionLeases.rows) {
    sessionActiveByPool.set(row.pool_id, (sessionActiveByPool.get(row.pool_id) ?? 0) + 1);
  }

  const pools = requested.map((id) => poolById.get(id)!);
  const enabledEligiblePools = pools.filter((p) => p.enabled && poolSessionEligible(p, session.agent));
  const limitBlocked = enabledEligiblePools.filter(
    (p) => (sessionActiveByPool.get(p.id) ?? 0) >= p.per_session_max_leases
  );

  if (enabledEligiblePools.length > 0 && limitBlocked.length === enabledEligiblePools.length && activeLeaseIds.length > 0) {
    throw new AppError("LEASE_LIMIT_REACHED", "This session already has the maximum number of active leases", 409, {
      active_lease_ids: activeLeaseIds,
    });
  }

  if (enabledEligiblePools.length === 0) {
    const disabled = pools.every((p) => !p.enabled);
    return {
      kind: "no_task",
      reasonCodes: [disabled ? "POOL_DISABLED" : "NO_MATCHING_CAPABILITIES"],
      waitable: false,
      budget,
      manifestRevision,
    };
  }

  if (budget.limit_usd !== null && budget.hard_limit && budget.spent_usd >= budget.limit_usd) {
    return { kind: "no_task", reasonCodes: ["SESSION_BUDGET_EXHAUSTED"], waitable: false, budget, manifestRevision };
  }

  const eligiblePoolIds = enabledEligiblePools.map((p) => p.id);
  const poolActiveResult = await client.query<{ pool_id: string; count: number }>(
    `SELECT t.pool_id, COUNT(*)::int AS count
       FROM leases l JOIN tasks t ON t.id = l.task_id
      WHERE l.workspace_id = $1 AND l.status = 'active' AND t.pool_id = ANY($2::text[])
      GROUP BY t.pool_id`,
    [workspaceId, eligiblePoolIds]
  );
  const poolActive = new Map(poolActiveResult.rows.map((r) => [r.pool_id, r.count]));
  const capacityPools = enabledEligiblePools.filter(
    (p) =>
      (sessionActiveByPool.get(p.id) ?? 0) < p.per_session_max_leases &&
      (poolActive.get(p.id) ?? 0) < p.max_active_leases
  );
  if (capacityPools.length === 0) {
    return { kind: "no_task", reasonCodes: ["POOL_QUOTA_REACHED"], waitable: true, budget, manifestRevision };
  }

  const manifestRows = await loadManifest(client, sessionId);
  const manifest: ManifestEntryLite[] = manifestRows.map((row) => ({
    artifactId: row.artifact_id,
    version: row.version,
    state: row.state,
    cacheState: row.cache_state,
    cacheConfidence: toNumber(row.cache_confidence, 0),
    tokens: row.tokens,
  }));
  const manifestArtifactIds = manifestRows.map((m) => m.artifact_id);

  const candidateResult = await client.query<TaskRow>(
    `WITH aff AS (
       SELECT t.* FROM tasks t
        WHERE t.workspace_id = $1 AND t.status = 'ready' AND t.pool_id = ANY($2::text[])
          AND EXISTS (
            SELECT 1 FROM jsonb_array_elements(t.context_needs) cn
             WHERE cn->>'artifact_id' = ANY($3::text[])
          )
        ORDER BY t.priority DESC, t.deadline_at ASC NULLS LAST, t.created_at ASC
        LIMIT 100
     ), pri AS (
       SELECT t.* FROM tasks t
        WHERE t.workspace_id = $1 AND t.status = 'ready' AND t.pool_id = ANY($2::text[])
        ORDER BY t.priority DESC, t.deadline_at ASC NULLS LAST, t.created_at ASC
        LIMIT 100
     )
     SELECT DISTINCT ON (id) * FROM (
       SELECT * FROM aff UNION ALL SELECT * FROM pri
     ) u
     ORDER BY id`,
    [workspaceId, capacityPools.map((p) => p.id), manifestArtifactIds]
  );

  if (candidateResult.rows.length === 0) {
    return { kind: "no_task", reasonCodes: ["NO_READY_TASKS"], waitable: true, budget, manifestRevision };
  }

  const needArtifactIds = new Set<string>();
  const needRefs = new Set<string>();
  for (const task of candidateResult.rows) {
    for (const need of task.context_needs ?? []) {
      if (need.artifact_id) needArtifactIds.add(need.artifact_id);
      if (need.ref) needRefs.add(need.ref);
    }
  }
  const artifactResult = await client.query<ArtifactRow>(
    `SELECT * FROM artifacts
      WHERE workspace_id = $1 AND (id = ANY($2::text[]) OR ref = ANY($3::text[]))`,
    [workspaceId, [...needArtifactIds], [...needRefs]]
  );
  const artifacts: ArtifactLite[] = artifactResult.rows.map((a) => ({
    id: a.id,
    ref: a.ref,
    currentVersion: a.current_version,
    sizeTokens: a.size_tokens,
    trust: a.trust,
  }));

  const locksResult = await client.query<{ lock_key: string }>(
    `SELECT rl.lock_key FROM resource_locks rl
       JOIN leases l ON l.id = rl.lease_id
      WHERE l.workspace_id = $1`,
    [workspaceId]
  );
  const activeLockKeys = locksResult.rows.map((r) => r.lock_key);
  const capacityById = new Map(capacityPools.map((p) => [p.id, p]));

  const drafts: Array<{
    task: TaskRow;
    pool: PoolRow;
    delta: DeltaResult;
    avoided: boolean;
  }> = [];
  const flags = { noCapabilities: false, pathLocks: false, missingArtifacts: false };
  const capabilitySet = new Set(session.agent.capabilities ?? []);

  for (const task of candidateResult.rows) {
    const poolRow = capacityById.get(task.pool_id);
    if (!poolRow) continue;
    if (!(task.capabilities ?? []).every((c) => capabilitySet.has(c))) {
      flags.noCapabilities = true;
      continue;
    }
    if (writeScopeConflicts(task.write_scope, activeLockKeys)) {
      flags.pathLocks = true;
      continue;
    }
    const delta = buildContextDelta({
      needs: task.context_needs ?? [],
      artifacts,
      manifest,
      manifestRevision,
      refreshTokenCap: config.refreshTokenCap,
    });
    if (delta.missingMust) {
      flags.missingArtifacts = true;
      continue;
    }
    delta.delta.estimated_cost_usd = estimateDeltaCost(delta.newTokens);
    drafts.push({ task, pool: poolRow, delta, avoided: task.avoid_session_id === sessionId });
  }

  if (drafts.length === 0) {
    const reasonCodes: string[] = [];
    if (flags.pathLocks) reasonCodes.push("PATH_LOCKS_BLOCKED");
    if (flags.missingArtifacts) reasonCodes.push("MISSING_REQUIRED_ARTIFACT");
    if (flags.noCapabilities) reasonCodes.push("NO_MATCHING_CAPABILITIES");
    if (reasonCodes.length === 0) reasonCodes.push("NO_READY_TASKS");
    return { kind: "no_task", reasonCodes, waitable: true, budget, manifestRevision };
  }

  // Locality gate: context-aware scoring is only enabled when at least one
  // candidate can actually reuse context this session already has. Otherwise
  // the broker behaves like a plain priority queue (and the model gets a compact
  // task packet), avoiding the overhead of context optimization without locality.
  const hasAffinity = drafts.some((d) => d.delta.hasAvailable || d.delta.delta.must_refresh.length > 0);
  const gateActive = manifestRows.length > 0 && !hasAffinity;
  const candidates: EvaluatedCandidate[] = drafts.map((draft) => {
    const useFallback = gateActive || manifestRows.length === 0 || draft.delta.requiredCount === 0;
    const score = scoreTask({
      task: draft.task,
      pool: draft.pool,
      session,
      delta: draft.delta,
      useFallback,
      config: {
        expectedTurns: config.expectedTurns,
        expectedOutputTokens: config.expectedOutputTokens,
        pricing: config.pricing,
      },
      now,
    });
    if (gateActive) score.reasonCodes = [...new Set([...score.reasonCodes, "LOCALITY_GATE_FALLBACK"])];
    return { ...draft, score };
  });

  const nonAvoided = candidates.filter((c) => !c.avoided).sort(sortCandidates);
  const avoided = candidates.filter((c) => c.avoided).sort(sortCandidates);
  const chosen = nonAvoided[0] ?? avoided[0]!;
  const rest = candidates.filter((c) => c !== chosen).sort(sortCandidates);
  const ordered = [chosen, ...rest];
  return { kind: "candidates", ordered, nonAvoided, avoided, budget, manifestRevision };
}

function topCandidates(ordered: EvaluatedCandidate[], chosen: boolean, limit = 3) {
  return ordered.slice(0, limit).map((c, index) => ({
    task_id: c.task.id,
    rank: index + 1,
    chosen: chosen && index === 0,
    score: c.score.score,
    fallback: c.score.fallback,
    reason_codes: c.score.reasonCodes,
    components: c.score.components,
  }));
}

async function attemptLease(args: {
  workspaceId: string;
  sessionId: string;
  poolIds?: string[];
  requestStart: number;
  requestId?: string;
}): Promise<{ kind: "leased"; body: Record<string, unknown> } | NoTask> {
  return withTransaction(async (client) => {
    await client.query("SELECT pg_advisory_xact_lock($1)", [SCHEDULER_LOCK_KEY]);
    const session = await loadSessionRow(client, args.workspaceId, args.sessionId, true);
    const now = new Date();
    const evaluation = await evaluate(client, session, args.poolIds, now);
    if (evaluation.kind === "no_task") return evaluation;

    const chosen = evaluation.ordered[0]!;
    const expiresAt = new Date(now.getTime() + chosen.pool.lease_ttl_seconds * 1000);
    const maxExpiresAt = new Date(now.getTime() + chosen.pool.lease_max_seconds * 1000);
    const updatedTaskRes = await client.query<TaskRow>(
      `UPDATE tasks SET
         status = 'leased', attempts_started = attempts_started + 1, fencing_seq = fencing_seq + 1,
         avoid_session_id = NULL, updated_at = $3, revision = revision + 1
       WHERE workspace_id = $1 AND id = $2 AND status = 'ready'
       RETURNING *`,
      [args.workspaceId, chosen.task.id, now]
    );
    const updatedTask = updatedTaskRes.rows[0];
    if (!updatedTask) {
      throw conflict("TASK_ALREADY_LEASED", "Task was leased by another session");
    }
    const leaseId = newId("lease");
    const waitMs = Math.max(0, Date.now() - args.requestStart);
    const leaseRes = await client.query<LeaseRow>(
      `INSERT INTO leases
         (id, workspace_id, task_id, session_id, attempt, fencing_token, status, acquired_at, expires_at, max_expires_at, pinned_artifacts, wait_ms)
       VALUES ($1,$2,$3,$4,$5,$6,'active',$7,$8,$9,$10::jsonb,$11)
       RETURNING *`,
      [
        leaseId,
        args.workspaceId,
        updatedTask.id,
        args.sessionId,
        updatedTask.attempts_started,
        updatedTask.fencing_seq,
        now,
        expiresAt,
        maxExpiresAt,
        JSON.stringify(chosen.delta.pinned),
        waitMs,
      ]
    );
    const lease = leaseRes.rows[0]!;
    const scopes = [...new Set(updatedTask.write_scope ?? [])];
    for (const lockKey of scopes) {
      await client.query(
        "INSERT INTO resource_locks (lease_id, lock_key, task_id, session_id) VALUES ($1,$2,$3,$4)",
        [leaseId, lockKey, updatedTask.id, args.sessionId]
      );
    }

    const candidatesForLog = topCandidates(evaluation.ordered, true, 3);
    const decisionId = newId("dec");
    await client.query(
      `INSERT INTO decisions
         (id, workspace_id, session_id, request_id, result, selected_task_id, lease_id, manifest_revision, policy, fallback, reason_codes, candidates, created_at)
       VALUES ($1,$2,$3,$4,'leased',$5,$6,$7,'rules_v0',$8,$9::jsonb,$10::jsonb,$11)`,
      [
        decisionId,
        args.workspaceId,
        args.sessionId,
        args.requestId ?? null,
        updatedTask.id,
        leaseId,
        session.manifest_revision,
        chosen.score.fallback,
        JSON.stringify(chosen.score.reasonCodes),
        JSON.stringify(candidatesForLog),
        now,
      ]
    );

    const body = {
      result: "task",
      lease: serializeLease(lease),
      task: buildTaskPacket(updatedTask, updatedTask.attempts_started),
      context_delta: chosen.delta.delta,
      budget: budgetFrom(session, evaluation.budget.spent_usd),
      reason_codes: chosen.score.reasonCodes,
      retry_after_ms: null,
      decision_id: decisionId,
    };
    return { kind: "leased", body };
  });
}

async function logNoTaskDecision(args: {
  workspaceId: string;
  sessionId: string;
  requestId?: string;
  reasonCodes: string[];
  manifestRevision: number;
}): Promise<string> {
  const decisionId = newId("dec");
  await pool.query(
    `INSERT INTO decisions
       (id, workspace_id, session_id, request_id, result, selected_task_id, lease_id, manifest_revision, policy, fallback, reason_codes, candidates, created_at)
     VALUES ($1,$2,$3,$4,'no_task',NULL,NULL,$5,'rules_v0',false,$6::jsonb,'[]'::jsonb,now())`,
    [decisionId, args.workspaceId, args.sessionId, args.requestId ?? null, args.manifestRevision, JSON.stringify(args.reasonCodes)]
  );
  return decisionId;
}

export async function nextTask(
  auth: AuthContext,
  sessionId: string,
  input: NextTaskInput,
  options: { requestId?: string } = {}
): Promise<{ status: number; body: Record<string, unknown> }> {
  assertSessionAccess(auth, sessionId);
  const requestId = options.requestId ?? input.request_id;
  assertIdempotencyKeySource(requestId);
  const requestHash = payloadHash({ wait_seconds: input.wait_seconds, pool_ids: input.pool_ids ?? null });
  const waitSeconds = input.wait_seconds ?? 25;
  const route = `/sessions/${sessionId}/next-task`;

  return runIdempotent({
    workspaceId: auth.workspaceId,
    scope: sessionId,
    route,
    key: requestId,
    requestHash,
    ttlSeconds: NEXT_TASK_IDEMPOTENCY_TTL_SECONDS,
    fn: async () => {
      const requestStart = Date.now();
      const deadline = requestStart + waitSeconds * 1000;
      let last: NoTask | null = null;

      while (true) {
        const outcome = await attemptLease({
          workspaceId: auth.workspaceId,
          sessionId,
          poolIds: input.pool_ids,
          requestStart,
          requestId,
        });
        if (outcome.kind === "leased") {
          return { status: 200, body: outcome.body };
        }
        last = outcome;
        if (!outcome.waitable || waitSeconds === 0) break;
        const remaining = deadline - Date.now();
        if (remaining <= 0) break;
        await notifier.wait(Math.min(remaining, 250));
      }

      const result = last ?? {
        kind: "no_task" as const,
        reasonCodes: ["WAIT_TIMEOUT"],
        waitable: false,
        budget: { limit_usd: null, spent_usd: 0, hard_limit: true },
        manifestRevision: 0,
      };
      const baseReasons = result.reasonCodes.length ? result.reasonCodes : ["NO_READY_TASKS"];
      const reasonCodes = waitSeconds > 0 && result.waitable ? ["WAIT_TIMEOUT", ...baseReasons] : baseReasons;
      const decisionId = await logNoTaskDecision({
        workspaceId: auth.workspaceId,
        sessionId,
        requestId,
        reasonCodes,
        manifestRevision: result.manifestRevision,
      });
      return {
        status: 200,
        body: {
          result: "no_task",
          lease: null,
          task: null,
          context_delta: null,
          budget: result.budget,
          reason_codes: reasonCodes,
          retry_after_ms: 5000,
          decision_id: decisionId,
        },
      };
    },
  });
}

export async function peekNext(
  auth: AuthContext,
  sessionId: string,
  input: PeekNextInput
): Promise<{ status: number; body: Record<string, unknown> }> {
  assertSessionAccess(auth, sessionId);
  const result = await withTransaction(async (client) => {
    await client.query("SELECT pg_advisory_xact_lock($1)", [SCHEDULER_LOCK_KEY]);
    const session = await loadSessionRow(client, auth.workspaceId, sessionId, false);
    const now = new Date();
    const evaluation = await evaluate(client, session, input.pool_ids, now);
    const decisionId = newId("dec");
    if (evaluation.kind === "no_task") {
      await client.query(
        `INSERT INTO decisions
           (id, workspace_id, session_id, request_id, result, selected_task_id, lease_id, manifest_revision, policy, fallback, reason_codes, candidates, created_at)
         VALUES ($1,$2,$3,NULL,'preview',NULL,NULL,$4,'rules_v0',false,$5::jsonb,'[]'::jsonb,$6)`,
        [decisionId, auth.workspaceId, sessionId, session.manifest_revision, JSON.stringify(evaluation.reasonCodes), now]
      );
      return {
        status: 200,
        body: { result: "no_task", candidates: [], reason_codes: evaluation.reasonCodes, decision_id: decisionId },
      };
    }
    const selected = evaluation.ordered.slice(0, input.max_candidates);
    const logCandidates = evaluation.ordered.slice(0, 3).map((c, index) => ({
      task_id: c.task.id,
      rank: index + 1,
      chosen: false,
      score: c.score.score,
      fallback: c.score.fallback,
      reason_codes: c.score.reasonCodes,
      components: c.score.components,
    }));
    await client.query(
      `INSERT INTO decisions
         (id, workspace_id, session_id, request_id, result, selected_task_id, lease_id, manifest_revision, policy, fallback, reason_codes, candidates, created_at)
       VALUES ($1,$2,$3,NULL,'preview',NULL,NULL,$4,'rules_v0',$5,$6::jsonb,$7::jsonb,$8)`,
      [
        decisionId,
        auth.workspaceId,
        sessionId,
        session.manifest_revision,
        evaluation.ordered[0]!.score.fallback,
        JSON.stringify(evaluation.ordered[0]!.score.reasonCodes),
        JSON.stringify(logCandidates),
        now,
      ]
    );
    return {
      status: 200,
      body: {
        result: "preview",
        candidates: selected.map((c, index) => ({
          rank: index + 1,
          task: {
            id: c.task.id,
            pool_id: c.task.pool_id,
            title: c.task.title,
            priority: c.task.priority,
          },
          estimated_new_context_tokens: c.delta.newTokens,
          reason_codes: c.score.reasonCodes,
        })),
        reason_codes: [],
        decision_id: decisionId,
      },
    };
  });
  return result;
}

export async function getLeaseForAuth(auth: AuthContext, leaseId: string) {
  const lease = await loadLeaseRow(pool, auth.workspaceId, leaseId);
  if (auth.type === "session" && lease.session_id !== auth.sessionId) {
    throw forbidden("You cannot access another session's lease");
  }
  return serializeLease(lease);
}

