import { MODULE_COUNT, type TaskStep } from "./repo-template.js";

export interface PilotArtifact {
  ref: string;
  initialVersion: string;
  sizeTokens: number;
}

export interface PilotTask {
  id: string;
  module: number;
  step: TaskStep;
  title: string;
  goal: string;
  acceptanceCriteria: string[];
  constraints: string[];
  priority: number;
  value: number;
  needs: Array<{ ref: string; operation: "read" | "edit" }>;
  dependencies: string[];
  writeFiles: string[];
  maxFailures: number;
}

// Priority bands are strictly ordered A > B > C > D, so a plain priority queue
// processes all step-A tasks first, then all B, then C, then D. Module order is
// permuted inside each band per seed, so the plain queue mixes modules across
// workers while the broker can keep a module chain on the same worker.
const PRIORITY_BANDS: Record<TaskStep, number[]> = {
  a: [98, 94, 90, 86],
  b: [84, 80, 76, 72],
  c: [70, 66, 62, 58],
  d: [56, 52, 48, 44],
};

export interface PilotPriorities {
  a: number[];
  b: number[];
  c: number[];
  d: number[];
}

function seededRng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function shuffled<T>(values: T[], rng: () => number): T[] {
  const result = [...values];
  for (let i = result.length - 1; i > 0; i -= 1) {
    const j = Math.floor(rng() * (i + 1));
    [result[i], result[j]] = [result[j]!, result[i]!];
  }
  return result;
}

const CANONICAL_ORDERS: Record<TaskStep, number[]> = {
  a: [0, 1, 2, 3],
  b: [1, 3, 0, 2],
  c: [2, 0, 3, 1],
  d: [3, 2, 1, 0],
};

/**
 * Seed 1 is the canonical layout. Other seeds shuffle the module order inside
 * each of the four priority bands independently.
 */
export function prioritiesForSeed(seed: number): PilotPriorities {
  const rng = seededRng(seed * 7919 + 17);
  const result = {} as PilotPriorities;
  for (const step of ["a", "b", "c", "d"] as TaskStep[]) {
    const order = seed === 1 ? CANONICAL_ORDERS[step] : shuffled([0, 1, 2, 3], rng);
    const values = new Array<number>(MODULE_COUNT);
    PRIORITY_BANDS[step].forEach((value, rank) => {
      values[order[rank]!] = value;
    });
    result[step] = values;
  }
  return result;
}

export function buildPilotWorkload(
  repoFiles: Record<string, string>,
  priorities: PilotPriorities = prioritiesForSeed(1)
): {
  artifacts: PilotArtifact[];
  tasks: PilotTask[];
} {
  const artifacts: PilotArtifact[] = [];
  const pushArtifact = (ref: string) => {
    artifacts.push({ ref, initialVersion: "v1", sizeTokens: Math.ceil(repoFiles[ref]!.length / 4) });
  };
  pushArtifact("src/common.js");
  for (let i = 0; i < MODULE_COUNT; i += 1) pushArtifact(`src/m${i}.js`);

  const tasks: PilotTask[] = [];
  for (let i = 0; i < MODULE_COUNT; i += 1) {
    const srcRef = `src/m${i}.js`;
    const ids: Record<TaskStep, string> = {
      a: `m${i}_a`,
      b: `m${i}_b`,
      c: `m${i}_c`,
      d: `m${i}_d`,
    };
    const constraints = [`Edit only ${srcRef}`, "Do not modify src/common.js or other modules"];
    const commonNeeds: Array<{ ref: string; operation: "read" | "edit" }> = [
      { ref: srcRef, operation: "edit" },
      { ref: "src/common.js", operation: "read" },
    ];
    const base = {
      module: i,
      constraints,
      needs: commonNeeds,
      writeFiles: [srcRef],
      maxFailures: 2,
    };

    tasks.push({
      ...base,
      id: ids.a,
      step: "a",
      title: `m${i}: implement greet`,
      goal:
        `In ${srcRef} implement greet(name). Use normalizeName(name) from src/common.js: it trims and lowercases the name ` +
        `and throws Error("name is required") for an empty name. greet(name) must return "Hello, <normalized>!". ` +
        `Keep the other exports intact.`,
      acceptanceCriteria: [
        "greet returns 'Hello, <normalized>!' for normal and padded names",
        "empty or whitespace-only name throws Error('name is required')",
        "only the allowed file is modified",
      ],
      priority: priorities.a[i]!,
      value: Number((priorities.a[i]! / 50).toFixed(2)),
      dependencies: [],
    });

    tasks.push({
      ...base,
      id: ids.b,
      step: "b",
      title: `m${i}: implement farewell`,
      goal:
        `In ${srcRef} implement farewell(name, formal = false). Use normalizeName(name) from src/common.js. ` +
        `If formal is true return "Goodbye, <normalized>.", otherwise return "Bye, <normalized>!". ` +
        `Keep the other exports working.`,
      acceptanceCriteria: [
        "farewell(name) returns 'Bye, <normalized>!'",
        "farewell(name, true) returns 'Goodbye, <normalized>.'",
        "empty or whitespace-only name throws Error('name is required')",
        "existing greet behavior remains intact",
      ],
      priority: priorities.b[i]!,
      value: Number((priorities.b[i]! / 50).toFixed(2)),
      dependencies: [ids.a],
    });

    tasks.push({
      ...base,
      id: ids.c,
      step: "c",
      title: `m${i}: implement initials`,
      goal:
        `In ${srcRef} implement initials(name). Use nameTokens(name) from src/common.js: it normalizes the name and splits it ` +
        `on whitespace and hyphens into non-empty tokens. Return the uppercase first character of each token joined with periods; ` +
        `for example initials("Ada Lovelace") === "A.L." and initials("Mary-Jane Watson") === "M.J.W.". ` +
        `An empty or whitespace-only name must throw Error("name is required"). Keep the other exports working.`,
      acceptanceCriteria: [
        "initials('Ada Lovelace') === 'A.L.'",
        "initials('  grace   brewster   hopper ') === 'G.B.H.'",
        "hyphenated names produce initials for each part: 'Mary-Jane Watson' -> 'M.J.W.'",
        "empty or whitespace-only name throws Error('name is required')",
        "existing greet and farewell behavior remains intact",
      ],
      priority: priorities.c[i]!,
      value: Number((priorities.c[i]! / 50).toFixed(2)),
      dependencies: [ids.b],
    });

    tasks.push({
      ...base,
      id: ids.d,
      step: "d",
      title: `m${i}: implement formatProfile`,
      goal:
        `In ${srcRef} implement formatProfile(name, options = {}), where options may contain formal (default false) and badge ` +
        `(default ""). Use titleCase, normalizeName and nameTokens from src/common.js and the module's greet, farewell and initials. ` +
        `Return an object { display, initials, greeting, farewell }. ` +
        `display is "<Title Case Name> (<initials>)"; when badge.trim() is non-empty it is "[<BADGE>] <Title Case Name> (<initials>)" ` +
        `where BADGE is badge.trim().toUpperCase(). greeting is greet(name), farewell is farewell(name, formal), initials is initials(name). ` +
        `An empty or whitespace-only name must throw Error("name is required"). Keep all other exports working.`,
      acceptanceCriteria: [
        "formatProfile('  ada   lovelace ') returns { display: 'Ada Lovelace (A.L.)', initials: 'A.L.', greeting: 'Hello, ada lovelace!', farewell: 'Bye, ada lovelace!' }",
        "formatProfile('Grace Hopper', { formal: true, badge: ' lead ' }) returns display '[LEAD] Grace Hopper (G.H.)', greeting 'Hello, grace hopper!', farewell 'Goodbye, grace hopper.'",
        "blank badge does not add brackets",
        "empty or whitespace-only name throws Error('name is required')",
        "existing greet, farewell and initials behavior remains intact",
      ],
      priority: priorities.d[i]!,
      value: Number((priorities.d[i]! / 50).toFixed(2)),
      dependencies: [ids.c],
    });
  }
  return { artifacts, tasks };
}

const SHARED_INSTRUCTIONS =
  "You are an autonomous coding agent working in a shared repository. Complete only the task below. " +
  "Other agents may work in the same repository; never modify or revert files outside the allowed list. " +
  "Read the allowed source file before editing, use helpers from src/common.js where appropriate, " +
  "and verify behavior yourself before finishing. Reply with a one-line summary.";

export function renderBaselinePrompt(task: PilotTask): string {
  const files = [...new Set(task.needs.map((n) => n.ref))].join(", ");
  return [
    SHARED_INSTRUCTIONS,
    "",
    `Task: ${task.title}`,
    `Goal: ${task.goal}`,
    "Acceptance criteria:",
    ...task.acceptanceCriteria.map((c) => `- ${c}`),
    "Constraints:",
    ...task.constraints.map((c) => `- ${c}`),
    `Relevant files for this task: ${files}`,
    "",
    "Implement the task now in the current repository.",
  ].join("\n");
}

export interface BrokerPromptContext {
  taskId: string;
  task: {
    title: string;
    goal: string;
    acceptance_criteria: string[];
    constraints: string[];
    write_scope: string[];
  };
  delta: {
    already_available: Array<{ ref: string; version: string }>;
    must_read: Array<{ ref: string; version: string; tokens?: number }>;
    must_refresh: Array<{ ref: string; from_version: string; to_version: string }>;
    should_read?: Array<{ ref: string; version: string }>;
    optional?: Array<{ ref: string; version: string }>;
  };
}

export function renderBrokerPilotPrompt(response: BrokerPromptContext): string {
  const { taskId, task, delta } = response;
  const lines = [
    SHARED_INSTRUCTIONS,
    "",
    `Task: ${task.title}`,
    `Goal: ${task.goal}`,
    "Acceptance criteria:",
    ...task.acceptance_criteria.map((c) => `- ${c}`),
    "Constraints:",
    ...task.constraints.map((c) => `- ${c}`),
    "Repository context from Context Broker:",
  ];
  if (delta.already_available.length) {
    lines.push(`- Already in your context (do not reread): ${delta.already_available.map((a) => `${a.ref}@${a.version}`).join(", ")}`);
  }
  if (delta.must_read.length) {
    lines.push(`- Must read: ${delta.must_read.map((a) => `${a.ref}@${a.version}`).join(", ")}`);
  }
  if (delta.must_refresh.length) {
    lines.push(
      `- Must refresh (changed since you read it): ${delta.must_refresh
        .map((a) => `${a.ref} (${a.from_version} -> ${a.to_version})`)
        .join(", ")}`
    );
  }
  if (!delta.already_available.length && !delta.must_read.length && !delta.must_refresh.length) {
    lines.push("- No additional repository context required.");
  }
  lines.push("", `Implement task ${taskId} now in the current repository.`);
  return lines.join("\n");
}
