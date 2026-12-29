import test from "node:test";
import assert from "node:assert/strict";

import {
  compactionEventsFromBusEvent,
  createReporter,
  normalizeOptions,
  toolEventsFromHook,
  usageEventsFromBusEvent,
} from "../src/telemetry.js";

test("normalizeOptions defaults, env fallbacks and validation", () => {
  const env = normalizeOptions({}, {}, "/repo");
  assert.equal(env.enabled, false);
  assert.equal(env.brokerUrl, "http://127.0.0.1:8787");
  assert.equal(env.repoRoot, "/repo");
  assert.match(env.reason, /sessionId/);

  const fromEnv = normalizeOptions(
    {},
    {
      CB_URL: "http://broker.local:9999/",
      CB_SESSION_ID: "sess_123",
      CB_SESSION_TOKEN: "cb_sess_abc",
      CB_REPO_REF: "repo://shop/",
      CB_OPENCODE_SESSION_ID: "ses_abc",
      CB_PLUGIN_DEBUG: "1",
    },
    "/repo",
  );
  assert.equal(fromEnv.enabled, true);
  assert.equal(fromEnv.brokerUrl, "http://broker.local:9999");
  assert.equal(fromEnv.sessionId, "sess_123");
  assert.equal(fromEnv.token, "cb_sess_abc");
  assert.equal(fromEnv.repoRef, "repo://shop/");
  assert.equal(fromEnv.opencodeSessionId, "ses_abc");
  assert.equal(fromEnv.debug, true);

  const opts = normalizeOptions(
    {
      brokerUrl: "http://cb.test/",
      sessionId: "s",
      token: "t",
      ingestToken: "ing",
      source: "gateway",
      batchMs: 5,
      maxBatch: 999,
      enabled: false,
    },
    {},
    "",
  );
  assert.equal(opts.enabled, false);
  assert.equal(opts.reason, "disabled in plugin options");
  assert.equal(opts.token, "ing");
  assert.equal(opts.source, "gateway");
  assert.equal(opts.batchMs, 50);
  assert.equal(opts.maxBatch, 200);

  const ingestPref = normalizeOptions(
    { sessionId: "s" },
    { CB_INGEST_TOKEN: "cb_ing_1", CB_SESSION_TOKEN: "cb_sess_1" },
  );
  assert.equal(ingestPref.token, "cb_ing_1");
});

test("toolEventsFromHook maps read and edit/write calls", () => {
  assert.deepEqual(
    toolEventsFromHook(
      { tool: "read", sessionID: "oc1", callID: "c1", args: { filePath: "/repo/a.go" } },
      { title: "a.go", output: "..." },
    ),
    [
      {
        hook: "PostToolUse",
        tool: "read",
        file_path: "/repo/a.go",
        action: "seen",
        cache_state: "hot",
      },
    ],
  );

  assert.deepEqual(
    toolEventsFromHook({ tool: "edit", args: { filePath: "/repo/b.go" } }, {}),
    [
      {
        hook: "PostToolUse",
        tool: "edit",
        file_path: "/repo/b.go",
        action: "written",
      },
    ],
  );

  assert.equal(
    toolEventsFromHook({ tool: "write", args: { filePath: "/repo/c.go" } }, {})[0].action,
    "written",
  );
  assert.equal(
    toolEventsFromHook({ tool: "filesystem.edit", args: { path: "/repo/d.go" } }, {})[0].file_path,
    "/repo/d.go",
  );
  assert.equal(
    toolEventsFromHook({ tool: "write", args: { filePath: "/repo/c.go" } }, { isError: true })
      .length,
    0,
  );
  assert.equal(toolEventsFromHook({ tool: "read", args: { filePath: "/repo/" } }, {}).length, 0);
  assert.equal(toolEventsFromHook({ tool: "bash", args: { command: "ls" } }, {}).length, 0);
  assert.equal(toolEventsFromHook({ tool: "grep", args: { pattern: "x" } }, {}).length, 0);
});

test("toolEventsFromHook expands apply_patch file headers", () => {
  const patch = [
    "*** Begin Patch",
    "*** Update File: /repo/a.go",
    "@@",
    "*** Add File: /repo/b.go",
    "+package b",
    "*** Delete File: /repo/c.go",
    "*** End Patch",
  ].join("\n");
  const events = toolEventsFromHook({ tool: "apply_patch", args: { patchText: patch } }, {});
  assert.deepEqual(
    events.map((e) => [e.file_path, e.action]),
    [
      ["/repo/a.go", "written"],
      ["/repo/b.go", "written"],
      ["/repo/c.go", "written"],
    ],
  );
  // Duplicate headers are collapsed.
  const dup = toolEventsFromHook(
    { tool: "apply_patch", args: { patchText: "*** Update File: /repo/a.go\n*** Update File: /repo/a.go" } },
    {},
  );
  assert.equal(dup.length, 1);
});

function assistantMessage(overrides = {}) {
  return {
    id: "msg_1",
    sessionID: "oc_sess_1",
    role: "assistant",
    providerID: "anthropic",
    modelID: "claude-sonnet",
    time: { created: 1000, completed: 2000 },
    tokens: {
      input: 1200,
      output: 150,
      reasoning: 50,
      cache: { read: 4000, write: 300 },
    },
    ...overrides,
  };
}

test("usageEventsFromBusEvent emits once per completed message with mapped tokens", () => {
  const state = new Map();
  const incomplete = assistantMessage({ time: { created: 1000 } });
  assert.deepEqual(
    usageEventsFromBusEvent(
      { type: "message.updated", properties: { info: incomplete } },
      state,
    ),
    [],
  );

  const events = usageEventsFromBusEvent(
    { type: "message.updated", properties: { info: assistantMessage() } },
    state,
  );
  assert.equal(events.length, 1);
  assert.deepEqual(events[0], {
    hook: "usage",
    usage: {
      provider: "anthropic",
      model: "claude-sonnet",
      uncached_input_tokens: 1200,
      cache_read_input_tokens: 4000,
      cache_write_input_tokens: 300,
      output_tokens: 200,
    },
  });

  // Duplicate completed event does not double-count.
  assert.deepEqual(
    usageEventsFromBusEvent(
      { type: "message.updated", properties: { info: assistantMessage() } },
      state,
    ),
    [],
  );

  // A later increase emits only the delta.
  const more = assistantMessage({
    tokens: { input: 1200, output: 300, reasoning: 50, cache: { read: 4000, write: 300 } },
  });
  const delta = usageEventsFromBusEvent(
    { type: "message.updated", properties: { info: more } },
    state,
  );
  assert.equal(delta.length, 1);
  assert.equal(delta[0].usage.output_tokens, 150);
  assert.equal(delta[0].usage.uncached_input_tokens, 0);
});

test("usageEventsFromBusEvent flushes pending messages on session.idle without double counting", () => {
  const state = new Map();
  const pending = assistantMessage({ time: { created: 1000 } });
  assert.deepEqual(
    usageEventsFromBusEvent(
      { type: "message.updated", properties: { info: pending } },
      state,
    ),
    [],
  );

  const idle = usageEventsFromBusEvent(
    { type: "session.idle", properties: { sessionID: "oc_sess_1" } },
    state,
  );
  assert.equal(idle.length, 1);
  assert.equal(idle[0].usage.uncached_input_tokens, 1200);

  // Other sessions are not flushed.
  assert.deepEqual(
    usageEventsFromBusEvent(
      { type: "session.idle", properties: { sessionID: "other" } },
      state,
    ),
    [],
  );

  // Completing the same totals after the idle flush emits nothing new.
  assert.deepEqual(
    usageEventsFromBusEvent(
      { type: "message.updated", properties: { info: assistantMessage() } },
      state,
    ),
    [],
  );
});

test("usageEventsFromBusEvent supports V2 session.step.ended events", () => {
  const state = new Map();
  const events = usageEventsFromBusEvent(
    {
      type: "session.step.ended",
      data: {
        sessionID: "v2_sess",
        assistantMessageID: "v2_msg_1",
        tokens: { input: 900, output: 50, reasoning: 25, cache: { read: 8000, write: 100 } },
        cost: 0.02,
      },
    },
    state,
  );
  assert.equal(events.length, 1);
  assert.deepEqual(events[0], {
    hook: "usage",
    usage: {
      uncached_input_tokens: 900,
      cache_read_input_tokens: 8000,
      cache_write_input_tokens: 100,
      output_tokens: 75,
    },
  });
  // Duplicate event for the same assistant message emits nothing.
  assert.deepEqual(
    usageEventsFromBusEvent(
      {
        type: "session.step.ended",
        data: {
          sessionID: "v2_sess",
          assistantMessageID: "v2_msg_1",
          tokens: { input: 900, output: 50, reasoning: 25, cache: { read: 8000, write: 100 } },
        },
      },
      state,
    ),
    [],
  );
  // V2 idle flushes nothing new for an already emitted step.
  assert.deepEqual(
    usageEventsFromBusEvent({ type: "session.idle", data: { sessionID: "v2_sess" } }, state),
    [],
  );
  // Missing tokens or huge zero tokens are ignored.
  assert.deepEqual(
    usageEventsFromBusEvent(
      {
        type: "session.step.ended",
        data: {
          sessionID: "v2_sess",
          assistantMessageID: "v2_msg_2",
          tokens: { input: 0, output: 0, reasoning: 0, cache: { read: 0, write: 0 } },
        },
      },
      state,
    ),
    [],
  );
});

test("usageEventsFromBusEvent ignores user/zero/empty events and maps compaction", () => {
  const state = new Map();
  assert.deepEqual(
    usageEventsFromBusEvent(
      {
        type: "message.updated",
        properties: {
          info: { id: "u1", role: "user", sessionID: "oc", tokens: { input: 5 } },
        },
      },
      state,
    ),
    [],
  );
  assert.deepEqual(
    usageEventsFromBusEvent(
      {
        type: "message.updated",
        properties: {
          info: assistantMessage({
            tokens: { input: 0, output: 0, reasoning: 0, cache: { read: 0, write: 0 } },
          }),
        },
      },
      state,
    ),
    [],
  );
  assert.deepEqual(usageEventsFromBusEvent(null, state), []);
  assert.deepEqual(usageEventsFromBusEvent({ type: "session.idle" }, state), []);
  assert.deepEqual(compactionEventsFromBusEvent({ type: "session.compacted" }), [
    { hook: "compaction" },
  ]);
  assert.deepEqual(
    compactionEventsFromBusEvent({ type: "session.compaction.ended", data: {} }),
    [{ hook: "compaction" }],
  );
  assert.deepEqual(
    compactionEventsFromBusEvent({ type: "session.compaction.started", data: {} }),
    [],
  );
  assert.deepEqual(compactionEventsFromBusEvent({ type: "session.idle" }), []);
});

function fakeResponse(ok, body = "{}", status = ok ? 200 : 500) {
  return {
    ok,
    status,
    async text() {
      return body;
    },
  };
}

test("createReporter posts batched hook events with auth and repo metadata", async () => {
  const calls = [];
  const options = {
    brokerUrl: "http://cb.test",
    sessionId: "sess/1",
    token: "cb_sess_tok",
    repoRef: "repo://shop/",
    repoRoot: "/repo",
    source: "hooks",
    batchMs: 1000,
    maxBatch: 2,
    debug: false,
  };
  const reporter = createReporter(options, {
    fetchImpl: async (url, init) => {
      calls.push({ url, init, payload: JSON.parse(init.body) });
      return fakeResponse(true);
    },
    logger: { log() {}, warn() {} },
    setTimeoutImpl: () => ({ unref() {} }),
    clearTimeoutImpl: () => {},
  });

  reporter.emit({ hook: "PostToolUse", tool: "read", file_path: "/repo/a.go" });
  reporter.emit({ hook: "PostToolUse", tool: "edit", file_path: "/repo/b.go" });
  reporter.emit({ hook: "usage", usage: { uncached_input_tokens: 10 } });
  await reporter.flush();

  assert.equal(calls.length, 2);
  assert.equal(calls[0].url, "http://cb.test/v1/adapters/hooks/sess%2F1");
  assert.equal(calls[0].init.method, "POST");
  assert.equal(calls[0].init.headers.Authorization, "Bearer cb_sess_tok");
  assert.equal(calls[0].init.headers["Content-Type"], "application/json");
  assert.equal(calls[0].payload.source, "hooks");
  assert.equal(calls[0].payload.repo_ref, "repo://shop/");
  assert.equal(calls[0].payload.repo_root, "/repo");
  assert.equal(calls[0].payload.events.length, 2);
  assert.equal(calls[1].payload.events.length, 1);
  assert.equal(reporter.stats.events, 3);
  assert.equal(reporter.stats.batches, 2);
  assert.equal(reporter.stats.ok, 2);
  assert.equal(reporter.stats.failed, 0);
});

test("createReporter reports HTTP errors without throwing and stop flushes", async () => {
  let calls = 0;
  const warns = [];
  const options = {
    brokerUrl: "http://cb.test",
    sessionId: "s",
    token: "t",
    repoRef: "",
    repoRoot: "",
    source: "self_report",
    batchMs: 1000,
    maxBatch: 10,
    debug: false,
  };
  const reporter = createReporter(options, {
    fetchImpl: async () => {
      calls += 1;
      return fakeResponse(false, '{"error":"bad"}', 500);
    },
    logger: { log() {}, warn: (msg) => warns.push(msg) },
    setTimeoutImpl: () => ({ unref() {} }),
    clearTimeoutImpl: () => {},
  });

  reporter.emit({ hook: "compaction" });
  await reporter.stop();
  assert.equal(calls, 1);
  assert.equal(reporter.stats.failed, 1);
  assert.match(reporter.stats.lastError, /HTTP 500/);
  assert.equal(warns.length, 1);
  assert.match(warns[0], /failed to send telemetry/);

  // After stop, new events are ignored.
  reporter.emit({ hook: "usage" });
  await reporter.flush();
  assert.equal(calls, 1);
  assert.equal(reporter.stats.events, 1);
});

test("createReporter schedules automatic batch flush", async () => {
  let scheduled = null;
  let scheduledMs = 0;
  let calls = 0;
  const options = {
    brokerUrl: "http://cb.test",
    sessionId: "s",
    token: "t",
    repoRef: "",
    repoRoot: "",
    source: "hooks",
    batchMs: 250,
    maxBatch: 10,
    debug: false,
  };
  const reporter = createReporter(options, {
    fetchImpl: async () => {
      calls += 1;
      return fakeResponse(true);
    },
    logger: { log() {}, warn() {} },
    setTimeoutImpl: (fn, ms) => {
      scheduled = fn;
      scheduledMs = ms;
      return { unref() {} };
    },
    clearTimeoutImpl: () => {
      scheduled = null;
    },
  });

  reporter.emit({ hook: "usage" });
  assert.ok(scheduled);
  assert.equal(scheduledMs, 250);
  scheduled();
  await reporter.flush();
  assert.equal(calls, 1);
});
