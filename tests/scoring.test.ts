import { describe, expect, it } from "vitest";
import { buildContextDelta, scoreTask, type ArtifactLite, type ManifestEntryLite } from "../src/domain/scoring.js";
import { lockKeysOverlap, writeScopeConflicts } from "../src/domain/locks.js";
import type { PoolRow, SessionRow, TaskNeed, TaskRow } from "../src/domain/model.js";

const now = new Date("2026-12-26T12:00:00Z");

function makeTask(overrides: Partial<TaskRow> = {}): TaskRow {
  return {
    id: "task_1",
    workspace_id: "ws_test",
    pool_id: "pool_1",
    title: "task",
    goal: "goal",
    constraints: [],
    acceptance_criteria: [],
    status: "ready",
    priority: 50,
    value: 1,
    deadline_at: null,
    capabilities: [],
    context_needs: [],
    write_scope: [],
    verification: { mode: "evidence", required_evidence: ["tests"] },
    max_failures: 3,
    attempts_started: 0,
    failures: 0,
    releases: 0,
    fencing_seq: 0,
    avoid_session_id: null,
    created_at: new Date(now.getTime() - 60_000),
    updated_at: new Date(now.getTime() - 60_000),
    completed_at: null,
    failed_at: null,
    cancelled_at: null,
    revision: 1,
    ...overrides,
  };
}

const pool = {
  id: "pool_1",
  workspace_id: "ws_test",
  name: "Pool",
  description: "",
  enabled: true,
  allowed_capabilities: [],
  allowed_models: [],
  max_active_leases: 10,
  per_session_max_leases: 1,
  lease_ttl_seconds: 900,
  lease_max_seconds: 3600,
  default_max_failures: 3,
  max_releases_per_task: 3,
  default_verification: { mode: "evidence", required_evidence: ["tests"] },
  budget: {},
  sla: { target_wait_seconds: 600, aging_boost_per_minute: 0 },
  fairness_group: null,
  quota_weight: 1,
  revision: 1,
  created_at: now,
  updated_at: now,
} as PoolRow;

const session = {
  id: "sess_1",
  workspace_id: "ws_test",
  agent: { key: "a", name: "a", capabilities: [], provider: "anthropic", model: "m" },
  pool_ids: ["pool_1"],
  acl_subjects: ["team:backend"],
  context_window_tokens: 100000,
  reserved_output_tokens: 8000,
  telemetry_mode: "snapshot",
  frame: null,
  budget_limit_usd: 10,
  budget_hard_limit: true,
  status: "active",
  manifest_revision: 1,
  manifest_source: "snapshot",
  manifest_used_tokens: 1000,
  manifest_observed_at: now,
  token_hash: "x",
  revision: 1,
  created_at: now,
  updated_at: now,
  closed_at: null,
} as SessionRow;

const scoringConfig = {
  expectedTurns: 6,
  expectedOutputTokens: 2500,
  pricing: {
    inputPerMillionUsd: 3,
    outputPerMillionUsd: 15,
    cacheReadPerMillionUsd: 0.3,
    cacheWritePerMillionUsd: 3.75,
  },
};

describe("lock keys", () => {
  it("matches exact keys and prefix keys", () => {
    expect(lockKeysOverlap("repo://shop/foo.go", "repo://shop/foo.go")).toBe(true);
    expect(lockKeysOverlap("repo://shop/pkg/", "repo://shop/pkg/a.go")).toBe(true);
    expect(lockKeysOverlap("repo://shop/pkg/a.go", "repo://shop/pkg/")).toBe(true);
    expect(lockKeysOverlap("repo://shop/pkg/", "repo://shop/pkg2/a.go")).toBe(false);
    expect(lockKeysOverlap("repo://shop/a.go", "repo://shop/b.go")).toBe(false);
  });

  it("detects write scope conflicts", () => {
    expect(writeScopeConflicts(["repo://shop/foo.go"], ["repo://shop/foo.go"])).toBe(true);
    expect(writeScopeConflicts(["repo://shop/"], ["repo://shop/foo.go"])).toBe(true);
    expect(writeScopeConflicts(["repo://shop/foo.go"], ["repo://shop/bar.go"])).toBe(false);
    expect(writeScopeConflicts([], ["repo://shop/foo.go"])).toBe(false);
  });
});

describe("context delta", () => {
  const artifacts: ArtifactLite[] = [
    { id: "art_foo", ref: "repo://shop/foo.go", currentVersion: "v2", sizeTokens: 1800, trust: "source_code" },
    { id: "art_test", ref: "repo://shop/foo_test.go", currentVersion: "t1", sizeTokens: 2000, trust: "source_code" },
    { id: "art_help", ref: "repo://shop/helpers.go", currentVersion: "h1", sizeTokens: 900, trust: "source_code" },
  ];
  const manifest: ManifestEntryLite[] = [
    { artifactId: "art_foo", version: "v1", state: "in_context", cacheState: "cold", cacheConfidence: 0.5, tokens: 1700 },
    { artifactId: "art_test", version: "t1", state: "in_context", cacheState: "hot", cacheConfidence: 0.9, tokens: 2000 },
  ];

  it("classifies available, refresh, new and optional needs", () => {
    const needs: TaskNeed[] = [
      { artifact_id: "art_foo", necessity: "must", operation: "read" },
      { artifact_id: "art_test", necessity: "must", operation: "edit" },
      { artifact_id: "art_help", necessity: "may", operation: "read" },
    ];
    const result = buildContextDelta({ needs, artifacts, manifest, manifestRevision: 1, refreshTokenCap: 400 });
    expect(result.missingMust).toBe(false);
    expect(result.delta.must_refresh).toEqual([
      expect.objectContaining({ artifact_id: "art_foo", from_version: "v1", to_version: "v2", tokens: 400 }),
    ]);
    expect(result.delta.already_available).toEqual([
      expect.objectContaining({ artifact_id: "art_test", version: "t1", cache: "hot" }),
    ]);
    expect(result.delta.do_not_reload).toEqual([{ artifact_id: "art_test", version: "t1" }]);
    expect(result.delta.must_read).toEqual([]);
    expect(result.delta.optional).toEqual([expect.objectContaining({ artifact_id: "art_help", tokens: 900 })]);
    expect(result.delta.estimated_new_context_tokens).toBe(400);
    expect(result.hasHot).toBe(true);
    expect(result.profileDrift).toBe(false);
    expect(result.pinned).toEqual([
      { artifact_id: "art_foo", version: "v2" },
      { artifact_id: "art_test", version: "t1" },
      { artifact_id: "art_help", version: "h1" },
    ]);
  });

  it("reports missing must-have artifacts even if they are in the manifest", () => {
    const result = buildContextDelta({
      needs: [{ artifact_id: "art_missing", necessity: "must", operation: "read" }],
      artifacts,
      manifest,
      manifestRevision: 1,
      refreshTokenCap: 400,
    });
    expect(result.missingMust).toBe(true);
    expect(result.missingMustArtifacts).toEqual(["art_missing"]);
  });
});

describe("scoring", () => {
  const artifacts: ArtifactLite[] = [
    { id: "art_foo", ref: "repo://shop/foo.go", currentVersion: "v1", sizeTokens: 1800, trust: "source_code" },
    { id: "art_test", ref: "repo://shop/foo_test.go", currentVersion: "t1", sizeTokens: 2000, trust: "source_code" },
    { id: "art_bar", ref: "repo://shop/bar.go", currentVersion: "b1", sizeTokens: 20000, trust: "source_code" },
  ];
  const manifest: ManifestEntryLite[] = [
    { artifactId: "art_foo", version: "v1", state: "in_context", cacheState: "hot", cacheConfidence: 0.9, tokens: 1800 },
  ];

  function score(needs: TaskNeed[], overrides: Partial<TaskRow> = {}) {
    const task = makeTask({ context_needs: needs, ...overrides });
    const delta = buildContextDelta({ needs, artifacts, manifest, manifestRevision: 1, refreshTokenCap: 400 });
    return scoreTask({ task, pool, session, delta, useFallback: false, config: scoringConfig, now });
  }

  it("prefers a hot small-delta task over a higher-priority cold task", () => {
    const hot = score(
      [
        { artifact_id: "art_foo", necessity: "must", operation: "read" },
        { artifact_id: "art_test", necessity: "must", operation: "edit" },
      ],
      { id: "task_hot", priority: 50, value: 3 }
    );
    const cold = score([{ artifact_id: "art_bar", necessity: "must", operation: "read" }], {
      id: "task_cold",
      priority: 95,
      value: 4,
    });
    expect(hot.fallback).toBe(false);
    expect(hot.components).not.toBeNull();
    expect(hot.score).toBeGreaterThan(cold.score);
    expect(hot.reasonCodes).toContain("AFFINITY_HOT");
    expect(hot.reasonCodes).toContain("LOW_DELTA");
    expect(cold.reasonCodes).not.toContain("AFFINITY_HOT");
    expect(cold.components!.cost_add_usd).toBeGreaterThan(hot.components!.cost_add_usd);
  });

  it("uses priority fallback when requested", () => {
    const result = scoreTask({
      task: makeTask({ priority: 73 }),
      pool,
      session,
      delta: buildContextDelta({ needs: [], artifacts, manifest, manifestRevision: 0, refreshTokenCap: 400 }),
      useFallback: true,
      config: scoringConfig,
      now,
    });
    expect(result.fallback).toBe(true);
    expect(result.components).toBeNull();
    expect(result.reasonCodes).toContain("FALLBACK_PRIORITY");
    expect(result.score).toBeCloseTo(73, 5);
  });
});
