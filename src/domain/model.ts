import { iso, roundUsd, toInt, toNumber } from "../utils.js";
import type { VerificationPolicy } from "../schemas.js";

export type PoolRow = {
  id: string;
  workspace_id: string;
  name: string;
  description: string;
  enabled: boolean;
  allowed_capabilities: string[];
  allowed_models: string[];
  max_active_leases: number;
  per_session_max_leases: number;
  lease_ttl_seconds: number;
  lease_max_seconds: number;
  default_max_failures: number;
  max_releases_per_task: number;
  default_verification: VerificationPolicy;
  budget: Record<string, unknown>;
  sla: Record<string, unknown>;
  fairness_group: string | null;
  quota_weight: string | number;
  revision: number;
  created_at: Date;
  updated_at: Date;
};

export type TaskRow = {
  id: string;
  workspace_id: string;
  pool_id: string;
  title: string;
  goal: string;
  constraints: string[];
  acceptance_criteria: string[];
  status: string;
  priority: number;
  value: string | number;
  deadline_at: Date | null;
  capabilities: string[];
  context_needs: TaskNeed[];
  write_scope: string[];
  verification: VerificationPolicy;
  max_failures: number;
  attempts_started: number;
  failures: number;
  releases: number;
  fencing_seq: number;
  avoid_session_id: string | null;
  created_at: Date;
  updated_at: Date;
  completed_at: Date | null;
  failed_at: Date | null;
  cancelled_at: Date | null;
  revision: number;
  /** Derived by task selects: ids of dependencies not yet done. */
  blocked_by?: string[] | null;
};

export type TaskNeed = {
  artifact_id?: string;
  ref?: string;
  version?: string;
  necessity: "must" | "should" | "may";
  operation: "read" | "edit" | "create" | "delete" | "test";
  weight?: number;
  confidence?: number;
  reason?: string;
};

export type ArtifactRow = {
  id: string;
  workspace_id: string;
  ref: string;
  kind: string;
  current_version: string;
  size_tokens: number;
  acl: string[];
  trust: string;
  metadata: Record<string, unknown>;
  revision: number;
  created_at: Date;
  updated_at: Date;
};

export type ArtifactVersionRow = {
  artifact_id: string;
  version: string;
  size_tokens: number;
  content: string | null;
  content_uri: string | null;
  content_type: string | null;
  trust: string;
  created_at: Date;
};

export type SessionRow = {
  id: string;
  workspace_id: string;
  agent: SessionAgent;
  pool_ids: string[];
  acl_subjects: string[];
  context_window_tokens: number;
  reserved_output_tokens: number;
  telemetry_mode: string;
  frame: Record<string, unknown> | null;
  budget_limit_usd: string | number | null;
  budget_hard_limit: boolean;
  status: string;
  manifest_revision: number;
  manifest_source: string;
  manifest_used_tokens: number;
  manifest_observed_at: Date | null;
  token_hash: string;
  revision: number;
  created_at: Date;
  updated_at: Date;
  closed_at: Date | null;
};

export type SessionAgent = {
  key: string;
  name: string;
  capabilities: string[];
  provider: string;
  model: string;
  account_scope?: string;
};

export type ManifestEntryRow = {
  session_id: string;
  artifact_id: string;
  version: string;
  state: "in_context" | "seen" | "stale" | "unknown";
  position: string;
  tokens: number;
  cache_state: "hot" | "warm" | "cold" | "unknown";
  cache_confidence: string | number;
  last_turn: number | null;
  last_read_at: Date | null;
};

export type LeaseRow = {
  id: string;
  workspace_id: string;
  task_id: string;
  session_id: string;
  attempt: number;
  fencing_token: number;
  status: string;
  acquired_at: Date;
  expires_at: Date;
  max_expires_at: Date;
  pinned_artifacts: Array<{ artifact_id: string; version: string }>;
  wait_ms: number | null;
  close_reason: string | null;
  closed_at: Date | null;
};

export type DecisionRow = {
  id: string;
  workspace_id: string;
  session_id: string;
  request_id: string | null;
  result: string;
  selected_task_id: string | null;
  lease_id: string | null;
  manifest_revision: number;
  policy: string;
  fallback: boolean;
  reason_codes: string[];
  candidates: unknown[];
  created_at: Date;
};

export type UsageRow = {
  id: number;
  workspace_id: string;
  session_id: string;
  lease_id: string | null;
  task_id: string | null;
  provider: string;
  model: string;
  uncached_input_tokens: string;
  cache_read_input_tokens: string;
  cache_write_input_tokens: string;
  output_tokens: string;
  cost_usd: string;
  source: string;
  created_at: Date;
};

export type AuthContext =
  | { type: "admin"; workspaceId: string; token: string }
  | { type: "session"; workspaceId: string; sessionId: string; token: string };

export function serializePool(row: PoolRow) {
  return {
    id: row.id,
    name: row.name,
    description: row.description,
    enabled: row.enabled,
    allowed_capabilities: row.allowed_capabilities ?? [],
    allowed_models: row.allowed_models ?? [],
    max_active_leases: row.max_active_leases,
    per_session_max_leases: row.per_session_max_leases,
    lease_ttl_seconds: row.lease_ttl_seconds,
    lease_max_seconds: row.lease_max_seconds,
    default_max_failures: row.default_max_failures,
    max_releases_per_task: row.max_releases_per_task,
    default_verification: row.default_verification,
    budget: row.budget,
    sla: row.sla,
    fairness_group: row.fairness_group,
    quota_weight: toNumber(row.quota_weight, 1),
    revision: row.revision,
    created_at: iso(row.created_at),
    updated_at: iso(row.updated_at),
  };
}

export function serializeTask(row: TaskRow) {
  return {
    id: row.id,
    pool_id: row.pool_id,
    title: row.title,
    goal: row.goal,
    constraints: row.constraints ?? [],
    acceptance_criteria: row.acceptance_criteria ?? [],
    status: row.status,
    priority: row.priority,
    value: toNumber(row.value, 1),
    deadline_at: iso(row.deadline_at),
    capabilities: row.capabilities ?? [],
    context_needs: row.context_needs ?? [],
    dependencies: [] as string[], // filled by task service
    write_scope: row.write_scope ?? [],
    verification: row.verification,
    max_failures: row.max_failures,
    attempts_started: row.attempts_started,
    failures: row.failures,
    releases: row.releases,
    blocked_by: row.blocked_by ?? [],
    revision: row.revision,
    created_at: iso(row.created_at),
    updated_at: iso(row.updated_at),
  };
}

export function serializeArtifact(row: ArtifactRow) {
  return {
    id: row.id,
    ref: row.ref,
    kind: row.kind,
    current_version: row.current_version,
    size_tokens: row.size_tokens,
    acl: row.acl ?? [],
    trust: row.trust,
    metadata: row.metadata ?? {},
    revision: row.revision,
    created_at: iso(row.created_at),
    updated_at: iso(row.updated_at),
  };
}

export function serializeArtifactVersion(row: ArtifactVersionRow) {
  return {
    artifact_id: row.artifact_id,
    version: row.version,
    size_tokens: row.size_tokens,
    content_type: row.content_type,
    content: row.content,
    content_uri: row.content_uri,
    trust: row.trust,
    created_at: iso(row.created_at),
  };
}

export function serializeSession(row: SessionRow, extras: { spentUsd: number; activeLeaseIds: string[] }) {
  return {
    id: row.id,
    workspace_id: row.workspace_id,
    agent: row.agent,
    pool_ids: row.pool_ids ?? [],
    acl_subjects: row.acl_subjects ?? [],
    context_window_tokens: row.context_window_tokens,
    reserved_output_tokens: row.reserved_output_tokens,
    telemetry_mode: row.telemetry_mode,
    frame: row.frame,
    budget: {
      limit_usd: row.budget_limit_usd === null ? null : toNumber(row.budget_limit_usd, 0),
      spent_usd: roundUsd(extras.spentUsd),
      hard_limit: row.budget_hard_limit,
    },
    status: row.status,
    active_lease_ids: extras.activeLeaseIds,
    manifest_revision: row.manifest_revision,
    revision: row.revision,
    created_at: iso(row.created_at),
    updated_at: iso(row.updated_at),
    closed_at: iso(row.closed_at),
  };
}

export function serializeManifestEntry(row: ManifestEntryRow) {
  return {
    artifact_id: row.artifact_id,
    version: row.version,
    state: row.state,
    position: row.position,
    tokens: row.tokens,
    cache: { state: row.cache_state, confidence: toNumber(row.cache_confidence, 0) },
    ...(row.last_turn !== null ? { last_turn: row.last_turn } : {}),
    ...(row.last_read_at !== null ? { last_read_at: iso(row.last_read_at) } : {}),
  };
}

export function serializeManifest(session: SessionRow, entries: ManifestEntryRow[]) {
  return {
    session_id: session.id,
    revision: session.manifest_revision,
    source: session.manifest_source,
    used_tokens: session.manifest_used_tokens,
    observed_at: iso(session.manifest_observed_at),
    entries: entries.map(serializeManifestEntry),
  };
}

export function serializeLease(row: LeaseRow) {
  return {
    id: row.id,
    task_id: row.task_id,
    session_id: row.session_id,
    attempt: row.attempt,
    fencing_token: row.fencing_token,
    status: row.status,
    acquired_at: iso(row.acquired_at),
    expires_at: iso(row.expires_at),
    max_expires_at: iso(row.max_expires_at),
    pinned_artifacts: row.pinned_artifacts ?? [],
  };
}

export function serializeDecision(row: DecisionRow) {
  const candidates = Array.isArray(row.candidates) ? row.candidates : [];
  return {
    id: row.id,
    session_id: row.session_id,
    result: row.result,
    selected_task_id: row.selected_task_id,
    lease_id: row.lease_id,
    manifest_revision: row.manifest_revision,
    policy: row.policy,
    fallback: row.fallback,
    reason_codes: row.reason_codes ?? [],
    created_at: iso(row.created_at),
    candidates: candidates.map((c) => {
      const candidate = c as Record<string, unknown>;
      return {
        ...candidate,
        chosen: candidate.chosen ?? (row.selected_task_id !== null && candidate.task_id === row.selected_task_id),
      };
    }),
  };
}

export function buildTaskPacket(task: TaskRow, attempt: number) {
  return {
    id: task.id,
    pool_id: task.pool_id,
    title: task.title,
    goal: task.goal,
    constraints: task.constraints ?? [],
    acceptance_criteria: task.acceptance_criteria ?? [],
    priority: task.priority,
    attempt,
    failures_remaining: Math.max(0, task.max_failures - task.failures),
    verification: task.verification,
    write_scope: task.write_scope ?? [],
  };
}

export function compactTaskSummary(task: { id: string; pool_id: string; title: string; priority: number }) {
  return { id: task.id, pool_id: task.pool_id, title: task.title, priority: task.priority };
}

export function usageCostUsd(
  usage: { uncached_input_tokens?: number; cache_read_input_tokens?: number; cache_write_input_tokens?: number; output_tokens?: number },
  pricing: { inputPerMillionUsd: number; outputPerMillionUsd: number; cacheReadPerMillionUsd: number; cacheWritePerMillionUsd: number }
): number {
  const cost =
    (toInt(usage.uncached_input_tokens) * pricing.inputPerMillionUsd +
      toInt(usage.cache_read_input_tokens) * pricing.cacheReadPerMillionUsd +
      toInt(usage.cache_write_input_tokens) * pricing.cacheWritePerMillionUsd +
      toInt(usage.output_tokens) * pricing.outputPerMillionUsd) /
    1_000_000;
  return roundUsd(cost);
}
