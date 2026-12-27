import { pool, withTransaction } from "../db.js";
import { notifier } from "../notifier.js";
import { forbidden, unprocessable, conflict, validationError, AppError } from "../errors.js";
import { type AuthContext } from "../auth.js";
import {
  IDEMPOTENCY_TTL_SECONDS,
  assertIdempotencyKeySource,
  payloadHash,
  runIdempotent,
} from "../idempotency.js";
import { newId } from "../utils.js";
import type {
  CompleteTaskInput,
  FailTaskInput,
  HeartbeatInput,
  ReleaseTaskInput,
  TaskVerificationInput,
} from "../schemas.js";
import type { LeaseRow, TaskRow } from "../domain/model.js";
import {
  closeExpiredLeaseInTx,
  expireLeaseIfDue,
  freeLeaseLocks,
  insertUsageRecord,
  invalidateManifestForLease,
  loadLeaseRow,
  loadPoolRow,
  loadSessionRow,
  loadTaskRow,
  unblockDependents,
} from "./lease-core.js";

type ServiceResult<T = Record<string, unknown>> = { status: number; body: T };

function stripRequestId<T extends { request_id?: string }>(input: T): Omit<T, "request_id"> {
  const { request_id: _ignored, ...payload } = input;
  return payload;
}

function assertOwner(auth: AuthContext, lease: LeaseRow): void {
  if (auth.type === "session" && lease.session_id !== auth.sessionId) {
    throw forbidden("You cannot access another session's lease", { lease_id: lease.id });
  }
}

async function assertActiveOrThrow(auth: AuthContext, workspaceId: string, leaseId: string, now = new Date()): Promise<LeaseRow> {
  const lease = await loadLeaseRow(pool, workspaceId, leaseId);
  assertOwner(auth, lease);
  if (lease.status === "active" && new Date(lease.expires_at).getTime() <= now.getTime()) {
    await expireLeaseIfDue(workspaceId, leaseId);
    throw new AppError("LEASE_EXPIRED", "Lease has expired", 409, { lease_id: leaseId, task_id: lease.task_id });
  }
  if (lease.status !== "active") throw leaseStateError(lease);
  return lease;
}

function leaseStateError(lease: Pick<LeaseRow, "id" | "task_id" | "status" | "close_reason">): AppError {
  if (lease.status === "expired" || (lease.status === "failed" && lease.close_reason === "lease_expired")) {
    return new AppError("LEASE_EXPIRED", "Lease has expired", 409, { lease_id: lease.id, task_id: lease.task_id });
  }
  if (lease.status === "revoked") {
    return new AppError("LEASE_REVOKED", "Lease was revoked", 409, { lease_id: lease.id, task_id: lease.task_id });
  }
  return new AppError("LEASE_NOT_ACTIVE", `Lease is not active (status=${lease.status})`, 409, {
    lease_id: lease.id,
    task_id: lease.task_id,
    lease_status: lease.status,
  });
}

async function expireInsideTxOrThrow(client: import("pg").PoolClient, lease: LeaseRow, task: TaskRow, now: Date): Promise<never> {
  if (lease.status !== "active" || new Date(lease.expires_at).getTime() > now.getTime()) {
    throw leaseStateError(lease);
  }
  await closeExpiredLeaseInTx(client, lease, task, now);
  throw new AppError("LEASE_EXPIRED", "Lease has expired", 409, { lease_id: lease.id, task_id: lease.task_id });
}

export async function heartbeatLease(
  auth: AuthContext,
  leaseId: string,
  input: HeartbeatInput,
  options: { requestId?: string } = {}
): Promise<ServiceResult> {
  const requestId = options.requestId ?? input.request_id;
  assertIdempotencyKeySource(requestId);
  const requestHash = payloadHash(stripRequestId(input));
  return runIdempotent({
    workspaceId: auth.workspaceId,
    scope: auth.type === "session" ? auth.sessionId : "admin",
    route: `/leases/${leaseId}/heartbeat`,
    key: requestId,
    requestHash,
    ttlSeconds: IDEMPOTENCY_TTL_SECONDS,
    fn: async () => {
      const initial = await loadLeaseRow(pool, auth.workspaceId, leaseId);
      assertOwner(auth, initial);
      if (initial.status === "active" && new Date(initial.expires_at).getTime() <= Date.now()) {
        await expireLeaseIfDue(auth.workspaceId, leaseId);
        throw new AppError("LEASE_EXPIRED", "Lease has expired", 409, { lease_id: leaseId, task_id: initial.task_id });
      }
      if (initial.status !== "active") throw leaseStateError(initial);

      const body = await withTransaction(async (client) => {
        const lease = await loadLeaseRow(client, auth.workspaceId, leaseId, true);
        assertOwner(auth, lease);
        if (lease.fencing_token !== input.fencing_token) {
          throw new AppError("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, {
            lease_id: leaseId,
            expected_fencing_token: lease.fencing_token,
          });
        }
        const task = await loadTaskRow(client, auth.workspaceId, lease.task_id, true);
        const now = new Date();
        if (lease.status !== "active") throw leaseStateError(lease);
        if (new Date(lease.expires_at).getTime() <= now.getTime()) {
          await expireInsideTxOrThrow(client, lease, task, now);
        }
        const poolRow = await loadPoolRow(client, auth.workspaceId, task.pool_id);
        const extendSeconds = input.extend_seconds ?? poolRow.lease_ttl_seconds;
        const maxExpiresMs = new Date(lease.max_expires_at).getTime();
        const currentExpiresMs = new Date(lease.expires_at).getTime();
        const wantedMs = Math.min(now.getTime() + extendSeconds * 1000, maxExpiresMs);
        const newExpires = new Date(Math.max(currentExpiresMs, wantedMs));
        await client.query("UPDATE leases SET expires_at = $3 WHERE workspace_id = $1 AND id = $2", [
          auth.workspaceId,
          leaseId,
          newExpires,
        ]);
        return {
          lease_id: lease.id,
          fencing_token: lease.fencing_token,
          status: "active" as const,
          expires_at: newExpires.toISOString(),
          max_expires_at: new Date(lease.max_expires_at).toISOString(),
        };
      });
      return { status: 200, body };
    },
  });
}

export async function completeLease(
  auth: AuthContext,
  leaseId: string,
  input: CompleteTaskInput,
  options: { requestId?: string } = {}
): Promise<ServiceResult> {
  const requestId = options.requestId ?? input.request_id;
  assertIdempotencyKeySource(requestId);
  const requestHash = payloadHash(stripRequestId(input));
  return runIdempotent({
    workspaceId: auth.workspaceId,
    scope: auth.type === "session" ? auth.sessionId : "admin",
    route: `/leases/${leaseId}/complete`,
    key: requestId,
    requestHash,
    ttlSeconds: IDEMPOTENCY_TTL_SECONDS,
    fn: async () => {
      await assertActiveOrThrow(auth, auth.workspaceId, leaseId);
      const result = await withTransaction(async (client) => {
        const lease = await loadLeaseRow(client, auth.workspaceId, leaseId, true);
        assertOwner(auth, lease);
        if (lease.fencing_token !== input.fencing_token) {
          throw new AppError("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, {
            lease_id: leaseId,
            expected_fencing_token: lease.fencing_token,
          });
        }
        const task = await loadTaskRow(client, auth.workspaceId, lease.task_id, true);
        const now = new Date();
        if (lease.status !== "active") throw leaseStateError(lease);
        if (new Date(lease.expires_at).getTime() <= now.getTime()) await expireInsideTxOrThrow(client, lease, task, now);

        const policy = task.verification;
        const checks = input.verification?.checks ?? [];
        if (policy.mode === "evidence") {
          const missing = policy.required_evidence.filter(
            (type) => !checks.some((c) => c.type === type && c.status === "passed")
          );
          const failedChecks = checks.filter((c) => c.status !== "passed").map((c) => c.name);
          if (missing.length > 0 || failedChecks.length > 0) {
            throw unprocessable("VERIFICATION_NOT_SATISFIED", "Required verification evidence is missing or failed", {
              missing_evidence: missing,
              failed_checks: failedChecks,
            });
          }
        }

        const session = await loadSessionRow(client, auth.workspaceId, lease.session_id);
        const awaitingVerification = policy.mode !== "evidence";
        const verificationId = awaitingVerification ? newId("ver") : null;

        if (awaitingVerification) {
          await client.query(
            `UPDATE leases SET status='submitted', close_reason='submitted' WHERE workspace_id=$1 AND id=$2`,
            [auth.workspaceId, lease.id]
          );
          await client.query(
            `INSERT INTO verifications (id, workspace_id, task_id, lease_id, mode, status, evidence, created_at, updated_at)
             VALUES ($1,$2,$3,$4,$5,'pending',$6::jsonb,$7,$7)`,
            [
              verificationId,
              auth.workspaceId,
              task.id,
              lease.id,
              policy.mode,
              JSON.stringify({
                summary: input.summary,
                checks,
                artifacts_touched: input.artifacts_touched ?? [],
              }),
              now,
            ]
          );
          await client.query(
            `UPDATE tasks SET status='verification_pending', avoid_session_id=NULL, updated_at=$3, revision=revision+1
              WHERE workspace_id=$1 AND id=$2`,
            [auth.workspaceId, task.id, now]
          );
        } else {
          await client.query(
            `UPDATE leases SET status='completed', close_reason='completed', closed_at=$3 WHERE workspace_id=$1 AND id=$2`,
            [auth.workspaceId, lease.id, now]
          );
          await client.query(
            `UPDATE tasks SET status='done', completed_at=$3, failed_at=NULL, avoid_session_id=NULL, updated_at=$3, revision=revision+1
              WHERE workspace_id=$1 AND id=$2`,
            [auth.workspaceId, task.id, now]
          );
        }

        await freeLeaseLocks(client, lease.id);
        await invalidateManifestForLease(client, {
          lease,
          task,
          extraArtifactIds: (input.artifacts_touched ?? []).map((a) => a.artifact_id).filter((x): x is string => Boolean(x)),
          extraRefs: (input.artifacts_touched ?? []).map((a) => a.ref).filter((x): x is string => Boolean(x)),
        });

        if (input.usage) {
          await insertUsageRecord(client, {
            workspaceId: auth.workspaceId,
            session,
            leaseId: lease.id,
            taskId: task.id,
            usage: input.usage,
            source: "complete_task",
          });
        }
        if (!awaitingVerification) await unblockDependents(client, auth.workspaceId, task.id);

        return {
          accepted: true,
          task_id: task.id,
          lease_id: lease.id,
          lease_status: awaitingVerification ? "submitted" : "completed",
          task_status: awaitingVerification ? "verification_pending" : "done",
          verification_id: verificationId,
          reason_codes: [awaitingVerification ? "AWAITING_EXTERNAL_VERIFICATION" : "EVIDENCE_SATISFIED"],
        };
      });
      notifier.notify();
      return { status: 200, body: result };
    },
  });
}

export async function failLease(
  auth: AuthContext,
  leaseId: string,
  input: FailTaskInput,
  options: { requestId?: string } = {}
): Promise<ServiceResult> {
  const requestId = options.requestId ?? input.request_id;
  assertIdempotencyKeySource(requestId);
  const requestHash = payloadHash(stripRequestId(input));
  return runIdempotent({
    workspaceId: auth.workspaceId,
    scope: auth.type === "session" ? auth.sessionId : "admin",
    route: `/leases/${leaseId}/fail`,
    key: requestId,
    requestHash,
    ttlSeconds: IDEMPOTENCY_TTL_SECONDS,
    fn: async () => {
      await assertActiveOrThrow(auth, auth.workspaceId, leaseId);
      const result = await withTransaction(async (client) => {
        const lease = await loadLeaseRow(client, auth.workspaceId, leaseId, true);
        assertOwner(auth, lease);
        if (lease.fencing_token !== input.fencing_token) {
          throw new AppError("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, {
            lease_id: leaseId,
            expected_fencing_token: lease.fencing_token,
          });
        }
        const task = await loadTaskRow(client, auth.workspaceId, lease.task_id, true);
        const now = new Date();
        if (lease.status !== "active") throw leaseStateError(lease);
        if (new Date(lease.expires_at).getTime() <= now.getTime()) await expireInsideTxOrThrow(client, lease, task, now);

        const failures = task.failures + 1;
        const retryRequested = input.retry_requested !== false;
        const retryScheduled = retryRequested && failures < task.max_failures;
        const reasonCodes: string[] = [];
        if (retryScheduled) {
          if (input.failure_class === "mechanical") reasonCodes.push("RETRY_SAME_SESSION");
          else if (input.failure_class === "approach" || input.failure_class === "context_lost") reasonCodes.push("RETRY_OTHER_SESSION");
          else reasonCodes.push("RETRY_QUEUED");
        } else if (!retryRequested) {
          reasonCodes.push("RETRY_NOT_REQUESTED");
        } else {
          reasonCodes.push("MAX_FAILURES_REACHED");
        }
        const avoidSession =
          retryScheduled && (input.failure_class === "approach" || input.failure_class === "context_lost") ? lease.session_id : null;

        await client.query(
          `UPDATE leases SET status='failed', close_reason=$3, closed_at=$4 WHERE workspace_id=$1 AND id=$2`,
          [auth.workspaceId, lease.id, `failed:${input.failure_class}`, now]
        );
        await freeLeaseLocks(client, lease.id);
        await invalidateManifestForLease(client, { lease, task });
        await client.query(
          `UPDATE tasks SET
             status=$3,
             failures=$4,
             avoid_session_id=$5,
             failed_at = CASE WHEN $3 = 'failed' THEN $6::timestamptz ELSE failed_at END,
             updated_at=$6,
             revision=revision+1
           WHERE workspace_id=$1 AND id=$2`,
          [auth.workspaceId, task.id, retryScheduled ? "ready" : "failed", failures, avoidSession, now]
        );
        return {
          accepted: true,
          task_id: task.id,
          lease_id: lease.id,
          lease_status: "failed",
          task_status: retryScheduled ? "ready" : "failed",
          failures,
          retry_scheduled: retryScheduled,
          reason_codes: reasonCodes,
        };
      });
      notifier.notify();
      return { status: 200, body: result };
    },
  });
}

export async function releaseLease(
  auth: AuthContext,
  leaseId: string,
  input: ReleaseTaskInput,
  options: { requestId?: string } = {}
): Promise<ServiceResult> {
  const requestId = options.requestId ?? input.request_id;
  assertIdempotencyKeySource(requestId);
  const requestHash = payloadHash(stripRequestId(input));
  return runIdempotent({
    workspaceId: auth.workspaceId,
    scope: auth.type === "session" ? auth.sessionId : "admin",
    route: `/leases/${leaseId}/release`,
    key: requestId,
    requestHash,
    ttlSeconds: IDEMPOTENCY_TTL_SECONDS,
    fn: async () => {
      await assertActiveOrThrow(auth, auth.workspaceId, leaseId);
      const result = await withTransaction(async (client) => {
        const lease = await loadLeaseRow(client, auth.workspaceId, leaseId, true);
        assertOwner(auth, lease);
        if (lease.fencing_token !== input.fencing_token) {
          throw new AppError("FENCING_TOKEN_MISMATCH", "fencing_token does not match the active lease", 409, {
            lease_id: leaseId,
            expected_fencing_token: lease.fencing_token,
          });
        }
        const task = await loadTaskRow(client, auth.workspaceId, lease.task_id, true);
        const now = new Date();
        if (lease.status !== "active") throw leaseStateError(lease);
        if (new Date(lease.expires_at).getTime() <= now.getTime()) await expireInsideTxOrThrow(client, lease, task, now);
        const poolRow = await loadPoolRow(client, auth.workspaceId, task.pool_id);

        const releases = task.releases + 1;
        const tooMany = releases > poolRow.max_releases_per_task;
        await client.query(
          `UPDATE leases SET status='released', close_reason=$3, closed_at=$4 WHERE workspace_id=$1 AND id=$2`,
          [auth.workspaceId, lease.id, `released:${input.reason}`, now]
        );
        await freeLeaseLocks(client, lease.id);
        await invalidateManifestForLease(client, { lease, task });
        await client.query(
          `UPDATE tasks SET
             status=$3,
             releases=$4,
             avoid_session_id=NULL,
             failed_at = CASE WHEN $3 = 'failed' THEN $5::timestamptz ELSE failed_at END,
             updated_at=$5,
             revision=revision+1
           WHERE workspace_id=$1 AND id=$2`,
          [auth.workspaceId, task.id, tooMany ? "failed" : "ready", releases, now]
        );
        return {
          accepted: true,
          task_id: task.id,
          lease_id: lease.id,
          lease_status: "released",
          task_status: tooMany ? "failed" : "ready",
          releases,
          reason_codes: [tooMany ? "TOO_MANY_RELEASES" : "RELEASED"],
        };
      });
      notifier.notify();
      return { status: 200, body: result };
    },
  });
}

export async function verifyTask(
  workspaceId: string,
  taskId: string,
  input: TaskVerificationInput
): Promise<ServiceResult> {
  if (input.status === "passed" && (input.checks ?? []).some((c) => c.status !== "passed")) {
    throw validationError("passed verification cannot contain failed checks");
  }
  const result = await withTransaction(async (client) => {
    const task = await loadTaskRow(client, workspaceId, taskId, true);
    if (task.status !== "verification_pending") {
      throw conflict("VERIFICATION_NOT_PENDING", `Task is not awaiting verification (status=${task.status})`, {
        task_id: taskId,
        status: task.status,
      });
    }
    const leaseRes = await client.query<LeaseRow>(
      `SELECT * FROM leases
        WHERE workspace_id=$1 AND task_id=$2 AND status='submitted'
        ORDER BY acquired_at DESC LIMIT 1 FOR UPDATE`,
      [workspaceId, taskId]
    );
    const lease = leaseRes.rows[0];
    if (!lease) throw conflict("VERIFICATION_NOT_PENDING", "No submitted lease is awaiting verification", { task_id: taskId });
    const verRes = await client.query<{ id: string }>(
      `SELECT id FROM verifications
        WHERE workspace_id=$1 AND task_id=$2 AND lease_id=$3 AND status='pending'
        ORDER BY created_at DESC LIMIT 1 FOR UPDATE`,
      [workspaceId, taskId, lease.id]
    );
    const verificationId = verRes.rows[0]?.id;
    if (!verificationId) {
      throw conflict("VERIFICATION_NOT_PENDING", "No pending verification record found", { task_id: taskId, lease_id: lease.id });
    }
    const now = new Date();
    const evidence = {
      summary: input.summary ?? null,
      evidence_refs: input.evidence_refs ?? [],
      checks: input.checks ?? [],
      reviewer: input.reviewer ?? null,
    };
    await client.query(
      `UPDATE verifications SET status=$3, evidence = evidence || $4::jsonb, reviewer=$5, updated_at=$6
        WHERE workspace_id=$1 AND id=$2`,
      [verificationId, workspaceId, input.status, JSON.stringify(evidence), input.reviewer ?? null, now]
    );

    if (input.status === "passed") {
      await client.query(
        `UPDATE leases SET status='completed', close_reason='verified', closed_at=$3 WHERE workspace_id=$1 AND id=$2`,
        [workspaceId, lease.id, now]
      );
      await freeLeaseLocks(client, lease.id);
      await client.query(
        `UPDATE tasks SET status='done', completed_at=$3, failed_at=NULL, avoid_session_id=NULL, updated_at=$3, revision=revision+1
          WHERE workspace_id=$1 AND id=$2`,
        [workspaceId, task.id, now]
      );
      await unblockDependents(client, workspaceId, task.id);
      return {
        status: 200,
        body: {
          task_id: task.id,
          status: "passed",
          task_status: "done",
          lease_id: lease.id,
          lease_status: "completed",
        },
      };
    }

    const failures = task.failures + 1;
    const failedTask = failures >= task.max_failures;
    await client.query(
      `UPDATE leases SET status='failed', close_reason='verification_failed', closed_at=$3 WHERE workspace_id=$1 AND id=$2`,
      [workspaceId, lease.id, now]
    );
    await client.query(
      `UPDATE tasks SET
         status=$3, failures=$4, avoid_session_id=NULL,
         failed_at = CASE WHEN $3='failed' THEN $5::timestamptz ELSE failed_at END,
         updated_at=$5, revision=revision+1
       WHERE workspace_id=$1 AND id=$2`,
      [workspaceId, task.id, failedTask ? "failed" : "ready", failures, now]
    );
    return {
      status: 200,
      body: {
        task_id: task.id,
        status: "failed",
        task_status: failedTask ? "failed" : "ready",
        lease_id: lease.id,
        lease_status: "failed",
        failures,
        reason_codes: ["VERIFICATION_FAILED"],
      },
    };
  });
  notifier.notify();
  return result;
}
