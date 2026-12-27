import { notifier } from "../notifier.js";
import { pool, withTransaction, type Queryable } from "../db.js";
import { conflict, forbidden, notFound, validationError, AppError } from "../errors.js";
import { newId, newToken, roundUsd, sha256Hex } from "../utils.js";
import { assertSessionAccess, requireAdmin, type AuthContext } from "../auth.js";
import type {
  ContextEventInput,
  ContextManifestEntryInput,
  ContextManifestPutInput,
  McpReportUsageInput,
  SessionCloseInput,
  SessionCreateInput,
  SessionPatchInput,
} from "../schemas.js";
import {
  serializeManifest,
  serializeSession,
  type LeaseRow,
  type ManifestEntryRow,
  type SessionRow,
} from "../domain/model.js";
import { assertSessionEligibleForPools } from "./pools.js";
import {
  activeLeaseIdsForSession,
  getSessionSpent,
  insertUsageRecord,
  loadLeaseRow,
  loadPoolRow,
  loadSessionRow,
  loadTaskRow,
  revokeActiveLeaseInTx,
} from "./lease-core.js";

async function serializeSessionWithExtras(db: Queryable, row: SessionRow) {
  const [spentUsd, activeLeaseIds] = await Promise.all([
    getSessionSpent(db, row.workspace_id, row.id),
    activeLeaseIdsForSession(db, row.workspace_id, row.id),
  ]);
  return serializeSession(row, { spentUsd, activeLeaseIds });
}

function parseOptionalDate(value: string | null | undefined): Date | null {
  if (!value) return null;
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) throw validationError("Invalid timestamp");
  return d;
}

async function assertArtifactsExist(db: Queryable, workspaceId: string, artifactIds: string[]): Promise<void> {
  const ids = [...new Set(artifactIds)];
  if (ids.length === 0) return;
  const result = await db.query<{ id: string }>("SELECT id FROM artifacts WHERE workspace_id = $1 AND id = ANY($2::text[])", [
    workspaceId,
    ids,
  ]);
  if (result.rows.length !== ids.length) {
    const found = new Set(result.rows.map((r) => r.id));
    throw validationError("Unknown artifact id in manifest", { missing: ids.filter((id) => !found.has(id)) });
  }
}

async function replaceManifestEntries(
  db: Queryable,
  sessionId: string,
  entries: ContextManifestEntryInput[],
  factor: number
): Promise<void> {
  await db.query("DELETE FROM session_manifest_entries WHERE session_id = $1", [sessionId]);
  for (const e of entries) {
    const cacheState = e.cache?.state ?? "unknown";
    const confidence = (e.cache?.confidence ?? 0) * factor;
    await db.query(
      `INSERT INTO session_manifest_entries
         (session_id, artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_turn, last_read_at)
       VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
      [
        sessionId,
        e.artifact_id,
        e.version,
        e.state,
        e.position,
        e.tokens,
        cacheState,
        confidence,
        e.last_turn ?? null,
        parseOptionalDate(e.last_read_at),
      ]
    );
  }
}

export async function createSession(workspaceId: string, input: SessionCreateInput) {
  if (input.reserved_output_tokens >= input.context_window_tokens) {
    throw validationError("reserved_output_tokens must be less than context_window_tokens");
  }
  const result = await withTransaction(async (client) => {
    const pools = await assertSessionEligibleForPools(client, workspaceId, input.agent, input.pool_ids);
    for (const p of pools) {
      if (!p) throw notFound("Pool not found");
    }
    if (input.initial_manifest) {
      await assertArtifactsExist(client, workspaceId, input.initial_manifest.entries.map((e) => e.artifact_id));
    }
    const id = newId("sess");
    const token = newToken("cb_sess");
    const tokenHash = sha256Hex(token);
    const now = new Date();
    const hasManifest = Boolean(input.initial_manifest);
    const inserted = await client.query<SessionRow>(
      `INSERT INTO sessions (
         id, workspace_id, agent, pool_ids, acl_subjects, context_window_tokens, reserved_output_tokens,
         telemetry_mode, frame, budget_limit_usd, budget_hard_limit, status,
         manifest_revision, manifest_source, manifest_used_tokens, manifest_observed_at,
         token_hash, created_at, updated_at
       ) VALUES ($1,$2,$3::jsonb,$4::jsonb,$5::jsonb,$6,$7,$8,$9::jsonb,$10,$11,'active',$12,'snapshot',$13,$14,$15,$16,$16)
       RETURNING *`,
      [
        id,
        workspaceId,
        JSON.stringify(input.agent),
        JSON.stringify([...new Set(input.pool_ids)]),
        JSON.stringify(input.acl_subjects),
        input.context_window_tokens,
        input.reserved_output_tokens,
        input.telemetry_mode,
        input.frame ? JSON.stringify(input.frame) : null,
        input.budget?.limit_usd ?? null,
        input.budget?.hard_limit ?? true,
        hasManifest ? 1 : 0,
        input.initial_manifest?.used_tokens ?? 0,
        hasManifest ? now : null,
        tokenHash,
        now,
      ]
    );
    if (input.initial_manifest) {
      await replaceManifestEntries(client, id, input.initial_manifest.entries, 1);
    }
    const session = await serializeSessionWithExtras(client, inserted.rows[0]!);
    return { session, session_token: token };
  });
  return result;
}

export async function getSession(auth: AuthContext, sessionId: string) {
  assertSessionAccess(auth, sessionId);
  const row = await loadSessionRow(pool, auth.workspaceId, sessionId);
  return serializeSessionWithExtras(pool, row);
}

export async function updateSession(auth: AuthContext, sessionId: string, patch: SessionPatchInput, expectedRevision: number) {
  requireAdmin(auth);
  return withTransaction(async (client) => {
    const current = await loadSessionRow(client, auth.workspaceId, sessionId, true);
    if (current.revision !== expectedRevision) {
      throw new AppError("REVISION_MISMATCH", `Session revision is ${current.revision}, got If-Match ${expectedRevision}`, 412, {
        current_revision: current.revision,
      });
    }
    const poolIds = patch.pool_ids ?? current.pool_ids;
    if (patch.pool_ids) {
      await assertSessionEligibleForPools(client, auth.workspaceId, current.agent, patch.pool_ids);
    }
    if (patch.frame !== undefined) {
      const leases = await client.query<{ count: string }>("SELECT COUNT(*)::text AS count FROM leases WHERE session_id = $1", [sessionId]);
      if (Number(leases.rows[0]?.count ?? 0) > 0) {
        throw conflict("FRAME_LOCKED", "frame can only be changed before the first lease");
      }
    }
    const frame = patch.frame !== undefined ? patch.frame : current.frame;
    const acl = patch.acl_subjects ?? current.acl_subjects;
    const limit =
      patch.budget && "limit_usd" in patch.budget ? patch.budget.limit_usd ?? null : current.budget_limit_usd;
    const hard = patch.budget?.hard_limit ?? current.budget_hard_limit;
    const updated = await client.query<SessionRow>(
      `UPDATE sessions SET
         pool_ids=$3::jsonb, acl_subjects=$4::jsonb, frame=$5::jsonb, budget_limit_usd=$6,
         budget_hard_limit=$7, revision=revision+1, updated_at=now()
       WHERE workspace_id=$1 AND id=$2 RETURNING *`,
      [auth.workspaceId, sessionId, JSON.stringify([...new Set(poolIds)]), JSON.stringify(acl), frame ? JSON.stringify(frame) : null, limit, hard]
    );
    return serializeSessionWithExtras(client, updated.rows[0]!);
  });
}

export async function closeSession(auth: AuthContext, sessionId: string, input: SessionCloseInput) {
  assertSessionAccess(auth, sessionId);
  const result = await withTransaction(async (client) => {
    const current = await loadSessionRow(client, auth.workspaceId, sessionId, true);
    if (current.status === "closed") return serializeSessionWithExtras(client, current);
    const active = await client.query<LeaseRow>(
      "SELECT * FROM leases WHERE workspace_id = $1 AND session_id = $2 AND status = 'active' FOR UPDATE",
      [auth.workspaceId, sessionId]
    );
    if (active.rows.length > 0 && !input.revoke_leases) {
      throw conflict("SESSION_LEASE_ACTIVE", "Session has active leases; finish them or close with revoke_leases=true", {
        active_lease_ids: active.rows.map((l) => l.id),
      });
    }
    const now = new Date();
    for (const lease of active.rows) {
      const task = await loadTaskRow(client, auth.workspaceId, lease.task_id, true);
      const poolRow = await loadPoolRow(client, auth.workspaceId, task.pool_id);
      await revokeActiveLeaseInTx(client, lease, task, poolRow, now, "session_closed");
    }
    const updated = await client.query<SessionRow>(
      `UPDATE sessions SET status='closed', closed_at=$3, updated_at=$3, revision=revision+1
        WHERE workspace_id=$1 AND id=$2 RETURNING *`,
      [auth.workspaceId, sessionId, now]
    );
    return serializeSessionWithExtras(client, updated.rows[0]!);
  });
  notifier.notify();
  return result;
}

export async function getManifest(auth: AuthContext, sessionId: string) {
  assertSessionAccess(auth, sessionId);
  const session = await loadSessionRow(pool, auth.workspaceId, sessionId);
  const entries = await pool.query<ManifestEntryRow>(
    "SELECT * FROM session_manifest_entries WHERE session_id = $1 ORDER BY artifact_id",
    [sessionId]
  );
  return serializeManifest(session, entries.rows);
}

export async function putManifest(auth: AuthContext, sessionId: string, input: ContextManifestPutInput) {
  assertSessionAccess(auth, sessionId);
  if (auth.type === "session" && ["gateway", "hooks", "sdk"].includes(input.source)) {
    throw forbidden("Session tokens cannot claim a gateway/hooks/sdk manifest source");
  }
  return withTransaction(async (client) => {
    const session = await loadSessionRow(client, auth.workspaceId, sessionId, true);
    if (session.status === "closed") throw conflict("SESSION_CLOSED", "Session is closed");
    if (input.base_revision !== session.manifest_revision) {
      throw conflict("MANIFEST_REVISION_CONFLICT", "base_revision does not match the current manifest revision", {
        current_revision: session.manifest_revision,
      });
    }
    await assertArtifactsExist(client, auth.workspaceId, input.entries.map((e) => e.artifact_id));
    const factor = input.source === "self_report" ? 0.5 : 1;
    await replaceManifestEntries(client, sessionId, input.entries, factor);
    const now = new Date();
    const observedAt = input.observed_at ? parseOptionalDate(input.observed_at) : now;
    const updated = await client.query<{ manifest_revision: number }>(
      `UPDATE sessions SET
         manifest_revision = manifest_revision + 1,
         manifest_source = $3,
         manifest_used_tokens = $4,
         manifest_observed_at = $5,
         updated_at = $6
       WHERE workspace_id=$1 AND id=$2 RETURNING manifest_revision`,
      [auth.workspaceId, sessionId, input.source, input.used_tokens, observedAt, now]
    );
    return { manifest_revision: updated.rows[0]!.manifest_revision };
  });
}

async function manifestVersionForReport(db: Queryable, workspaceId: string, artifactId: string, version?: string): Promise<{ version: string; tokens: number }> {
  const result = await db.query<{ current_version: string; size_tokens: number }>(
    "SELECT current_version, size_tokens FROM artifacts WHERE workspace_id = $1 AND id = $2",
    [workspaceId, artifactId]
  );
  const row = result.rows[0];
  if (!row) throw validationError("Unknown artifact id in report", { artifact_id: artifactId });
  return { version: version ?? row.current_version, tokens: row.size_tokens };
}

export async function applyContextEvents(
  auth: AuthContext,
  sessionId: string,
  input: { events: ContextEventInput[] },
  options: { sourceOverride?: string } = {}
) {
  assertSessionAccess(auth, sessionId);
  return withTransaction(async (client) => {
    const session = await loadSessionRow(client, auth.workspaceId, sessionId, true);
    if (session.status === "closed") throw conflict("SESSION_CLOSED", "Session is closed");
    const now = new Date();
    let manifestChanged = false;
    let resetManifestUsedTokens = false;
    let usageCost = 0;

    for (const event of input.events) {
      if (event.type === "artifacts_seen") {
        for (const item of event.artifacts) {
          const artifact = await client.query<{ id: string; size_tokens: number }>(
            "SELECT id, size_tokens FROM artifacts WHERE workspace_id = $1 AND id = $2",
            [auth.workspaceId, item.artifact_id]
          );
          const row = artifact.rows[0];
          if (!row) throw validationError("Unknown artifact id in event", { artifact_id: item.artifact_id });
          const cacheState = item.cache_state ?? "unknown";
          const confidence = item.cache_state ? (auth.type === "admin" ? 0.6 : 0.4) : 0;
          await client.query(
            `INSERT INTO session_manifest_entries
               (session_id, artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_read_at)
             VALUES ($1,$2,$3,'in_context',$4,$5,$6,$7,$8)
             ON CONFLICT (session_id, artifact_id) DO UPDATE SET
               version = EXCLUDED.version, state = 'in_context', position = EXCLUDED.position,
               tokens = EXCLUDED.tokens, cache_state = EXCLUDED.cache_state,
               cache_confidence = EXCLUDED.cache_confidence, last_read_at = EXCLUDED.last_read_at`,
            [sessionId, item.artifact_id, item.version, item.position ?? "unknown", item.tokens ?? row.size_tokens, cacheState, confidence, now]
          );
        }
        manifestChanged = true;
      } else if (event.type === "artifact_evicted") {
        await client.query(
          `UPDATE session_manifest_entries SET state='seen', cache_state='cold', cache_confidence=0
            WHERE session_id=$1 AND artifact_id = ANY($2::text[])`,
          [sessionId, event.artifact_ids]
        );
        manifestChanged = true;
      } else if (event.type === "compaction") {
        if (event.retained_artifact_ids === undefined) {
          await client.query(
            "UPDATE session_manifest_entries SET state='unknown', cache_state='cold', cache_confidence=0 WHERE session_id=$1",
            [sessionId]
          );
        } else {
          await client.query(
            `UPDATE session_manifest_entries SET state='unknown', cache_state='cold', cache_confidence=0
              WHERE session_id=$1 AND NOT (artifact_id = ANY($2::text[]))`,
            [sessionId, event.retained_artifact_ids]
          );
        }
        manifestChanged = true;
      } else if (event.type === "reset") {
        await client.query(
          "UPDATE session_manifest_entries SET state='unknown', cache_state='cold', cache_confidence=0 WHERE session_id=$1",
          [sessionId]
        );
        resetManifestUsedTokens = true;
        manifestChanged = true;
      } else if (event.type === "usage") {
        let taskId: string | null = null;
        if (event.lease_id) {
          const lease = await loadLeaseRow(client, auth.workspaceId, event.lease_id).catch(() => null);
          if (!lease) throw validationError("Unknown lease_id in usage event", { lease_id: event.lease_id });
          if (lease.session_id !== sessionId) throw validationError("lease_id belongs to another session", { lease_id: event.lease_id });
          taskId = lease.task_id;
        }
        const source = options.sourceOverride ?? (auth.type === "admin" ? "hooks" : "context_events");
        usageCost += await insertUsageRecord(client, {
          workspaceId: auth.workspaceId,
          session,
          leaseId: event.lease_id ?? null,
          taskId,
          usage: event.usage,
          source,
        });
      }
    }

    const newSource = options.sourceOverride ?? (auth.type === "admin" ? "hooks" : "self_report");
    const updated = await client.query<{ manifest_revision: number }>(
      `UPDATE sessions SET
         manifest_revision = manifest_revision + 1,
         manifest_source = CASE WHEN $3 THEN $4 ELSE manifest_source END,
         manifest_used_tokens = CASE WHEN $5 THEN 0 ELSE manifest_used_tokens END,
         manifest_observed_at = $6,
         updated_at = $6
       WHERE workspace_id=$1 AND id=$2 RETURNING manifest_revision`,
      [auth.workspaceId, sessionId, manifestChanged, newSource, resetManifestUsedTokens, now]
    );
    const spent = await getSessionSpent(client, auth.workspaceId, sessionId);
    return {
      accepted: input.events.length,
      manifest_revision: updated.rows[0]!.manifest_revision,
      estimated_cost_usd: roundUsd(usageCost),
      budget_spent_usd: spent,
    };
  });
}

export async function reportUsageForSession(auth: AuthContext, input: McpReportUsageInput) {
  if (auth.type !== "session") throw forbidden("This operation requires a session token");
  const session = await loadSessionRow(pool, auth.workspaceId, auth.sessionId);
  const events: ContextEventInput[] = [];
  if (input.artifacts_read?.length) {
    const artifacts = [];
    for (const item of input.artifacts_read) {
      const resolved = await manifestVersionForReport(pool, auth.workspaceId, item.artifact_id, item.version);
      artifacts.push({
        artifact_id: item.artifact_id,
        version: resolved.version,
        tokens: item.tokens ?? resolved.tokens,
      });
    }
    events.push({ type: "artifacts_seen", artifacts });
  }
  if (input.compaction) events.push({ type: "compaction", retained_artifact_ids: input.compaction.retained_artifact_ids });
  if (input.context_reset) events.push({ type: "reset" });
  if (input.usage) events.push({ type: "usage", lease_id: input.lease_id, usage: input.usage });
  if (events.length === 0) {
    throw validationError("At least one of usage, artifacts_read, compaction, or context_reset is required");
  }
  const sourceOverride = session.telemetry_mode === "tools" ? "tools" : "self_report";
  const result = await applyContextEvents(auth, auth.sessionId, { events }, { sourceOverride });
  return {
    accepted: true,
    manifest_revision: result.manifest_revision,
    estimated_cost_usd: result.estimated_cost_usd,
    budget_spent_usd: result.budget_spent_usd,
  };
}
