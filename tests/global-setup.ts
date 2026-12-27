import pg from "pg";
import { runMigrations } from "../src/migrate.js";
import { TEST_DATABASE_URL } from "./test-env.js";

export default async function globalSetup() {
  const adminUrl = TEST_DATABASE_URL.replace(/\/[^/]+$/, "/postgres");
  const client = new pg.Client({ connectionString: adminUrl });
  await client.connect();
  try {
    const exists = await client.query("SELECT 1 FROM pg_database WHERE datname = 'context_broker_test'");
    if (!exists.rowCount) {
      await client.query("CREATE DATABASE context_broker_test");
    }
  } finally {
    await client.end();
  }
  await runMigrations(TEST_DATABASE_URL);
}
