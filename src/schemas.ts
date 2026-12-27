import * as z from "zod/v4";

export const TASK_STATUSES = ["blocked", "ready", "leased", "verification_pending", "done", "failed", "cancelled"] as const;
export const LEASE_STATUSES = ["active", "submitted", "completed", "failed", "released", "expired", "revoked"] as const;
export const SESSION_STATUSES = ["active", "retiring", "closed"] as const;
export const CONTEXT_STATES = ["in_context", "seen", "stale", "unknown"] as const;
export const CACHE_STATES = ["hot", "warm", "cold", "unknown"] as const;
export const POSITIONS = ["prefix", "history", "tail", "unknown"] as const;
export const VERIFICATION_MODES = ["evidence", "external", "manual"] as const;
export const TRUST_VALUES = ["source_code", "user_input", "external", "derived", "system"] as const;
export const NECESSITIES = ["must", "should", "may"] as const;
export const OPERATIONS = ["read", "edit", "create", "delete", "test"] as const;
export const FAILURE_CLASSES = ["mechanical", "approach", "blocked_external", "user_cancelled", "context_lost", "other"] as const;
export const RELEASE_REASONS = ["budget", "context_lost", "user_cancel", "other"] as const;
export const TELEMETRY_MODES = ["gateway", "hooks", "sdk", "snapshot", "tools", "self_report"] as const;
export const ARTIFACT_KINDS = ["file", "symbol", "diff", "doc", "issue", "test_result", "note", "dataset", "other"] as const;
export const CHANGE_TYPES = ["modified", "created", "deleted"] as const;
export const MANIFEST_SOURCES = ["gateway", "hooks", "sdk", "snapshot", "tools", "self_report"] as const;

const JsonObjectSchema = z.record(z.string(), z.unknown());

export const VerificationPolicySchema = z
  .strictObject({
    mode: z.enum(VERIFICATION_MODES),
    required_evidence: z.array(z.string().min(1)).max(20).default([]),
  })
  .refine((v) => v.mode !== "evidence" || v.required_evidence.length > 0, {
    message: "required_evidence must contain at least one item when mode=evidence",
    path: ["required_evidence"],
  });

export const ContextNeedSchema = z
  .strictObject({
    artifact_id: z.string().min(1).optional(),
    ref: z.string().min(1).optional(),
    version: z.string().min(1).optional(),
    necessity: z.enum(NECESSITIES).default("must"),
    operation: z.enum(OPERATIONS).default("read"),
    weight: z.number().min(0).max(10).optional(),
    confidence: z.number().min(0).max(1).optional(),
    reason: z.string().max(500).optional(),
  })
  .refine((v) => Boolean(v.artifact_id || v.ref), {
    message: "artifact_id or ref is required",
  });

// ---------- Pools ----------

export const PoolCreateSchema = z.strictObject({
  name: z.string().min(1).max(200),
  description: z.string().max(2000).default(""),
  enabled: z.boolean().default(true),
  allowed_capabilities: z.array(z.string().min(1)).max(50).default([]),
  allowed_models: z.array(z.string().min(1)).max(50).default([]),
  max_active_leases: z.number().int().min(1).max(1000).default(8),
  per_session_max_leases: z.number().int().min(1).max(100).default(1),
  lease_ttl_seconds: z.number().int().min(1).max(86400).default(900),
  lease_max_seconds: z.number().int().min(1).max(604800).default(3600),
  default_max_failures: z.number().int().min(1).max(20).default(3),
  max_releases_per_task: z.number().int().min(0).max(20).default(3),
  default_verification: VerificationPolicySchema.optional(),
  budget: z
    .strictObject({
      currency: z.string().default("USD"),
      monthly_limit_usd: z.number().min(0).nullable().optional(),
    })
    .optional(),
  sla: z
    .strictObject({
      target_wait_seconds: z.number().int().min(1).optional(),
      aging_boost_per_minute: z.number().min(0).optional(),
    })
    .optional(),
  fairness_group: z.string().min(1).nullable().optional(),
  quota_weight: z.number().min(0).default(1.0),
});

export const PoolPatchSchema = z.strictObject({
  name: z.string().min(1).max(200).optional(),
  description: z.string().max(2000).optional(),
  enabled: z.boolean().optional(),
  allowed_capabilities: z.array(z.string().min(1)).max(50).optional(),
  allowed_models: z.array(z.string().min(1)).max(50).optional(),
  max_active_leases: z.number().int().min(1).max(1000).optional(),
  per_session_max_leases: z.number().int().min(1).max(100).optional(),
  lease_ttl_seconds: z.number().int().min(1).max(86400).optional(),
  lease_max_seconds: z.number().int().min(1).max(604800).optional(),
  default_max_failures: z.number().int().min(1).max(20).optional(),
  max_releases_per_task: z.number().int().min(0).max(20).optional(),
  default_verification: VerificationPolicySchema.optional(),
  budget: z
    .strictObject({
      currency: z.string().optional(),
      monthly_limit_usd: z.number().min(0).nullable().optional(),
    })
    .optional(),
  sla: z
    .strictObject({
      target_wait_seconds: z.number().int().min(1).optional(),
      aging_boost_per_minute: z.number().min(0).optional(),
    })
    .optional(),
  fairness_group: z.string().min(1).nullable().optional(),
  quota_weight: z.number().min(0).optional(),
});

export const PoolListQuerySchema = z.object({
  limit: z.coerce.number().int().min(1).max(100).default(50),
  cursor: z.string().optional(),
});

// ---------- Tasks ----------

export const TaskCreateSchema = z.strictObject({
  pool_id: z.string().min(1),
  title: z.string().min(1).max(500),
  goal: z.string().max(10000).optional(),
  constraints: z.array(z.string().max(1000)).max(50).default([]),
  acceptance_criteria: z.array(z.string().max(1000)).max(50).default([]),
  priority: z.number().int().min(0).max(100).default(50),
  value: z.number().min(0).max(1_000_000).default(1.0),
  deadline_at: z.string().nullable().optional(),
  capabilities: z.array(z.string().min(1)).max(50).default([]),
  context_needs: z.array(ContextNeedSchema).max(200).default([]),
  dependencies: z.array(z.string().min(1)).max(100).default([]),
  write_scope: z.array(z.string().min(1)).max(200).optional(),
  verification: VerificationPolicySchema.optional(),
  max_failures: z.number().int().min(1).max(20).optional(),
  metadata: JsonObjectSchema.optional(),
});

export const TaskPatchSchema = z.strictObject({
  title: z.string().min(1).max(500).optional(),
  goal: z.string().max(10000).optional(),
  constraints: z.array(z.string().max(1000)).max(50).optional(),
  acceptance_criteria: z.array(z.string().max(1000)).max(50).optional(),
  priority: z.number().int().min(0).max(100).optional(),
  value: z.number().min(0).max(1_000_000).optional(),
  deadline_at: z.string().nullable().optional(),
  capabilities: z.array(z.string().min(1)).max(50).optional(),
  context_needs: z.array(ContextNeedSchema).max(200).optional(),
  dependencies: z.array(z.string().min(1)).max(100).optional(),
  write_scope: z.array(z.string().min(1)).max(200).optional(),
  verification: VerificationPolicySchema.optional(),
  max_failures: z.number().int().min(1).max(20).optional(),
});

export const TaskListQuerySchema = z.object({
  pool_id: z.string().optional(),
  status: z.enum(TASK_STATUSES).optional(),
  capability: z.string().optional(),
  limit: z.coerce.number().int().min(1).max(100).default(50),
  cursor: z.string().optional(),
});

export const CancelTaskSchema = z.strictObject({
  reason: z.string().max(1000).optional(),
});

// ---------- Artifacts ----------

export const ArtifactVersionCreateSchema = z.strictObject({
  artifact_id: z.string().min(1).optional(),
  ref: z.string().min(1),
  kind: z.enum(ARTIFACT_KINDS).default("file"),
  version: z.string().min(1),
  size_tokens: z.number().int().min(0).max(100_000_000),
  content: z.string().nullable().optional(),
  content_uri: z.string().min(1).nullable().optional(),
  content_type: z.string().min(1).nullable().optional(),
  acl: z.array(z.string().min(1)).max(100).optional(),
  trust: z.enum(TRUST_VALUES).default("source_code"),
  metadata: JsonObjectSchema.optional(),
});

// ---------- Sessions / manifests / telemetry ----------

export const FrameSchema = z.strictObject({
  id: z.string().min(1),
  version: z.string().min(1),
  prefix_hash: z.string().min(1).optional(),
});

export const ManifestCacheSchema = z.strictObject({
  state: z.enum(CACHE_STATES).default("unknown"),
  confidence: z.number().min(0).max(1).default(0),
});

export const ContextManifestEntrySchema = z.strictObject({
  artifact_id: z.string().min(1),
  version: z.string().min(1),
  state: z.enum(CONTEXT_STATES),
  position: z.enum(POSITIONS).default("unknown"),
  tokens: z.number().int().min(0).default(0),
  cache: ManifestCacheSchema.optional(),
  last_turn: z.number().int().min(0).nullable().optional(),
  last_read_at: z.string().nullable().optional(),
});

export const InitialManifestSchema = z.strictObject({
  used_tokens: z.number().int().min(0).default(0),
  entries: z.array(ContextManifestEntrySchema).max(2000).default([]),
});

export const AgentSchema = z.strictObject({
  key: z.string().min(1).max(100),
  name: z.string().min(1).max(200),
  capabilities: z.array(z.string().min(1)).max(50).default([]),
  provider: z.string().min(1).max(100),
  model: z.string().min(1).max(200),
  account_scope: z.string().max(200).optional(),
});

export const SessionCreateSchema = z.strictObject({
  agent: AgentSchema,
  pool_ids: z.array(z.string().min(1)).min(1).max(50),
  acl_subjects: z.array(z.string().min(1)).max(100).default([]),
  context_window_tokens: z.number().int().min(1000).max(10_000_000),
  reserved_output_tokens: z.number().int().min(0).default(0),
  telemetry_mode: z.enum(TELEMETRY_MODES).default("snapshot"),
  frame: FrameSchema.optional(),
  budget: z
    .strictObject({
      limit_usd: z.number().min(0).nullable().optional(),
      hard_limit: z.boolean().default(true),
    })
    .optional(),
  initial_manifest: InitialManifestSchema.optional(),
});

export const SessionPatchSchema = z.strictObject({
  pool_ids: z.array(z.string().min(1)).min(1).max(50).optional(),
  acl_subjects: z.array(z.string().min(1)).max(100).optional(),
  frame: FrameSchema.nullable().optional(),
  budget: z
    .strictObject({
      limit_usd: z.number().min(0).nullable().optional(),
      hard_limit: z.boolean().optional(),
    })
    .optional(),
});

export const SessionCloseSchema = z.strictObject({
  revoke_leases: z.boolean().default(false),
  reason: z.string().max(1000).optional(),
});

export const ContextManifestPutSchema = z.strictObject({
  base_revision: z.number().int().min(0),
  source: z.enum(MANIFEST_SOURCES).default("snapshot"),
  used_tokens: z.number().int().min(0).default(0),
  observed_at: z.string().optional(),
  entries: z.array(ContextManifestEntrySchema).max(2000),
});

export const UsageSchema = z.strictObject({
  provider: z.string().min(1).max(100).optional(),
  model: z.string().min(1).max(200).optional(),
  uncached_input_tokens: z.number().int().min(0).default(0),
  cache_read_input_tokens: z.number().int().min(0).default(0),
  cache_write_input_tokens: z.number().int().min(0).default(0),
  output_tokens: z.number().int().min(0).default(0),
});

export const ArtifactSeenEventSchema = z.strictObject({
  type: z.literal("artifacts_seen"),
  at: z.string().optional(),
  artifacts: z
    .array(
      z.strictObject({
        artifact_id: z.string().min(1),
        version: z.string().min(1),
        tokens: z.number().int().min(0).optional(),
        position: z.enum(POSITIONS).optional(),
        cache_state: z.enum(CACHE_STATES).optional(),
      })
    )
    .min(1)
    .max(200),
});

export const ContextEventSchema = z.discriminatedUnion("type", [
  ArtifactSeenEventSchema,
  z.strictObject({
    type: z.literal("artifact_evicted"),
    at: z.string().optional(),
    artifact_ids: z.array(z.string().min(1)).min(1).max(200),
  }),
  z.strictObject({
    type: z.literal("usage"),
    at: z.string().optional(),
    lease_id: z.string().min(1).optional(),
    usage: UsageSchema,
  }),
  z.strictObject({
    type: z.literal("compaction"),
    at: z.string().optional(),
    retained_artifact_ids: z.array(z.string().min(1)).max(2000).optional(),
  }),
  z.strictObject({
    type: z.literal("reset"),
    at: z.string().optional(),
  }),
]);

export const ContextEventsSchema = z.strictObject({
  events: z.array(ContextEventSchema).min(1).max(100),
});

export const GetContextSchema = z
  .strictObject({
    artifact_id: z.string().min(1).optional().describe("Artifact ID"),
    ref: z.string().min(1).optional().describe("Artifact logical ref, e.g. repo://shop/foo.go"),
    version: z.string().min(1).optional().describe("Specific version; defaults to the latest artifact version"),
    mode: z.enum(["full", "excerpt", "diff"]).default("full").describe("full, excerpt, or diff"),
    since_version: z.string().min(1).optional().describe("Required when mode=diff: base version for the diff"),
    max_tokens: z.number().int().min(1).max(32000).default(4000).describe("Maximum tokens to return"),
    focus: z.string().max(500).optional().describe("Symbol/path/text to focus an excerpt around"),
  })
  .refine((v) => Boolean(v.artifact_id || v.ref), { message: "artifact_id or ref is required" })
  .refine((v) => v.mode !== "diff" || Boolean(v.since_version), {
    message: "since_version is required when mode=diff",
    path: ["since_version"],
  });

export const McpReportUsageSchema = z.strictObject({
  lease_id: z.string().min(1).optional().describe("Lease this report belongs to, if any"),
  usage: UsageSchema.optional().describe("Token usage since the last report"),
  artifacts_read: z
    .array(
      z.strictObject({
        artifact_id: z.string().min(1),
        version: z.string().min(1).optional(),
        tokens: z.number().int().min(0).optional(),
      })
    )
    .max(200)
    .optional()
    .describe("Artifacts actually read by the agent"),
  artifacts_written: z
    .array(
      z.strictObject({
        artifact_id: z.string().min(1),
        version: z.string().min(1).optional(),
        tokens: z.number().int().min(0).optional(),
      })
    )
    .max(200)
    .optional(),
  turns: z.number().int().min(0).optional().describe("Model turns since the last report"),
  compaction: z
    .strictObject({ retained_artifact_ids: z.array(z.string().min(1)).max(2000).optional() })
    .optional()
    .describe("Set when context compaction happened; retained IDs stay in context"),
  context_reset: z.boolean().optional().describe("Set true when the context was reset/restarted"),
  request_id: z.string().optional().describe("Idempotency key; repeat it when retrying"),
});

// ---------- Scheduler / leases ----------

export const NextTaskSchema = z.strictObject({
  wait_seconds: z.number().int().min(0).max(25).default(25).describe("Seconds to wait for a suitable task (long-poll), 0 returns immediately"),
  pool_ids: z.array(z.string().min(1)).min(1).optional().describe("Subset of this session's pools to pull from"),
  request_id: z.string().min(1).optional().describe("Idempotency key; repeat it when retrying the same call"),
});

export const PeekNextSchema = z.strictObject({
  pool_ids: z.array(z.string().min(1)).min(1).optional().describe("Subset of this session's pools to preview"),
  max_candidates: z.number().int().min(1).max(5).default(1).describe("Number of candidates to preview (1-5)"),
});

export const HeartbeatSchema = z.strictObject({
  fencing_token: z.number().int().min(1).describe("Fencing token returned by next_task"),
  extend_seconds: z.number().int().min(1).max(604800).optional().describe("Seconds to extend; defaults to the pool lease TTL"),
  request_id: z.string().min(1).optional(),
});

export const VerificationCheckSchema = z.strictObject({
  name: z.string().min(1).max(200),
  type: z.string().min(1).max(100),
  status: z.enum(["passed", "failed"]),
  evidence_ref: z.string().max(1000).optional(),
});

export const ArtifactTouchedSchema = z.strictObject({
  artifact_id: z.string().min(1).optional(),
  ref: z.string().min(1).optional(),
  to_version: z.string().min(1),
  change: z.enum(CHANGE_TYPES),
});

export const CompleteTaskSchema = z.strictObject({
  fencing_token: z.number().int().min(1).describe("Fencing token returned by next_task"),
  summary: z.string().min(1).max(4000).describe("Short summary of the completed work"),
  verification: z
    .strictObject({ checks: z.array(VerificationCheckSchema).max(50).default([]) })
    .optional()
    .describe("Verification evidence; checks need a matching type and status=passed"),
  artifacts_touched: z.array(ArtifactTouchedSchema).max(200).optional(),
  usage: UsageSchema.optional().describe("Only when telemetry is not reported automatically"),
  request_id: z.string().min(1).optional(),
});

export const FailTaskSchema = z.strictObject({
  fencing_token: z.number().int().min(1).describe("Fencing token returned by next_task"),
  failure_class: z.enum(FAILURE_CLASSES).describe("mechanical, approach, blocked_external, user_cancelled, context_lost, other"),
  summary: z.string().min(1).max(4000).describe("What went wrong"),
  evidence_refs: z.array(z.string().max(1000)).max(50).optional(),
  retry_requested: z.boolean().default(true).describe("Whether the task should be retried if failures remain"),
  request_id: z.string().min(1).optional(),
});

export const ReleaseTaskSchema = z.strictObject({
  fencing_token: z.number().int().min(1).describe("Fencing token returned by next_task"),
  reason: z.enum(RELEASE_REASONS).describe("budget, context_lost, user_cancel, other"),
  summary: z.string().max(4000).optional(),
  request_id: z.string().min(1).optional(),
});

export const TaskVerificationSchema = z
  .strictObject({
    status: z.enum(["passed", "failed"]),
    summary: z.string().max(4000).optional(),
    evidence_refs: z.array(z.string().max(1000)).max(50).optional(),
    checks: z.array(VerificationCheckSchema).max(50).optional(),
    reviewer: z.string().max(200).optional(),
  })
  .refine((v) => v.status !== "passed" || !v.checks || v.checks.every((c) => c.status === "passed"), {
    message: "passed verification cannot contain failed checks",
  });

export type PoolCreateInput = z.infer<typeof PoolCreateSchema>;
export type PoolPatchInput = z.infer<typeof PoolPatchSchema>;
export type TaskCreateInput = z.infer<typeof TaskCreateSchema>;
export type TaskPatchInput = z.infer<typeof TaskPatchSchema>;
export type ArtifactVersionCreateInput = z.infer<typeof ArtifactVersionCreateSchema>;
export type SessionCreateInput = z.infer<typeof SessionCreateSchema>;
export type SessionPatchInput = z.infer<typeof SessionPatchSchema>;
export type SessionCloseInput = z.infer<typeof SessionCloseSchema>;
export type ContextManifestEntryInput = z.infer<typeof ContextManifestEntrySchema>;
export type ContextManifestPutInput = z.infer<typeof ContextManifestPutSchema>;
export type ContextEventInput = z.infer<typeof ContextEventSchema>;
export type UsageInput = z.infer<typeof UsageSchema>;
export type ContextNeedInput = z.infer<typeof ContextNeedSchema>;
export type VerificationPolicy = z.infer<typeof VerificationPolicySchema>;
export type VerificationCheckInput = z.infer<typeof VerificationCheckSchema>;
export type ArtifactTouchedInput = z.infer<typeof ArtifactTouchedSchema>;
export type GetContextInput = z.infer<typeof GetContextSchema>;
export type McpReportUsageInput = z.infer<typeof McpReportUsageSchema>;
export type NextTaskInput = z.infer<typeof NextTaskSchema>;
export type PeekNextInput = z.infer<typeof PeekNextSchema>;
export type HeartbeatInput = z.infer<typeof HeartbeatSchema>;
export type CompleteTaskInput = z.infer<typeof CompleteTaskSchema>;
export type FailTaskInput = z.infer<typeof FailTaskSchema>;
export type ReleaseTaskInput = z.infer<typeof ReleaseTaskSchema>;
export type TaskVerificationInput = z.infer<typeof TaskVerificationSchema>;
