#!/usr/bin/env tsx
/**
 * Deterministic A/B simulation: priority/FIFO queue (without broker) vs Context Broker (with broker).
 *
 * Run:
 *   npm run db:up
 *   npm run eval:sim -- --seeds=50
 *   npm run eval:sim -- --seeds=10 --scenarios=affinity_2_agents,null_independent
 */
import "dotenv/config";
import { mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import type { Server } from "node:http";
import type { AddressInfo } from "node:net";
import pg from "pg";
import { SCENARIOS, type ScenarioName } from "./sim/workload.js";
import { runSimulation, renderMarkdownReport } from "./sim/runner.js";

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

function argValue(name: string, fallback: string): string {
  const prefix = `--${name}=`;
  const found = process.argv.find((arg) => arg.startsWith(prefix));
  return found ? found.slice(prefix.length) : fallback;
}

async function ensureDatabase(databaseUrl: string): Promise<void> {
  const url = new URL(databaseUrl);
  const dbName = url.pathname.replace(/^\//, "");
  if (!/^[A-Za-z0-9_]+$/.test(dbName)) {
    throw new Error(`Unsafe evaluation database name: ${dbName}`);
  }
  const adminUrl = new URL(databaseUrl);
  adminUrl.pathname = "/postgres";
  const client = new pg.Client({ connectionString: adminUrl.toString() });
  await client.connect();
  try {
    const exists = await client.query("SELECT 1 FROM pg_database WHERE datname = $1", [dbName]);
    if (!exists.rowCount) {
      await client.query(`CREATE DATABASE "${dbName}"`);
    }
  } finally {
    await client.end();
  }
}

async function main() {
  const seeds = Number.parseInt(argValue("seeds", "50"), 10);
  if (!Number.isFinite(seeds) || seeds < 1) throw new Error("--seeds must be a positive integer");
  const scenarioNames = argValue("scenarios", Object.keys(SCENARIOS).join(","))
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean) as ScenarioName[];
  for (const name of scenarioNames) {
    if (!(name in SCENARIOS)) throw new Error(`Unknown scenario ${name}. Available: ${Object.keys(SCENARIOS).join(",")}`);
  }
  const overheadArg = argValue("overhead", "model_visible");
  if (overheadArg !== "model_visible" && overheadArg !== "full_json") {
    throw new Error("--overhead must be model_visible or full_json");
  }
  const dispatchMode = overheadArg as "model_visible" | "full_json";
  const outDir = path.resolve(process.cwd(), argValue("out", "eval/results"));
  const evalDatabaseUrl =
    process.env.EVAL_DATABASE_URL ?? "postgres://context_broker:context_broker@localhost:54329/context_broker_eval";
  const evalAdminToken = "cb_adm_eval_token";

  await ensureDatabase(evalDatabaseUrl);
  // Must be set before importing app/config/db modules (config reads env at import time).
  process.env.DATABASE_URL = evalDatabaseUrl;
  process.env.CB_ADMIN_TOKEN = evalAdminToken;
  process.env.CB_WORKSPACE_ID = "ws_eval";
  process.env.CB_AUTO_MIGRATE = "false";
  process.env.LEASE_SWEEP_INTERVAL_MS = "600000";

  const [{ runMigrations }, { createApp }, dbModule, { config }] = await Promise.all([
    import("../src/migrate.js"),
    import("../src/http/app.js"),
    import("../src/db.js"),
    import("../src/config.js"),
  ]);
  await runMigrations(evalDatabaseUrl);
  const app = createApp();
  let server: Server | null = null;
  try {
    server = await new Promise<Server>((resolve) => {
      const s = app.listen(0, "127.0.0.1", () => resolve(s));
    });
    const port = (server.address() as AddressInfo).port;
    const baseUrl = `http://127.0.0.1:${port}`;
    const resetDb = async () => {
      await dbModule.pool.query(`TRUNCATE TABLE ${TABLES.join(", ")} RESTART IDENTITY CASCADE`);
    };

    const report = await runSimulation({
      scenarios: scenarioNames,
      seeds,
      baseUrl,
      adminToken: evalAdminToken,
      pricing: config.pricing,
      refreshCap: config.refreshTokenCap,
      dispatchMode,
      resetDb,
      onProgress: (done, total, label) => {
        if (done === total || done % Math.max(1, Math.ceil(total / 20)) === 0) {
          console.error(`eval progress: ${done}/${total} (${label})`);
        }
      },
    });
    const markdown = renderMarkdownReport(report);
    const baseName = dispatchMode === "full_json" ? "simulation-full-json" : "simulation-latest";
    await mkdir(outDir, { recursive: true });
    await writeFile(path.join(outDir, `${baseName}.json`), `${JSON.stringify(report, null, 2)}\n`, "utf8");
    await writeFile(path.join(outDir, `${baseName}.md`), markdown, "utf8");
    console.log(markdown);
    console.error(`Saved report to ${path.join(outDir, `${baseName}.md`)} and ${baseName}.json`);
  } finally {
    if (server) await new Promise<void>((resolve) => server!.close(() => resolve()));
    await dbModule.closeDb();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
