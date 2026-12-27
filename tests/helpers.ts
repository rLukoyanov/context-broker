import type { Server } from "node:http";
import type { AddressInfo } from "node:net";
import { createApp } from "../src/http/app.js";
import { closeDb, pool } from "../src/db.js";
import { TEST_ADMIN_TOKEN } from "./test-env.js";

export type ApiResponse<T = any> = { status: number; body: T; headers: Headers };

const TABLES = [
  "idempotency_keys",
  "usage_records",
  "decisions",
  "verifications",
  "resource_locks",
  "leases",
  "session_manifest_entries",
  "sessions",
  "task_dependencies",
  "tasks",
  "artifact_versions",
  "artifacts",
  "pools",
];

export async function resetDb(): Promise<void> {
  await pool.query(`TRUNCATE TABLE ${TABLES.join(", ")} RESTART IDENTITY CASCADE`);
}

export async function startTestServer(): Promise<{ server: Server; baseUrl: string; close: () => Promise<void> }> {
  const app = createApp();
  const server = await new Promise<Server>((resolve) => {
    const s = app.listen(0, "127.0.0.1", () => resolve(s));
  });
  const port = (server.address() as AddressInfo).port;
  return {
    server,
    baseUrl: `http://127.0.0.1:${port}`,
    close: async () => {
      await new Promise<void>((resolve, reject) => server.close((err) => (err ? reject(err) : resolve())));
      await closeDb();
    },
  };
}

export function makeApi(baseUrl: string) {
  async function request<T = any>(
    method: string,
    path: string,
    options: { token?: string | null; body?: unknown; headers?: Record<string, string> } = {}
  ): Promise<ApiResponse<T>> {
    const headers: Record<string, string> = { ...(options.headers ?? {}) };
    if (options.token !== null) headers.Authorization = `Bearer ${options.token ?? TEST_ADMIN_TOKEN}`;
    if (options.body !== undefined) headers["Content-Type"] = "application/json";
    const response = await fetch(`${baseUrl}${path}`, {
      method,
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
    });
    const text = await response.text();
    let body: unknown = text;
    try {
      body = text ? JSON.parse(text) : null;
    } catch {
      // Keep raw text for diagnostics.
    }
    return { status: response.status, body: body as T, headers: response.headers };
  }

  async function artifact(
    ref: string,
    version: string,
    options: { size_tokens?: number; content?: string; acl?: string[]; kind?: string } = {}
  ) {
    const res = await request("POST", "/v1/artifacts/versions", {
      body: {
        ref,
        kind: options.kind ?? "file",
        version,
        size_tokens: options.size_tokens ?? 1000,
        content: options.content ?? `content of ${ref} @ ${version}\n`,
        content_type: "text/plain",
        acl: options.acl ?? ["team:backend"],
        trust: "source_code",
      },
    });
    if (res.status !== 200) throw new Error(`artifact failed: ${res.status} ${JSON.stringify(res.body)}`);
    return res.body as { artifact: { id: string; ref: string; current_version: string }; version_record: any };
  }

  async function pool(overrides: Record<string, unknown> = {}) {
    const res = await request("POST", "/v1/pools", {
      body: {
        name: `pool-${Math.random().toString(36).slice(2, 8)}`,
        allowed_capabilities: ["repo:shop", "lang:go"],
        allowed_models: ["anthropic/*"],
        max_active_leases: 4,
        per_session_max_leases: 1,
        lease_ttl_seconds: 60,
        lease_max_seconds: 120,
        default_max_failures: 3,
        max_releases_per_task: 3,
        ...overrides,
      },
    });
    if (res.status !== 201) throw new Error(`pool failed: ${res.status} ${JSON.stringify(res.body)}`);
    return res.body as any;
  }

  async function task(poolId: string, overrides: Record<string, unknown> = {}) {
    const res = await request("POST", "/v1/tasks", {
      body: {
        pool_id: poolId,
        title: `task-${Math.random().toString(36).slice(2, 8)}`,
        goal: "test goal",
        priority: 50,
        value: 1,
        capabilities: ["testing"],
        verification: { mode: "evidence", required_evidence: ["tests"] },
        ...overrides,
      },
    });
    if (res.status !== 201) throw new Error(`task failed: ${res.status} ${JSON.stringify(res.body)}`);
    return res.body as any;
  }

  async function session(poolIds: string[], overrides: Record<string, unknown> = {}) {
    const res = await request("POST", "/v1/sessions", {
      body: {
        agent: {
          key: "test-agent",
          name: "test-agent-1",
          capabilities: ["repo:shop", "lang:go", "testing"],
          provider: "anthropic",
          model: "claude-test",
        },
        pool_ids: poolIds,
        acl_subjects: ["team:backend"],
        context_window_tokens: 100000,
        reserved_output_tokens: 8000,
        telemetry_mode: "snapshot",
        budget: { limit_usd: 10, hard_limit: true },
        ...overrides,
      },
    });
    if (res.status !== 201) throw new Error(`session failed: ${res.status} ${JSON.stringify(res.body)}`);
    return res.body as { session: any; session_token: string };
  }

  async function nextTask(token: string, sessionId: string, body: Record<string, unknown> = {}, headers: Record<string, string> = {}) {
    return request("POST", `/v1/sessions/${sessionId}/next-task`, {
      token,
      body: { wait_seconds: 0, ...body },
      headers,
    });
  }

  return { request, artifact, pool, task, session, nextTask };
}

export type TestApi = ReturnType<typeof makeApi>;

export function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}
