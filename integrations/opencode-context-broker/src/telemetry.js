// Pure helpers for the OpenCode -> Context Broker telemetry plugin.
// Kept free of OpenCode imports so they can be unit-tested with node:test.

const READ_TOOLS = new Set([
  "read", "read_file", "readfile", "view", "view_file", "open_file", "cat",
]);
const WRITE_TOOLS = new Set([
  "edit", "edit_file", "write", "write_file", "multiedit", "multi_edit",
  "patch", "apply_patch", "create_file", "str_replace", "replace_file",
]);

function clampInt(value, fallback, min, max) {
  const n = Number(value);
  if (!Number.isFinite(n)) return fallback;
  return Math.min(max, Math.max(min, Math.trunc(n)));
}

function cleanString(value) {
  return typeof value === "string" ? value.trim() : "";
}

export function normalizeOptions(options, env = {}, cwd = "") {
  const raw = options && typeof options === "object" ? options : {};
  const e = env && typeof env === "object" ? env : {};
  const brokerUrl = String(raw.brokerUrl ?? raw.url ?? e.CB_URL ?? "http://127.0.0.1:8787")
    .trim()
    .replace(/\/+$/, "");
  const sessionId = String(raw.sessionId ?? raw.sessionID ?? e.CB_SESSION_ID ?? "").trim();
  const token = String(
    raw.ingestToken ??
      raw.sessionToken ??
      raw.token ??
      e.CB_INGEST_TOKEN ??
      e.CB_SESSION_TOKEN ??
      "",
  ).trim();
  const repoRef = String(raw.repoRef ?? raw.repo_ref ?? e.CB_REPO_REF ?? "").trim();
  const repoRoot = String(raw.repoRoot ?? raw.repo_root ?? e.CB_REPO_ROOT ?? cwd ?? "").trim();
  const opencodeSessionId = String(
    raw.opencodeSessionId ?? raw.opencode_session_id ?? e.CB_OPENCODE_SESSION_ID ?? "",
  ).trim();
  const source = String(raw.source ?? e.CB_HOOK_SOURCE ?? "hooks").trim() || "hooks";
  const batchMs = clampInt(raw.batchMs, 500, 50, 60_000);
  const maxBatch = clampInt(raw.maxBatch, 100, 1, 200);
  const debug = raw.debug === true || raw.debug === "true" || e.CB_PLUGIN_DEBUG === "1";
  let reason = "";
  if (raw.enabled === false) reason = "disabled in plugin options";
  else if (!brokerUrl) reason = "brokerUrl is empty";
  else if (!sessionId) reason = "sessionId / CB_SESSION_ID is missing";
  else if (!token) reason = "token / CB_INGEST_TOKEN / CB_SESSION_TOKEN is missing";
  return {
    enabled: reason === "",
    reason,
    brokerUrl,
    sessionId,
    token,
    repoRef,
    repoRoot,
    opencodeSessionId,
    source,
    batchMs,
    maxBatch,
    debug,
  };
}

function toolKind(tool) {
  const t = cleanString(tool).toLowerCase();
  if (!t) return null;
  if (WRITE_TOOLS.has(t)) return "write";
  if (READ_TOOLS.has(t)) return "read";
  // Handle namespaced tools such as "filesystem.edit" or "file:write".
  if (/(^|[._:-])(edit|write|patch|apply_patch|multiedit|create_file|str_replace)([._:-]|$)/.test(t)) return "write";
  if (/(^|[._:-])(read|read_file|view|cat)([._:-]|$)/.test(t)) return "read";
  // OpenCode tool ids are lowercase and may be exposed as "read", "edit", "write".
  return null;
}

function argsFromHook(input, output) {
  const src = input && typeof input === "object" ? input : {};
  const args = src.args ?? src.arguments ?? src.input ?? src.parameters;
  if (args && typeof args === "object") return args;
  const out = output && typeof output === "object" ? output : {};
  return out.args && typeof out.args === "object" ? out.args : {};
}

function filePathFromArgs(args) {
  if (!args || typeof args !== "object") return "";
  const keys = ["filePath", "file_path", "path", "file", "filename", "filepath", "target_file"];
  for (const key of keys) {
    const value = args[key];
    if (typeof value === "string" && value.trim()) return value.trim();
  }
  return "";
}

// OpenCode's apply_patch tool carries one `patchText` instead of a single path.
function patchPathsFromArgs(args) {
  if (!args || typeof args !== "object") return [];
  const patch = args.patchText ?? args.patch ?? args.patch_text ?? args.input;
  if (typeof patch !== "string" || !patch.trim()) return [];
  const paths = [];
  for (const line of patch.split(/\r?\n/)) {
    const m = /^\*\*\* (?:Add|Update|Delete) File:\s*(.+?)\s*$/.exec(line);
    if (m && m[1]) paths.push(m[1]);
  }
  return [...new Set(paths)];
}

function isErrorStatus(value) {
  if (typeof value !== "string") return false;
  const s = value.toLowerCase();
  return s === "error" || s === "failed" || s === "cancelled" || s === "canceled";
}

// toolEventsFromHook accepts an OpenCode V1 tool.execute.after call:
//   input = {tool, sessionID, callID, args}, output = {title, output, metadata}
// (and also tolerates an event-like object with `tool` + `input`/`args`).
// It returns zero or more Context Broker HookEvents.
export function toolEventsFromHook(input, output) {
  const src = input && typeof input === "object" ? input : {};
  const out = output && typeof output === "object" ? output : {};
  if (isErrorStatus(src.status) || isErrorStatus(out.status) || out.isError === true) return [];
  const tool = src.tool ?? src.toolID ?? src.toolName ?? src.name ?? out.tool;
  const kind = toolKind(tool);
  if (!kind) return [];
  const args = argsFromHook(src, out);
  const direct = filePathFromArgs(args);
  const paths = direct ? [direct] : patchPathsFromArgs(args);
  const events = [];
  for (const filePath of paths) {
    if (!filePath || filePath === "." || filePath === ".." || filePath.endsWith("/")) continue;
    if (kind === "read") {
      events.push({
        hook: "PostToolUse",
        tool: String(tool),
        file_path: filePath,
        action: "seen",
        cache_state: "hot",
      });
    } else {
      events.push({
        hook: "PostToolUse",
        tool: String(tool),
        file_path: filePath,
        action: "written",
      });
    }
  }
  return events;
}

function toCount(value) {
  const n = Number(value);
  if (!Number.isFinite(n) || n <= 0) return 0;
  return Math.trunc(n);
}

// Maps OpenCode AssistantMessage.tokens to Context Broker UsageInput units.
// OpenCode stores reasoning separately and prices it at the output rate, so
// output_tokens = output + reasoning (the same total OpenCode displays/bills).
function tokenSnapshot(tokens) {
  if (!tokens || typeof tokens !== "object") return null;
  const input = toCount(tokens.input ?? tokens.noCache);
  const cacheRead = toCount(tokens.cache?.read ?? tokens.cacheRead ?? tokens.cache_read);
  const cacheWrite = toCount(tokens.cache?.write ?? tokens.cacheWrite ?? tokens.cache_write);
  const output = toCount(tokens.output) + toCount(tokens.reasoning);
  if (input + cacheRead + cacheWrite + output <= 0) return null;
  return { input, cacheRead, cacheWrite, output };
}

const ZERO = Object.freeze({ input: 0, cacheRead: 0, cacheWrite: 0, output: 0 });

function usageDeltaEvent(entry) {
  if (!entry || !entry.latest) return null;
  const latest = entry.latest;
  const prev = entry.emitted || ZERO;
  const delta = {
    input: Math.max(0, latest.input - prev.input),
    cacheRead: Math.max(0, latest.cacheRead - prev.cacheRead),
    cacheWrite: Math.max(0, latest.cacheWrite - prev.cacheWrite),
    output: Math.max(0, latest.output - prev.output),
  };
  if (delta.input + delta.cacheRead + delta.cacheWrite + delta.output <= 0) return null;
  entry.emitted = { ...latest };
  const usage = {
    uncached_input_tokens: delta.input,
    cache_read_input_tokens: delta.cacheRead,
    cache_write_input_tokens: delta.cacheWrite,
    output_tokens: delta.output,
  };
  if (entry.provider) usage.provider = entry.provider;
  if (entry.model) usage.model = entry.model;
  return { hook: "usage", usage };
}

// usageEventsFromBusEvent returns zero or more `usage` hook events for OpenCode
// bus events. State is a Map(messageID -> {sessionID, provider, model, latest,
// emitted}); pass a persistent Map from the plugin instance.
//
// `message.updated` events stream repeatedly while a message is generated, so
// tokens are emitted only once per completed message (or partially once the
// session goes idle), and only as deltas against what was already emitted.
function getOrCreateUsageEntry(state, messageID, sessionID, provider, model, snapshot) {
  let entry = state.get(messageID);
  if (!entry) {
    entry = { sessionID: "", provider: "", model: "", latest: null, emitted: null };
    state.set(messageID, entry);
  }
  if (sessionID) entry.sessionID = sessionID;
  if (provider) entry.provider = provider;
  if (model) entry.model = model;
  entry.latest = snapshot;
  return entry;
}

export function usageEventsFromBusEvent(event, state = new Map()) {
  if (!event || typeof event !== "object") return [];
  // OpenCode V1: message.updated streams assistant messages; emit once the
  // message has time.completed (or at session.idle).
  if (event.type === "message.updated") {
    const info = event.properties?.info ?? event.data?.info ?? event.info;
    if (!info || info.role !== "assistant" || !info.id) return [];
    const snapshot = tokenSnapshot(info.tokens);
    if (!snapshot) return [];
    const entry = getOrCreateUsageEntry(
      state,
      info.id,
      info.sessionID,
      info.providerID,
      info.modelID,
      snapshot,
    );
    if (!info.time || !info.time.completed) return [];
    const ev = usageDeltaEvent(entry);
    return ev ? [ev] : [];
  }
  // OpenCode V2: one session.step.ended event per completed model step, with
  // that step's token counts and assistantMessageID.
  if (event.type === "session.step.ended") {
    const data = event.data ?? event.properties ?? event;
    const messageID = data.assistantMessageID ?? data.messageID ?? event.id;
    if (!messageID) return [];
    const snapshot = tokenSnapshot(data.tokens);
    if (!snapshot) return [];
    const entry = getOrCreateUsageEntry(
      state,
      messageID,
      data.sessionID,
      data.providerID,
      data.modelID,
      snapshot,
    );
    const ev = usageDeltaEvent(entry);
    return ev ? [ev] : [];
  }
  if (event.type === "session.idle") {
    const sid = event.properties?.sessionID ?? event.data?.sessionID ?? event.sessionID;
    if (!sid) return [];
    const events = [];
    for (const entry of state.values()) {
      if (entry.sessionID !== sid || !entry.latest) continue;
      const ev = usageDeltaEvent(entry);
      if (ev) events.push(ev);
    }
    return events;
  }
  return [];
}

// compactionEventsFromBusEvent maps OpenCode's post-compaction events to the
// hooks adapter `compaction` event (no retained ids => manifest becomes cold).
// V1 emits session.compacted; V2 emits session.compaction.ended.
export function compactionEventsFromBusEvent(event) {
  if (!event || typeof event !== "object") return [];
  if (event.type === "session.compacted" || event.type === "session.compaction.ended") {
    return [{ hook: "compaction" }];
  }
  return [];
}

export function createReporter(options, deps = {}) {
  const fetchImpl = deps.fetchImpl ?? globalThis.fetch;
  const logger = deps.logger ?? console;
  const setTimer = deps.setTimeoutImpl ?? setTimeout;
  const clearTimer = deps.clearTimeoutImpl ?? clearTimeout;
  const queue = [];
  let timer = null;
  let stopped = false;
  let activeFlush = null;
  const stats = { events: 0, batches: 0, ok: 0, failed: 0, lastError: "" };

  const endpoint = () =>
    `${options.brokerUrl}/v1/adapters/hooks/${encodeURIComponent(options.sessionId)}`;

  function clearScheduled() {
    if (timer !== null) {
      clearTimer(timer);
      timer = null;
    }
  }

  function schedule() {
    if (timer !== null || stopped) return;
    timer = setTimer(() => {
      timer = null;
      void flush();
    }, options.batchMs);
    if (timer && typeof timer.unref === "function") timer.unref();
  }

  async function sendBatch(batch) {
    const payload = { source: options.source, events: batch };
    if (options.repoRef) payload.repo_ref = options.repoRef;
    if (options.repoRoot) payload.repo_root = options.repoRoot;
    try {
      if (typeof fetchImpl !== "function") throw new Error("fetch is unavailable");
      const response = await fetchImpl(endpoint(), {
        method: "POST",
        headers: {
          Authorization: `Bearer ${options.token}`,
          "Content-Type": "application/json",
        },
        body: JSON.stringify(payload),
      });
      if (!response || !response.ok) {
        let detail = "";
        try {
          detail = response ? await response.text() : "no response";
        } catch {
          detail = "";
        }
        const err = new Error(
          `HTTP ${response ? response.status : "?"}${detail ? `: ${detail.slice(0, 300)}` : ""}`,
        );
        err.status = response ? response.status : 0;
        throw err;
      }
      stats.ok += 1;
      stats.batches += 1;
      if (options.debug) logger.log?.(`[context-broker] sent ${batch.length} hook event(s)`);
    } catch (err) {
      stats.failed += 1;
      stats.lastError = err instanceof Error ? err.message : String(err);
      // Avoid flooding the TUI when the broker is temporarily down, but keep
      // the first error and occasional reminders visible without debug mode.
      if (stats.failed === 1 || stats.failed % 20 === 0) {
        logger.warn?.(`[context-broker] failed to send telemetry: ${stats.lastError}`);
      }
    }
  }

  async function flush() {
    clearScheduled();
    if (activeFlush) {
      await activeFlush;
      if (queue.length === 0) return;
    }
    const drain = (async () => {
      while (queue.length > 0) {
        const batch = queue.splice(0, options.maxBatch);
        await sendBatch(batch);
      }
    })();
    activeFlush = drain;
    try {
      await drain;
    } finally {
      if (activeFlush === drain) activeFlush = null;
    }
    if (queue.length > 0) await flush();
  }

  function emit(events) {
    if (stopped) return;
    const list = Array.isArray(events) ? events : [events];
    for (const event of list) {
      if (!event || typeof event !== "object") continue;
      queue.push(event);
      stats.events += 1;
    }
    if (queue.length === 0) return;
    if (queue.length >= options.maxBatch) {
      void flush();
    } else {
      schedule();
    }
  }

  async function stop() {
    stopped = true;
    await flush();
  }

  return { endpoint, emit, flush, stop, stats, options };
}
