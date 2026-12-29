import test from "node:test";
import assert from "node:assert/strict";

import contextBrokerTelemetry from "../src/index.js";

function fakeEventStream() {
  const queue = [];
  let waiter = null;
  let closed = false;
  const push = (event) => {
    if (closed) return;
    if (waiter) {
      const resolve = waiter;
      waiter = null;
      resolve({ value: event, done: false });
    } else {
      queue.push(event);
    }
  };
  const end = () => {
    if (closed) return;
    closed = true;
    if (waiter) {
      const resolve = waiter;
      waiter = null;
      resolve({ value: undefined, done: true });
    }
  };
  const iterable = {
    [Symbol.asyncIterator]() {
      return {
        next() {
          if (queue.length > 0) return Promise.resolve({ value: queue.shift(), done: false });
          if (closed) return Promise.resolve({ value: undefined, done: true });
          return new Promise((resolve) => {
            waiter = resolve;
          });
        },
        return() {
          end();
          return Promise.resolve({ value: undefined, done: true });
        },
      };
    },
  };
  return { push, end, iterable };
}

async function waitFor(predicate, maxTicks = 100) {
  for (let i = 0; i < maxTicks; i += 1) {
    if (predicate()) return;
    await new Promise((resolve) => setTimeout(resolve, 2));
  }
  assert.fail("condition was not met in time");
}

test("plugin exposes both V1 server() and V2 id/setup()", () => {
  assert.equal(contextBrokerTelemetry.id, "context-broker-telemetry");
  assert.equal(typeof contextBrokerTelemetry.setup, "function");
  assert.equal(typeof contextBrokerTelemetry.server, "function");
});

test("V1 server returns no hooks and warns when configuration is missing", async () => {
  const warns = [];
  const origWarn = console.warn;
  console.warn = (msg) => warns.push(String(msg));
  try {
    const hooks = await contextBrokerTelemetry.server({ directory: "/repo" }, {});
    assert.deepEqual(hooks, {});
    assert.equal(warns.length, 1);
    assert.match(warns[0], /telemetry disabled: sessionId/);
  } finally {
    console.warn = origWarn;
  }
  const disabled = await contextBrokerTelemetry.server(
    {},
    { enabled: false, sessionId: "s", token: "t" },
  );
  assert.deepEqual(disabled, {});
});

test("V1 server hooks forward tool, usage and compaction events then flush on idle", async () => {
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
    const hooks = await contextBrokerTelemetry.server(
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

test("V1 server can restrict telemetry to one OpenCode session", async () => {
  const calls = [];
  const origFetch = globalThis.fetch;
  const origWarn = console.warn;
  globalThis.fetch = async (url, init) => {
    calls.push({ url, payload: JSON.parse(init.body) });
    return { ok: true, status: 200, text: async () => "{}" };
  };
  console.warn = () => {};
  try {
    const hooks = await contextBrokerTelemetry.server(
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

test("V1 server survives malformed hook payloads", async () => {
  const origWarn = console.warn;
  console.warn = () => {};
  try {
    const hooks = await contextBrokerTelemetry.server(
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

test("V2 setup registers tool hook and event subscription and emits telemetry", async () => {
  const calls = [];
  const origFetch = globalThis.fetch;
  const origWarn = console.warn;
  const stream = fakeEventStream();
  let toolCallback = null;
  let subscribeOptions = null;
  let registerName = "";
  globalThis.fetch = async (url, init) => {
    calls.push({ url, payload: JSON.parse(init.body), auth: init.headers.Authorization });
    return { ok: true, status: 200, text: async () => "{}" };
  };
  console.warn = () => {};
  try {
    const ctx = {
      options: {
        brokerUrl: "http://cb-v2.test",
        sessionId: "sess_v2",
        token: "cb_sess_v2",
        repoRef: "repo://shop/",
        repoRoot: "/repo",
        batchMs: 60_000,
      },
      location: { directory: "/repo", project: { id: "proj" } },
      tool: {
        async hook(name, callback) {
          registerName = name;
          toolCallback = callback;
          return { async dispose() {} };
        },
      },
      event: {
        subscribe(options) {
          subscribeOptions = options;
          options.signal.addEventListener("abort", () => stream.end());
          return stream.iterable;
        },
      },
    };

    const cleanup = await contextBrokerTelemetry.setup(ctx);
    assert.equal(typeof cleanup, "function");
    assert.equal(registerName, "execute.after");
    assert.equal(typeof toolCallback, "function");
    assert.ok(subscribeOptions && subscribeOptions.signal);

    await toolCallback({
      tool: "read",
      sessionID: "oc_v2",
      callID: "call_v2_1",
      input: { filePath: "/repo/src/a.go" },
      status: "completed",
      result: { content: [] },
    });
    // Failed tool calls must be ignored.
    await toolCallback({
      tool: "edit",
      sessionID: "oc_v2",
      callID: "call_v2_err",
      input: { filePath: "/repo/src/a.go" },
      status: "error",
      error: { message: "nope" },
    });
    stream.push({
      type: "session.step.ended",
      data: {
        sessionID: "oc_v2",
        assistantMessageID: "msg_v2_1",
        tokens: { input: 100, output: 20, reasoning: 5, cache: { read: 1000, write: 10 } },
        cost: 0.01,
      },
    });
    stream.push({
      type: "session.compaction.ended",
      data: { sessionID: "oc_v2", reason: "auto" },
    });
    await waitFor(() => calls.length === 0);
    stream.push({ type: "session.idle", data: { sessionID: "oc_v2" } });

    await waitFor(() => calls.length >= 1);
    assert.equal(calls[0].url, "http://cb-v2.test/v1/adapters/hooks/sess_v2");
    assert.equal(calls[0].auth, "Bearer cb_sess_v2");
    assert.equal(calls[0].payload.repo_ref, "repo://shop/");
    assert.equal(calls[0].payload.repo_root, "/repo");
    assert.deepEqual(
      calls[0].payload.events.map((e) => e.action ?? e.hook),
      ["seen", "usage", "compaction"],
    );
    const usage = calls[0].payload.events[1].usage;
    assert.equal(usage.uncached_input_tokens, 100);
    assert.equal(usage.cache_read_input_tokens, 1000);
    assert.equal(usage.cache_write_input_tokens, 10);
    assert.equal(usage.output_tokens, 25);
    assert.equal(usage.provider, undefined);

    await cleanup();
    assert.equal(subscribeOptions.signal.aborted, true);
  } finally {
    globalThis.fetch = origFetch;
    console.warn = origWarn;
  }
});

test("V2 cleanup flushes pending events and aborts subscription", async () => {
  const calls = [];
  const origFetch = globalThis.fetch;
  const origWarn = console.warn;
  const stream = fakeEventStream();
  let toolCallback = null;
  let subscribeSignal = null;
  globalThis.fetch = async (url, init) => {
    calls.push({ url, payload: JSON.parse(init.body) });
    return { ok: true, status: 200, text: async () => "{}" };
  };
  console.warn = () => {};
  try {
    const cleanup = await contextBrokerTelemetry.setup({
      options: {
        brokerUrl: "http://cb-v2.test",
        sessionId: "sess_v2",
        token: "tok",
        repoRef: "repo://shop/",
        repoRoot: "/repo",
        batchMs: 60_000,
      },
      location: { directory: "/repo" },
      tool: {
        async hook(_name, callback) {
          toolCallback = callback;
        },
      },
      event: {
        subscribe(options) {
          subscribeSignal = options.signal;
          options.signal.addEventListener("abort", () => stream.end());
          return stream.iterable;
        },
      },
    });
    await toolCallback({
      tool: "write",
      sessionID: "oc_v2",
      callID: "call_v2_2",
      input: { filePath: "/repo/src/b.go" },
      status: "completed",
      result: {},
    });
    assert.equal(calls.length, 0);
    await cleanup();
    assert.equal(subscribeSignal.aborted, true);
    assert.equal(calls.length, 1);
    assert.deepEqual(
      calls[0].payload.events.map((e) => [e.action, e.file_path]),
      [["written", "/repo/src/b.go"]],
    );
  } finally {
    globalThis.fetch = origFetch;
    console.warn = origWarn;
  }
});

test("V2 setup returns undefined when disabled or options are missing", async () => {
  const origWarn = console.warn;
  console.warn = () => {};
  try {
    const disabled = await contextBrokerTelemetry.setup({
      options: { enabled: false, sessionId: "s", token: "t" },
      location: { directory: "/repo" },
    });
    assert.equal(disabled, undefined);
    const missing = await contextBrokerTelemetry.setup({
      options: {},
      location: { directory: "/repo" },
    });
    assert.equal(missing, undefined);
  } finally {
    console.warn = origWarn;
  }
});
