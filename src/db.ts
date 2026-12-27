import pg from "pg";
import { config } from "./config.js";

const { Pool } = pg;

export type Queryable = pg.Pool | pg.PoolClient;
export type Row = pg.QueryResultRow;

export const pool = new Pool({
  connectionString: config.databaseUrl,
  max: 10,
  idleTimeoutMillis: 10_000,
});

pool.on("error", (err) => {
  console.error("Unexpected PostgreSQL pool error", err);
});

export async function withTransaction<T>(fn: (client: pg.PoolClient) => Promise<T>): Promise<T> {
  const client = await pool.connect();
  try {
    await client.query("BEGIN");
    const result = await fn(client);
    await client.query("COMMIT");
    return result;
  } catch (err) {
    try {
      await client.query("ROLLBACK");
    } catch {
      // Ignore rollback errors; the original error is more useful.
    }
    throw err;
  } finally {
    client.release();
  }
}

/** SQL helper that accepts either the pool or a transaction client. */
export function sql(db: Queryable, text: string, params: unknown[] = []): Promise<pg.QueryResult> {
  return db.query(text, params);
}

export async function closeDb(): Promise<void> {
  await pool.end();
}

/** Global scheduler lock used to serialize lease grants in the single-process MVP. */
export const SCHEDULER_LOCK_KEY = 742001;
