import { clamp, roundUsd, toNumber } from "../utils.js";
import type { PoolRow, SessionRow, TaskNeed, TaskRow } from "./model.js";

export type ArtifactLite = {
  id: string;
  ref: string;
  currentVersion: string;
  sizeTokens: number;
  trust: string;
};

export type ManifestEntryLite = {
  artifactId: string;
  version: string;
  state: "in_context" | "seen" | "stale" | "unknown";
  cacheState: "hot" | "warm" | "cold" | "unknown";
  cacheConfidence: number;
  tokens: number;
};

export type DeltaResult = {
  delta: ContextDelta;
  missingMust: boolean;
  missingMustArtifacts: string[];
  familiarity: number;
  requiredCount: number;
  requiredWeight: number;
  newTokens: number;
  pinned: Array<{ artifact_id: string; version: string }>;
  hasAvailable: boolean;
  hasHot: boolean;
  hasFresh: boolean;
  profileDrift: boolean;
};

export type ContextDelta = {
  manifest_revision: number;
  already_available: Array<Record<string, unknown>>;
  must_read: Array<Record<string, unknown>>;
  must_refresh: Array<Record<string, unknown>>;
  should_read: Array<Record<string, unknown>>;
  optional: Array<Record<string, unknown>>;
  do_not_reload: Array<{ artifact_id: string; version: string }>;
  estimated_new_context_tokens: number;
  estimated_cost_usd?: number;
};

const NECESSITY_RANK: Record<string, number> = { must: 3, should: 2, may: 1 };
const DEFAULT_WEIGHT: Record<string, number> = { must: 1, should: 0.6, may: 0.2 };

export function normalizeManifest(entries: Array<Record<string, unknown>>): ManifestEntryLite[] {
  return entries.map((e) => ({
    artifactId: String(e.artifact_id),
    version: String(e.version),
    state: (e.state as ManifestEntryLite["state"]) ?? "unknown",
    cacheState: ((e as { cache?: { state?: string } }).cache?.state as ManifestEntryLite["cacheState"]) ?? "unknown",
    cacheConfidence: toNumber((e as { cache?: { confidence?: number } }).cache?.confidence, 0),
    tokens: toNumber(e.tokens, 0),
  }));
}

export function buildContextDelta(args: {
  needs: TaskNeed[];
  artifacts: ArtifactLite[];
  manifest: ManifestEntryLite[];
  manifestRevision: number;
  refreshTokenCap: number;
}): DeltaResult {
  const { needs, artifacts, manifest, manifestRevision, refreshTokenCap } = args;
  const byId = new Map(artifacts.map((a) => [a.id, a]));
  const byRef = new Map(artifacts.map((a) => [a.ref, a]));
  const manifestById = new Map(manifest.map((m) => [m.artifactId, m]));

  const delta: ContextDelta = {
    manifest_revision: manifestRevision,
    already_available: [],
    must_read: [],
    must_refresh: [],
    should_read: [],
    optional: [],
    do_not_reload: [],
    estimated_new_context_tokens: 0,
  };

  const sortedNeeds = [...needs].sort((a, b) => (NECESSITY_RANK[b.necessity] ?? 0) - (NECESSITY_RANK[a.necessity] ?? 0));
  const seenArtifacts = new Set<string>();
  const pinned = new Map<string, string>();
  const missingMustArtifacts: string[] = [];
  let missingMust = false;
  let profileDrift = false;
  let requiredWeight = 0;
  let weightedFamiliarity = 0;
  let requiredCount = 0;
  let newTokens = 0;
  let hasAvailable = false;
  let hasHot = false;
  let hasFresh = false;

  for (const need of sortedNeeds) {
    const artifact = need.artifact_id ? byId.get(need.artifact_id) : need.ref ? byRef.get(need.ref) : undefined;
    if (!artifact) {
      if (need.necessity === "must") {
        missingMust = true;
        missingMustArtifacts.push(need.artifact_id ?? need.ref ?? "unknown");
      }
      continue;
    }
    if (seenArtifacts.has(artifact.id)) continue;
    seenArtifacts.add(artifact.id);

    const currentVersion = artifact.currentVersion;
    pinned.set(artifact.id, currentVersion);
    if (need.version && need.version !== currentVersion) profileDrift = true;

    const entry = manifestById.get(artifact.id);
    const isAvailable = Boolean(entry && entry.version === currentVersion && entry.state === "in_context");
    const needsRefresh = Boolean(entry && entry.version !== currentVersion);
    const isMissing = !isAvailable && !needsRefresh;

    const weight = (need.weight ?? DEFAULT_WEIGHT[need.necessity] ?? 1) * (need.confidence ?? 1);
    const isRequired = need.necessity === "must" || need.necessity === "should";
    if (isRequired) {
      requiredCount += 1;
      requiredWeight += weight;
    }

    const reason = need.reason ?? (need.necessity === "must" ? "Required context" : need.necessity === "should" ? "Recommended context" : "Optional context");
    const baseEntry = {
      artifact_id: artifact.id,
      ref: artifact.ref,
      version: currentVersion,
      reason,
      tokens: artifact.sizeTokens,
      trust: artifact.trust,
    };

    if (isAvailable && entry) {
      delta.already_available.push({
        artifact_id: artifact.id,
        ref: artifact.ref,
        version: currentVersion,
        state: "in_context",
        cache: entry.cacheState,
      });
      delta.do_not_reload.push({ artifact_id: artifact.id, version: currentVersion });
      hasAvailable = true;
      if (entry.cacheState === "hot" && entry.cacheConfidence >= 0.5) hasHot = true;
      else hasFresh = true;
      if (isRequired) weightedFamiliarity += weight * 1.0;
      continue;
    }

    if (needsRefresh && entry) {
      const refreshTokens = Math.min(artifact.sizeTokens, refreshTokenCap);
      if (isRequired) {
        delta.must_refresh.push({
          artifact_id: artifact.id,
          ref: artifact.ref,
          from_version: entry.version,
          to_version: currentVersion,
          reason: need.reason ?? "Version changed after you read it",
          tokens: refreshTokens,
        });
        newTokens += refreshTokens;
        weightedFamiliarity += weight * 0.3;
      } else {
        delta.optional.push({ ...baseEntry, tokens: refreshTokens, reason: `${reason} (stale version; refresh needed)` });
      }
      continue;
    }

    if (isMissing) {
      if (need.necessity === "must") {
        delta.must_read.push(baseEntry);
        newTokens += artifact.sizeTokens;
        weightedFamiliarity += weight * 0.0;
      } else if (need.necessity === "should") {
        delta.should_read.push(baseEntry);
        newTokens += artifact.sizeTokens;
        weightedFamiliarity += weight * 0.0;
      } else {
        delta.optional.push(baseEntry);
      }
    }
  }

  delta.estimated_new_context_tokens = newTokens;
  const familiarity = requiredWeight > 0 ? weightedFamiliarity / requiredWeight : 0;
  return {
    delta,
    missingMust,
    missingMustArtifacts,
    familiarity,
    requiredCount,
    requiredWeight,
    newTokens,
    pinned: [...pinned.entries()].map(([artifact_id, version]) => ({ artifact_id, version })),
    hasAvailable,
    hasHot,
    hasFresh: hasFresh || hasAvailable,
    profileDrift,
  };
}

export type ScoreComponents = {
  value: number;
  p_success: number;
  cost_add_usd: number;
  cost_carry_usd: number;
  cost_switch_usd: number;
  cost_compute_usd: number;
  cost_rework_usd: number;
  risk_penalty_usd: number;
  score: number;
};

export type ScoreResult = {
  score: number;
  fallback: boolean;
  reasonCodes: string[];
  components: ScoreComponents | null;
};

export type ScoringConfig = {
  expectedTurns: number;
  expectedOutputTokens: number;
  pricing: {
    inputPerMillionUsd: number;
    outputPerMillionUsd: number;
    cacheReadPerMillionUsd: number;
    cacheWritePerMillionUsd: number;
  };
};

function agingBoost(pool: PoolRow, task: TaskRow, now: Date): number {
  const perMinute = toNumber(pool.sla?.aging_boost_per_minute, 0);
  const ageMinutes = Math.max(0, (now.getTime() - new Date(task.created_at).getTime()) / 60_000);
  return perMinute * ageMinutes;
}

export function scoreTask(args: {
  task: TaskRow;
  pool: PoolRow;
  session: SessionRow;
  delta: DeltaResult;
  useFallback: boolean;
  config: ScoringConfig;
  now: Date;
}): ScoreResult {
  const { task, pool, delta, useFallback, config, now } = args;
  const reasons: string[] = [];
  const boost = agingBoost(pool, task, now);

  if (task.deadline_at) {
    const msLeft = new Date(task.deadline_at).getTime() - now.getTime();
    if (msLeft <= 2 * 60 * 60 * 1000) reasons.push("SLA_AT_RISK");
  }
  if (boost >= 0.05) reasons.push("SLA_AGING");
  if (task.priority >= 75 || toNumber(task.value, 1) >= 5) reasons.push("HIGH_VALUE");

  if (useFallback) {
    const effectivePriority = clamp(task.priority + boost, 0, 100);
    return {
      score: roundUsd(effectivePriority),
      fallback: true,
      reasonCodes: ["FALLBACK_PRIORITY", ...reasons],
      components: null,
    };
  }

  const pricing = config.pricing;
  const valueBase = Math.max(0, toNumber(task.value, 1));
  const agingRatio = clamp(boost / 100, 0, 1); // +100 priority points of waiting = up to +100% value
  const value = valueBase * (1 + agingRatio);
  const pSuccess = clamp(0.6 + 0.28 * delta.familiarity - 0.06 * task.failures, 0.1, 0.95);

  const newTokens = delta.newTokens;
  const inputCost = (newTokens * pricing.inputPerMillionUsd) / 1_000_000;
  const carryCost = (newTokens * config.expectedTurns * pricing.cacheReadPerMillionUsd) / 1_000_000;
  const switchCost = 0;
  const outputTokens = config.expectedOutputTokens + Math.round(newTokens * 0.25);
  const computeCost = (outputTokens * pricing.outputPerMillionUsd) / 1_000_000;
  const reworkCost = (1 - pSuccess) * (computeCost + inputCost);
  const riskPenalty = 0.002 + 0.001 * task.failures + (delta.profileDrift ? 0.001 : 0);
  const denominator = inputCost + carryCost + switchCost + computeCost + reworkCost + riskPenalty;
  const score = (value * pSuccess) / Math.max(denominator, 1e-9);

  if (delta.hasHot) reasons.push("AFFINITY_HOT");
  else if (delta.hasFresh || delta.hasAvailable) reasons.push("AFFINITY_FRESH");
  if (newTokens <= 4000) reasons.push("LOW_DELTA");
  if (pSuccess >= 0.75) reasons.push("SKILL_MATCH");
  if (delta.profileDrift) reasons.push("TASK_CONTEXT_DRIFT");

  return {
    score,
    fallback: false,
    reasonCodes: [...new Set(reasons)],
    components: {
      value: roundUsd(value),
      p_success: Math.round(pSuccess * 10_000) / 10_000,
      cost_add_usd: roundUsd(inputCost),
      cost_carry_usd: roundUsd(carryCost),
      cost_switch_usd: roundUsd(switchCost),
      cost_compute_usd: roundUsd(computeCost),
      cost_rework_usd: roundUsd(reworkCost),
      risk_penalty_usd: roundUsd(riskPenalty),
      score: roundUsd(score),
    },
  };
}
