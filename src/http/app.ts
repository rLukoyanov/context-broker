import express, { type NextFunction, type Request, type Response } from "express";
import * as z from "zod/v4";
import { createMcpExpressApp } from "@modelcontextprotocol/express";
import { toNodeHandler } from "@modelcontextprotocol/node";
import { createMcpHandler } from "@modelcontextprotocol/server";
import { config } from "../config.js";
import { pool } from "../db.js";
import { AppError, notFound } from "../errors.js";
import { newId } from "../utils.js";
import {
  authMiddleware,
  getAuth,
  parseIfMatch,
  requestIdFrom,
  requireAdmin,
} from "../auth.js";
import {
  ArtifactVersionCreateSchema,
  CancelTaskSchema,
  CompleteTaskSchema,
  ContextEventsSchema,
  ContextManifestPutSchema,
  FailTaskSchema,
  GetContextSchema,
  HeartbeatSchema,
  NextTaskSchema,
  PeekNextSchema,
  PoolCreateSchema,
  PoolListQuerySchema,
  PoolPatchSchema,
  ReleaseTaskSchema,
  SessionCloseSchema,
  SessionCreateSchema,
  SessionPatchSchema,
  TaskCreateSchema,
  TaskListQuerySchema,
  TaskPatchSchema,
  TaskVerificationSchema,
} from "../schemas.js";
import { createPool, getPool, listPools, updatePool } from "../services/pools.js";
import { createTask, getTask, listTasks, patchTask, cancelTask } from "../services/tasks.js";
import {
  getArtifact,
  getArtifactVersionMeta,
  registerArtifactVersion,
} from "../services/artifacts.js";
import {
  applyContextEvents,
  closeSession,
  createSession,
  getManifest,
  getSession,
  putManifest,
  updateSession,
} from "../services/sessions.js";
import { getContext } from "../services/context.js";
import {
  completeLease,
  failLease,
  heartbeatLease,
  releaseLease,
  verifyTask,
} from "../services/leases.js";
import {
  getLeaseForAuth,
  nextTask,
  peekNext,
} from "../services/scheduler.js";
import { getDecision, listSessionDecisions } from "../services/decisions.js";
import { getMetricsSummary } from "../services/metrics.js";
import { createMcpServer } from "../mcp/server.js";

function parse<T extends z.ZodType>(schema: T, value: unknown): z.infer<T> {
  const parsed = schema.safeParse(value ?? {});
  if (!parsed.success) {
    throw new AppError("VALIDATION_ERROR", "Request validation failed", 422, {
      issues: parsed.error.issues.map((issue) => ({
        path: issue.path.join("."),
        message: issue.message,
        code: issue.code,
      })),
    });
  }
  return parsed.data;
}

function param(req: Request, name: string): string {
  const value = req.params[name];
  if (typeof value !== "string" || !value) throw new AppError("INVALID_REQUEST", `Missing path parameter ${name}`, 400);
  return value;
}

const MetricsQuerySchema = z.object({
  from: z.string().min(1),
  to: z.string().min(1),
  pool_id: z.string().optional(),
  verification_assurance: z.enum(["evidence", "external", "manual"]).optional(),
});

const DecisionsQuerySchema = z.object({
  limit: z.coerce.number().int().min(1).max(100).default(20),
  cursor: z.string().optional(),
});

export function createApp() {
  const app = createMcpExpressApp({
    host: config.host,
    ...(config.allowedHosts ? { allowedHosts: config.allowedHosts } : {}),
    ...(config.allowedOrigins ? { allowedOrigins: config.allowedOrigins } : {}),
    jsonLimit: "2mb",
  });

  app.use((req, res, next) => {
    const requestId = req.header("x-request-id")?.trim() || newId("req");
    res.locals.requestId = requestId;
    res.setHeader("X-Request-Id", requestId);
    next();
  });

  app.get("/health", async (_req, res) => {
    try {
      await pool.query("SELECT 1");
      res.json({ status: "ok", service: "context-broker", version: "0.1.0" });
    } catch {
      res.status(503).json({ status: "degraded", service: "context-broker" });
    }
  });

  // MCP endpoint: session tokens only; requireAuth attaches AuthInfo to req.auth for toNodeHandler.
  const mcpHandler = createMcpHandler((ctx) => createMcpServer(ctx.authInfo));
  const mcpNodeHandler = toNodeHandler(mcpHandler, {
    onerror: (err) => console.error("MCP handler error", err),
  });
  app.all("/v1/mcp", authMiddleware({ sessionOnly: true }), (req, res) => {
    void mcpNodeHandler(req, res, req.body);
  });

  const api = express.Router();
  api.use(authMiddleware());

  // ---------- Pools ----------
  api.post("/pools", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(PoolCreateSchema, req.body);
    res.status(201).json(await createPool(auth.workspaceId, body));
  });
  api.get("/pools", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const query = parse(PoolListQuerySchema, req.query);
    res.json(await listPools(auth.workspaceId, query));
  });
  api.get("/pools/:poolId", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    res.json(await getPool(auth.workspaceId, param(req, "poolId")));
  });
  api.patch("/pools/:poolId", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(PoolPatchSchema, req.body);
    res.json(await updatePool(auth.workspaceId, param(req, "poolId"), body, parseIfMatch(req)));
  });

  // ---------- Tasks ----------
  api.post("/tasks", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(TaskCreateSchema, req.body);
    res.status(201).json(await createTask(auth.workspaceId, body));
  });
  api.get("/tasks", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const query = parse(TaskListQuerySchema, req.query);
    res.json(await listTasks(auth.workspaceId, query));
  });
  api.get("/tasks/:taskId", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    res.json(await getTask(auth.workspaceId, param(req, "taskId")));
  });
  api.patch("/tasks/:taskId", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(TaskPatchSchema, req.body);
    res.json(await patchTask(auth.workspaceId, param(req, "taskId"), body, parseIfMatch(req)));
  });
  api.post("/tasks/:taskId/cancel", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(CancelTaskSchema, req.body);
    res.json(await cancelTask(auth.workspaceId, param(req, "taskId"), body.reason));
  });

  // ---------- Artifacts ----------
  api.post("/artifacts/versions", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(ArtifactVersionCreateSchema, req.body);
    res.json(await registerArtifactVersion(auth.workspaceId, body));
  });
  api.get("/artifacts/:artifactId", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    res.json(await getArtifact(auth.workspaceId, param(req, "artifactId")));
  });
  api.get("/artifacts/:artifactId/versions/:version", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    res.json(await getArtifactVersionMeta(auth.workspaceId, param(req, "artifactId"), param(req, "version")));
  });

  // ---------- Sessions ----------
  api.post("/sessions", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(SessionCreateSchema, req.body);
    res.status(201).json(await createSession(auth.workspaceId, body));
  });
  api.get("/sessions/:sessionId", async (req, res) => {
    const auth = getAuth(res);
    res.json(await getSession(auth, param(req, "sessionId")));
  });
  api.patch("/sessions/:sessionId", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(SessionPatchSchema, req.body);
    res.json(await updateSession(auth, param(req, "sessionId"), body, parseIfMatch(req)));
  });
  api.post("/sessions/:sessionId/close", async (req, res) => {
    const auth = getAuth(res);
    const body = parse(SessionCloseSchema, req.body);
    res.json(await closeSession(auth, param(req, "sessionId"), body));
  });

  // ---------- Runtime: next task / context / telemetry ----------
  api.post("/sessions/:sessionId/next-task", async (req, res) => {
    const auth = getAuth(res);
    const sessionId = param(req, "sessionId");
    const body = parse(NextTaskSchema, req.body);
    const requestId = requestIdFrom(req, body as { request_id?: string });
    const result = await nextTask(auth, sessionId, body, { requestId });
    res.status(result.status).json(result.body);
  });
  api.post("/sessions/:sessionId/peek-next", async (req, res) => {
    const auth = getAuth(res);
    const sessionId = param(req, "sessionId");
    const body = parse(PeekNextSchema, req.body);
    const result = await peekNext(auth, sessionId, body);
    res.status(result.status).json(result.body);
  });
  api.get("/sessions/:sessionId/context-manifest", async (req, res) => {
    const auth = getAuth(res);
    res.json(await getManifest(auth, param(req, "sessionId")));
  });
  api.put("/sessions/:sessionId/context-manifest", async (req, res) => {
    const auth = getAuth(res);
    const body = parse(ContextManifestPutSchema, req.body);
    res.json(await putManifest(auth, param(req, "sessionId"), body));
  });
  api.post("/sessions/:sessionId/context-events", async (req, res) => {
    const auth = getAuth(res);
    const body = parse(ContextEventsSchema, req.body);
    res.json(await applyContextEvents(auth, param(req, "sessionId"), body));
  });
  api.post("/sessions/:sessionId/context", async (req, res) => {
    const auth = getAuth(res);
    const body = parse(GetContextSchema, req.body);
    res.json(await getContext(auth, param(req, "sessionId"), body));
  });

  // ---------- Leases ----------
  api.get("/leases/:leaseId", async (req, res) => {
    const auth = getAuth(res);
    res.json(await getLeaseForAuth(auth, param(req, "leaseId")));
  });
  api.post("/leases/:leaseId/heartbeat", async (req, res) => {
    const auth = getAuth(res);
    const leaseId = param(req, "leaseId");
    const body = parse(HeartbeatSchema, req.body);
    const requestId = requestIdFrom(req, body as { request_id?: string });
    const result = await heartbeatLease(auth, leaseId, body, { requestId });
    res.status(result.status).json(result.body);
  });
  api.post("/leases/:leaseId/complete", async (req, res) => {
    const auth = getAuth(res);
    const leaseId = param(req, "leaseId");
    const body = parse(CompleteTaskSchema, req.body);
    const requestId = requestIdFrom(req, body as { request_id?: string });
    const result = await completeLease(auth, leaseId, body, { requestId });
    res.status(result.status).json(result.body);
  });
  api.post("/leases/:leaseId/fail", async (req, res) => {
    const auth = getAuth(res);
    const leaseId = param(req, "leaseId");
    const body = parse(FailTaskSchema, req.body);
    const requestId = requestIdFrom(req, body as { request_id?: string });
    const result = await failLease(auth, leaseId, body, { requestId });
    res.status(result.status).json(result.body);
  });
  api.post("/leases/:leaseId/release", async (req, res) => {
    const auth = getAuth(res);
    const leaseId = param(req, "leaseId");
    const body = parse(ReleaseTaskSchema, req.body);
    const requestId = requestIdFrom(req, body as { request_id?: string });
    const result = await releaseLease(auth, leaseId, body, { requestId });
    res.status(result.status).json(result.body);
  });

  // ---------- Verification ----------
  api.post("/tasks/:taskId/verifications", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const body = parse(TaskVerificationSchema, req.body);
    const result = await verifyTask(auth.workspaceId, param(req, "taskId"), body);
    res.status(result.status).json(result.body);
  });

  // ---------- Decisions / metrics ----------
  api.get("/decisions/:decisionId", async (req, res) => {
    const auth = getAuth(res);
    res.json(await getDecision(auth, param(req, "decisionId")));
  });
  api.get("/sessions/:sessionId/decisions", async (req, res) => {
    const auth = getAuth(res);
    const query = parse(DecisionsQuerySchema, req.query);
    res.json(await listSessionDecisions(auth, param(req, "sessionId"), query));
  });
  api.get("/metrics/summary", async (req, res) => {
    const auth = getAuth(res);
    requireAdmin(auth);
    const query = parse(MetricsQuerySchema, req.query);
    res.json(await getMetricsSummary(auth.workspaceId, query));
  });

  app.use("/v1", api);

  app.use((_req, _res, next) => next(notFound("Endpoint not found")));

  // Express error handler: keep AppError codes stable across REST.
  app.use((err: unknown, _req: Request, res: Response, _next: NextFunction) => {
    const requestId = (res.locals.requestId as string | undefined) ?? undefined;
    if (res.headersSent) return;
    if (err instanceof AppError) {
      res.status(err.status).json(err.toJSON(requestId));
      return;
    }
    const expressErr = err as { type?: string; status?: number };
    if (expressErr?.type === "entity.parse.failed") {
      const e = new AppError("INVALID_REQUEST", "Request body is not valid JSON", 400);
      res.status(400).json(e.toJSON(requestId));
      return;
    }
    if (expressErr?.type === "entity.too.large") {
      const e = new AppError("INVALID_REQUEST", "Request body is too large", 413);
      res.status(413).json(e.toJSON(requestId));
      return;
    }
    console.error("Unhandled request error", { requestId, err });
    const e = new AppError("INTERNAL", "Internal server error", 500, undefined, true);
    res.status(500).json(e.toJSON(requestId));
  });

  return app;
}
