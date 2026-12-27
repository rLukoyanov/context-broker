import type { Workload, SimTask } from "./workload.js";
import {
  addCostToTotals,
  computeTaskCost,
  emptyTokenTotals,
  estimateTokensFromJson,
  roundUsd,
  type ArmResult,
  type EvalPricing,
} from "./cost.js";

interface AgentState {
  knowledge: Map<string, { version: string }>;
  contextTokens: number;
}

interface ArtifactState {
  id: string;
  ref: string;
  currentVersion: string;
  versionSeq: number;
  sizeTokens: number;
}

interface TaskState extends SimTask {
  status: "blocked" | "ready" | "done";
  failures: number;
  attempts: number;
}

/**
 * Baseline arm: no Context Broker.
 * A plain priority/FIFO queue assigns ready tasks to agents in round-robin order.
 * Agents still remember what they read; they just do not get context-aware routing.
 */
export function runBaselineArm(workload: Workload, options: { pricing: EvalPricing; refreshCap: number }): ArmResult {
  const artifacts = new Map<string, ArtifactState>();
  for (const a of workload.artifacts) {
    artifacts.set(a.id, {
      id: a.id,
      ref: a.ref,
      currentVersion: a.initialVersion,
      versionSeq: 1,
      sizeTokens: a.sizeTokens,
    });
  }

  const tasks = new Map<string, TaskState>();
  for (const t of workload.tasks) {
    tasks.set(t.id, { ...t, status: t.dependencies.length === 0 ? "ready" : "blocked", failures: 0, attempts: 0 });
  }
  const agents: AgentState[] = Array.from({ length: workload.agents }, () => ({ knowledge: new Map(), contextTokens: 0 }));

  const totals = emptyTokenTotals();
  let totalCost = 0;
  let verified = 0;
  let readCalls = 0;
  let retries = 0;
  let attempts = 0;
  let totalTurns = 0;
  let dispatchTokensTotal = 0;

  function taskPromptTokens(task: SimTask): number {
    const payload = {
      task: {
        id: task.id,
        title: task.title,
        goal: task.goal,
        priority: task.priority,
        acceptance_criteria: ["verified"],
        context_files: task.contextNeeds.map((n) => ({
          ref: artifacts.get(n.artifactId)!.ref,
          operation: n.operation,
        })),
      },
    };
    return estimateTokensFromJson(payload);
  }

  function executeAttempt(agent: AgentState, task: TaskState): void {
    const contextBefore = agent.contextTokens;
    const uniqueNeeds = [...new Map(task.contextNeeds.map((n) => [n.artifactId, n])).values()];
    let newContextTokens = 0;
    let localReadCalls = 0;
    for (const need of uniqueNeeds) {
      const artifact = artifacts.get(need.artifactId)!;
      const known = agent.knowledge.get(artifact.id);
      if (known && known.version === artifact.currentVersion) continue;
      const tokens = known ? Math.min(artifact.sizeTokens, options.refreshCap) : artifact.sizeTokens;
      localReadCalls += 1;
      newContextTokens += tokens;
      agent.contextTokens += tokens;
      agent.knowledge.set(artifact.id, { version: artifact.currentVersion });
    }
    const editCount = task.contextNeeds.filter((n) => n.operation === "edit").length;
    const dispatchTokens = taskPromptTokens(task);
    const cost = computeTaskCost({
      dispatchTokens,
      readCalls: localReadCalls,
      editCount,
      sessionContextBefore: contextBefore,
      newContextTokens,
      pricing: options.pricing,
    });
    addCostToTotals(totals, cost);
    totalCost += cost.costUsd;
    totalTurns += cost.turns;
    dispatchTokensTotal += dispatchTokens;
    readCalls += localReadCalls;
    attempts += 1;
    task.attempts += 1;

    if (task.failures < task.failurePlan) {
      task.failures += 1;
      retries += 1;
      return;
    }

    // Success: apply edits, mark done, unblock dependents.
    for (const need of task.contextNeeds) {
      if (need.operation !== "edit") continue;
      const artifact = artifacts.get(need.artifactId)!;
      artifact.versionSeq += 1;
      artifact.currentVersion = `v${artifact.versionSeq}`;
      agent.knowledge.set(artifact.id, { version: artifact.currentVersion });
    }
    task.status = "done";
    verified += 1;
    for (const candidate of tasks.values()) {
      if (candidate.status !== "blocked") continue;
      if (candidate.dependencies.every((d) => tasks.get(d)!.status === "done")) candidate.status = "ready";
    }
  }

  let cursor = 0;
  let safety = 0;
  const maxSteps = workload.tasks.length * 10 * workload.agents + 1000;
  while (verified < workload.tasks.length) {
    const ready = [...tasks.values()]
      .filter((t) => t.status === "ready")
      .sort((a, b) => b.priority - a.priority || a.order - b.order);
    if (ready.length === 0) {
      throw new Error(`Baseline deadlock: ${verified}/${workload.tasks.length} tasks verified but none ready`);
    }
    const agent = agents[cursor % workload.agents]!;
    cursor += 1;
    executeAttempt(agent, ready[0]!);
    safety += 1;
    if (safety > maxSteps) throw new Error("Baseline exceeded safety step limit");
  }

  return {
    arm: "baseline",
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
