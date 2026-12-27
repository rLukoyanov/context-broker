import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { makeApi, resetDb, startTestServer, type TestApi } from "./helpers.js";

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

async function base() {
  const foo = await api.artifact("repo://shop/foo.go", "v1", { size_tokens: 1000 });
  const pool = await api.pool({ max_active_leases: 4, per_session_max_leases: 1 });
  const t1 = await api.task(pool.id, {
    title: "Task A",
    priority: 80,
    context_needs: [{ artifact_id: foo.artifact.id, necessity: "must", operation: "read" }],
  });
  const t2 = await api.task(pool.id, {
    title: "Task B",
    priority: 60,
    context_needs: [{ artifact_id: foo.artifact.id, necessity: "must", operation: "read" }],
  });
  const a = await api.session([pool.id]);
  const b = await api.session([pool.id], {
    agent: {
      key: "test-agent",
      name: "agent-b",
      capabilities: ["repo:shop", "lang:go", "testing"],
      provider: "anthropic",
      model: "claude-test",
    },
  });
  return { foo, pool, t1, t2, a, b };
}

describe("sessions, authorization and workflow", () => {
  it("isolates session tokens and enforces artifact ACLs", async () => {
    const { pool, a, b } = await base();
    const secret = await api.artifact("repo://shop/secret.go", "v1", { acl: ["team:other"] });

    const crossSession = await api.request("GET", `/v1/sessions/${b.session.id}`, { token: a.session_token });
    expect(crossSession.status).toBe(403);
    expect(crossSession.body.error.code).toBe("FORBIDDEN");

    const adminEndpoint = await api.request("GET", "/v1/pools", { token: a.session_token });
    expect(adminEndpoint.status).toBe(403);

    const listSessions = await api.request("GET", `/v1/sessions/${a.session.id}`, { token: b.session_token });
    expect(listSessions.status).toBe(403);

    const lease = (await api.nextTask(a.session_token, a.session.id, {}, { "Idempotency-Key": "sec-next-a" })).body.lease;
    expect(lease).toBeTruthy();
    const foreignComplete = await api.request("POST", `/v1/leases/${lease.id}/complete`, {
      token: b.session_token,
      body: { fencing_token: lease.fencing_token, summary: "hijack", verification: { checks: [{ name: "t", type: "tests", status: "passed" }] } },
    });
    expect(foreignComplete.status).toBe(403);

    const secretRead = await api.request("POST", `/v1/sessions/${a.session.id}/context`, {
      token: a.session_token,
      body: { artifact_id: secret.artifact.id, mode: "full" },
    });
    expect(secretRead.status).toBe(404);
    expect(secretRead.body.error.code).toBe("NOT_FOUND");

    const verifyWithSession = await api.request("POST", `/v1/tasks/${(await api.request("GET", `/v1/tasks?pool_id=${pool.id}`)).body.items[0].id}/verifications`, {
      token: a.session_token,
      body: { status: "passed" },
    });
    expect(verifyWithSession.status).toBe(403);
  });

  it("enforces manifest source restrictions and revision checks", async () => {
    const { foo, pool, a } = await base();
    const token = a.session_token;
    const sid = a.session.id;

    const initial = await api.request("GET", `/v1/sessions/${sid}/context-manifest`, { token });
    expect(initial.body.revision).toBe(0);

    const spoofed = await api.request("PUT", `/v1/sessions/${sid}/context-manifest`, {
      token,
      body: {
        base_revision: 0,
        source: "gateway",
        used_tokens: 1000,
        entries: [{ artifact_id: foo.artifact.id, version: "v1", state: "in_context", tokens: 1000 }],
      },
    });
    expect(spoofed.status).toBe(403);

    const ok = await api.request("PUT", `/v1/sessions/${sid}/context-manifest`, {
      token,
      body: {
        base_revision: 0,
        source: "snapshot",
        used_tokens: 1000,
        entries: [
          {
            artifact_id: foo.artifact.id,
            version: "v1",
            state: "in_context",
            position: "prefix",
            tokens: 1000,
            cache: { state: "hot", confidence: 0.8 },
          },
        ],
      },
    });
    expect(ok.status).toBe(200);
    expect(ok.body.manifest_revision).toBe(1);

    const staleBase = await api.request("PUT", `/v1/sessions/${sid}/context-manifest`, {
      token,
      body: { base_revision: 0, source: "snapshot", entries: [] },
    });
    expect(staleBase.status).toBe(409);
    expect(staleBase.body.error.code).toBe("MANIFEST_REVISION_CONFLICT");

    const adminHooks = await api.request("PUT", `/v1/sessions/${sid}/context-manifest`, {
      body: {
        base_revision: 1,
        source: "hooks",
        used_tokens: 500,
        entries: [{ artifact_id: foo.artifact.id, version: "v1", state: "seen", tokens: 500, cache: { state: "warm", confidence: 0.5 } }],
      },
    });
    expect(adminHooks.status).toBe(200);
    expect(adminHooks.body.manifest_revision).toBe(2);

    const manifest = await api.request("GET", `/v1/sessions/${sid}/context-manifest`, { token });
    expect(manifest.body.source).toBe("hooks");
    expect(manifest.body.entries[0].state).toBe("seen");

    const events = await api.request("POST", `/v1/sessions/${sid}/context-events`, {
      token,
      body: {
        events: [
          { type: "artifacts_seen", artifacts: [{ artifact_id: foo.artifact.id, version: "v1", tokens: 1000, position: "prefix", cache_state: "hot" }] },
          { type: "usage", usage: { uncached_input_tokens: 100, output_tokens: 50 } },
          { type: "compaction", retained_artifact_ids: [] },
        ],
      },
    });
    expect(events.status).toBe(200);
    expect(events.body.manifest_revision).toBe(3);
    expect(events.body.estimated_cost_usd).toBeGreaterThan(0);
    const afterEvents = await api.request("GET", `/v1/sessions/${sid}/context-manifest`, { token });
    expect(afterEvents.body.entries[0].state).toBe("unknown");
    expect(afterEvents.body.entries[0].cache.state).toBe("cold");

    // The pool/task fixture is intentionally unused beyond session setup here.
    expect(pool.id).toBeTruthy();
  });

  it("blocks session close while a lease is active, revokes on request, and surfaces stale submitted leases to verification", async () => {
    const { a, b, t1 } = await base();
    const lease = (await api.nextTask(a.session_token, a.session.id, {}, { "Idempotency-Key": "close-next-a" })).body.lease;
    expect(lease).toBeTruthy();

    const refused = await api.request("POST", `/v1/sessions/${a.session.id}/close`, {
      token: a.session_token,
      body: { revoke_leases: false },
    });
    expect(refused.status).toBe(409);
    expect(refused.body.error.code).toBe("SESSION_LEASE_ACTIVE");

    const closed = await api.request("POST", `/v1/sessions/${a.session.id}/close`, {
      token: a.session_token,
      body: { revoke_leases: true, reason: "test cleanup" },
    });
    expect(closed.status).toBe(200);
    expect(closed.body.status).toBe("closed");
    expect(closed.body.active_lease_ids).toEqual([]);

    const leaseAfter = await api.request("GET", `/v1/leases/${lease.id}`, { token: a.session_token });
    expect(leaseAfter.body.status).toBe("revoked");
    const taskAfter = await api.request("GET", `/v1/tasks/${t1.id}`);
    expect(taskAfter.body.status).toBe("ready");
    expect(taskAfter.body.releases).toBe(1);

    const afterClose = await api.nextTask(a.session_token, a.session.id, {}, { "Idempotency-Key": "close-next-a2" });
    expect(afterClose.status).toBe(409);
    expect(afterClose.body.error.code).toBe("SESSION_CLOSED");

    // Session B can pick up the released work.
    const bNext = await api.nextTask(b.session_token, b.session.id, {}, { "Idempotency-Key": "close-next-b" });
    expect(bNext.status).toBe(200);
    expect(bNext.body.result).toBe("task");
    expect(bNext.body.task.id).toBe(t1.id);
  });

  it("returns no_task with SESSION_BUDGET_EXHAUSTED when the hard budget limit is reached", async () => {
    const { foo, pool } = await base();
    await api.task(pool.id, {
      title: "Budget task",
      priority: 10,
      context_needs: [{ artifact_id: foo.artifact.id, necessity: "must", operation: "read" }],
    });
    const poor = await api.session([pool.id], { budget: { limit_usd: 0, hard_limit: true } });
    const result = await api.nextTask(poor.session_token, poor.session.id, { wait_seconds: 0 });
    expect(result.status).toBe(200);
    expect(result.body.result).toBe("no_task");
    expect(result.body.reason_codes).toContain("SESSION_BUDGET_EXHAUSTED");
  });

  it("honors dependencies and rejects dependency cycles", async () => {
    const pool = await api.pool();
    const depA = await api.task(pool.id, { title: "Dependency A", priority: 10 });
    const depB = await api.task(pool.id, { title: "Dependency B", priority: 99, dependencies: [depA.id] });
    expect(depA.status).toBe("ready");
    expect(depB.status).toBe("blocked");
    expect(depB.blocked_by).toEqual([depA.id]);

    const created = await api.session([pool.id]);
    const token = created.session_token;
    const sid = created.session.id;

    const first = await api.nextTask(token, sid, { wait_seconds: 0 }, { "Idempotency-Key": "dep-next-1" });
    expect(first.body.task.id).toBe(depA.id); // B is blocked, so lower priority A is the only candidate.
    // Release A so that the session can pick it again? No: complete it to unblock B.
    const leaseA = first.body.lease;
    const completeA = await api.request("POST", `/v1/leases/${leaseA.id}/complete`, {
      token,
      body: {
        fencing_token: leaseA.fencing_token,
        summary: "A done",
        verification: { checks: [{ name: "tests", type: "tests", status: "passed" }] },
      },
    });
    expect(completeA.status).toBe(200);
    const bAfter = await api.request("GET", `/v1/tasks/${depB.id}`);
    expect(bAfter.body.status).toBe("ready");
    expect(bAfter.body.blocked_by).toEqual([]);

    const second = await api.nextTask(token, sid, { wait_seconds: 0 }, { "Idempotency-Key": "dep-next-2" });
    expect(second.body.task.id).toBe(depB.id);

    const unknownDep = await api.request("POST", "/v1/tasks", {
      body: { pool_id: pool.id, title: "Bad dependency", dependencies: ["task_does_not_exist"] },
    });
    expect(unknownDep.status).toBe(422);
    expect(unknownDep.body.error.code).toBe("VALIDATION_ERROR");

    const c = await api.task(pool.id, { title: "Cycle C" });
    const d = await api.task(pool.id, { title: "Cycle D" });
    const patchC = await api.request("PATCH", `/v1/tasks/${c.id}`, {
      headers: { "If-Match": `"${c.revision}"` },
      body: { dependencies: [d.id] },
    });
    expect(patchC.status).toBe(200);
    expect(patchC.body.blocked_by).toEqual([d.id]);
    const patchD = await api.request("PATCH", `/v1/tasks/${d.id}`, {
      headers: { "If-Match": `"${d.revision}"` },
      body: { dependencies: [c.id] },
    });
    expect(patchD.status).toBe(422);
    expect(patchD.body.error.message).toMatch(/cycle/i);
  });
});
