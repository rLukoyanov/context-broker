// OpenCode server plugin (V1 + V2): forwards file read/edit telemetry,
// compaction events and token usage to Context Broker's hooks adapter
// (POST /v1/adapters/hooks/{sessionId}).
//
// V1 (OpenCode 1.18.29+): default export object with server(input, options)
//   returning Hooks; loaded via config `plugin`.
// V2: the same object's { id, setup(ctx) } is called; loaded via config
//   `plugins` / local plugin directory. V2 registers hooks on domains
//   (ctx.tool.hook, ctx.event.subscribe) instead of returning them.
//
// No runtime dependency on @opencode/plugin or @opencode-ai/plugin is needed.
import {
  compactionEventsFromBusEvent,
  createReporter,
  normalizeOptions,
  toolEventsFromHook,
  usageEventsFromBusEvent,
} from "./telemetry.js";

const PLUGIN_ID = "context-broker-telemetry";

function eventSessionId(event) {
  if (!event || typeof event !== "object") return "";
  return (
    event.properties?.sessionID ??
    event.properties?.info?.sessionID ??
    event.data?.sessionID ??
    event.data?.info?.sessionID ??
    event.sessionID ??
    event.info?.sessionID ??
    ""
  );
}

function createRuntime(rawOptions, input) {
  const env = typeof process !== "undefined" && process.env ? process.env : {};
  const ctx = input && typeof input === "object" ? input : {};
  const cwd =
    ctx.worktree ||
    ctx.directory ||
    ctx.location?.directory ||
    (typeof process !== "undefined" && typeof process.cwd === "function" ? process.cwd() : "");
  const opts = normalizeOptions(rawOptions, env, cwd);
  const logger = console;

  if (!opts.enabled) {
    if (opts.reason && opts.reason !== "disabled in plugin options") {
      logger.warn?.(`[context-broker] telemetry disabled: ${opts.reason}`);
    }
    return null;
  }

  const reporter = createReporter(opts, { logger });
  const usageState = new Map();
  const allowedOpenCodeSession = (sid) =>
    !opts.opencodeSessionId || sid === opts.opencodeSessionId;

  if (opts.debug) {
    logger.log?.(
      `[context-broker] telemetry: url=${opts.brokerUrl} session=${opts.sessionId} repoRef=${opts.repoRef || "(unset)"} repoRoot=${opts.repoRoot || "(unset)"}${opts.opencodeSessionId ? ` opencodeSession=${opts.opencodeSessionId}` : ""}`,
    );
  }
  if (!opts.repoRef) {
    logger.warn?.(
      "[context-broker] repoRef is not set: file read/edit events will be sent without a repo_ref and will not match artifacts",
    );
  }

  const safe = (fn) => {
    try {
      return fn();
    } catch (err) {
      if (opts.debug) {
        logger.warn?.(
          `[context-broker] telemetry hook error: ${err instanceof Error ? err.message : String(err)}`,
        );
      }
      return undefined;
    }
  };

  return {
    opts,
    reporter,
    // Accepts both V1 tool.execute.after(input, output) and V2 tool hook
    // execute.after(event). Failed V2 calls have status "error" and are skipped.
    async onTool(hookInput, output) {
      if (!allowedOpenCodeSession(hookInput?.sessionID)) return;
      const events = safe(() => toolEventsFromHook(hookInput, output));
      if (events && events.length > 0) reporter.emit(events);
    },
    // Accepts both V1 event({ event }) and V2 event stream events. V1 events
    // use `properties`; V2 events use `data` (both handled by telemetry.js).
    async onBusEvent(event) {
      if (!event) return;
      if (!allowedOpenCodeSession(eventSessionId(event))) return;
      const events = safe(() => [
        ...usageEventsFromBusEvent(event, usageState),
        ...compactionEventsFromBusEvent(event),
      ]);
      if (events && events.length > 0) reporter.emit(events);
      // Flush all pending tool/usage/compaction events when the session
      // finishes its turn; `opencode run` exits shortly after this event.
      if (event.type === "session.idle") {
        await safe(() => reporter.flush());
      }
    },
  };
}

const plugin = {
  id: PLUGIN_ID,

  // OpenCode V2 entrypoint: ctx.tool.hook + ctx.event.subscribe.
  async setup(ctx) {
    const runtime = createRuntime(ctx?.options, ctx);
    if (!runtime) return;
    const controller = new AbortController();

    if (ctx?.tool && typeof ctx.tool.hook === "function") {
      await ctx.tool.hook("execute.after", async (event) => {
        await runtime.onTool(event);
      });
    }

    let subscription = Promise.resolve();
    if (ctx?.event && typeof ctx.event.subscribe === "function") {
      subscription = (async () => {
        try {
          for await (const event of ctx.event.subscribe({ signal: controller.signal })) {
            await runtime.onBusEvent(event);
          }
        } catch (err) {
          if (!controller.signal.aborted && runtime.opts.debug) {
            console.warn?.(
              `[context-broker] event subscription stopped: ${err instanceof Error ? err.message : String(err)}`,
            );
          }
        }
      })();
    }

    return async () => {
      controller.abort();
      try {
        await subscription;
      } catch {
        // Subscription failures must not block plugin cleanup.
      }
      await runtime.reporter.stop();
    };
  },

  // OpenCode V1 entrypoint (1.18.29+ object form): returns legacy Hooks.
  async server(input, options) {
    const runtime = createRuntime(options, input);
    if (!runtime) return {};
    return {
      "tool.execute.after": async (hookInput, output) => {
        await runtime.onTool(hookInput, output);
      },
      event: async (hookInput) => {
        const event = hookInput && typeof hookInput === "object" ? hookInput.event : undefined;
        await runtime.onBusEvent(event);
      },
    };
  },
};

export default plugin;
