import { SCENARIOS, generateWorkload, mulberry32, type ScenarioName, type Workload } from "./workload.js";
import { runBaselineArm } from "./baseline.js";
import { runBrokerArm } from "./broker.js";
import { EVAL_MODEL, roundUsd, type ArmResult, type EvalPricing } from "./cost.js";

export interface RunSimulationOptions {
  scenarios: ScenarioName[];
  seeds: number;
  baseUrl: string;
  adminToken: string;
  pricing: EvalPricing;
  refreshCap: number;
  resetDb: () => Promise<void>;
  onProgress?: (done: number, total: number, label: string) => void;
  seedOffset?: number;
  dispatchMode?: "model_visible" | "full_json";
}

export interface SeedRun {
  scenario: ScenarioName;
  seed: number;
  baseline: ArmResult;
  broker: ArmResult;
}

export interface ArmSummary {
  cvtUsdMean: number;
  totalCostUsdMean: number;
  tokensPerVerifiedTask: {
    promptInput: number;
    newContext: number;
    carry: number;
    output: number;
    total: number;
  };
  dispatchTokensPerTask: number;
  readCallsPerTask: number;
  attemptsPerTask: number;
  retriesPerTask: number;
  turnsPerTask: number;
  passRateMean: number;
}

export interface ScenarioSummary {
  scenario: ScenarioName;
  seeds: number;
  baseline: ArmSummary;
  broker: ArmSummary;
  pairedDiffUsdMean: number;
  relativeReductionMean: number;
  relativeReductionCi95: [number, number] | null;
  brokerWins: number;
  brokerLosses: number;
  ties: number;
}

export interface SimulationReport {
  generatedAt: string;
  config: {
    seeds: number;
    scenarios: ScenarioName[];
    pricing: EvalPricing;
    refreshCap: number;
    model: typeof EVAL_MODEL;
    dispatchMode: "model_visible" | "full_json";
  };
  summaries: ScenarioSummary[];
  runs: SeedRun[];
}

function mean(values: number[]): number {
  return values.length ? values.reduce((a, b) => a + b, 0) / values.length : 0;
}

function quantile(sorted: number[], q: number): number {
  if (sorted.length === 0) return 0;
  const pos = (sorted.length - 1) * q;
  const base = Math.floor(pos);
  const rest = pos - base;
  return sorted[base + 1] !== undefined ? sorted[base]! + rest * (sorted[base + 1]! - sorted[base]!) : sorted[base]!;
}

function bootstrapMeanRelativeReduction(
  baselineCvt: number[],
  brokerCvt: number[],
  iterations = 4000,
  seed = 20261226
): [number, number] | null {
  const n = baselineCvt.length;
  if (n < 2) return null;
  const rng = mulberry32(seed);
  const values: number[] = [];
  for (let i = 0; i < iterations; i += 1) {
    let baseSum = 0;
    let brokerSum = 0;
    for (let j = 0; j < n; j += 1) {
      const idx = Math.floor(rng() * n);
      baseSum += baselineCvt[idx]!;
      brokerSum += brokerCvt[idx]!;
    }
    values.push((baseSum - brokerSum) / baseSum);
  }
  values.sort((a, b) => a - b);
  return [quantile(values, 0.025), quantile(values, 0.975)];
}

function summarizeArm(results: ArmResult[]): ArmSummary {
  const n = results.length || 1;
  const sumPerVerified = (key: keyof ArmResult["tokens"]) =>
    results.reduce((acc, r) => acc + (r.verifiedTasks > 0 ? r.tokens[key] / r.verifiedTasks : 0), 0) / n;
  const promptInput = sumPerVerified("promptInputTokens");
  const newContext = sumPerVerified("newContextTokens");
  const carry = sumPerVerified("carryTokens");
  const output = sumPerVerified("outputTokens");
  return {
    cvtUsdMean: roundUsd(mean(results.map((r) => r.cvtUsd))),
    totalCostUsdMean: roundUsd(mean(results.map((r) => r.totalCostUsd))),
    tokensPerVerifiedTask: {
      promptInput,
      newContext,
      carry,
      output,
      total: promptInput + newContext + carry + output,
    },
    dispatchTokensPerTask: mean(results.map((r) => r.dispatchTokens / Math.max(1, r.verifiedTasks))),
    readCallsPerTask: mean(results.map((r) => r.readCalls / Math.max(1, r.verifiedTasks))),
    attemptsPerTask: mean(results.map((r) => r.attempts / Math.max(1, r.verifiedTasks))),
    retriesPerTask: mean(results.map((r) => r.retries / Math.max(1, r.verifiedTasks))),
    turnsPerTask: mean(results.map((r) => r.totalTurns / Math.max(1, r.verifiedTasks))),
    passRateMean: mean(results.map((r) => r.passRate)),
  };
}

export function summarizeRuns(runs: SeedRun[]): ScenarioSummary[] {
  const scenarios: ScenarioName[] = [];
  for (const run of runs) if (!scenarios.includes(run.scenario)) scenarios.push(run.scenario);
  return scenarios.map((scenario) => {
    const subset = runs.filter((r) => r.scenario === scenario);
    const base = subset.map((r) => r.baseline);
    const broker = subset.map((r) => r.broker);
    const baseCvt = base.map((r) => r.cvtUsd);
    const brokerCvt = broker.map((r) => r.cvtUsd);
    const diffs = baseCvt.map((b, i) => b - brokerCvt[i]!);
    let wins = 0;
    let losses = 0;
    let ties = 0;
    for (const d of diffs) {
      if (d > 1e-9) wins += 1;
      else if (d < -1e-9) losses += 1;
      else ties += 1;
    }
    return {
      scenario,
      seeds: subset.length,
      baseline: summarizeArm(base),
      broker: summarizeArm(broker),
      pairedDiffUsdMean: roundUsd(mean(diffs)),
      relativeReductionMean: mean(baseCvt.map((b, i) => (b - brokerCvt[i]!) / b)),
      relativeReductionCi95: bootstrapMeanRelativeReduction(baseCvt, brokerCvt),
      brokerWins: wins,
      brokerLosses: losses,
      ties,
    };
  });
}

export async function runSimulation(options: RunSimulationOptions): Promise<SimulationReport> {
  const runs: SeedRun[] = [];
  const offset = options.seedOffset ?? 0;
  const seeds = Array.from({ length: options.seeds }, (_, i) => offset + i + 1);
  const total = options.scenarios.length * seeds.length;
  let done = 0;

  for (const scenario of options.scenarios) {
    for (const seed of seeds) {
      const workload: Workload = generateWorkload(scenario, seed);
      const baseline = runBaselineArm(workload, { pricing: options.pricing, refreshCap: options.refreshCap });
      await options.resetDb();
      const broker = await runBrokerArm(workload, {
        baseUrl: options.baseUrl,
        adminToken: options.adminToken,
        pricing: options.pricing,
        refreshCap: options.refreshCap,
        dispatchMode: options.dispatchMode ?? "model_visible",
      });
      runs.push({ scenario, seed, baseline, broker });
      done += 1;
      options.onProgress?.(done, total, `${scenario} seed ${seed}`);
    }
  }

  return {
    generatedAt: new Date().toISOString(),
    config: {
      seeds: options.seeds,
      scenarios: options.scenarios,
      pricing: options.pricing,
      refreshCap: options.refreshCap,
      model: EVAL_MODEL,
      dispatchMode: options.dispatchMode ?? "model_visible",
    },
    summaries: summarizeRuns(runs),
    runs,
  };
}

function pct(value: number, digits = 1): string {
  return `${(value * 100).toFixed(digits)}%`;
}

function usd(value: number): string {
  return `$${value.toFixed(4)}`;
}

function num(value: number, digits = 0): string {
  return value.toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits });
}

function pair(a: number, b: number, digits = 0): string {
  return `${num(a, digits)} → ${num(b, digits)}`;
}

export function renderMarkdownReport(report: SimulationReport): string {
  const lines: string[] = [];
  lines.push("# Context Broker — simulation A/B report");
  lines.push("");
  lines.push(`Generated: ${report.generatedAt}`);
  lines.push("");
  lines.push(
    "Deterministic scheduling simulation: same generated workload, simulated agents, and cost model for both arms. " +
      "Only the scheduler differs: plain priority/FIFO queue (`without broker`) vs Context Broker next_task/scoring (`with broker`). " +
      `Model-visible dispatch overhead mode: \`${report.config.dispatchMode}\`.`
  );
  lines.push("");
  lines.push("## Assumptions");
  lines.push("");
  lines.push(
    `- Pricing (USD / 1M tokens): input $${report.config.pricing.inputPerMillionUsd}, output $${report.config.pricing.outputPerMillionUsd}, ` +
      `cache read $${report.config.pricing.cacheReadPerMillionUsd}.`
  );
  lines.push(
    `- Simulated agent: ${report.config.model.systemPromptTokens} base prompt tokens, ${report.config.model.baseTurns} base turns, ` +
      `${report.config.model.outputTokensPerTurn} output tokens per turn, ${report.config.model.editOutputTokens} extra output tokens per edit, ` +
      `diff refresh capped at ${report.config.refreshCap} tokens.`
  );
  lines.push(
    "- Broker dispatch overhead accounting: " +
      (report.config.dispatchMode === "full_json"
        ? "`full_json` — the entire next_task response is counted as model input (pessimistic upper bound)."
        : "`model_visible` — only the concise text returned to the model in the MCP text block is counted; structuredContent stays with the harness.")
  );
  lines.push(
    "- Both arms receive accurate telemetry from the simulated harness. The broker arm uploads a manifest snapshot before next_task; " +
      "the baseline arm uses its own memory without manifests."
  );
  lines.push(
    "- Failure plans are fixed per task/seed and identical in both arms (all tasks eventually succeed within max_failures=3), " +
      "so the pass-rate guardrail is constant in this simulation and is not evidence about real LLM quality."
  );
  lines.push("- Infrastructure/scheduler compute, network latency, and human review cost are excluded; only model token cost is counted.");
  lines.push("");
  lines.push("## Cost and primary result");
  lines.push("");
  lines.push(
    "| Scenario | Seeds | CVT without broker | CVT with broker | Δ CVT (paired mean) | Relative reduction (mean) | 95% bootstrap CI | Wins / losses / ties |"
  );
  lines.push("|---|---:|---:|---:|---:|---:|---|---|");
  for (const s of report.summaries) {
    const ci = s.relativeReductionCi95
      ? `[${pct(s.relativeReductionCi95[0])}, ${pct(s.relativeReductionCi95[1])}]`
      : "n/a";
    lines.push(
      `| \`${s.scenario}\` | ${s.seeds} | ${usd(s.baseline.cvtUsdMean)} | ${usd(s.broker.cvtUsdMean)} | ` +
        `${s.pairedDiffUsdMean >= 0 ? "-" : "+"}${usd(Math.abs(s.pairedDiffUsdMean))} | ${pct(s.relativeReductionMean)} | ${ci} | ` +
        `${s.brokerWins} / ${s.brokerLosses} / ${s.ties} |`
    );
  }
  lines.push("");
  lines.push("CVT = total model cost / verified tasks; lower is better. Wins/losses/ties = seeds where with-broker CVT was lower/higher/equal.");
  lines.push("");
  lines.push("## Token and behavior breakdown (mean per verified task)");
  lines.push("");
  lines.push(
    "| Scenario | Tokens without → with | New context tokens | Carry tokens | Output tokens | Read calls | Attempts | Turns | Pass rate (without / with) |"
  );
  lines.push("|---|---|---|---|---|---|---|---|---|");
  for (const s of report.summaries) {
    lines.push(
      `| \`${s.scenario}\` | ${pair(s.baseline.tokensPerVerifiedTask.total, s.broker.tokensPerVerifiedTask.total)} | ` +
        `${pair(s.baseline.tokensPerVerifiedTask.newContext, s.broker.tokensPerVerifiedTask.newContext)} | ` +
        `${pair(s.baseline.tokensPerVerifiedTask.carry, s.broker.tokensPerVerifiedTask.carry)} | ` +
        `${pair(s.baseline.tokensPerVerifiedTask.output, s.broker.tokensPerVerifiedTask.output)} | ` +
        `${pair(s.baseline.readCallsPerTask, s.broker.readCallsPerTask, 2)} | ` +
        `${pair(s.baseline.attemptsPerTask, s.broker.attemptsPerTask, 2)} | ` +
        `${pair(s.baseline.turnsPerTask, s.broker.turnsPerTask, 1)} | ` +
        `${pct(s.baseline.passRateMean, 2)} / ${pct(s.broker.passRateMean, 2)} |`
    );
  }
  lines.push("");
  lines.push("## Token decomposition detail");
  lines.push("");
  lines.push(
    "| Scenario | Arm | Prompt input | New context | Carry | Output | Total | Dispatch overhead |"
  );
  lines.push("|---|---|---:|---:|---:|---:|---:|---:|");
  for (const s of report.summaries) {
    for (const [label, arm] of [
      ["without broker", s.baseline],
      ["with broker", s.broker],
    ] as const) {
      const t = arm.tokensPerVerifiedTask;
      lines.push(
        `| \`${s.scenario}\` | ${label} | ${num(t.promptInput)} | ${num(t.newContext)} | ${num(t.carry)} | ${num(t.output)} | ${num(t.total)} | ${num(arm.dispatchTokensPerTask)} |`
      );
    }
  }
  lines.push("");
  lines.push("## How to reproduce");
  lines.push("");
  lines.push("```bash");
  lines.push("npm run db:up");
  lines.push(
    `npm run eval:sim -- --seeds=${report.config.seeds} --scenarios=${report.config.scenarios.join(",")}` +
      (report.config.dispatchMode === "full_json" ? " --overhead=full_json" : "")
  );
  lines.push("```");
  lines.push("");
  lines.push(
    report.config.dispatchMode === "full_json"
      ? "Raw per-seed results are in `eval/results/simulation-full-json.json`."
      : "Raw per-seed results are in `eval/results/simulation-latest.json`."
  );
  lines.push("");
  return lines.join("\n");
}
