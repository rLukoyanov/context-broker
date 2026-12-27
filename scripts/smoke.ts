#!/usr/bin/env tsx
/**
 * Self-check smoke test: starts the built server, seeds data via REST,
 * and calls the MCP endpoint as a real client. Requires PostgreSQL (npm run db:up).
 *
 * Run: npm run build && npm run smoke
 */
import "dotenv/config";
import { strict as assert } from "node:assert";
import { spawn, type ChildProcess } from "node:child_process";
import net from "node:net";
import { setTimeout as delay } from "node:timers/promises";
import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client";

const ADMIN_TOKEN = process.env.CB_ADMIN_TOKEN ?? "cb_adm_dev_token_change_me";
const DATABASE_URL =
  process.env.DATABASE_URL ?? "postgres://context_broker:context_broker@localhost:54329/context_broker";

async function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.once("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const address = srv.address();
      const port = typeof address === "object" && address ? address.port : 0;
      srv.close(() => resolve(port));
    });
  });
}

async function waitForHealth(baseUrl: string, child: ChildProcess, logs: string[]): Promise<void> {
  for (let i = 0; i < 80; i += 1) {
    if (child.exitCode !== null) throw new Error(`Server exited early with code ${child.exitCode}\n${logs.join("")}`);
    try {
      const res = await fetch(`${baseUrl}/health`);
      if (res.ok) return;
    } catch {
      // Not up yet.
    }
    await delay(150);
  }
  throw new Error(`Server did not become healthy\n${logs.join("")}`);
}

async function main() {
  const port = await freePort();
  const baseUrl = `http://127.0.0.1:${port}`;
  const logs: string[] = [];
  const child = spawn(process.execPath, ["dist/index.js"], {
    cwd: process.cwd(),
    env: {
      ...process.env,
      PORT: String(port),
      HOST: "127.0.0.1",
      DATABASE_URL,
      CB_ADMIN_TOKEN: ADMIN_TOKEN,
      CB_AUTO_MIGRATE: "true",
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  child.stdout?.on("data", (chunk) => logs.push(String(chunk)));
  child.stderr?.on("data", (chunk) => logs.push(String(chunk)));

  let client: Client | null = null;
  try {
    await waitForHealth(baseUrl, child, logs);
    const suffix = Math.random().toString(36).slice(2, 10);
    const api = async (method: string, path: string, token: string, body?: unknown) => {
      const res = await fetch(`${baseUrl}${path}`, {
        method,
        headers: {
          Authorization: `Bearer ${token}`,
          ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
        },
        body: body === undefined ? undefined : JSON.stringify(body),
      });
      const json = (await res.json()) as any;
      if (!res.ok) throw new Error(`${method} ${path} -> ${res.status} ${JSON.stringify(json)}`);
      return json;
    };

    const foo = await api("POST", "/v1/artifacts/versions", ADMIN_TOKEN, {
      ref: `repo://smoke${suffix}/foo.go`,
      kind: "file",
      version: "v1",
      size_tokens: 900,
      content: "package smoke\nfunc Foo() error { return nil }\n",
      content_type: "text/x-go",
      acl: ["team:smoke"],
      trust: "source_code",
    });
    const test = await api("POST", "/v1/artifacts/versions", ADMIN_TOKEN, {
      ref: `repo://smoke${suffix}/foo_test.go`,
      kind: "file",
      version: "v1",
      size_tokens: 600,
      content: "package smoke\n// test file\n",
      content_type: "text/x-go",
      acl: ["team:smoke"],
      trust: "source_code",
    });
    const pool = await api("POST", "/v1/pools", ADMIN_TOKEN, {
      name: `Smoke pool ${suffix}`,
      allowed_capabilities: ["repo:smoke", "lang:go"],
      allowed_models: ["anthropic/*"],
      max_active_leases: 2,
      per_session_max_leases: 1,
      lease_ttl_seconds: 60,
      lease_max_seconds: 120,
    });
    const task = await api("POST", "/v1/tasks", ADMIN_TOKEN, {
      pool_id: pool.id,
      title: "Smoke: cover foo.go",
      goal: "Add unit tests for foo.go",
      acceptance_criteria: ["go test ./... passes"],
      priority: 60,
      value: 3,
      capabilities: ["testing"],
      context_needs: [
        { artifact_id: foo.artifact.id, necessity: "must", operation: "read" },
        { artifact_id: test.artifact.id, necessity: "must", operation: "edit" },
      ],
      verification: { mode: "evidence", required_evidence: ["tests"] },
    });
    const session = await api("POST", "/v1/sessions", ADMIN_TOKEN, {
      agent: {
        key: "smoke",
        name: "smoke-agent",
        capabilities: ["repo:smoke", "lang:go", "testing"],
        provider: "anthropic",
        model: "claude-test",
      },
      pool_ids: [pool.id],
      acl_subjects: ["team:smoke"],
      context_window_tokens: 100000,
      reserved_output_tokens: 8000,
      telemetry_mode: "snapshot",
      initial_manifest: {
        used_tokens: 900,
        entries: [
          {
            artifact_id: foo.artifact.id,
            version: "v1",
            state: "in_context",
            position: "prefix",
            tokens: 900,
            cache: { state: "hot", confidence: 0.9 },
          },
        ],
      },
    });

    const transport = new StreamableHTTPClientTransport(new URL(`${baseUrl}/v1/mcp`), {
      requestInit: { headers: { Authorization: `Bearer ${session.session_token}` } },
    });
    client = new Client({ name: "context-broker-smoke", version: "0.1.0" });
    await client.connect(transport);

    const { tools } = await client.listTools();
    assert.deepEqual(tools.map((t) => t.name).sort(), [
      "complete_task",
      "fail_task",
      "get_context",
      "next_task",
      "peek_next",
      "release_task",
      "renew_lease",
      "report_usage",
    ]);

    const next = await client.callTool({ name: "next_task", arguments: { wait_seconds: 0, request_id: `smoke-next-${suffix}` } });
    assert.ok(!next.isError, `next_task failed: ${JSON.stringify(next.content)}`);
    const nextData = next.structuredContent as any;
    assert.equal(nextData.result, "task");
    assert.equal(nextData.task.id, task.id);
    assert.ok(nextData.context_delta.must_read.some((a: any) => a.artifact_id === test.artifact.id));

    const context = await client.callTool({ name: "get_context", arguments: { artifact_id: test.artifact.id } });
    assert.ok(!context.isError, `get_context failed: ${JSON.stringify(context.content)}`);
    assert.match((context.structuredContent as any).content, /package smoke/);

    const invalidInput = await client
      .callTool({ name: "next_task", arguments: { wait_seconds: 99 } })
      .then((r) => ({ rejected: r.isError === true }))
      .catch(() => ({ rejected: true }));
    assert.equal(invalidInput.rejected, true, "out-of-range wait_seconds must be rejected");

    const missingEvidence = await client.callTool({
      name: "complete_task",
      arguments: { lease_id: nextData.lease.id, fencing_token: nextData.lease.fencing_token, summary: "no evidence" },
    });
    assert.equal(missingEvidence.isError, true, "missing evidence must be rejected");

    const completeArgs = {
      lease_id: nextData.lease.id,
      fencing_token: nextData.lease.fencing_token,
      summary: "tests added",
      verification: { checks: [{ name: "go test ./...", type: "tests", status: "passed" }] },
      request_id: `smoke-complete-${suffix}`,
    };
    const complete = await client.callTool({ name: "complete_task", arguments: completeArgs });
    assert.ok(!complete.isError, `complete_task failed: ${JSON.stringify(complete.content)}`);
    assert.equal((complete.structuredContent as any).task_status, "done");

    const replay = await client.callTool({ name: "complete_task", arguments: completeArgs });
    assert.deepEqual(replay.structuredContent, complete.structuredContent, "idempotent complete_task replay must match");

    console.error("Smoke test passed");
  } finally {
    if (client) await client.close().catch(() => undefined);
    child.kill("SIGTERM");
    await delay(200);
    if (child.exitCode === null) child.kill("SIGKILL");
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
