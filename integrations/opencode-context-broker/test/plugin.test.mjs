import test from "node:test";
import assert from "node:assert/strict";

import contextBrokerTelemetry from "../src/index.js";

test("plugin returns no hooks and warns when configuration is missing", async () => {
  const warns = [];
  const origWarn = console.warn;
  console.warn = (msg) => warns.push(String(msg));
  try {
    const hooks = await contextBrokerTelemetry({ directory: "/repo" }, {});
    assert.deepEqual(hooks, {});
    assert.equal(warns.length, 1);
    assert.match(warns[0], /telemetry disabled: sessionId/);
  } finally {
    console.warn = origWarn;
  }
  const disabled = await contextBrokerTelemetry(
    {},
    { enabled: false, sessionId: "s", token: "t" },
  );
  assert.deepEqual(disabled, {});
});

test("plugin hooks forward tool, usage and compaction events then flush on idle", async () => {
  const calls = [];
  const origFetch = globalThis.fetch;
  const warnings = [];
  const origWarn = console.warn;
  globalThis.fetch = async (url, init) => {
    calls.push({ url, payload: JSON.parse(init.body), auth: init.headers.Authorization });
    return { ok: true, status: 200, text: async () => "{}" };
  };
  console.warn = (msg) => warnings.push(String(msg));
  try {
    const hooks = await contextBrokerTelemetry(
      { directory: "/repo" },
      {
        brokerUrl: "http://cb.test",
        sessionId: "sess_plugin",
        token: "cb_sess_tok",
        repoRef: "repo://shop/",
        batchMs: 60_000,
      },
    );
    assert.equal(typeof hooks["tool.execute.after"], "function");
    assert.equal(typeof hooks.event, "function");

    await hooks["tool.execute.after"](
      { tool: "read", sessionID: "oc_1", callID: "call_1", args: { filePath: "/repo/src/a.go" } },
      { title: "a.go", output: "package a" },
    );
    await hooks["tool.execute.after"](
      { tool: "edit", sessionID: "oc_1", callID: "call_2", args: { filePath: "/repo/src/b.go" } },
      {},
    );
    await hooks.event({
      event: {
        type: "message.updated",
        properties: {
          info: {
            id: "msg_1",
            sessionID: "oc_1",
            role: "assistant",
            providerID: "anthropic",
            modelID: "claude-sonnet",
            time: { created: 1, completed: 2 },
            tokens: { input: 100, output: 20, reasoning: 5, cache: { read: 1000, write: 10 } },
          },
        },
      },
    });
    await hooks.event({
      event: { type: "session.compacted", properties: { sessionID: "oc_1" } },
    });
    // Nothing has been sent yet because the batch timer is 60s.
    assert.equal(calls.length, 0);

    await hooks.event({ event: { type: "session.idle", properties: { sessionID: "oc_1" } } });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, "http://cb.test/v1/adapters/hooks/sess_plugin");
    assert.equal(calls[0].auth, "Bearer cb_sess_tok");
    assert.equal(calls[0].payload.repo_ref, "repo://shop/");
    assert.equal(calls[0].payload.repo_root, "/repo");
    assert.deepEqual(
      calls[0].payload.events.map((e) => e.action ?? e.hook),
      ["seen", "written", "usage", "compaction"],
    );
    const usage = calls[0].payload.events[2].usage;
    assert.equal(usage.uncached_input_tokens, 100);
    assert.equal(usage.cache_read_input_tokens, 1000);
    assert.equal(usage.cache_write_input_tokens, 10);
    assert.equal(usage.output_tokens, 25);
    assert.equal(warnings.length, 0);
  } finally {
    globalThis.fetch = origFetch;
    console.warn = origWarn;
  }
});

test("plugin can restrict telemetry to one OpenCode session", async () => {
  const calls = [];
  const origFetch = globalThis.fetch;
  const origWarn = console.warn;
  globalThis.fetch = async (url, init) => {
    calls.push({ url, payload: JSON.parse(init.body) });
    return { ok: true, status: 200, text: async () => "{}" };
  };
  console.warn = () => {};
  try {
    const hooks = await contextBrokerTelemetry(
      { directory: "/repo" },
      {
        brokerUrl: "http://cb.test",
        sessionId: "sess_plugin",
        token: "cb_sess_tok",
        repoRef: "repo://shop/",
        opencodeSessionId: "oc_target",
        batchMs: 60_000,
      },
    );
    await hooks["tool.execute.after"](
      { tool: "read", sessionID: "oc_other", callID: "c1", args: { filePath: "/repo/a.go" } },
      {},
    );
    await hooks["tool.execute.after"](
      { tool: "edit", sessionID: "oc_target", callID: "c2", args: { filePath: "/repo/b.go" } },
      {},
    );
    await hooks.event({
      event: {
        type: "message.updated",
        properties: {
          info: {
            id: "msg_other",
            sessionID: "oc_other",
            role: "assistant",
            time: { created: 1, completed: 2 },
            tokens: { input: 10, output: 1, reasoning: 0, cache: { read: 0, write: 0 } },
          },
        },
      },
    });
    await hooks.event({
      event: {
        type: "message.updated",
        properties: {
          info: {
            id: "msg_target",
            sessionID: "oc_target",
            role: "assistant",
            time: { created: 1, completed: 2 },
            tokens: { input: 20, output: 2, reasoning: 1, cache: { read: 0, write: 0 } },
          },
        },
      },
    });
    // Idle from a different OpenCode session does not flush.
    await hooks.event({ event: { type: "session.idle", properties: { sessionID: "oc_other" } } });
    assert.equal(calls.length, 0);

    await hooks.event({ event: { type: "session.idle", properties: { sessionID: "oc_target" } } });
    assert.equal(calls.length, 1);
    assert.deepEqual(
      calls[0].payload.events.map((e) => [e.action ?? e.hook, e.file_path ?? e.usage?.output_tokens]),
      [
        ["written", "/repo/b.go"],
        ["usage", 3],
      ],
    );
  } finally {
    globalThis.fetch = origFetch;
    console.warn = origWarn;
  }
});

test("plugin survives malformed hook payloads", async () => {
  const origWarn = console.warn;
  console.warn = () => {};
  try {
    const hooks = await contextBrokerTelemetry(
      {},
      { sessionId: "s", token: "t", repoRef: "repo://shop/", batchMs: 60_000 },
    );
    await hooks["tool.execute.after"](null, null);
    await hooks["tool.execute.after"]({ tool: "read", args: null }, undefined);
    await hooks.event({ event: null });
    await hooks.event({ event: { type: "message.updated", properties: {} } });
    await hooks.event({ event: { type: "session.idle", properties: {} } });
  } finally {
    console.warn = origWarn;
  }
});
