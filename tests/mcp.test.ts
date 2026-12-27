import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client";
import { makeApi, resetDb, startTestServer, type TestApi } from "./helpers.js";

let api: TestApi;
let baseUrl: string;
let closeServer: () => Promise<void>;

beforeAll(async () => {
  const started = await startTestServer();
  api = makeApi(started.baseUrl);
  baseUrl = started.baseUrl;
  closeServer = started.close;
});

afterAll(async () => {
  await closeServer();
});

beforeEach(async () => {
  await resetDb();
});

async function connectMcp(token: string): Promise<Client> {
  const transport = new StreamableHTTPClientTransport(new URL(`${baseUrl}/v1/mcp`), {
    requestInit: { headers: { Authorization: `Bearer ${token}` } },
  });
  const client = new Client({ name: "context-broker-test", version: "0.1.0" });
  await client.connect(transport);
  return client;
}

describe("MCP server", () => {
  it("exposes the toolset and runs the next_task -> get_context -> complete_task flow with structured content", async () => {
    const foo = await api.artifact("repo://shop/foo.go", "v1", {
      size_tokens: 1840,
      content: "package shop\nfunc Foo() error { return nil }\n",
    });
    const test = await api.artifact("repo://shop/foo_test.go", "v1", {
      size_tokens: 2100,
      content: "package shop\n// test placeholder\n",
    });
    const secret = await api.artifact("repo://shop/secret.go", "v1", {
      size_tokens: 100,
      content: "TOP SECRET",
      acl: ["team:other"],
    });
    const pool = await api.pool();
    const cold = await api.task(pool.id, {
      title: "Cold task",
      priority: 90,
      value: 4,
      context_needs: [{ artifact_id: test.artifact.id, necessity: "must", operation: "read" }],
    });
    const hot = await api.task(pool.id, {
      title: "Hot foo tests",
      goal: "Cover foo.go with tests",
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
        used_tokens: 1840,
        entries: [
          {
            artifact_id: foo.artifact.id,
            version: "v1",
            state: "in_context",
            position: "prefix",
            tokens: 1840,
            cache: { state: "hot", confidence: 0.9 },
          },
        ],
      },
    });
    const token = created.session_token;
    const client = await connectMcp(token);

    try {
      const tools = await client.listTools();
      expect(tools.tools.map((t) => t.name).sort()).toEqual([
        "complete_task",
        "fail_task",
        "get_context",
        "next_task",
        "peek_next",
        "release_task",
        "renew_lease",
        "report_usage",
      ]);

      const peek = await client.callTool({ name: "peek_next", arguments: { max_candidates: 2 } });
      expect(peek.isError).toBeFalsy();
      const peekData = peek.structuredContent as any;
      expect(peekData.result).toBe("preview");
      expect(peekData.candidates[0].task.id).toBe(hot.id);
      expect(peekData.candidates[0].estimated_new_context_tokens).toBe(2100);

      const next = await client.callTool({
        name: "next_task",
        arguments: { wait_seconds: 0, request_id: "mcp-next-1" },
      });
      expect(next.isError).toBeFalsy();
      const nextData = next.structuredContent as any;
      expect(nextData.result).toBe("task");
      expect(nextData.task.id).toBe(hot.id);
      expect(nextData.task.id).not.toBe(cold.id);
      expect(nextData.context_delta.already_available[0].artifact_id).toBe(foo.artifact.id);
      expect(nextData.context_delta.must_read[0].artifact_id).toBe(test.artifact.id);
      expect(nextData.reason_codes).toEqual(expect.arrayContaining(["AFFINITY_HOT", "LOW_DELTA"]));
      const text = (next.content as Array<{ type: string; text?: string }>)[0]?.text ?? "";
      expect(text).toContain("Already in context");
      expect(text).toContain("Must read");

      const replay = await client.callTool({
        name: "next_task",
        arguments: { wait_seconds: 0, request_id: "mcp-next-1" },
      });
      expect(replay.structuredContent).toEqual(nextData);

      const context = await client.callTool({
        name: "get_context",
        arguments: { artifact_id: test.artifact.id, mode: "full", max_tokens: 200 },
      });
      expect(context.isError).toBeFalsy();
      const contextData = context.structuredContent as any;
      expect(contextData.content).toContain("package shop");
      expect(contextData.trust).toBe("source_code");
      expect((context.content as Array<{ text?: string }>)[0]?.text).toContain("package shop");

      const denied = await client.callTool({
        name: "get_context",
        arguments: { artifact_id: secret.artifact.id, mode: "full" },
      });
      expect(denied.isError).toBe(true);
      expect((denied.structuredContent as any).error.code).toBe("NOT_FOUND");

      const lease = nextData.lease;
      const missingEvidence = await client.callTool({
        name: "complete_task",
        arguments: { lease_id: lease.id, fencing_token: lease.fencing_token, summary: "no proof" },
      });
      expect(missingEvidence.isError).toBe(true);
      expect((missingEvidence.structuredContent as any).error.code).toBe("VERIFICATION_NOT_SATISFIED");

      const completeArgs = {
        lease_id: lease.id,
        fencing_token: lease.fencing_token,
        summary: "foo tests added",
        verification: { checks: [{ name: "go test ./...", type: "tests", status: "passed" }] },
        usage: { uncached_input_tokens: 1000, cache_read_input_tokens: 4000, output_tokens: 600 },
        request_id: "mcp-complete-1",
      };
      const complete = await client.callTool({ name: "complete_task", arguments: completeArgs });
      expect(complete.isError).toBeFalsy();
      expect(complete.structuredContent).toEqual(
        expect.objectContaining({
          accepted: true,
          task_id: hot.id,
          lease_status: "completed",
          task_status: "done",
          reason_codes: ["EVIDENCE_SATISFIED"],
        })
      );
      const completeReplay = await client.callTool({ name: "complete_task", arguments: completeArgs });
      expect(completeReplay.structuredContent).toEqual(complete.structuredContent);

      const usage = await client.callTool({
        name: "report_usage",
        arguments: {
          usage: { uncached_input_tokens: 100, cache_read_input_tokens: 1000, output_tokens: 50 },
          artifacts_read: [{ artifact_id: foo.artifact.id }],
        },
      });
      expect(usage.isError).toBeFalsy();
      const usageData = usage.structuredContent as any;
      expect(usageData.accepted).toBe(true);
      expect(usageData.budget_spent_usd).toBeGreaterThan(0);
      expect(usageData.manifest_revision).toBe(2);

      const manifest = await api.request("GET", `/v1/sessions/${created.session.id}/context-manifest`, { token });
      expect(manifest.body.revision).toBe(usageData.manifest_revision);
      const fooEntry = manifest.body.entries.find((e: any) => e.artifact_id === foo.artifact.id);
      expect(fooEntry.state).toBe("in_context");
      const testEntry = manifest.body.entries.find((e: any) => e.artifact_id === test.artifact.id);
      expect(testEntry?.state ?? "unknown").toBe("unknown");

      const peekNoTask = await client.callTool({ name: "peek_next", arguments: {} });
      // cold is still in the pool and ready, so preview exists; completing/refusing it is not needed.
      expect(peekNoTask.isError).toBeFalsy();
    } finally {
      await client.close();
    }
  });

  it("rejects MCP requests without a session token", async () => {
    const noAuth = await fetch(`${baseUrl}/v1/mcp`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list", params: {} }),
    });
    expect([401, 403]).toContain(noAuth.status);

    const admin = await fetch(`${baseUrl}/v1/mcp`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: "Bearer cb_adm_test_token" },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list", params: {} }),
    });
    expect([401, 403]).toContain(admin.status);
  });
});
