#!/usr/bin/env tsx
/**
 * Aggregates real-agent pilot runs (pilot/results/real-agent-seed-*.json),
 * writes summary JSON/Markdown + HTML, and invokes matplotlib for charts.
 */
import { execFile } from "node:child_process";
import { readdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);
const dirArg = process.argv.find((arg) => arg.startsWith("--dir="))?.slice("--dir=".length) ?? "pilot/results/hard";
const RESULTS_DIR = path.resolve(process.cwd(), dirArg);

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function quantile(sorted: number[], q: number): number {
  if (!sorted.length) return 0;
  const pos = (sorted.length - 1) * q;
  const base = Math.floor(pos);
  const rest = pos - base;
  return sorted[base + 1] !== undefined ? sorted[base]! + rest * (sorted[base + 1]! - sorted[base]!) : sorted[base]!;
}

function bootstrapMeanCi(values: number[], iterations = 4000, seed = 20261226): [number, number] | null {
  if (values.length < 2) return null;
  const rng = mulberry32(seed);
  const means: number[] = [];
  for (let i = 0; i < iterations; i += 1) {
    let sum = 0;
    for (let j = 0; j < values.length; j += 1) sum += values[Math.floor(rng() * values.length)]!;
    means.push(sum / values.length);
  }
  means.sort((a, b) => a - b);
  return [quantile(means, 0.025), quantile(means, 0.975)];
}

function fmtUsd(value: number | null | undefined, digits = 4): string {
  return value === null || value === undefined ? "n/a" : `$${value.toFixed(digits)}`;
}

function pct(value: number | null | undefined, digits = 1): string {
  return value === null || value === undefined ? "n/a" : `${value >= 0 ? "" : "−"}${Math.abs(value * 100).toFixed(digits)}%`;
}

function num(value: unknown): number {
  const n = Number(value ?? 0);
  return Number.isFinite(n) ? n : 0;
}

interface RunSummary {
  seed: number;
  file: string;
  model: string | null;
  generated_at: string;
  baseline: any;
  broker: any;
}

interface PerSeed {
  seed: number;
  verified_baseline: number;
  verified_broker: number;
  pass_baseline: number;
  pass_broker: number;
  attempts_baseline: number;
  attempts_broker: number;
  cost_baseline: number;
  cost_broker: number;
  cvt_baseline: number;
  cvt_broker: number;
  abs_diff_usd: number;
  relative_change: number;
  tokens_baseline: { input: number; cache_read: number; output: number; total: number };
  tokens_broker: { input: number; cache_read: number; output: number; total: number };
  turns_baseline: number;
  turns_broker: number;
}

function tokenTotal(t: any): { input: number; cache_read: number; output: number; total: number } {
  const input = num(t?.input_tokens);
  const cacheRead = num(t?.cache_read_input_tokens);
  const output = num(t?.output_tokens);
  return { input, cache_read: cacheRead, output, total: input + cacheRead + num(t?.cache_creation_input_tokens) + output };
}

async function loadRuns(): Promise<RunSummary[]> {
  const files = (await readdir(RESULTS_DIR)).filter((f) => /^real-agent-seed-\d+\.json$/.test(f));
  const runs: RunSummary[] = [];
  for (const file of files) {
    const data = JSON.parse(await readFile(path.join(RESULTS_DIR, file), "utf8"));
    const match = /^real-agent-seed-(\d+)\.json$/.exec(file);
    const seed = Number(data.seed ?? match?.[1] ?? 0);
    runs.push({
      seed,
      file,
      model: data.model ?? null,
      generated_at: data.generated_at ?? "",
      baseline: data.baseline,
      broker: data.broker,
    });
  }
  return runs.sort((a, b) => a.seed - b.seed);
}

function summarizeSeed(run: RunSummary): PerSeed {
  const b = run.baseline;
  const t = run.broker;
  const cvtB = num(b.cvt_usd);
  const cvtT = num(t.cvt_usd);
  return {
    seed: run.seed,
    verified_baseline: num(b.verified_tasks),
    verified_broker: num(t.verified_tasks),
    pass_baseline: num(b.pass_rate),
    pass_broker: num(t.pass_rate),
    attempts_baseline: num(b.attempts),
    attempts_broker: num(t.attempts),
    cost_baseline: num(b.total_cost_usd),
    cost_broker: num(t.total_cost_usd),
    cvt_baseline: cvtB,
    cvt_broker: cvtT,
    abs_diff_usd: cvtB - cvtT,
    relative_change: cvtB > 0 ? (cvtB - cvtT) / cvtB : 0,
    tokens_baseline: tokenTotal(b.tokens),
    tokens_broker: tokenTotal(t.tokens),
    turns_baseline: num(b.total_turns),
    turns_broker: num(t.total_turns),
  };
}

function htmlTable(perSeed: PerSeed[], aggregate: any): string {
  const overallRel = aggregate.overall_relative_change ?? 0;
  const rows = perSeed
    .map(
      (r) => `<tr>
<td>${r.seed}</td>
<td>${r.verified_baseline} / ${r.verified_broker}</td>
<td>${fmtUsd(r.cvt_baseline)}</td>
<td>${fmtUsd(r.cvt_broker)}</td>
<td class="${r.relative_change >= 0 ? "good" : "bad"}">${r.relative_change >= 0 ? "−" : "+"}${Math.abs(r.relative_change * 100).toFixed(1)}%</td>
<td>${fmtUsd(r.cost_baseline)}</td>
<td>${fmtUsd(r.cost_broker)}</td>
<td>${r.tokens_baseline.input.toLocaleString()} → ${r.tokens_broker.input.toLocaleString()}</td>
<td>${r.tokens_baseline.cache_read.toLocaleString()} → ${r.tokens_broker.cache_read.toLocaleString()}</td>
</tr>`
    )
    .join("\n");
  return `<table>
<thead><tr><th>Seed</th><th>Verified (base / broker)</th><th>CVT base</th><th>CVT broker</th><th>Δ CVT</th><th>Cost base</th><th>Cost broker</th><th>Uncached input</th><th>Cache read</th></tr></thead>
<tbody>${rows}
<tr class="total"><td>All runs</td><td>${aggregate.verified_baseline} / ${aggregate.verified_broker}</td><td>${fmtUsd(aggregate.overall_cvt_baseline)}</td><td>${fmtUsd(aggregate.overall_cvt_broker)}</td><td class="${overallRel >= 0 ? "good" : "bad"}">${overallRel >= 0 ? "−" : "+"}${Math.abs(overallRel * 100).toFixed(1)}%</td><td>${fmtUsd(aggregate.total_cost_baseline)}</td><td>${fmtUsd(aggregate.total_cost_broker)}</td><td>${aggregate.tokens_baseline.input.toLocaleString()} → ${aggregate.tokens_broker.input.toLocaleString()}</td><td>${aggregate.tokens_baseline.cache_read.toLocaleString()} → ${aggregate.tokens_broker.cache_read.toLocaleString()}</td></tr>
</tbody></table>`;
}

async function main() {
  const runs = await loadRuns();
  if (runs.length === 0) throw new Error("No pilot/results/real-agent-seed-*.json files found");
  const models = [...new Set(runs.map((r) => r.model).filter(Boolean))];
  const perSeed = runs.map(summarizeSeed);
  const n = perSeed.length;
  const tasksPerRun = Math.max(...runs.map((r) => num(r.baseline.tasks_total) || num(r.broker.tasks_total) || 0), 0);
  const totalPossible = n * tasksPerRun;
  const mean = (values: number[]) => (values.length ? values.reduce((a, b) => a + b, 0) / values.length : 0);
  const relative = perSeed.map((r) => r.relative_change);
  const totalVerifiedBase = perSeed.reduce((s, r) => s + r.verified_baseline, 0);
  const totalVerifiedBroker = perSeed.reduce((s, r) => s + r.verified_broker, 0);
  const totalCostBase = perSeed.reduce((s, r) => s + r.cost_baseline, 0);
  const totalCostBroker = perSeed.reduce((s, r) => s + r.cost_broker, 0);
  const sumTokens = (key: "tokens_baseline" | "tokens_broker") =>
    perSeed.reduce(
      (acc, r) => ({
        input: acc.input + r[key].input,
        cache_read: acc.cache_read + r[key].cache_read,
        output: acc.output + r[key].output,
        total: acc.total + r[key].total,
      }),
      { input: 0, cache_read: 0, output: 0, total: 0 }
    );
  const aggregate = {
    runs: n,
    seeds: perSeed.map((r) => r.seed),
    wins: perSeed.filter((r) => r.relative_change > 1e-9).length,
    losses: perSeed.filter((r) => r.relative_change < -1e-9).length,
    ties: perSeed.filter((r) => Math.abs(r.relative_change) <= 1e-9).length,
    verified_baseline: totalVerifiedBase,
    verified_broker: totalVerifiedBroker,
    total_cost_baseline: Math.round(totalCostBase * 1_000_000) / 1_000_000,
    total_cost_broker: Math.round(totalCostBroker * 1_000_000) / 1_000_000,
    overall_cvt_baseline: totalVerifiedBase ? totalCostBase / totalVerifiedBase : null,
    overall_cvt_broker: totalVerifiedBroker ? totalCostBroker / totalVerifiedBroker : null,
    overall_relative_change: totalCostBase > 0 ? (totalCostBase / Math.max(1, totalVerifiedBase) - totalCostBroker / Math.max(1, totalVerifiedBroker)) / (totalCostBase / Math.max(1, totalVerifiedBase)) : null,
    mean_cvt_baseline: mean(perSeed.map((r) => r.cvt_baseline)),
    mean_cvt_broker: mean(perSeed.map((r) => r.cvt_broker)),
    mean_relative_change: mean(relative),
    median_relative_change: quantile([...relative].sort((a, b) => a - b), 0.5),
    relative_change_ci95: bootstrapMeanCi(relative),
    mean_paired_diff_usd: mean(perSeed.map((r) => r.abs_diff_usd)),
    tokens_baseline: sumTokens("tokens_baseline"),
    tokens_broker: sumTokens("tokens_broker"),
    turns_baseline: perSeed.reduce((s, r) => s + r.turns_baseline, 0),
    turns_broker: perSeed.reduce((s, r) => s + r.turns_broker, 0),
    attempts_baseline: perSeed.reduce((s, r) => s + r.attempts_baseline, 0),
    attempts_broker: perSeed.reduce((s, r) => s + r.attempts_broker, 0),
    pass_rate_baseline: totalPossible > 0 ? totalVerifiedBase / totalPossible : 0,
    pass_rate_broker: totalPossible > 0 ? totalVerifiedBroker / totalPossible : 0,
  };

  const overallRel = aggregate.overall_relative_change ?? 0;
  const summary = {
    generated_at: new Date().toISOString(),
    models,
    methodology: {
      tasks_per_arm_per_run: tasksPerRun,
      workers: 2,
      arms: ["baseline", "broker"],
      seeds: perSeed.map((r) => r.seed),
      files: runs.map((r) => r.file),
    },
    per_seed: perSeed,
    aggregate,
  };
  const summaryPath = path.join(RESULTS_DIR, "real-agent-summary.json");
  await writeFile(summaryPath, `${JSON.stringify(summary, null, 2)}\n`, "utf8");

  const lines: string[] = [];
  lines.push("# Real-agent pilot — aggregated results");
  lines.push("");
  lines.push(`Generated: ${summary.generated_at}`);
  lines.push(`Runs (seeds): ${perSeed.map((r) => r.seed).join(", ")}  ·  model: \`${models.join(", ") || "unknown"}\`  ·  tasks: ${tasksPerRun} per arm per run, 2 agents.`);
  lines.push("");
  lines.push("![CVT chart](real-agent-chart.png)");
  lines.push("");
  lines.push("## Per-seed table");
  lines.push("");
  lines.push("| Seed | Verified (base / broker) | Pass (base / broker) | Attempts (base / broker) | Cost base | Cost broker | CVT base | CVT broker | Δ CVT | Uncached input (base → broker) | Cache read (base → broker) | Turns (base → broker) |");
  lines.push("|---:|---|---|---|---:|---:|---:|---:|---:|---|---|---|");
  for (const r of perSeed) {
    const change = r.relative_change >= 0 ? `−${(r.relative_change * 100).toFixed(1)}%` : `+${Math.abs(r.relative_change * 100).toFixed(1)}%`;
    lines.push(
      `| ${r.seed} | ${r.verified_baseline} / ${r.verified_broker} | ${(r.pass_baseline * 100).toFixed(0)}% / ${(r.pass_broker * 100).toFixed(0)}% | ${r.attempts_baseline} / ${r.attempts_broker} | ${fmtUsd(r.cost_baseline)} | ${fmtUsd(r.cost_broker)} | ${fmtUsd(r.cvt_baseline)} | ${fmtUsd(r.cvt_broker)} | ${change} | ${r.tokens_baseline.input.toLocaleString()} → ${r.tokens_broker.input.toLocaleString()} | ${r.tokens_baseline.cache_read.toLocaleString()} → ${r.tokens_broker.cache_read.toLocaleString()} | ${r.turns_baseline} → ${r.turns_broker} |`
    );
  }
  lines.push("");
  lines.push("## Aggregate");
  lines.push("");
  lines.push("| Metric | Baseline | Context Broker |");
  lines.push("|---|---:|---:|");
  lines.push(`| Verified tasks (all runs) | ${aggregate.verified_baseline} / ${totalPossible} | ${aggregate.verified_broker} / ${totalPossible} |`);
  lines.push(`| Pass rate | ${(aggregate.pass_rate_baseline * 100).toFixed(1)}% | ${(aggregate.pass_rate_broker * 100).toFixed(1)}% |`);
  lines.push(`| Agent attempts | ${aggregate.attempts_baseline} | ${aggregate.attempts_broker} |`);
  lines.push(`| Total cost | ${fmtUsd(aggregate.total_cost_baseline)} | ${fmtUsd(aggregate.total_cost_broker)} |`);
  lines.push(`| Overall CVT (sum cost / sum verified) | ${fmtUsd(aggregate.overall_cvt_baseline)} | ${fmtUsd(aggregate.overall_cvt_broker)} |`);
  lines.push(`| Mean per-seed CVT | ${fmtUsd(aggregate.mean_cvt_baseline)} | ${fmtUsd(aggregate.mean_cvt_broker)} |`);
  lines.push(`| Uncached input tokens | ${aggregate.tokens_baseline.input.toLocaleString()} | ${aggregate.tokens_broker.input.toLocaleString()} |`);
  lines.push(`| Cache read tokens | ${aggregate.tokens_baseline.cache_read.toLocaleString()} | ${aggregate.tokens_broker.cache_read.toLocaleString()} |`);
  lines.push(`| Output tokens | ${aggregate.tokens_baseline.output.toLocaleString()} | ${aggregate.tokens_broker.output.toLocaleString()} |`);
  lines.push(`| Model turns | ${aggregate.turns_baseline} | ${aggregate.turns_broker} |`);
  lines.push("");
  const ci = aggregate.relative_change_ci95;
  lines.push(
    `**CVT change:** mean paired reduction **${(aggregate.mean_relative_change * 100).toFixed(1)}%**, median ${(aggregate.median_relative_change * 100).toFixed(1)}%, 95% bootstrap CI ${ci ? `[${(ci[0] * 100).toFixed(1)}%, ${(ci[1] * 100).toFixed(1)}%]` : "n/a"}; overall cost-weighted reduction **${(overallRel * 100).toFixed(1)}%**; wins/losses/ties: **${aggregate.wins}/${aggregate.losses}/${aggregate.ties}**.`
  );
  lines.push("");
  lines.push("## Notes");
  lines.push("");
  lines.push("- Each seed is a full paired real-agent run on the same benchmark repository; arms are interleaved step by step, both start with empty manifests. Priorities are permuted per seed.");
  lines.push(`- Agent: Claude Code CLI (\`${models.join(", ") || "unknown"}\`), persistent sessions, hidden verifier, out-of-scope edits rolled back.`);
  lines.push("- The harness calls Context Broker REST; the agent does not call MCP tools directly in this pilot.");
  lines.push(`- Small n (one run per seed, ${tasksPerRun} tasks per arm per run): bootstrap CI is indicative; this is a pilot, not a powered benchmark.`);
  lines.push("- Cost is CLI-reported `total_cost_usd`; infrastructure/latency/human review are excluded. Only completed seed files in this directory are included; aborted/debug runs are excluded.");
  lines.push("- Full per-seed details: `real-agent-seed-<n>.md` / `.json`; summary JSON: `real-agent-summary.json`; chart: `real-agent-chart.png` / `.svg`.");
  lines.push("");
  const markdown = lines.join("\n");
  await writeFile(path.join(RESULTS_DIR, "real-agent-summary.md"), markdown, "utf8");

  const html = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Context Broker — real-agent pilot</title>
<style>
body{font-family:-apple-system,BlinkMacSystemFont,Segoe UI,sans-serif;margin:32px auto;max-width:1180px;padding:0 20px;color:#1c2430;line-height:1.45}
h1{font-size:26px;margin:0 0 6px}h2{font-size:18px;margin:28px 0 10px}
.meta{color:#57606a;margin-bottom:18px}.card{border:1px solid #d0d7de;border-radius:10px;padding:18px 20px;margin:16px 0;background:#fbfcfd}
table{border-collapse:collapse;width:100%;font-size:13px}th,td{border-bottom:1px solid #d8dee4;padding:8px 6px;text-align:right;white-space:nowrap}
th:first-child,td:first-child{text-align:left}th{background:#f3f5f7}.good{color:#0a7d32;font-weight:600}.bad{color:#c62828;font-weight:600}
.total td{font-weight:700;background:#f6f8fa}img{max-width:100%;height:auto;border:1px solid #e1e4e8;border-radius:10px;background:white}
code{background:#eff2f5;padding:1px 5px;border-radius:4px}.small{font-size:12px;color:#57606a}
</style></head><body>
<h1>Context Broker — real-agent pilot</h1>
<div class="meta">Claude Code CLI · model <code>${models.join(", ") || "unknown"}</code> · seeds ${perSeed.map((r) => r.seed).join(", ")} · ${tasksPerRun} tasks per arm per seed · 2 agents</div>
<div class="card"><img src="real-agent-chart.png" alt="CVT comparison chart"></div>
<div class="card">${htmlTable(perSeed, aggregate)}</div>
<div class="card">
<strong>CVT change:</strong> mean <span class="good">${(aggregate.mean_relative_change * 100).toFixed(1)}%</span>,
median ${(aggregate.median_relative_change * 100).toFixed(1)}%,
95% bootstrap CI ${ci ? `[${(ci[0] * 100).toFixed(1)}%, ${(ci[1] * 100).toFixed(1)}%]` : "n/a"},
overall cost-weighted ${(overallRel * 100).toFixed(1)}%;
wins/losses/ties ${aggregate.wins}/${aggregate.losses}/${aggregate.ties}.<br>
<strong>Pass rate:</strong> ${(aggregate.pass_rate_baseline * 100).toFixed(1)}% baseline vs ${(aggregate.pass_rate_broker * 100).toFixed(1)}% broker.
</div>
<p class="small">Small-n pilot: ${tasksPerRun} tasks/arm/seed, one model, harness calls the broker via REST; agent does not call MCP tools directly. Not a statistically powered benchmark. Raw details: <code>real-agent-seed-&lt;n&gt;.json</code> and <code>real-agent-summary.json</code>.</p>
</body></html>
`;
  await writeFile(path.join(RESULTS_DIR, "real-agent-report.html"), html, "utf8");

  try {
    await execFileAsync("python3", [path.resolve(process.cwd(), "pilot/plot_real_pilot.py"), summaryPath], { timeout: 60_000 });
    console.error(`Charts written: ${path.join(RESULTS_DIR, "real-agent-chart.png")}, .svg`);
  } catch (err) {
    console.error("Chart generation failed; summary files are still written.", err);
  }
  console.log(markdown);
  console.error(`Saved ${summaryPath}`);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
