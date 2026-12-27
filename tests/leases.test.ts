import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { makeApi, resetDb, sleep, startTestServer, type TestApi } from "./helpers.js";
import { expireDueLeases } from "../src/services/lease-core.js";

let api: TestApi;
let closeServer: () => Promise<void>;

beforeAll(async () => {
  const started = await startTestServer();
  api = makeApi(started.baseUrl);
  closeServer = started.close;
});

afterAll(async () => {
  await closeServer();
});

beforeEach(async () => {
  await resetDb();
});

async function seedHot(overrides: { pool?: Record<string, unknown>; task?: Record<string, unknown>; session?: Record<string, unknown> } = {}) {
  const foo = await api.artifact("repo://shop/foo.go", "v1", { size_tokens: 1800 });
  const pool = await api.pool(overrides.pool ?? {});
  const task = await api.task(pool.id, {
    title: "Task for lease tests",
    priority: 70,
    value: 3,
    context_needs: [{ artifact_id: foo.artifact.id, necessity: "must", operation: "read" }],
    verification: { mode: "evidence", required_evidence: ["tests"] },
    ...(overrides.task ?? {}),
  });
  const created = await api.session([pool.id], {
    initial_manifest: {
      used_tokens: 1800,
      entries: [
        { artifact_id: foo.artifact.id, version: "v1", state: "in_context", position: "prefix", tokens: 1800, cache: { state: "hot", confidence: 0.9 } },
      ],
    },
    ...(overrides.session ?? {}),
  });
  return { foo, pool, task, token: created.session_token, sid: created.session.id };
}

describe("leases, verification and idempotency", () => {
  it("replays next_task with the same request_id, enforces evidence, and replays complete_task", async () => {
    const { token, sid, task } = await seedHot();
    const first = await api.nextTask(token, sid, {}, { "Idempotency-Key": "idem-next-1" });
    expect(first.status).toBe(200);
    expect(first.body.result).toBe("task");
    expect(first.body.task.id).toBe(task.id);

    const replayNext = await api.nextTask(token, sid, {}, { "Idempotency-Key": "idem-next-1" });
    expect(replayNext.status).toBe(200);
    expect(replayNext.body).toEqual(first.body);

    const concurrent = await api.nextTask(token, sid, {}, { "Idempotency-Key": "idem-next-2" });
    expect(concurrent.status).toBe(409);
    expect(concurrent.body.error.code).toBe("LEASE_LIMIT_REACHED");

    const lease = first.body.lease;
    const completeBody = {
      fencing_token: lease.fencing_token,
      summary: "tests written",
      verification: { checks: [{ name: "go test ./...", type: "tests", status: "passed" }] },
      usage: {
        uncached_input_tokens: 1200,
        cache_read_input_tokens: 48200,
        cache_write_input_tokens: 2100,
        output_tokens: 3400,
      },
    };
    const missingEvidence = await api.request("POST", `/v1/leases/${lease.id}/complete`, {
      token,
      body: { fencing_token: lease.fencing_token, summary: "no evidence" },
      headers: { "Idempotency-Key": "idem-complete-missing" },
    });
    expect(missingEvidence.status).toBe(422);
    expect(missingEvidence.body.error.code).toBe("VERIFICATION_NOT_SATISFIED");
    expect(missingEvidence.body.error.details.missing_evidence).toEqual(["tests"]);

    const stillActive = await api.request("GET", `/v1/leases/${lease.id}`, { token });
    expect(stillActive.body.status).toBe("active");

    const complete = await api.request("POST", `/v1/leases/${lease.id}/complete`, {
      token,
      body: completeBody,
      headers: { "Idempotency-Key": "idem-complete-1" },
    });
    expect(complete.status).toBe(200);
    expect(complete.body).toEqual(
      expect.objectContaining({
        accepted: true,
        task_id: task.id,
        lease_id: lease.id,
        lease_status: "completed",
        task_status: "done",
        verification_id: null,
        reason_codes: ["EVIDENCE_SATISFIED"],
      })
    );

    const replayComplete = await api.request("POST", `/v1/leases/${lease.id}/complete`, {
      token,
      body: completeBody,
      headers: { "Idempotency-Key": "idem-complete-1" },
    });
    expect(replayComplete.status).toBe(200);
    expect(replayComplete.body).toEqual(complete.body);

    const differentKey = await api.request("POST", `/v1/leases/${lease.id}/complete`, {
      token,
      body: completeBody,
      headers: { "Idempotency-Key": "idem-complete-2" },
    });
    expect(differentKey.status).toBe(409);
    expect(differentKey.body.error.code).toBe("LEASE_NOT_ACTIVE");

    const taskRes = await api.request("GET", `/v1/tasks/${task.id}`);
    expect(taskRes.body.status).toBe("done");
    expect(taskRes.body.attempts_started).toBe(1);
    expect(taskRes.body.failures).toBe(0);
  });

  it("extends a lease with heartbeat but caps expiry at max_expires_at", async () => {
    const { token, sid } = await seedHot({ pool: { lease_ttl_seconds: 2, lease_max_seconds: 3 } });
    const next = await api.nextTask(token, sid, {}, { "Idempotency-Key": "hb-next" });
    const lease = next.body.lease;
    const heartbeat = await api.request("POST", `/v1/leases/${lease.id}/heartbeat`, {
      token,
      body: { fencing_token: lease.fencing_token, extend_seconds: 100 },
      headers: { "Idempotency-Key": "hb-1" },
    });
    expect(heartbeat.status).toBe(200);
    expect(heartbeat.body.fencing_token).toBe(lease.fencing_token);
    expect(new Date(heartbeat.body.expires_at).getTime()).toBeLessThanOrEqual(new Date(heartbeat.body.max_expires_at).getTime());
    expect(heartbeat.body.expires_at).toBe(heartbeat.body.max_expires_at);

    const badFence = await api.request("POST", `/v1/leases/${lease.id}/heartbeat`, {
      token,
      body: { fencing_token: lease.fencing_token + 1, extend_seconds: 1 },
    });
    expect(badFence.status).toBe(409);
    expect(badFence.body.error.code).toBe("FENCING_TOKEN_MISMATCH");
  });

  it("sweeps an expired lease, rejects the late completion, and fences the next attempt", async () => {
    const { token, sid, task } = await seedHot({ pool: { lease_ttl_seconds: 1, lease_max_seconds: 2 } });
    const first = await api.nextTask(token, sid, {}, { "Idempotency-Key": "exp-next-1" });
    const oldLease = first.body.lease;
    await sleep(1150);
    const swept = await expireDueLeases();
    expect(swept).toBeGreaterThanOrEqual(1);

    const oldLeaseRes = await api.request("GET", `/v1/leases/${oldLease.id}`, { token });
    expect(oldLeaseRes.body.status).toBe("expired");
    const taskAfterExpiry = await api.request("GET", `/v1/tasks/${task.id}`);
    expect(taskAfterExpiry.body.status).toBe("ready");
    expect(taskAfterExpiry.body.failures).toBe(1);

    const late = await api.request("POST", `/v1/leases/${oldLease.id}/complete`, {
      token,
      body: {
        fencing_token: oldLease.fencing_token,
        summary: "too late",
        verification: { checks: [{ name: "tests", type: "tests", status: "passed" }] },
      },
    });
    expect(late.status).toBe(409);
    expect(late.body.error.code).toBe("LEASE_EXPIRED");

    const second = await api.nextTask(token, sid, {}, { "Idempotency-Key": "exp-next-2" });
    expect(second.status).toBe(200);
    expect(second.body.result).toBe("task");
    expect(second.body.lease.attempt).toBe(2);
    expect(second.body.lease.fencing_token).toBeGreaterThan(oldLease.fencing_token);

    const oldFence = await api.request("POST", `/v1/leases/${oldLease.id}/complete`, {
      token,
      body: {
        fencing_token: oldLease.fencing_token,
        summary: "old fence",
        verification: { checks: [{ name: "tests", type: "tests", status: "passed" }] },
      },
    });
    expect(oldFence.status).toBe(409);
    expect(oldFence.body.error.code).toBe("LEASE_EXPIRED");

    const newComplete = await api.request("POST", `/v1/leases/${second.body.lease.id}/complete`, {
      token,
      body: {
        fencing_token: second.body.lease.fencing_token,
        summary: "done on retry",
        verification: { checks: [{ name: "tests", type: "tests", status: "passed" }] },
      },
    });
    expect(newComplete.status).toBe(200);
    expect(newComplete.body.task_status).toBe("done");
  });

  it("retries mechanical failures on the same session and avoids that session after approach failures", async () => {
    const { token, sid, task, pool } = await seedHot({ pool: { per_session_max_leases: 1, max_active_leases: 3 } });
    const aNext = await api.nextTask(token, sid, {}, { "Idempotency-Key": "fail-next-1" });
    const lease1 = aNext.body.lease;
    const fail1 = await api.request("POST", `/v1/leases/${lease1.id}/fail`, {
      token,
      body: { fencing_token: lease1.fencing_token, failure_class: "mechanical", summary: "lint error", retry_requested: true },
      headers: { "Idempotency-Key": "fail-1" },
    });
    expect(fail1.status).toBe(200);
    expect(fail1.body).toEqual(
      expect.objectContaining({
        task_status: "ready",
        lease_status: "failed",
        failures: 1,
        retry_scheduled: true,
        reason_codes: ["RETRY_SAME_SESSION"],
      })
    );

    const aRetry = await api.nextTask(token, sid, {}, { "Idempotency-Key": "fail-next-2" });
    expect(aRetry.body.result).toBe("task");
    expect(aRetry.body.task.id).toBe(task.id);
    expect(aRetry.body.lease.attempt).toBe(2);
    const lease2 = aRetry.body.lease;
    const fail2 = await api.request("POST", `/v1/leases/${lease2.id}/fail`, {
      token,
      body: { fencing_token: lease2.fencing_token, failure_class: "approach", summary: "wrong approach" },
    });
    expect(fail2.status).toBe(200);
    expect(fail2.body.reason_codes).toEqual(["RETRY_OTHER_SESSION"]);
    expect(fail2.body.task_status).toBe("ready");

    const sessionB = await api.session([pool.id], {
      agent: {
        key: "test-agent",
        name: "agent-b",
        capabilities: ["repo:shop", "lang:go", "testing"],
        provider: "anthropic",
        model: "claude-test",
      },
    });
    const bNext = await api.nextTask(sessionB.session_token, sessionB.session.id, {}, { "Idempotency-Key": "b-next-1" });
    expect(bNext.body.result).toBe("task");
    expect(bNext.body.task.id).toBe(task.id);
    expect(bNext.body.lease.attempt).toBe(3);
    const lease3 = bNext.body.lease;
    const fail3 = await api.request("POST", `/v1/leases/${lease3.id}/fail`, {
      token: sessionB.session_token,
      body: { fencing_token: lease3.fencing_token, failure_class: "approach", summary: "third failure" },
    });
    expect(fail3.status).toBe(200);
    expect(fail3.body.task_status).toBe("failed");
    expect(fail3.body.failures).toBe(3);
    expect(fail3.body.reason_codes).toEqual(["MAX_FAILURES_REACHED"]);
    const taskRes = await api.request("GET", `/v1/tasks/${task.id}`);
    expect(taskRes.body.status).toBe("failed");
  });

  it("does not count release as failure and fails a task after too many releases", async () => {
    const { token, sid, task } = await seedHot({ pool: { max_releases_per_task: 1 } });
    const next = await api.nextTask(token, sid, {}, { "Idempotency-Key": "rel-next-1" });
    const lease1 = next.body.lease;
    const release = await api.request("POST", `/v1/leases/${lease1.id}/release`, {
      token,
      body: { fencing_token: lease1.fencing_token, reason: "budget", summary: "out of budget" },
    });
    expect(release.status).toBe(200);
    expect(release.body).toEqual(
      expect.objectContaining({ lease_status: "released", task_status: "ready", releases: 1, reason_codes: ["RELEASED"] })
    );
    const taskMid = await api.request("GET", `/v1/tasks/${task.id}`);
    expect(taskMid.body.failures).toBe(0);

    const next2 = await api.nextTask(token, sid, {}, { "Idempotency-Key": "rel-next-2" });
    const lease2 = next2.body.lease;
    const release2 = await api.request("POST", `/v1/leases/${lease2.id}/release`, {
      token,
      body: { fencing_token: lease2.fencing_token, reason: "other" },
    });
    expect(release2.status).toBe(200);
    expect(release2.body.task_status).toBe("failed");
    expect(release2.body.reasons ?? release2.body.reason_codes).toEqual(["TOO_MANY_RELEASES"]);
  });

  it("supports external verification: submitted lease frees the session, passed -> done, failed -> requeue/fail", async () => {
    const foo = await api.artifact("repo://shop/ext.go", "v1", { size_tokens: 500 });
    const pool = await api.pool({ per_session_max_leases: 1, max_active_leases: 3, default_max_failures: 2 });
    const externalTask = await api.task(pool.id, {
      title: "External verify",
      context_needs: [{ artifact_id: foo.artifact.id, necessity: "must", operation: "read" }],
      verification: { mode: "external", required_evidence: [] },
    });
    const otherTask = await api.task(pool.id, { title: "Other task after submit", priority: 10 });
    const created = await api.session([pool.id]);
    const token = created.session_token;
    const sid = created.session.id;

    const first = await api.nextTask(token, sid, {}, { "Idempotency-Key": "ext-next-1" });
    expect(first.body.task.id).toBe(externalTask.id);
    const lease1 = first.body.lease;
    const submitted = await api.request("POST", `/v1/leases/${lease1.id}/complete`, {
      token,
      body: { fencing_token: lease1.fencing_token, summary: "implemented; CI pending" },
      headers: { "Idempotency-Key": "ext-complete-1" },
    });
    expect(submitted.status).toBe(200);
    expect(submitted.body).toEqual(
      expect.objectContaining({
        lease_status: "submitted",
        task_status: "verification_pending",
        verification_id: expect.any(String),
      })
    );

    // Submitted lease no longer counts as active for per_session_max_leases.
    const second = await api.nextTask(token, sid, {}, { "Idempotency-Key": "ext-next-2" });
    expect(second.status).toBe(200);
    expect(second.body.result).toBe("task");
    const secondLease = second.body.lease;

    const pass = await api.request("POST", `/v1/tasks/${externalTask.id}/verifications`, {
      body: { status: "passed", summary: "CI green", evidence_refs: ["ci://run/1"] },
    });
    expect(pass.status).toBe(200);
    expect(pass.body).toEqual(
      expect.objectContaining({ task_status: "done", lease_status: "completed", lease_id: lease1.id, status: "passed" })
    );
    const again = await api.request("POST", `/v1/tasks/${externalTask.id}/verifications`, {
      body: { status: "passed", summary: "duplicate" },
    });
    expect(again.status).toBe(409);
    expect(again.body.error.code).toBe("VERIFICATION_NOT_PENDING");

    // Second task: failed verification should requeue once, then fail on max_failures=2.
    const submit2 = await api.request("POST", `/v1/leases/${secondLease.id}/complete`, {
      token,
      body: { fencing_token: secondLease.fencing_token, summary: "done" },
    });
    // secondTask is the other task with evidence mode, so missing evidence is rejected.
    expect(submit2.status).toBe(422);
    const otherDone = await api.request("POST", `/v1/leases/${secondLease.id}/complete`, {
      token,
      body: {
        fencing_token: secondLease.fencing_token,
        summary: "done with evidence",
        verification: { checks: [{ name: "tests", type: "tests", status: "passed" }] },
      },
    });
    expect(otherDone.status).toBe(200);
    expect(otherDone.body.task_status).toBe("done");

    // Re-run a failed external verification on a fresh task to test requeue/fail semantics.
    const failTask = await api.task(pool.id, {
      title: "External verify fails",
      context_needs: [{ artifact_id: foo.artifact.id, necessity: "must", operation: "read" }],
      verification: { mode: "external", required_evidence: [] },
    });
    // per_session limit is free now; pool has capacity.
    const third = await api.nextTask(token, sid, {}, { "Idempotency-Key": "ext-next-3" });
    expect(third.body.task.id).toBe(failTask.id);
    const lease3 = third.body.lease;
    const submit3 = await api.request("POST", `/v1/leases/${lease3.id}/complete`, {
      token,
      body: { fencing_token: lease3.fencing_token, summary: "maybe wrong" },
    });
    expect(submit3.body.task_status).toBe("verification_pending");
    const failed = await api.request("POST", `/v1/tasks/${failTask.id}/verifications`, {
      body: { status: "failed", summary: "CI red" },
    });
    expect(failed.status).toBe(200);
    expect(failed.body).toEqual(
      expect.objectContaining({
        task_status: "ready",
        lease_status: "failed",
        failures: 1,
        reason_codes: ["VERIFICATION_FAILED"],
      })
    );
    const retry = await api.nextTask(token, sid, {}, { "Idempotency-Key": "ext-next-4" });
    expect(retry.body.task.id).toBe(failTask.id);
    expect(retry.body.lease.attempt).toBe(2);
    const lease4 = retry.body.lease;
    const submit4 = await api.request("POST", `/v1/leases/${lease4.id}/complete`, {
      token,
      body: { fencing_token: lease4.fencing_token, summary: "second try" },
    });
    expect(submit4.body.task_status).toBe("verification_pending");
    const failed2 = await api.request("POST", `/v1/tasks/${failTask.id}/verifications`, {
      body: { status: "failed", summary: "CI red again" },
    });
    expect(failed2.body.task_status).toBe("failed");
    expect(failed2.body.failures).toBe(2);
  });
});
