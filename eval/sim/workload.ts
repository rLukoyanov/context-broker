export type ScenarioName =
  | "affinity_2_agents"
  | "affinity_2_agents_no_failures"
  | "affinity_4_agents"
  | "null_independent";
export type TaskType = "feature" | "tests" | "bugfix" | "review" | "independent";

export interface ScenarioDef {
  name: ScenarioName;
  kind: "affinity" | "independent";
  modules: number;
  agents: number;
  failureMode: "mixed" | "none";
}

export const SCENARIOS: Record<ScenarioName, ScenarioDef> = {
  affinity_2_agents: { name: "affinity_2_agents", kind: "affinity", modules: 4, agents: 2, failureMode: "mixed" },
  affinity_2_agents_no_failures: {
    name: "affinity_2_agents_no_failures",
    kind: "affinity",
    modules: 4,
    agents: 2,
    failureMode: "none",
  },
  affinity_4_agents: { name: "affinity_4_agents", kind: "affinity", modules: 4, agents: 4, failureMode: "mixed" },
  null_independent: { name: "null_independent", kind: "independent", modules: 8, agents: 2, failureMode: "none" },
};

export interface SimArtifact {
  id: string;
  ref: string;
  kind: "file";
  initialVersion: string;
  sizeTokens: number;
}

export interface SimNeed {
  artifactId: string;
  operation: "read" | "edit";
}

export interface SimTask {
  id: string;
  order: number;
  module: number;
  type: TaskType;
  title: string;
  goal: string;
  pool: "feature" | "quality";
  priority: number;
  value: number;
  capabilities: string[];
  contextNeeds: SimNeed[];
  dependencies: string[];
  /** Number of failed attempts before the eventual success. */
  failurePlan: number;
  maxFailures: number;
}

export interface Workload {
  scenario: ScenarioDef;
  seed: number;
  artifacts: SimArtifact[];
  tasks: SimTask[];
  agents: number;
}

/** Small deterministic PRNG; same seed gives the same workload for both arms. */
export function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function failurePlanFor(rng: () => number): number {
  const r = rng();
  if (r < 0.1) return 2;
  if (r < 0.25) return 1;
  return 0;
}

function intIn(rng: () => number, min: number, max: number): number {
  return min + Math.floor(rng() * (max - min + 1));
}

function affinityWorkload(seed: number, scenario: ScenarioDef): Workload {
  const rng = mulberry32(seed);
  const artifacts: SimArtifact[] = [];
  const tasks: SimTask[] = [];
  let order = 0;

  const commonSize = intIn(rng, 900, 1300);
  artifacts.push({
    id: "common_util",
    ref: "repo://eval/common/util.go",
    kind: "file",
    initialVersion: "v1",
    sizeTokens: commonSize,
  });

  for (let m = 0; m < scenario.modules; m += 1) {
    const src = `m${m}_src`;
    const test = `m${m}_test`;
    artifacts.push(
      { id: src, ref: `repo://eval/module-${m}/src.go`, kind: "file", initialVersion: "v1", sizeTokens: intIn(rng, 1400, 1900) },
      { id: test, ref: `repo://eval/module-${m}/src_test.go`, kind: "file", initialVersion: "v1", sizeTokens: intIn(rng, 700, 1000) }
    );

    const featureId = `m${m}_feature`;
    const testsId = `m${m}_tests`;
    const bugfixId = `m${m}_bugfix`;
    const reviewId = `m${m}_review`;
    const featurePriority = intIn(rng, 80, 95);
    const testsPriority = intIn(rng, 55, 78);
    const bugfixPriority = intIn(rng, 65, 90);
    const reviewPriority = intIn(rng, 20, 45);

    const mk = (id: string, type: TaskType, title: string, pool: "feature" | "quality", priority: number, needs: SimNeed[], deps: string[]): SimTask => ({
      id,
      order: order++,
      module: m,
      type,
      title,
      goal: `${title} for module-${m}`,
      pool,
      priority,
      value: Number((priority / 50).toFixed(2)),
      capabilities: pool === "quality" ? ["testing"] : [],
      contextNeeds: needs,
      dependencies: deps,
      failurePlan: scenario.failureMode === "none" ? 0 : failurePlanFor(rng),
      maxFailures: 3,
    });

    tasks.push(
      mk(featureId, "feature", `Implement module-${m} feature`, "feature", featurePriority, [
        { artifactId: src, operation: "edit" },
        { artifactId: "common_util", operation: "read" },
      ], []),
      mk(testsId, "tests", `Add tests for module-${m}`, "quality", testsPriority, [
        { artifactId: src, operation: "read" },
        { artifactId: test, operation: "edit" },
        { artifactId: "common_util", operation: "read" },
      ], [featureId]),
      mk(bugfixId, "bugfix", `Fix edge case in module-${m}`, "feature", bugfixPriority, [
        { artifactId: src, operation: "edit" },
        { artifactId: test, operation: "read" },
        { artifactId: "common_util", operation: "read" },
      ], [testsId]),
      mk(reviewId, "review", `Review module-${m}`, "quality", reviewPriority, [
        { artifactId: src, operation: "read" },
        { artifactId: test, operation: "read" },
        { artifactId: "common_util", operation: "read" },
      ], [bugfixId])
    );
  }

  return { scenario, seed, artifacts, tasks, agents: scenario.agents };
}

function independentWorkload(seed: number, scenario: ScenarioDef): Workload {
  const rng = mulberry32(seed);
  const artifacts: SimArtifact[] = [];
  const tasks: SimTask[] = [];
  const count = scenario.modules; // 8 independent tasks/files in the null scenario
  for (let i = 0; i < count; i += 1) {
    const artifactId = `ind_${i}`;
    artifacts.push({
      id: artifactId,
      ref: `repo://eval/independent/file-${i}.go`,
      kind: "file",
      initialVersion: "v1",
      sizeTokens: intIn(rng, 900, 1500),
    });
    const priority = intIn(rng, 40, 95);
    tasks.push({
      id: `ind_task_${i}`,
      order: i,
      module: i,
      type: "independent",
      title: `Independent task ${i}`,
      goal: `One-off independent task ${i} with no shared context`,
      pool: "feature",
      priority,
      value: Number((priority / 50).toFixed(2)),
      capabilities: [],
      contextNeeds: [{ artifactId, operation: "edit" }],
      dependencies: [],
      failurePlan: 0,
      maxFailures: 3,
    });
  }
  return { scenario, seed, artifacts, tasks, agents: scenario.agents };
}

export function generateWorkload(scenarioName: ScenarioName, seed: number): Workload {
  const scenario = SCENARIOS[scenarioName];
  return scenario.kind === "affinity" ? affinityWorkload(seed, scenario) : independentWorkload(seed, scenario);
}
