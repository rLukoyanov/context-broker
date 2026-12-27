#!/usr/bin/env tsx
/**
 * Real-agent pilot: Claude Code CLI on the same synthetic repo/workload,
 * baseline priority queue (no broker) vs Context Broker.
 *
 * Requires: `claude` CLI authenticated and authorized for use, Postgres up.
 * Run: npm run db:up && npm run pilot:real
 */
import "dotenv/config";
import { randomUUID } from "node:crypto";
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import type { Server } from "node:http";
import type { AddressInfo } from "node:net";
import pg from "pg";
import {
  MODULE_COUNT,
  createRepo,
  enforceWriteScope,
  initialRepoFiles,
  restoreRepoSnapshot,
  snapshotRepo,
  verifyTask,
} from "./repo-template.js";
import {
  buildPilotWorkload,
  prioritiesForSeed,
  renderBaselinePrompt,
  renderBrokerPilotPrompt,
  type PilotPriorities,
  type PilotTask,
} from "./workload.js";
import { runClaudeTask, type ClaudeRunResult } from "./claude.js";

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

type Json = Record<string, any>;
type ArmName = "baseline" | "broker";

interface AttemptRecord {
  arm: ArmName;
  task_id: string;
  worker: number;
  attempt: number;
  ok: boolean;
  scope_ok: boolean;
  scope_detail: string;
  verify_ok: boolean;
  verify_detail: string;
  prompt_chars: number;
  context?: {
    already_available: string[];
    must_read: string[];
    must_refresh: string[];
  };
  claude: {
    ok: boolean;
    model?: string;
    cost_usd: number;
    input_tokens: number;
    cache_creation_input_tokens: number;
    cache_read_input_tokens: number;
    output_tokens: number;
    num_turns: number;
    duration_ms: number;
    error?: string;
  };
}

interface ArmSummary {
  tasks_total: number;
  verified_tasks: number;
  pass_rate: number;
  attempts: number;
  total_cost_usd: number;
  cvt_usd: number | null;
  tokens: {
    input_tokens: number;
    cache_creation_input_tokens: number;
    cache_read_input_tokens: number;
    output_tokens: number;
  };
  total_turns: number;
  total_claude_duration_ms: number;
}

function argValue(name: string, fallback: string): string {
  const prefix = `--${name}=`;
  const found = process.argv.find((arg) => arg.startsWith(prefix));
  return found ? found.slice(prefix.length) : fallback;
}

function roundUsd(value: number): number {
  return Math.round((value + Number.EPSILON) * 1_000_000) / 1_000_000;
}

function tokensFor(text: string): number {
  return Math.ceil(text.length / 4);
}

function claudeFields(result: ClaudeRunResult): AttemptRecord["claude"] {
  return {
    ok: result.ok,
    ...(result.model ? { model: result.model } : {}),
    cost_usd: result.costUsd,
    input_tokens: result.usage.inputTokens,
    cache_creation_input_tokens: result.usage.cacheCreationInputTokens,
    cache_read_input_tokens: result.usage.cacheReadInputTokens,
    output_tokens: result.usage.outputTokens,
    num_turns: result.numTurns,
    duration_ms: result.durationMs,
    ...(result.error ? { error: result.error } : {}),
  };
}

function summarize(records: AttemptRecord[], totalTasks: number): ArmSummary {
  const verified = new Set(records.filter((r) => r.ok).map((r) => r.task_id)).size;
  const totalCost = records.reduce((sum, r) => sum + r.claude.cost_usd, 0);
  const tokens = records.reduce(
    (acc, r) => ({
      input_tokens: acc.input_tokens + r.claude.input_tokens,
      cache_creation_input_tokens: acc.cache_creation_input_tokens + r.claude.cache_creation_input_tokens,
      cache_read_input_tokens: acc.cache_read_input_tokens + r.claude.cache_read_input_tokens,
      output_tokens: acc.output_tokens + r.claude.output_tokens,
    }),
    { input_tokens: 0, cache_creation_input_tokens: 0, cache_read_input_tokens: 0, output_tokens: 0 }
  );
  return {
    tasks_total: totalTasks,
    verified_tasks: verified,
    pass_rate: totalTasks > 0 ? verified / totalTasks : 0,
    attempts: records.length,
    total_cost_usd: roundUsd(totalCost),
    cvt_usd: verified > 0 ? roundUsd(totalCost / verified) : null,
    tokens,
    total_turns: records.reduce((sum, r) => sum + r.claude.num_turns, 0),
    total_claude_duration_ms: records.reduce((sum, r) => sum + r.claude.duration_ms, 0),
  };
}

async function ensureDatabase(databaseUrl: string): Promise<void> {
  const url = new URL(databaseUrl);
  const dbName = url.pathname.replace(/^\//, "");
  if (!/^[A-Za-z0-9_]+$/.test(dbName)) throw new Error(`Unsafe database name: ${dbName}`);
  const adminUrl = new URL(databaseUrl);
  adminUrl.pathname = "/postgres";
  const client = new pg.Client({ connectionString: adminUrl.toString() });
  await client.connect();
  try {
    const exists = await client.query("SELECT 1 FROM pg_database WHERE datname = $1", [dbName]);
    if (!exists.rowCount) await client.query(`CREATE DATABASE "${dbName}"`);
  } finally {
    await client.end();
  }
}

class BaselineArm {
  readonly records: AttemptRecord[] = [];
  finished = false;
  private cursor = 0;
  private readonly states: Array<{
    task: PilotTask;
    order: number;
    status: "blocked" | "ready" | "done" | "failed";
    failures: number;
    attempts: number;
  }>;
  private readonly workers: Array<{ index: number; sessionId: string; started: boolean }>;

  constructor(
    private readonly repoDir: string,
    tasks: PilotTask[],
    private readonly workerCount: number
  ) {
    this.states = tasks.map((task, order) => ({
      task,
      order,
      status: task.dependencies.length === 0 ? "ready" : "blocked",
      failures: 0,
      attempts: 0,
    }));
    this.workers = Array.from({ length: workerCount }, (_, index) => ({
      index,
      sessionId: randomUUID(),
      started: false,
    }));
  }

  private unblockDependents(): void {
    const byId = new Map(this.states.map((s) => [s.task.id, s]));
    for (const state of this.states) {
      if (state.status !== "blocked") continue;
      if (state.task.dependencies.every((dep) => byId.get(dep)?.status === "done")) state.status = "ready";
    }
  }

  async step(): Promise<void> {
    if (this.finished) return;
    const ready = this.states
      .filter((s) => s.status === "ready")
      .sort((a, b) => b.task.priority - a.task.priority || a.order - b.order);
    if (ready.length === 0) {
      this.finished = true;
      return;
    }
    const state = ready[0]!;
    const worker = this.workers[this.cursor % this.workerCount]!;
    this.cursor += 1;
    const task = state.task;
    state.attempts += 1;
    const prompt = renderBaselinePrompt(task);
    const before = await snapshotRepo(this.repoDir);
    const claude = await runClaudeTask({
      repoDir: this.repoDir,
      sessionId: worker.sessionId,
      resume: worker.started,
      prompt,
    });
    worker.started = true;

    let scope = { ok: false, detail: "claude invocation failed" };
    let verify = { ok: false, detail: "not run" };
    if (claude.ok) {
      scope = await enforceWriteScope(this.repoDir, before, task.writeFiles[0]!);
      if (scope.ok) verify = await verifyTask(this.repoDir, task.module, task.step);
    }
    const ok = claude.ok && scope.ok && verify.ok;
    if (ok) {
      state.status = "done";
      this.unblockDependents();
    } else {
      await restoreRepoSnapshot(this.repoDir, before);
      state.failures += 1;
      if (state.failures >= task.maxFailures) state.status = "failed";
    }
    this.records.push({
      arm: "baseline",
      task_id: task.id,
      worker: worker.index,
      attempt: state.attempts,
      ok,
      scope_ok: scope.ok,
      scope_detail: scope.detail,
      verify_ok: verify.ok,
      verify_detail: verify.detail,
      prompt_chars: prompt.length,
      claude: claudeFields(claude),
    });
  }
}

interface ArtifactState {
  ref: string;
  brokerId: string;
  currentVersion: string;
  versionSeq: number;
  sizeTokens: number;
}

interface BrokerWorker {
  index: number;
  sessionId: string;
  claudeSessionId: string;
  token: string;
  knowledge: Map<string, { version: string }>;
  contextTokens: number;
  started: boolean;
}

class BrokerArm {
  readonly records: AttemptRecord[] = [];
  finished = false;
  private cursor = 0;
  private readonly attempts = new Map<string, number>();
  private requestSeq = 0;

  constructor(
    private readonly repoDir: string,
    private readonly tasks: PilotTask[],
    private readonly baseUrl: string,
    private readonly adminToken: string,
    private readonly artifacts: Map<string, ArtifactState>,
    private readonly artifactByBrokerId: Map<string, ArtifactState>,
    private readonly taskByBrokerId: Map<string, PilotTask>,
    private readonly workers: BrokerWorker[]
  ) {}

  private api(method: string, route: string, token: string, body?: unknown): Promise<Json> {
    return pilotApi(this.baseUrl, method, route, token, body);
  }

  private async syncManifest(worker: BrokerWorker): Promise<void> {
    const manifest = await this.api("GET", `/v1/sessions/${worker.sessionId}/context-manifest`, worker.token);
    const entries = [...worker.knowledge.entries()].map(([ref, known]) => {
      const artifact = this.artifacts.get(ref)!;
      const current = known.version === artifact.currentVersion;
      return {
        artifact_id: artifact.brokerId,
        version: known.version,
        state: current ? "in_context" : "stale",
        position: "history",
        tokens: artifact.sizeTokens,
        cache: { state: current ? "hot" : "unknown", confidence: current ? 0.8 : 0 },
      };
    });
    await this.api("PUT", `/v1/sessions/${worker.sessionId}/context-manifest`, worker.token, {
      base_revision: manifest.revision,
      source: "snapshot",
      used_tokens: worker.contextTokens,
      entries,
    });
  }

  private noteContextFromDelta(worker: BrokerWorker, delta: Json): void {
    for (const entry of delta.must_read ?? []) {
      const artifact = this.artifactByBrokerId.get(entry.artifact_id);
      if (!artifact) continue;
      worker.knowledge.set(artifact.ref, { version: entry.version });
      worker.contextTokens += Number(entry.tokens ?? artifact.sizeTokens);
    }
    for (const entry of delta.must_refresh ?? []) {
      const artifact = this.artifactByBrokerId.get(entry.artifact_id);
      if (!artifact) continue;
      worker.knowledge.set(artifact.ref, { version: entry.to_version });
      worker.contextTokens += Number(entry.tokens ?? 400);
    }
  }

  async step(): Promise<void> {
    if (this.finished) return;
    const worker = this.workers[this.cursor % this.workers.length]!;
    this.cursor += 1;
    await this.syncManifest(worker);
    const next = await this.api("POST", `/v1/sessions/${worker.sessionId}/next-task`, worker.token, {
      wait_seconds: 0,
      request_id: `pilot-next-${++this.requestSeq}`,
    });
    if (next.result !== "task") {
      this.finished = true;
      return;
    }
    const task = this.taskByBrokerId.get(next.task.id);
    if (!task) throw new Error(`Unknown broker task id ${next.task.id}`);
    const lease = next.lease;
    const delta = next.context_delta;
    const attempt = (this.attempts.get(task.id) ?? 0) + 1;
    this.attempts.set(task.id, attempt);
    const prompt = renderBrokerPilotPrompt({ taskId: task.id, task: next.task, delta });
    const before = await snapshotRepo(this.repoDir);
    const claude = await runClaudeTask({
      repoDir: this.repoDir,
      sessionId: worker.claudeSessionId,
      resume: worker.started,
      prompt,
    });
    worker.started = true;

    let scope = { ok: false, detail: "claude invocation failed" };
    let verify = { ok: false, detail: "not run" };
    if (claude.ok) {
      this.noteContextFromDelta(worker, delta);
      scope = await enforceWriteScope(this.repoDir, before, task.writeFiles[0]!);
      if (scope.ok) verify = await verifyTask(this.repoDir, task.module, task.step);
    }
    const ok = claude.ok && scope.ok && verify.ok;
    const contextInfo = {
      already_available: (delta.already_available ?? []).map((a: Json) => `${a.ref}@${a.version}`),
      must_read: (delta.must_read ?? []).map((a: Json) => `${a.ref}@${a.version}`),
      must_refresh: (delta.must_refresh ?? []).map((a: Json) => `${a.ref}:${a.from_version}->${a.to_version}`),
    };

    if (ok) {
      const ref = task.writeFiles[0]!;
      const artifact = this.artifacts.get(ref)!;
      const content = await readFile(path.join(this.repoDir, ref), "utf8");
      artifact.versionSeq += 1;
      const newVersion = `v${artifact.versionSeq}`;
      const newSize = tokensFor(content);
      await this.api("POST", "/v1/artifacts/versions", this.adminToken, {
        ref,
        kind: "file",
        version: newVersion,
        size_tokens: newSize,
      });
      artifact.currentVersion = newVersion;
      artifact.sizeTokens = newSize;
      worker.knowledge.set(ref, { version: newVersion });
      const completed = await this.api("POST", `/v1/leases/${lease.id}/complete`, worker.token, {
        fencing_token: lease.fencing_token,
        summary: "Pilot task completed",
        verification: { checks: [{ name: "hidden verifier", type: "tests", status: "passed" }] },
        request_id: `pilot-complete-${++this.requestSeq}`,
      });
      if (completed.task_status !== "done") {
        throw new Error(`complete_task did not finish ${task.id}: ${JSON.stringify(completed)}`);
      }
    } else {
      await restoreRepoSnapshot(this.repoDir, before);
      await this.api("POST", `/v1/leases/${lease.id}/fail`, worker.token, {
        fencing_token: lease.fencing_token,
        failure_class: "mechanical",
        summary: `scope_ok=${scope.ok}; verify_ok=${verify.ok}; ${verify.detail}`.slice(0, 1000),
        retry_requested: true,
        request_id: `pilot-fail-${++this.requestSeq}`,
      });
    }

    this.records.push({
      arm: "broker",
      task_id: task.id,
      worker: worker.index,
      attempt,
      ok,
      scope_ok: scope.ok,
      scope_detail: scope.detail,
      verify_ok: verify.ok,
      verify_detail: verify.detail,
      prompt_chars: prompt.length,
      context: contextInfo,
      claude: claudeFields(claude),
    });
  }
}

async function pilotApi(baseUrl: string, method: string, route: string, token: string, body?: unknown): Promise<Json> {
  const response = await fetch(`${baseUrl}${route}`, {
    method,
    headers: {
      Authorization: `Bearer ${token}`,
      ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await response.text();
  let parsed: unknown = text;
  try {
    parsed = text ? JSON.parse(text) : null;
  } catch {
    // keep raw text
  }
  if (!response.ok) throw new Error(`${method} ${route} -> ${response.status} ${JSON.stringify(parsed)}`);
  return parsed as Json;
}

async function setupBroker(
  baseUrl: string,
  adminToken: string,
  workersCount: number,
  repoFiles: Record<string, string>,
  priorities: PilotPriorities
): Promise<{
  tasks: PilotTask[];
  artifacts: Map<string, ArtifactState>;
  artifactByBrokerId: Map<string, ArtifactState>;
  taskByBrokerId: Map<string, PilotTask>;
  workers: BrokerWorker[];
}> {
  const workload = buildPilotWorkload(repoFiles, priorities);
  const artifacts = new Map<string, ArtifactState>();
  const artifactByBrokerId = new Map<string, ArtifactState>();
  for (const a of workload.artifacts) {
    const created = await pilotApi(baseUrl, "POST", "/v1/artifacts/versions", adminToken, {
      ref: a.ref,
      kind: "file",
      version: a.initialVersion,
      size_tokens: a.sizeTokens,
      content: repoFiles[a.ref]!,
      content_type: "text/javascript",
      acl: ["team:pilot"],
      trust: "source_code",
    });
    const state: ArtifactState = {
      ref: a.ref,
      brokerId: created.artifact.id,
      currentVersion: a.initialVersion,
      versionSeq: 1,
      sizeTokens: a.sizeTokens,
    };
    artifacts.set(a.ref, state);
    artifactByBrokerId.set(state.brokerId, state);
  }

  const pool = await pilotApi(baseUrl, "POST", "/v1/pools", adminToken, {
    name: "real-pilot",
    allowed_capabilities: ["repo:pilot", "lang:js"],
    allowed_models: [],
    max_active_leases: 8,
    per_session_max_leases: 1,
    lease_ttl_seconds: 300,
    lease_max_seconds: 900,
    default_max_failures: 2,
    max_releases_per_task: 2,
    default_verification: { mode: "evidence", required_evidence: ["tests"] },
    sla: { target_wait_seconds: 600, aging_boost_per_minute: 0.05 },
  });

  const taskByBrokerId = new Map<string, PilotTask>();
  const brokerIdByLogical = new Map<string, string>();
  for (const task of workload.tasks) {
    const created = await pilotApi(baseUrl, "POST", "/v1/tasks", adminToken, {
      pool_id: pool.id,
      title: task.title,
      goal: task.goal,
      acceptance_criteria: task.acceptanceCriteria,
      constraints: task.constraints,
      priority: task.priority,
      value: task.value,
      capabilities: [],
      context_needs: task.needs.map((n) => ({
        ref: n.ref,
        necessity: "must",
        operation: n.operation,
      })),
      dependencies: task.dependencies.map((dep) => {
        const brokerId = brokerIdByLogical.get(dep);
        if (!brokerId) throw new Error(`Unknown dependency ${dep}`);
        return brokerId;
      }),
      verification: { mode: "evidence", required_evidence: ["tests"] },
      max_failures: task.maxFailures,
    });
    brokerIdByLogical.set(task.id, created.id);
    taskByBrokerId.set(created.id, task);
  }

  const workers: BrokerWorker[] = [];
  for (let i = 0; i < workersCount; i += 1) {
    const created = await pilotApi(baseUrl, "POST", "/v1/sessions", adminToken, {
      agent: {
        key: "claude-code",
        name: `pilot-agent-${i}`,
        capabilities: ["repo:pilot", "lang:js"],
        provider: "local",
        model: "claude-code-default",
      },
      pool_ids: [pool.id],
      acl_subjects: ["team:pilot"],
      context_window_tokens: 200000,
      reserved_output_tokens: 8000,
      telemetry_mode: "snapshot",
      budget: { limit_usd: 1000, hard_limit: true },
    });
    workers.push({
      index: i,
      sessionId: created.session.id,
      claudeSessionId: randomUUID(),
      token: created.session_token,
      knowledge: new Map(),
      contextTokens: 0,
      started: false,
    });
  }
  return { tasks: workload.tasks, artifacts, artifactByBrokerId, taskByBrokerId, workers };
}

function renderRealPilotReport(args: {
  runId: string;
  generatedAt: string;
  seed: number;
  model?: string;
  workers: number;
  workRoot: string;
  baseline: AttemptRecord[];
  broker: AttemptRecord[];
  tasks: PilotTask[];
}): { markdown: string; json: Json } {
  const baseline = summarize(args.baseline, args.tasks.length);
  const broker = summarize(args.broker, args.tasks.length);
  const savings =
    baseline.cvt_usd !== null && broker.cvt_usd !== null && baseline.cvt_usd > 0
      ? (baseline.cvt_usd - broker.cvt_usd) / baseline.cvt_usd
      : null;
  const lines: string[] = [];
  lines.push("# Real-agent pilot — baseline vs Context Broker");
  lines.push("");
  lines.push(`Generated: ${args.generatedAt}`);
  lines.push(`Run ID: \`${args.runId}\``);
  lines.push(`Seed: \`${args.seed}\``);
  lines.push(`Agent: Claude Code CLI, model: \`${args.model ?? "unknown"}\``);
  lines.push(
    `Workload: ${MODULE_COUNT} modules × ${args.tasks.length / MODULE_COUNT} tasks = ${args.tasks.length} tasks, ${args.workers} agents/workers, shared repository, hidden verifier.`
  );
  lines.push("Order: arms interleaved step by step; both start from an empty manifest/context.");
  lines.push("");
  lines.push("## Summary");
  lines.push("");
  lines.push("| Metric | Baseline (no broker) | Context Broker |");
  lines.push("|---|---:|---:|");
  lines.push(`| Verified tasks | ${baseline.verified_tasks} / ${baseline.tasks_total} | ${broker.verified_tasks} / ${broker.tasks_total} |`);
  lines.push(`| Pass rate | ${(baseline.pass_rate * 100).toFixed(1)}% | ${(broker.pass_rate * 100).toFixed(1)}% |`);
  lines.push(`| Agent attempts | ${baseline.attempts} | ${broker.attempts} |`);
  lines.push(`| Total cost (CLI-reported) | $${baseline.total_cost_usd.toFixed(4)} | $${broker.total_cost_usd.toFixed(4)} |`);
  lines.push(
    `| CVT (cost per verified task) | ${baseline.cvt_usd === null ? "n/a" : `$${baseline.cvt_usd.toFixed(4)}`} | ${broker.cvt_usd === null ? "n/a" : `$${broker.cvt_usd.toFixed(4)}`} |`
  );
  lines.push(
    `| CVT change | — | ${savings === null ? "n/a" : `${savings >= 0 ? "−" : "+"}${Math.abs(savings * 100).toFixed(1)}% ${savings >= 0 ? "cheaper" : "more expensive"}`} |`
  );
  lines.push(`| Input tokens (uncached) | ${baseline.tokens.input_tokens.toLocaleString()} | ${broker.tokens.input_tokens.toLocaleString()} |`);
  lines.push(`| Cache read tokens | ${baseline.tokens.cache_read_input_tokens.toLocaleString()} | ${broker.tokens.cache_read_input_tokens.toLocaleString()} |`);
  lines.push(`| Cache write tokens | ${baseline.tokens.cache_creation_input_tokens.toLocaleString()} | ${broker.tokens.cache_creation_input_tokens.toLocaleString()} |`);
  lines.push(`| Output tokens | ${baseline.tokens.output_tokens.toLocaleString()} | ${broker.tokens.output_tokens.toLocaleString()} |`);
  lines.push(`| Model turns | ${baseline.total_turns} | ${broker.total_turns} |`);
  lines.push(`| Claude duration | ${(baseline.total_claude_duration_ms / 1000).toFixed(1)}s | ${(broker.total_claude_duration_ms / 1000).toFixed(1)}s |`);
  lines.push("");
  lines.push("## Attempts");
  lines.push("");
  lines.push("| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |");
  lines.push("|---|---|---:|---:|---|---:|---:|---|---|---|");
  for (const rec of [...args.baseline, ...args.broker].sort((a, b) => (a.arm === b.arm ? 0 : a.arm === "baseline" ? -1 : 1))) {
    const ctx = rec.context
      ? `have:[${rec.context.already_available.join(",")}]; read:[${rec.context.must_read.join(",")}]; refresh:[${rec.context.must_refresh.join(",")}]`
      : "n/a";
    const verifier = rec.ok ? "passed" : `${rec.verify_ok ? "passed" : "failed"}: ${rec.verify_detail || rec.scope_detail}`.replace(/\|/g, "/").slice(0, 180);
    lines.push(
      `| ${rec.arm} | ${rec.task_id} | ${rec.worker} | ${rec.attempt} | ${rec.ok ? "yes" : "no"} | $${rec.claude.cost_usd.toFixed(4)} | ${rec.claude.num_turns} | ` +
        `${rec.claude.input_tokens} / ${rec.claude.cache_read_input_tokens} / ${rec.claude.output_tokens} | ${ctx.replace(/\|/g, "/")} | ${verifier} |`
    );
  }
  lines.push("");
  lines.push("## Setup & limitations");
  lines.push("");
  lines.push(
    "- Benchmark repo: `src/common.js` (`normalizeName`, `nameTokens`, `titleCase`) + 4 module files (`src/m0.js`..`src/m3.js`), 4 tasks per module (`greet` → `farewell` → `initials` → `formatProfile`)."
  );
  lines.push("- Verification is external: hidden Node asserts run after each attempt; out-of-scope edits are rejected and rolled back.");
  lines.push("- Baseline: plain priority queue with the same dependencies, workers, prompts (task + relevant files), and verifier; agents keep session memory.");
  lines.push("- Broker: harness calls Context Broker `next_task` / `complete_task` / `fail_task`; agent receives the same task details plus a compact `context_delta` hint (`already available`, `must read`, `must refresh`). The harness uploads an accurate per-session manifest snapshot before each `next_task`.");
  lines.push("- The agent does not call MCP tools directly in this pilot; MCP transport is covered by integration tests/smoke.");
  lines.push("- This is a single small run (8 tasks/arm, one model); it is a sanity pilot, not a statistically powered benchmark. CLI-reported `total_cost_usd` is used as money cost.");
  lines.push("");
  lines.push("## Reproducibility");
  lines.push("");
  lines.push("```bash");
  lines.push("npm run db:up");
  lines.push("CB_PILOT_CONFIRM=1 npm run pilot:real");
  lines.push("```");
  lines.push("");
  lines.push(`Run workspace (repo copies and sessions): \`${args.workRoot}\``);
  lines.push("");
  const markdown = lines.join("\n");
  return {
    markdown,
    json: {
      run_id: args.runId,
      generated_at: args.generatedAt,
      seed: args.seed,
      model: args.model ?? null,
      workers: args.workers,
      work_root: args.workRoot,
      workload: args.tasks.map((t) => ({ id: t.id, title: t.title, priority: t.priority, dependencies: t.dependencies })),
      baseline,
      broker,
      cvt_relative_change: savings,
      records: [...args.baseline, ...args.broker],
    },
  };
}

async function main() {
  const workers = Number.parseInt(argValue("workers", "2"), 10);
  if (workers !== 2) throw new Error("This pilot workload is calibrated for --workers=2");
  const seed = Number.parseInt(argValue("seed", "1"), 10);
  if (!Number.isFinite(seed) || seed < 1) throw new Error("--seed must be a positive integer");
  const priorities = prioritiesForSeed(seed);
  if (!process.env.CB_PILOT_CONFIRM) {
    throw new Error(
      "Real-agent pilot uses the authenticated Claude Code CLI and spends model tokens. Run with CB_PILOT_CONFIRM=1 to acknowledge."
    );
  }
  const runId = new Date().toISOString().replace(/[-:.TZ]/g, "").slice(0, 14) + "-" + Math.random().toString(36).slice(2, 6);
  const workRoot = await mkdtemp(path.join(os.tmpdir(), "cb-real-pilot-"));
  const baselineRepo = path.join(workRoot, "baseline", "repo");
  const brokerRepo = path.join(workRoot, "broker", "repo");
  const repoFiles = initialRepoFiles();
  await createRepo(baselineRepo, repoFiles);
  await createRepo(brokerRepo, repoFiles);

  const databaseUrl =
    process.env.PILOT_DATABASE_URL ?? "postgres://context_broker:context_broker@localhost:54329/context_broker_pilot";
  await ensureDatabase(databaseUrl);
  process.env.DATABASE_URL = databaseUrl;
  process.env.CB_ADMIN_TOKEN = "cb_adm_pilot_token";
  process.env.CB_WORKSPACE_ID = "ws_pilot";
  process.env.CB_AUTO_MIGRATE = "false";
  process.env.LEASE_SWEEP_INTERVAL_MS = "600000";

  const [{ runMigrations }, { createApp }, dbModule] = await Promise.all([
    import("../src/migrate.js"),
    import("../src/http/app.js"),
    import("../src/db.js"),
  ]);
  await runMigrations(databaseUrl);
  await dbModule.pool.query(`TRUNCATE TABLE ${TABLES.join(", ")} RESTART IDENTITY CASCADE`);
  const app = createApp();
  let server: Server | null = null;
  try {
    server = await new Promise<Server>((resolve) => {
      const s = app.listen(0, "127.0.0.1", () => resolve(s));
    });
    const port = (server.address() as AddressInfo).port;
    const baseUrl = `http://127.0.0.1:${port}`;
    const adminToken = "cb_adm_pilot_token";

    const brokerSetup = await setupBroker(baseUrl, adminToken, workers, repoFiles, priorities);
    const baselineArm = new BaselineArm(baselineRepo, brokerSetup.tasks, workers);
    const brokerArm = new BrokerArm(
      brokerRepo,
      brokerSetup.tasks,
      baseUrl,
      adminToken,
      brokerSetup.artifacts,
      brokerSetup.artifactByBrokerId,
      brokerSetup.taskByBrokerId,
      brokerSetup.workers
    );

    let previousBaseline = 0;
    let previousBroker = 0;
    let iterations = 0;
    while (!baselineArm.finished || !brokerArm.finished) {
      if (iterations++ > 40) throw new Error("Pilot exceeded 40 interleaved steps");
      if (!baselineArm.finished) await baselineArm.step();
      if (!brokerArm.finished) await brokerArm.step();
      for (const rec of baselineArm.records.slice(previousBaseline)) {
        console.error(
          `[baseline] ${rec.task_id} w${rec.worker} a${rec.attempt} ok=${rec.ok} cost=$${rec.claude.cost_usd.toFixed(4)} turns=${rec.claude.num_turns} verify=${rec.verify_ok ? "pass" : "fail"}`
        );
      }
      for (const rec of brokerArm.records.slice(previousBroker)) {
        console.error(
          `[broker]   ${rec.task_id} w${rec.worker} a${rec.attempt} ok=${rec.ok} cost=$${rec.claude.cost_usd.toFixed(4)} turns=${rec.claude.num_turns} verify=${rec.verify_ok ? "pass" : "fail"} ctx=${JSON.stringify(rec.context)}`
        );
      }
      previousBaseline = baselineArm.records.length;
      previousBroker = brokerArm.records.length;
    }

    const allModel = [...baselineArm.records, ...brokerArm.records].map((r) => r.claude.model).find(Boolean);
    const report = renderRealPilotReport({
      runId,
      generatedAt: new Date().toISOString(),
      seed,
      model: allModel,
      workers,
      workRoot,
      baseline: baselineArm.records,
      broker: brokerArm.records,
      tasks: brokerSetup.tasks,
    });
    const outDir = path.resolve(process.cwd(), argValue("out", "pilot/results/hard"));
    await mkdir(outDir, { recursive: true });
    const seedBase = `real-agent-seed-${seed}`;
    await writeFile(path.join(outDir, `${seedBase}.md`), report.markdown, "utf8");
    await writeFile(path.join(outDir, `${seedBase}.json`), `${JSON.stringify(report.json, null, 2)}\n`, "utf8");
    await writeFile(path.join(outDir, "real-agent-latest.md"), report.markdown, "utf8");
    await writeFile(path.join(outDir, "real-agent-latest.json"), `${JSON.stringify(report.json, null, 2)}\n`, "utf8");
    await writeFile(path.join(workRoot, "report.json"), `${JSON.stringify(report.json, null, 2)}\n`, "utf8");
    console.log(report.markdown);
    console.error(`Saved report to ${path.join(outDir, `${seedBase}.md`)}`);
  } finally {
    if (server) await new Promise<void>((resolve) => server!.close(() => resolve()));
    await dbModule.closeDb();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
