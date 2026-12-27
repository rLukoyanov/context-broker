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

describe("get_context", () => {
  it("returns the lease-pinned version by default, supports explicit versions, diff and focused excerpt", async () => {
    const v1 = await api.artifact("repo://shop/foo.go", "v1", {
      size_tokens: 30,
      content: "package shop\nconst A = 1\nconst B = 2\n",
    });
    await api.artifact("repo://shop/foo.go", "v2", {
      size_tokens: 40,
      content: "package shop\nconst A = 1\nconst B = 42\nconst C = 3\n",
    });
    const pool = await api.pool();
    await api.task(pool.id, {
      title: "Inspect foo",
      context_needs: [{ artifact_id: v1.artifact.id, necessity: "must", operation: "read" }],
    });
    const created = await api.session([pool.id]);
    const token = created.session_token;
    const sid = created.session.id;
    const next = await api.nextTask(token, sid, {}, { "Idempotency-Key": "ctx-next" });
    expect(next.status).toBe(200);
    expect(next.body.lease.pinned_artifacts).toEqual([{ artifact_id: v1.artifact.id, version: "v2" }]);

    // A newer version appears after the lease; default get_context must use the pinned version.
    await api.artifact("repo://shop/foo.go", "v3", { size_tokens: 10, content: "package shop\nconst A = 99\n" });

    const pinned = await api.request("POST", `/v1/sessions/${sid}/context`, {
      token,
      body: { artifact_id: v1.artifact.id, mode: "full", max_tokens: 500 },
    });
    expect(pinned.status).toBe(200);
    expect(pinned.body.version).toBe("v2");
    expect(pinned.body.content).toContain("const B = 42");
    expect(pinned.body.content).not.toContain("const A = 99");
    expect(pinned.body.truncated).toBe(false);

    const explicitOld = await api.request("POST", `/v1/sessions/${sid}/context`, {
      token,
      body: { artifact_id: v1.artifact.id, version: "v1", mode: "full", max_tokens: 500 },
    });
    expect(explicitOld.status).toBe(200);
    expect(explicitOld.body.version).toBe("v1");
    expect(explicitOld.body.content).toContain("const B = 2");

    const diff = await api.request("POST", `/v1/sessions/${sid}/context`, {
      token,
      body: { artifact_id: v1.artifact.id, mode: "diff", since_version: "v1", max_tokens: 500 },
    });
    expect(diff.status).toBe(200);
    expect(diff.body.mode).toBe("diff");
    expect(diff.body.version).toBe("v2");
    expect(diff.body.from_version).toBe("v1");
    expect(diff.body.content).toContain("-const B = 2");
    expect(diff.body.content).toContain("+const B = 42");

    const excerpt = await api.request("POST", `/v1/sessions/${sid}/context`, {
      token,
      body: { artifact_id: v1.artifact.id, mode: "excerpt", version: "v2", focus: "B =", max_tokens: 20 },
    });
    expect(excerpt.status).toBe(200);
    expect(excerpt.body.mode).toBe("excerpt");
    expect(excerpt.body.content).toContain("B = 42");

    const missingSince = await api.request("POST", `/v1/sessions/${sid}/context`, {
      token,
      body: { artifact_id: v1.artifact.id, mode: "diff" },
    });
    expect(missingSince.status).toBe(422);
    expect(missingSince.body.error.code).toBe("VALIDATION_ERROR");
  });
});
