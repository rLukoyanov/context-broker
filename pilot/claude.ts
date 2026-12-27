import { spawn } from "node:child_process";

export interface ClaudeUsage {
  inputTokens: number;
  cacheCreationInputTokens: number;
  cacheReadInputTokens: number;
  outputTokens: number;
}

export interface ClaudeRunResult {
  ok: boolean;
  sessionId: string;
  model?: string;
  costUsd: number;
  usage: ClaudeUsage;
  numTurns: number;
  durationMs: number;
  resultText: string;
  error?: string;
}

export interface RunClaudeArgs {
  repoDir: string;
  sessionId: string;
  resume: boolean;
  prompt: string;
  timeoutMs?: number;
  claudeBin?: string;
}

function num(value: unknown): number {
  const n = Number(value ?? 0);
  return Number.isFinite(n) ? n : 0;
}

function parseJsonOutput(stdout: string): Record<string, unknown> | null {
  const trimmed = stdout.trim();
  if (!trimmed) return null;
  try {
    return JSON.parse(trimmed) as Record<string, unknown>;
  } catch {
    // Fallback: some clients may print extra lines before the final JSON result.
    const lines = trimmed.split(/\r?\n/).filter((line) => line.trim().startsWith("{"));
    for (let i = lines.length - 1; i >= 0; i -= 1) {
      try {
        return JSON.parse(lines[i]!) as Record<string, unknown>;
      } catch {
        // try previous line
      }
    }
    return null;
  }
}

/**
 * Runs one non-interactive Claude Code turn in the repository directory.
 * First call of a worker uses --session-id; later calls use --resume.
 * MCP is disabled for both arms (the pilot harness talks to the broker itself).
 */
export function runClaudeTask(args: RunClaudeArgs): Promise<ClaudeRunResult> {
  const claudeBin = args.claudeBin ?? process.env.CLAUDE_BIN ?? "claude";
  const claudeArgs = [
    "-p",
    args.prompt,
    "--output-format",
    "json",
    "--dangerously-skip-permissions",
    "--strict-mcp-config",
    "--mcp-config",
    JSON.stringify({ mcpServers: {} }),
    ...(args.resume ? ["--resume", args.sessionId] : ["--session-id", args.sessionId]),
  ];
  const timeoutMs = args.timeoutMs ?? 240_000;

  return new Promise((resolve) => {
    const child = spawn(claudeBin, claudeArgs, {
      cwd: args.repoDir,
      env: { ...process.env },
      stdio: ["ignore", "pipe", "pipe"],
    });
    let stdout = "";
    let stderr = "";
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      child.kill("SIGKILL");
    }, timeoutMs);
    child.stdout.on("data", (chunk) => {
      stdout += String(chunk);
    });
    child.stderr.on("data", (chunk) => {
      stderr += String(chunk);
      if (stderr.length > 20_000) stderr = stderr.slice(-20_000);
    });
    const finish = (result: ClaudeRunResult) => {
      clearTimeout(timer);
      resolve(result);
    };
    child.on("error", (err) => {
      finish({
        ok: false,
        sessionId: args.sessionId,
        costUsd: 0,
        usage: { inputTokens: 0, cacheCreationInputTokens: 0, cacheReadInputTokens: 0, outputTokens: 0 },
        numTurns: 0,
        durationMs: 0,
        resultText: "",
        error: `failed to start claude: ${err.message}`,
      });
    });
    child.on("close", (code) => {
      const parsed = parseJsonOutput(stdout);
      if (!parsed) {
        finish({
          ok: false,
          sessionId: args.sessionId,
          costUsd: 0,
          usage: { inputTokens: 0, cacheCreationInputTokens: 0, cacheReadInputTokens: 0, outputTokens: 0 },
          numTurns: 0,
          durationMs: 0,
          resultText: "",
          error: timedOut
            ? `claude timed out after ${timeoutMs} ms`
            : `claude returned no JSON (exit=${code}): ${(stderr || stdout).slice(-1000)}`,
        });
        return;
      }
      const modelUsage = parsed.modelUsage as Record<string, unknown> | undefined;
      const model = modelUsage && Object.keys(modelUsage)[0] ? Object.keys(modelUsage)[0] : undefined;
      const usage = (parsed.usage ?? {}) as Record<string, unknown>;
      const isError = Boolean(parsed.is_error) || code !== 0 || timedOut;
      const resultText = typeof parsed.result === "string" ? parsed.result : "";
      finish({
        ok: !isError,
        sessionId: typeof parsed.session_id === "string" ? parsed.session_id : args.sessionId,
        model,
        costUsd: num(parsed.total_cost_usd),
        usage: {
          inputTokens: num(usage.input_tokens),
          cacheCreationInputTokens: num(usage.cache_creation_input_tokens),
          cacheReadInputTokens: num(usage.cache_read_input_tokens),
          outputTokens: num(usage.output_tokens),
        },
        numTurns: num(parsed.num_turns),
        durationMs: num(parsed.duration_ms),
        resultText: resultText.slice(0, 4000),
        ...(isError
          ? {
              error: timedOut
                ? `claude timed out after ${timeoutMs} ms`
                : `claude error: subtype=${String(parsed.subtype)} api_error_status=${String(parsed.api_error_status)} ${resultText.slice(0, 500)}`,
            }
          : {}),
      });
    });
  });
}
