import { pool } from "../db.js";
import { AppError, notFound } from "../errors.js";
import { assertSessionAccess, type AuthContext } from "../auth.js";
import { decodeCursor, encodeCursor } from "../utils.js";
import { serializeDecision, type DecisionRow } from "../domain/model.js";

export async function getDecision(auth: AuthContext, decisionId: string) {
  const result = await pool.query<DecisionRow>(
    "SELECT * FROM decisions WHERE workspace_id = $1 AND id = $2",
    [auth.workspaceId, decisionId]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Decision not found", { decision_id: decisionId });
  if (auth.type === "session" && row.session_id !== auth.sessionId) {
    throw notFound("Decision not found", { decision_id: decisionId });
  }
  return serializeDecision(row);
}

export async function listSessionDecisions(
  auth: AuthContext,
  sessionId: string,
  args: { limit: number; cursor?: string }
) {
  assertSessionAccess(auth, sessionId);
  const params: unknown[] = [auth.workspaceId, sessionId];
  let cursorClause = "";
  if (args.cursor) {
    let decoded: { createdAt: string; id: string };
    try {
      decoded = decodeCursor(args.cursor);
    } catch {
      throw new AppError("INVALID_REQUEST", "Invalid cursor", 400);
    }
    params.push(decoded.createdAt, decoded.id);
    cursorClause = ` AND (created_at, id) < ($3::timestamptz, $4)`;
  }
  params.push(args.limit + 1);
  const result = await pool.query<DecisionRow>(
    `SELECT * FROM decisions
      WHERE workspace_id = $1 AND session_id = $2${cursorClause}
      ORDER BY created_at DESC, id DESC
      LIMIT $${params.length}`,
    params
  );
  const hasMore = result.rows.length > args.limit;
  const rows = result.rows.slice(0, args.limit);
  return {
    items: rows.map(serializeDecision),
    next_cursor: hasMore && rows.length ? encodeCursor(rows[rows.length - 1]!.created_at, rows[rows.length - 1]!.id) : null,
  };
}
