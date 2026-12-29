// OpenCode server plugin: forwards file read/edit telemetry, compaction events
// and per-message token usage to Context Broker's hooks adapter
// (POST /v1/adapters/hooks/{sessionId}).
//
// OpenCode 1.x loads plugin modules as:
//   export default async (input: PluginInput, options?: PluginOptions) => Hooks
// so this module has no runtime dependency on @opencode-ai/plugin.
import {
  compactionEventsFromBusEvent,
  createReporter,
  normalizeOptions,
  toolEventsFromHook,
  usageEventsFromBusEvent,
} from "./telemetry.js";

export default async function contextBrokerTelemetry(input = {}, options = {}) {
  const env = typeof process !== "undefined" && process.env ? process.env : {};
  const ctx = input && typeof input === "object" ? input : {};
  const cwd =
    ctx.worktree ||
    ctx.directory ||
    (typeof process !== "undefined" && typeof process.cwd === "function" ? process.cwd() : "");
  const opts = normalizeOptions(options, env, cwd);

  if (!opts.enabled) {
    if (opts.reason && opts.reason !== "disabled in plugin options") {
      console.warn(`[context-broker] telemetry disabled: ${opts.reason}`);
    }
    return {};
  }

  const logger = console;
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

  function eventSessionId(event) {
    if (!event || typeof event !== "object") return "";
    return (
      event.properties?.sessionID ??
      event.properties?.info?.sessionID ??
      event.sessionID ??
      event.info?.sessionID ??
      ""
    );
  }

  return {
    "tool.execute.after": async (hookInput, output) => {
      if (!allowedOpenCodeSession(hookInput?.sessionID)) return;
      const events = safe(() => toolEventsFromHook(hookInput, output));
      if (events && events.length > 0) reporter.emit(events);
    },
    event: async (hookInput) => {
      const event = hookInput && typeof hookInput === "object" ? hookInput.event : undefined;
      if (!event) return;
      if (!allowedOpenCodeSession(eventSessionId(event))) return;
      const events = safe(() => [
        ...usageEventsFromBusEvent(event, usageState),
        ...compactionEventsFromBusEvent(event),
      ]);
      if (events && events.length > 0) reporter.emit(events);
      // Flush all pending tool/usage/compaction events when the session finishes
      // its turn; `opencode run` exits shortly after this event.
      if (event.type === "session.idle") {
        await safe(() => reporter.flush());
      }
    },
  };
}
