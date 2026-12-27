import { createApp } from "./http/app.js";
import { config } from "./config.js";
import { closeDb } from "./db.js";
import { runMigrations } from "./migrate.js";
import { expireDueLeases } from "./services/lease-core.js";

async function main() {
  if (config.autoMigrate) {
    await runMigrations(config.databaseUrl);
  }
  const app = createApp();
  const server = app.listen(config.port, config.host, () => {
    console.error(`Context Broker listening on http://${config.host}:${config.port}`);
  });

  let sweeping = false;
  const timer = setInterval(() => {
    if (sweeping) return;
    sweeping = true;
    expireDueLeases()
      .catch((err) => console.error("Lease expiry sweep failed", err))
      .finally(() => {
        sweeping = false;
      });
  }, config.leaseSweepIntervalMs);

  let shuttingDown = false;
  const shutdown = (signal: string) => {
    if (shuttingDown) return;
    shuttingDown = true;
    console.error(`Received ${signal}, shutting down`);
    clearInterval(timer);
    server.close(() => {
      closeDb()
        .catch((err) => console.error("Error closing DB pool", err))
        .finally(() => process.exit(0));
    });
    setTimeout(() => process.exit(1), 10_000).unref();
  };
  process.on("SIGINT", () => shutdown("SIGINT"));
  process.on("SIGTERM", () => shutdown("SIGTERM"));
}

main().catch((err) => {
  console.error("Fatal startup error", err);
  process.exit(1);
});
