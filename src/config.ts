import "dotenv/config";

function intEnv(name: string, fallback: number): number {
  const raw = process.env[name];
  if (!raw) return fallback;
  const value = Number.parseInt(raw, 10);
  if (!Number.isFinite(value)) throw new Error(`Invalid integer env ${name}=${raw}`);
  return value;
}

function floatEnv(name: string, fallback: number): number {
  const raw = process.env[name];
  if (!raw) return fallback;
  const value = Number(raw);
  if (!Number.isFinite(value)) throw new Error(`Invalid number env ${name}=${raw}`);
  return value;
}

function listEnv(name: string): string[] | undefined {
  const raw = process.env[name];
  if (!raw) return undefined;
  const items = raw.split(",").map((s) => s.trim()).filter(Boolean);
  return items.length ? items : undefined;
}

const isProduction = process.env.NODE_ENV === "production";
const adminToken = process.env.CB_ADMIN_TOKEN ?? (isProduction ? "" : "cb_adm_dev_token_change_me");

if (!adminToken) {
  throw new Error("CB_ADMIN_TOKEN is required when NODE_ENV=production");
}
if (isProduction && adminToken === "cb_adm_dev_token_change_me") {
  throw new Error("CB_ADMIN_TOKEN must be changed from the development default in production");
}

export const config = {
  env: process.env.NODE_ENV ?? "development",
  host: process.env.HOST ?? "127.0.0.1",
  port: intEnv("PORT", 8787),
  databaseUrl:
    process.env.DATABASE_URL ??
    "postgres://context_broker:context_broker@localhost:54329/context_broker",
  workspaceId: process.env.CB_WORKSPACE_ID ?? "ws_default",
  adminToken,
  allowedHosts: listEnv("CB_ALLOWED_HOSTS"),
  allowedOrigins: listEnv("CB_ALLOWED_ORIGINS"),
  leaseSweepIntervalMs: intEnv("LEASE_SWEEP_INTERVAL_MS", 5000),
  autoMigrate: (process.env.CB_AUTO_MIGRATE ?? "true") !== "false",
  /** Number of remaining model calls used for carry-cost estimation. */
  expectedTurns: intEnv("CB_EXPECTED_TURNS", 6),
  /** Baseline expected output tokens per task for scoring. */
  expectedOutputTokens: intEnv("CB_EXPECTED_OUTPUT_TOKENS", 2500),
  /** Number of refresh tokens for an artifact, capped by its size. */
  refreshTokenCap: intEnv("CB_REFRESH_TOKEN_CAP", 400),
  pricing: {
    inputPerMillionUsd: floatEnv("CB_PRICE_INPUT_PER_MTOK", 3.0),
    outputPerMillionUsd: floatEnv("CB_PRICE_OUTPUT_PER_MTOK", 15.0),
    cacheReadPerMillionUsd: floatEnv("CB_PRICE_CACHE_READ_PER_MTOK", 0.3),
    cacheWritePerMillionUsd: floatEnv("CB_PRICE_CACHE_WRITE_PER_MTOK", 3.75),
  },
} as const;

export type PricingConfig = typeof config.pricing;
