import type { NextFunction, Request, RequestHandler, Response } from "express";
import { config } from "./config.js";
import { pool } from "./db.js";
import { AppError, forbidden } from "./errors.js";
import type { AuthContext } from "./domain/model.js";
import { hashToken } from "./utils.js";

export type { AuthContext } from "./domain/model.js";

function bearerToken(req: Request): string | null {
  const header = req.header("authorization");
  if (!header) return null;
  const match = /^Bearer\s+(.+)$/i.exec(header.trim());
  return match ? match[1]!.trim() : null;
}

export async function resolveAuth(req: Request): Promise<AuthContext> {
  const token = bearerToken(req);
  if (!token) throw new AppError("UNAUTHENTICATED", "Missing bearer token", 401);
  const tokenHash = hashToken(token);
  if (tokenHash === hashToken(config.adminToken)) {
    return { type: "admin", workspaceId: config.workspaceId, token };
  }
  const result = await pool.query<{ id: string; workspace_id: string }>(
    "SELECT id, workspace_id FROM sessions WHERE token_hash = $1",
    [tokenHash]
  );
  const row = result.rows[0];
  if (!row) throw new AppError("UNAUTHENTICATED", "Invalid bearer token", 401);
  return { type: "session", workspaceId: row.workspace_id, sessionId: row.id, token };
}

export function authMiddleware(options: { sessionOnly?: boolean } = {}): RequestHandler {
  return (req: Request, res: Response, next: NextFunction) => {
    void (async () => {
      try {
        const auth = await resolveAuth(req);
        if (options.sessionOnly && auth.type !== "session") {
          throw forbidden("This endpoint requires a session token");
        }
        res.locals.auth = auth;
        // toNodeHandler forwards req.auth as MCP AuthInfo.
        (req as unknown as { auth: unknown }).auth = {
          token: auth.token,
          clientId: auth.type === "admin" ? "admin" : auth.sessionId,
          scopes: [auth.type === "admin" ? "admin" : "session"],
          extra: {
            authType: auth.type,
            workspaceId: auth.workspaceId,
            ...(auth.type === "session" ? { sessionId: auth.sessionId } : {}),
          },
        };
        next();
      } catch (err) {
        next(err);
      }
    })();
  };
}

export function getAuth(res: Response): AuthContext {
  const auth = res.locals.auth as AuthContext | undefined;
  if (!auth) throw new AppError("UNAUTHENTICATED", "Missing authentication context", 401);
  return auth;
}

export function isAdmin(auth: AuthContext): boolean {
  return auth.type === "admin";
}

export function assertSessionAccess(auth: AuthContext, sessionId: string): void {
  if (auth.type === "admin") return;
  if (auth.sessionId !== sessionId) throw forbidden("You cannot access another session");
}

export function requireAdmin(auth: AuthContext): void {
  if (auth.type !== "admin") throw forbidden("Admin token required");
}

export function parseIfMatch(req: Request): number {
  const raw = req.header("if-match");
  if (!raw) {
    throw new AppError("PRECONDITION_REQUIRED", "If-Match header with the resource revision is required", 428);
  }
  const cleaned = raw.trim().replace(/^W\//, "").replace(/^"|"$/g, "");
  const revision = Number.parseInt(cleaned, 10);
  if (!Number.isFinite(revision) || revision < 1) {
    throw new AppError("INVALID_REQUEST", "If-Match must contain a positive integer revision", 400);
  }
  return revision;
}

export function requestIdFrom(req: Request, body?: { request_id?: unknown }): string | undefined {
  const headerKey = req.header("idempotency-key")?.trim() || undefined;
  const bodyKey = typeof body?.request_id === "string" && body.request_id.trim() ? body.request_id.trim() : undefined;
  if (headerKey && bodyKey && headerKey !== bodyKey) {
    throw new AppError("INVALID_REQUEST", "Idempotency-Key header and request_id body field must match", 400);
  }
  return headerKey ?? bodyKey;
}
