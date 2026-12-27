import type { SimTask, Workload } from "./workload.js";
import {
  addCostToTotals,
  computeTaskCost,
  emptyTokenTotals,
  estimateTokensFromJson,
  estimateTokensFromText,
  roundUsd,
  type ArmResult,
  type EvalPricing,
} from "./cost.js";
import { renderNextTaskText } from "../../src/domain/render.js";

interface BrokerArtifactState {
  logicalId: string;
  brokerId: string;
  ref: string;
  currentVersion: string;
  versionSeq: number;
  sizeTokens: number;
}

interface BrokerAgentState {
  index: number;
  sessionId: string;
  token: string;
  knowledge: Map<string, { version: string }>;
  contextTokens: number;
}

interface BrokerArmOptions {
  baseUrl: string;
  adminToken: string;
  pricing: EvalPricing;
  refreshCap?: number;
  /**
   * model_visible: count the concise text the model sees in the MCP text block.
   * full_json: count the entire REST/MCP structured result as model input (pessimistic upper bound).
   */
  dispatchMode?: "model_visible" | "full_json";
}

type Json = Record<string, any>;

async function request(baseUrl: string, method: string, path: string, token: string, body?: unknown): Promise<Json> {
  const response = await fetch(`${baseUrl}${path}`, {
    method,
    headers: {
      Authorization: `Bearer ${token}`,
      ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
      ...(body && typeof body === "object" && "request_id" in body
        ? { "Idempotency-Key": String((body as Json).request_id) }
        : {}),
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await response.text();
  let parsed: unknown = text;
  try {
    parsed = text ? JSON.parse(text) : null;
  } catch {
    // Keep raw text for diagnostics.
  }
  if (!response.ok) {
    throw new Error(`${method} ${path} -> ${response.status} ${JSON.stringify(parsed)}`);
  }
  return parsed as Json;
}

/**
 * Treatment arm: the same simulated agents and workload, but tasks are pulled
 * through Context Broker via MCP-equivalent REST endpoints.
 *
 * The harness uploads an accurate snapshot of each agent's current context
 * before next_task (as a gateway/hook telemetry adapter would), then follows
 * context_delta and completes/fails the lease.
 */
export async function runBrokerArm(workload: Workload, options: BrokerArmOptions): Promise<ArmResult> {
  const { baseUrl, adminToken, pricing } = options;
  const dispatchMode = options.dispatchMode ?? "model_visible";
  const admin = (method: string, path: string, body?: unknown) => request(baseUrl, method, path, adminToken, body);
  const suffix = `${workload.scenario.name}-${workload.seed}-${Date.now().toString(36)}`;

  // 1. Register artifacts; logical IDs stay local to the simulator.
  const artifacts = new Map<string, BrokerArtifactState>();
  const artifactByBrokerId = new Map<string, BrokerArtifactState>();
  for (const a of workload.artifacts) {
    const created = await admin("POST", "/v1/artifacts/versions", {
      ref: a.ref,
      kind: a.kind,
      version: a.initialVersion,
      size_tokens: a.sizeTokens,
      acl: ["team:eval"],
      trust: "source_code",
    });
    const state: BrokerArtifactState = {
      logicalId: a.id,
      brokerId: created.artifact.id,
      ref: a.ref,
      currentVersion: a.initialVersion,
      versionSeq: 1,
      sizeTokens: a.sizeTokens,
    };
    artifacts.set(a.id, state);
    artifactByBrokerId.set(state.brokerId, state);
  }

  // 2. Pools: feature + quality, with overlapping agent eligibility and two pools.
  const poolFeature = await admin("POST", "/v1/pools", {
    name: `eval-feature-${suffix}`,
    allowed_capabilities: ["repo:eval", "lang:go"],
    allowed_models: [],
    max_active_leases: 32,
    per_session_max_leases: 1,
    lease_ttl_seconds: 120,
    lease_max_seconds: 600,
    default_max_failures: 3,
    max_releases_per_task: 3,
    default_verification: { mode: "evidence", required_evidence: ["tests"] },
    sla: { target_wait_seconds: 600, aging_boost_per_minute: 0.05 },
  });
  const poolQuality = await admin("POST", "/v1/pools", {
    name: `eval-quality-${suffix}`,
    allowed_capabilities: ["repo:eval", "lang:go", "testing"],
    allowed_models: [],
    max_active_leases: 32,
    per_session_max_leases: 1,
    lease_ttl_seconds: 120,
    lease_max_seconds: 600,
    default_max_failures: 3,
    max_releases_per_task: 3,
    default_verification: { mode: "evidence", required_evidence: ["tests"] },
    sla: { target_wait_seconds: 600, aging_boost_per_minute: 0.05 },
  });
  const poolByRole: Record<string, string> = { feature: poolFeature.id, quality: poolQuality.id };

  // 3. Create tasks and map logical IDs to broker IDs. Workload order is dependency-safe.
  const brokerTaskIdByLogical = new Map<string, string>();
  const logicalTaskByBrokerId = new Map<string, SimTask>();
  for (const task of workload.tasks) {
    const created = await admin("POST", "/v1/tasks", {
      pool_id: poolByRole[task.pool]!,
      title: task.title,
      goal: task.goal,
      priority: task.priority,
      value: task.value,
      capabilities: task.capabilities,
      context_needs: task.contextNeeds.map((n) => ({
        artifact_id: artifacts.get(n.artifactId)!.brokerId,
        necessity: "must",
        operation: n.operation,
      })),
      dependencies: task.dependencies.map((d) => {
        const mapped = brokerTaskIdByLogical.get(d);
        if (!mapped) throw new Error(`Dependency ${d} for ${task.id} was not created yet`);
        return mapped;
      }),
      verification: { mode: "evidence", required_evidence: ["tests"] },
      max_failures: task.maxFailures,
    });
    brokerTaskIdByLogical.set(task.id, created.id);
    logicalTaskByBrokerId.set(created.id, task);
  }

  // 4. Create agent sessions (all agents can pull from both pools).
  const agents: BrokerAgentState[] = [];
  for (let i = 0; i < workload.agents; i += 1) {
    const created = await admin("POST", "/v1/sessions", {
      agent: {
        key: "sim-agent",
        name: `sim-agent-${i}`,
        capabilities: ["repo:eval", "lang:go", "testing"],
        provider: "sim",
        model: "sim-agent",
      },
      pool_ids: [poolFeature.id, poolQuality.id],
      acl_subjects: ["team:eval"],
      context_window_tokens: 200000,
      reserved_output_tokens: 8000,
      telemetry_mode: "snapshot",
      budget: { limit_usd: 1000, hard_limit: true },
    });
    agents.push({
      index: i,
      sessionId: created.session.id,
      token: created.session_token,
      knowledge: new Map(),
      contextTokens: 0,
    });
  }

  const totals = emptyTokenTotals();
  let totalCost = 0;
  let verified = 0;
  let readCalls = 0;
  let retries = 0;
  let attempts = 0;
  let totalTurns = 0;
  let dispatchTokensTotal = 0;
  const failuresByLogical = new Map<string, number>();
  const done = new Set<string>();
  let requestSeq = 0;
  const requestId = (prefix: string) => `eval-${workload.seed}-${prefix}-${++requestSeq}`;

  async function syncManifest(agent: BrokerAgentState): Promise<void> {
    const manifest = await request(baseUrl, "GET", `/v1/sessions/${agent.sessionId}/context-manifest`, agent.token);
    const entries = [...agent.knowledge.entries()].map(([logicalId, known]) => {
      const artifact = artifacts.get(logicalId)!;
      const current = known.version === artifact.currentVersion;
      return {
        artifact_id: artifact.brokerId,
        version: known.version,
        state: current ? "in_context" : "stale",
        position: "history",
        tokens: artifact.sizeTokens,
        cache: { state: current ? "hot" : "unknown", confidence: current ? 0.8 : 0 },
      };
    });
    await request(baseUrl, "PUT", `/v1/sessions/${agent.sessionId}/context-manifest`, agent.token, {
      base_revision: manifest.revision,
      source: "snapshot",
      used_tokens: agent.contextTokens,
      entries,
    });
  }

  let cursor = 0;
  let safety = 0;
  const maxSteps = workload.tasks.length * 10 * workload.agents + 1000;
  while (verified < workload.tasks.length) {
    const agent = agents[cursor % workload.agents]!;
    cursor += 1;

    await syncManifest(agent);
    const response = await request(baseUrl, "POST", `/v1/sessions/${agent.sessionId}/next-task`, agent.token, {
      wait_seconds: 0,
      request_id: requestId("next"),
    });
    if (response.result !== "task") {
      throw new Error(
        `Broker returned no task while ${verified}/${workload.tasks.length} verified: ${JSON.stringify(response)}`
      );
    }
    const task = logicalTaskByBrokerId.get(response.task.id);
    if (!task) throw new Error(`Unknown broker task id ${response.task.id}`);
    if (done.has(task.id)) throw new Error(`Task ${task.id} was leased after completion`);

    const lease = response.lease;
    const contextBefore = agent.contextTokens;
    let newContextTokens = 0;
    let localReadCalls = 0;

    for (const entry of response.context_delta.must_read ?? []) {
      const artifact = artifactByBrokerId.get(entry.artifact_id);
      if (!artifact) throw new Error(`Unknown artifact in must_read: ${entry.artifact_id}`);
      const tokens = Number(entry.tokens ?? artifact.sizeTokens);
      agent.knowledge.set(artifact.logicalId, { version: entry.version });
      agent.contextTokens += tokens;
      newContextTokens += tokens;
      localReadCalls += 1;
    }
    for (const entry of response.context_delta.must_refresh ?? []) {
      const artifact = artifactByBrokerId.get(entry.artifact_id);
      if (!artifact) throw new Error(`Unknown artifact in must_refresh: ${entry.artifact_id}`);
      const tokens = Number(entry.tokens ?? Math.min(artifact.sizeTokens, options.refreshCap ?? 400));
      agent.knowledge.set(artifact.logicalId, { version: entry.to_version });
      agent.contextTokens += tokens;
      newContextTokens += tokens;
      localReadCalls += 1;
    }

    const editCount = task.contextNeeds.filter((n) => n.operation === "edit").length;
    const dispatchTokens =
      dispatchMode === "full_json"
        ? estimateTokensFromJson(response)
        : estimateTokensFromText(renderNextTaskText(response));
    const cost = computeTaskCost({
      dispatchTokens,
      readCalls: localReadCalls,
      editCount,
      sessionContextBefore: contextBefore,
      newContextTokens,
      pricing,
    });
    addCostToTotals(totals, cost);
    totalCost += cost.costUsd;
    totalTurns += cost.turns;
    dispatchTokensTotal += dispatchTokens;
    readCalls += localReadCalls;
    attempts += 1;

    const failures = failuresByLogical.get(task.id) ?? 0;
    if (failures < task.failurePlan) {
      failuresByLogical.set(task.id, failures + 1);
      retries += 1;
      const failResponse = await request(baseUrl, "POST", `/v1/leases/${lease.id}/fail`, agent.token, {
        fencing_token: lease.fencing_token,
        failure_class: "mechanical",
        summary: "Simulated transient attempt failure",
        retry_requested: true,
        request_id: requestId("fail"),
      });
      if (failResponse.task_status !== "ready") {
        throw new Error(`fail_task did not requeue ${task.id}: ${JSON.stringify(failResponse)}`);
      }
      safety += 1;
      if (safety > maxSteps) throw new Error("Broker simulation exceeded safety step limit");
      continue;
    }

    // Success: register the edited version like a VCS/indexer hook would, update local knowledge, complete.
    for (const need of task.contextNeeds) {
      if (need.operation !== "edit") continue;
      const artifact = artifacts.get(need.artifactId)!;
      artifact.versionSeq += 1;
      const newVersion = `v${artifact.versionSeq}`;
      const registered = await admin("POST", "/v1/artifacts/versions", {
        ref: artifact.ref,
        kind: "file",
        version: newVersion,
        size_tokens: artifact.sizeTokens,
      });
      if (registered.artifact.current_version !== newVersion) {
        throw new Error(`Artifact version was not updated for ${artifact.logicalId}`);
      }
      artifact.currentVersion = newVersion;
      agent.knowledge.set(artifact.logicalId, { version: newVersion });
    }

    const completeResponse = await request(baseUrl, "POST", `/v1/leases/${lease.id}/complete`, agent.token, {
      fencing_token: lease.fencing_token,
      summary: "Simulated task completed",
      verification: { checks: [{ name: "sim-check", type: "tests", status: "passed" }] },
      request_id: requestId("complete"),
    });
    if (completeResponse.task_status !== "done") {
      throw new Error(`complete_task did not finish ${task.id}: ${JSON.stringify(completeResponse)}`);
    }
    done.add(task.id);
    verified += 1;
    safety += 1;
    if (safety > maxSteps) throw new Error("Broker simulation exceeded safety step limit");
  }

  return {
    arm: "broker",
    tasks: workload.tasks.length,
    verifiedTasks: verified,
    passRate: verified / workload.tasks.length,
    totalCostUsd: roundUsd(totalCost),
    cvtUsd: roundUsd(totalCost / verified),
    tokens: totals,
    readCalls,
    attempts,
    retries,
    totalTurns,
    dispatchTokens: dispatchTokensTotal,
  };
}
