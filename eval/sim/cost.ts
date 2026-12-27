export interface EvalPricing {
  inputPerMillionUsd: number;
  outputPerMillionUsd: number;
  cacheReadPerMillionUsd: number;
  cacheWritePerMillionUsd: number;
}

/** Behavioral constants for the deterministic simulated agent; documented in docs/EVALUATION.md. */
export const EVAL_MODEL = {
  systemPromptTokens: 800,
  baseTurns: 2,
  outputTokensPerTurn: 200,
  editOutputTokens: 300,
};

export interface TaskCostInput {
  dispatchTokens: number;
  readCalls: number;
  editCount: number;
  /** Tokens already in the session context before this task starts. */
  sessionContextBefore: number;
  /** Fresh tokens read or refreshed during this task. */
  newContextTokens: number;
  pricing: EvalPricing;
}

export interface TaskCostBreakdown {
  turns: number;
  promptInputTokens: number;
  newContextTokens: number;
  carryTokens: number;
  outputTokens: number;
  costUsd: number;
}

/**
 * Per-task cost model:
 * - base system + dispatch payload is paid on each model call;
 * - context already in the session is carry cost at cache-read price;
 * - new context is paid once at input price and then carried at cache-read price;
 * - outputs are paid per generated token.
 * This is a transparent proxy, not a provider billing simulation.
 */
export function computeTaskCost(input: TaskCostInput): TaskCostBreakdown {
  const { dispatchTokens, readCalls, editCount, sessionContextBefore, newContextTokens, pricing } = input;
  const turns = EVAL_MODEL.baseTurns + readCalls + editCount;
  const promptInputTokens = (EVAL_MODEL.systemPromptTokens + dispatchTokens) * turns;
  const carryTokens = sessionContextBefore * turns + newContextTokens * Math.max(0, turns - 1);
  const outputTokens = turns * EVAL_MODEL.outputTokensPerTurn + editCount * EVAL_MODEL.editOutputTokens;
  const costUsd =
    (promptInputTokens * pricing.inputPerMillionUsd +
      newContextTokens * pricing.inputPerMillionUsd +
      carryTokens * pricing.cacheReadPerMillionUsd +
      outputTokens * pricing.outputPerMillionUsd) /
    1_000_000;
  return {
    turns,
    promptInputTokens,
    newContextTokens,
    carryTokens,
    outputTokens,
    costUsd: Math.round((costUsd + Number.EPSILON) * 1_000_000_000) / 1_000_000_000,
  };
}

export function estimateTokensFromJson(value: unknown): number {
  return Math.ceil(JSON.stringify(value).length / 4);
}

export function estimateTokensFromText(text: string): number {
  return Math.ceil(text.length / 4);
}

export function roundUsd(value: number): number {
  return Math.round((value + Number.EPSILON) * 1_000_000) / 1_000_000;
}

export interface TokenTotals {
  promptInputTokens: number;
  newContextTokens: number;
  carryTokens: number;
  outputTokens: number;
  totalTokens: number;
}

export function emptyTokenTotals(): TokenTotals {
  return { promptInputTokens: 0, newContextTokens: 0, carryTokens: 0, outputTokens: 0, totalTokens: 0 };
}

export function addCostToTotals(totals: TokenTotals, cost: TaskCostBreakdown): void {
  totals.promptInputTokens += cost.promptInputTokens;
  totals.newContextTokens += cost.newContextTokens;
  totals.carryTokens += cost.carryTokens;
  totals.outputTokens += cost.outputTokens;
  totals.totalTokens += cost.promptInputTokens + cost.newContextTokens + cost.carryTokens + cost.outputTokens;
}

export interface ArmResult {
  arm: "baseline" | "broker";
  tasks: number;
  verifiedTasks: number;
  passRate: number;
  totalCostUsd: number;
  cvtUsd: number;
  tokens: TokenTotals;
  readCalls: number;
  attempts: number;
  retries: number;
  totalTurns: number;
  dispatchTokens: number;
}
