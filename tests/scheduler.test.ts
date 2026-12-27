import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { makeApi, resetDb, sleep, startTestServer, type TestApi } from "./helpers.js";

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

describe("scheduler HTTP API", () => {
  it("prefers a hot low-delta task over a higher-priority cold task, then returns a task with a minimal delta", async () => {
    const foo = await api.artifact("repo://shop/foo.go", "v1", { size_tokens: 1800 });
    const test = await api.artifact("repo://shop/foo_test.go", "v1", { size_tokens: 2100 });
    const bar = await api.artifact("repo://shop/bar.go", "v1", { size_tokens: 20000 });
    const pool = await api.pool();
    const cold = await api.task(pool.id, {
      title: "Cold unrelated task",
      priority: 95,
      value: 4,
      context_needs: [{ artifact_id: bar.artifact.id, necessity: "must", operation: "read" }],
    });
    const hot = await api.task(pool.id, {
      title: "Hot foo tests",
      priority: 55,
      value: 3,
      acceptance_criteria: ["go test ./... passes"],
      context_needs: [
        { artifact_id: foo.artifact.id, necessity: "must", operation: "read" },
        { artifact_id: test.artifact.id, necessity: "must", operation: "edit" },
      ],
    });
    const created = await api.session([pool.id], {
      initial_manifest: {
        used_tokens: 1800,
        entries: [
          {
            artifact_id: foo.artifact.id,
            version: "v1",
            state: "in_context",
            position: "prefix",
            tokens: 1800,
            cache: { state: "hot", confidence: 0.8 },
          },
        ],
      },
    });
    const token = created.session_token;
    const sid = created.session.id;

    const next = await api.nextTask(token, sid, {}, { "Idempotency-Key": "next-1" });
    expect(next.status).toBe(200);
    expect(next.body.result).toBe("task");
    expect(next.body.task.id).toBe(hot.id);
    expect(next.body.task.id).not.toBe(cold.id);
    expect(next.body.reason_codes).toEqual(expect.arrayContaining(["AFFINITY_HOT", "LOW_DELTA"]));
    expect(next.body.context_delta.already_available).toEqual([
      expect.objectContaining({ artifact_id: foo.artifact.id, version: "v1", cache: "hot" }),
    ]);
    expect(next.body.context_delta.must_read).toEqual([
      expect.objectContaining({ artifact_id: test.artifact.id, version: "v1", tokens: 2100 }),
    ]);
    expect(next.body.context_delta.do_not_reload).toEqual([{ artifact_id: foo.artifact.id, version: "v1" }]);
    expect(next.body.context_delta.estimated_new_context_tokens).toBe(2100);
    expect(next.body.lease.attempt).toBe(1);
    expect(next.body.lease.fencing_token).toBe(1);
    expect(next.body.lease.pinned_artifacts).toEqual(
      expect.arrayContaining([
        { artifact_id: foo.artifact.id, version: "v1" },
        { artifact_id: test.artifact.id, version: "v1" },
      ])
    );

    const decision = await api.request("GET", `/v1/decisions/${next.body.decision_id}`, { token: token });
    expect(decision.status).toBe(200);
    expect(decision.body.result).toBe("leased");
    expect(decision.body.selected_task_id).toBe(hot.id);
    expect(decision.body.candidates[0]).toEqual(
      expect.objectContaining({ task_id: hot.id, chosen: true, rank: 1 })
    );
    expect(decision.body.candidates[0].components).toEqual(
      expect.objectContaining({
        value: expect.any(Number),
        p_success: expect.any(Number),
        cost_add_usd: expect.any(Number),
        cost_carry_usd: expect.any(Number),
        cost_compute_usd: expect.any(Number),
        cost_rework_usd: expect.any(Number),
        risk_penalty_usd: expect.any(Number),
      })
    );
    expect(decision.body.candidates.length).toBeLessThanOrEqual(3);

    // per_session_max_leases = 1: a second request while the lease is active is rejected.
    const second = await api.nextTask(token, sid, {}, { "Idempotency-Key": "next-2" });
    expect(second.status).toBe(409);
    expect(second.body.error.code).toBe("LEASE_LIMIT_REACHED");
    expect(second.body.error.details.active_lease_ids).toEqual([next.body.lease.id]);
  });

  it("applies the locality gate: without reusable context it falls back to priority instead of context scoring", async () => {
    const unrelated = await api.artifact("repo://shop/unrelated.go", "v1", { size_tokens: 500 });
    const bigCold = await api.artifact("repo://shop/big.go", "v1", { size_tokens: 5000 });
    const smallCold = await api.artifact("repo://shop/small.go", "v1", { size_tokens: 500 });
    const pool = await api.pool();
    const highPriority = await api.task(pool.id, {
      title: "High priority, expensive context",
      priority: 90,
      value: 1,
      context_needs: [{ artifact_id: bigCold.artifact.id, necessity: "must", operation: "read" }],
    });
    const highValue = await api.task(pool.id, {
      title: "Low priority, cheap context, high value",
      priority: 30,
      value: 10,
      context_needs: [{ artifact_id: smallCold.artifact.id, necessity: "must", operation: "read" }],
    });
    const created = await api.session([pool.id], {
      initial_manifest: {
        used_tokens: 500,
        entries: [
          {
            artifact_id: unrelated.artifact.id,
            version: "v1",
            state: "in_context",
            position: "history",
            tokens: 500,
            cache: { state: "hot", confidence: 0.9 },
          },
        ],
      },
    });
    const next = await api.nextTask(created.session_token, created.session.id, {}, { "Idempotency-Key": "gate-next" });
    expect(next.status).toBe(200);
    expect(next.body.result).toBe("task");
    expect(next.body.task.id).toBe(highPriority.id);
    expect(next.body.task.id).not.toBe(highValue.id);
    expect(next.body.reason_codes).toEqual(expect.arrayContaining(["FALLBACK_PRIORITY", "LOCALITY_GATE_FALLBACK"]));
    expect(next.body.context_delta.already_available).toEqual([]);
    expect(next.body.context_delta.must_read[0].artifact_id).toBe(bigCold.artifact.id);
  });

  it("long-polls until a task is created and then wakes up", async () => {
    const pool = await api.pool();
    const created = await api.session([pool.id]);
    const token = created.session_token;
    const sid = created.session.id;

    const pending = api.nextTask(token, sid, { wait_seconds: 3 }, { "Idempotency-Key": "next-longpoll" });
    await sleep(300);
    const task = await api.task(pool.id, { title: "Created while waiting" });
    const result = await pending;
    expect(result.status).toBe(200);
    expect(result.body.result).toBe("task");
    expect(result.body.task.id).toBe(task.id);
    expect(result.body.lease.task_id).toBe(task.id);
  });

  it("returns no_task with WAIT_TIMEOUT when no task appears during the wait", async () => {
    const pool = await api.pool();
    const created = await api.session([pool.id]);
    const result = await api.nextTask(created.session_token, created.session.id, { wait_seconds: 1 });
    expect(result.status).toBe(200);
    expect(result.body.result).toBe("no_task");
    expect(result.body.reason_codes).toContain("WAIT_TIMEOUT");
    expect(result.body.reason_codes).toContain("NO_READY_TASKS");
    expect(result.body.retry_after_ms).toBeGreaterThanOrEqual(1000);
    expect(result.body.retry_after_ms).toBeLessThanOrEqual(60000);
  });

  it("serializes overlapping write scopes across sessions and releases locks when the lease is released", async () => {
    const pool = await api.pool({ max_active_leases: 4, per_session_max_leases: 1 });
    const t1 = await api.task(pool.id, { title: "Write shared 1", write_scope: ["repo://shop/shared.go"], priority: 70 });
    const t2 = await api.task(pool.id, { title: "Write shared 2", write_scope: ["repo://shop/shared.go"], priority: 60 });
    const a = await api.session([pool.id]);
    const b = await api.session([pool.id]);

    const first = await api.nextTask(a.session_token, a.session.id, {}, { "Idempotency-Key": "a-next-1" });
    expect(first.status).toBe(200);
    expect(first.body.result).toBe("task");
    expect([t1.id, t2.id]).toContain(first.body.task.id);

    const blocked = await api.nextTask(b.session_token, b.session.id, {}, { "Idempotency-Key": "b-next-1" });
    expect(blocked.status).toBe(200);
    expect(blocked.body.result).toBe("no_task");
    expect(blocked.body.reason_codes).toContain("PATH_LOCKS_BLOCKED");

    const lease = first.body.lease;
    const release = await api.request("POST", `/v1/leases/${lease.id}/release`, {
      token: a.session_token,
      body: { fencing_token: lease.fencing_token, reason: "other", summary: "yielding" },
      headers: { "Idempotency-Key": "a-release-1" },
    });
    expect(release.status).toBe(200);
    expect(release.body.lease_status).toBe("released");
    expect(release.body.task_status).toBe("ready");

    const afterRelease = await api.nextTask(b.session_token, b.session.id, {}, { "Idempotency-Key": "b-next-2" });
    expect(afterRelease.status).toBe(200);
    expect(afterRelease.body.result).toBe("task");
    expect([t1.id, t2.id]).toContain(afterRelease.body.task.id);
  });

  it("returns must_refresh for an outdated manifest version and invalidates write scope after completion", async () => {
    const fooV1 = await api.artifact("repo://shop/foo.go", "v1", { size_tokens: 1800 });
    await api.artifact("repo://shop/foo.go", "v2", { size_tokens: 1900 });
    const pool = await api.pool();
    const task = await api.task(pool.id, {
      title: "Edit foo.go",
      context_needs: [{ artifact_id: fooV1.artifact.id, necessity: "must", operation: "edit" }],
    });
    const created = await api.session([pool.id], {
      initial_manifest: {
        used_tokens: 1800,
        entries: [
          {
            artifact_id: fooV1.artifact.id,
            version: "v1",
            state: "in_context",
            position: "prefix",
            tokens: 1800,
            cache: { state: "hot", confidence: 0.9 },
          },
        ],
      },
    });
    const token = created.session_token;
    const sid = created.session.id;

    const next = await api.nextTask(token, sid, {}, { "Idempotency-Key": "stale-next-1" });
    expect(next.status).toBe(200);
    expect(next.body.result).toBe("task");
    expect(next.body.task.id).toBe(task.id);
    expect(next.body.context_delta.already_available).toEqual([]);
    expect(next.body.context_delta.must_refresh).toEqual([
      expect.objectContaining({
        artifact_id: fooV1.artifact.id,
        from_version: "v1",
        to_version: "v2",
        tokens: 400,
      }),
    ]);
    expect(next.body.context_delta.must_read).toEqual([]);
    expect(next.body.context_delta.estimated_new_context_tokens).toBe(400);
    expect(next.body.lease.pinned_artifacts).toEqual([{ artifact_id: fooV1.artifact.id, version: "v2" }]);

    const lease = next.body.lease;
    const complete = await api.request("POST", `/v1/leases/${lease.id}/complete`, {
      token,
      body: {
        fencing_token: lease.fencing_token,
        summary: "edited",
        verification: { checks: [{ name: "go test ./...", type: "tests", status: "passed" }] },
      },
      headers: { "Idempotency-Key": "stale-complete-1" },
    });
    expect(complete.status).toBe(200);
    expect(complete.body.task_status).toBe("done");

    const manifest = await api.request("GET", `/v1/sessions/${sid}/context-manifest`, { token });
    expect(manifest.status).toBe(200);
    expect(manifest.body.revision).toBe(2);
    expect(manifest.body.entries).toEqual([
      expect.objectContaining({
        artifact_id: fooV1.artifact.id,
        version: "v1",
        state: "unknown",
        cache: expect.objectContaining({ state: "cold", confidence: 0 }),
      }),
    ]);
  });
});
