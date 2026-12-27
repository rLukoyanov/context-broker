import { execFile } from "node:child_process";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { promisify } from "node:util";
import { pathToFileURL } from "node:url";

const execFileAsync = promisify(execFile);
export const MODULE_COUNT = 4;
export type TaskStep = "a" | "b" | "c" | "d";

export function initialRepoFiles(): Record<string, string> {
  const files: Record<string, string> = {};
  files["package.json"] = JSON.stringify({ name: "cb-pilot-hard", private: true, type: "module" }, null, 2) + "\n";
  files["src/common.js"] = `export function normalizeName(name) {
  const normalized = String(name ?? "").trim().toLowerCase();
  if (!normalized) {
    throw new Error("name is required");
  }
  return normalized;
}

export function nameTokens(name) {
  return normalizeName(name).split(/[\\s-]+/).filter(Boolean);
}

export function titleCase(name) {
  return normalizeName(name)
    .split(/\\s+/)
    .filter(Boolean)
    .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
    .join(" ");
}
`;
  for (let i = 0; i < MODULE_COUNT; i += 1) {
    files[`src/m${i}.js`] = `import { normalizeName, nameTokens, titleCase } from "./common.js";

export function greet(name) {
  throw new Error("greet is not implemented");
}

export function farewell(name, formal = false) {
  throw new Error("farewell is not implemented");
}

export function initials(name) {
  throw new Error("initials is not implemented");
}

export function formatProfile(name, options = {}) {
  throw new Error("formatProfile is not implemented");
}
`;
  }
  return files;
}

export async function createRepo(repoDir: string, files: Record<string, string> = initialRepoFiles()): Promise<void> {
  await mkdir(path.join(repoDir, "src"), { recursive: true });
  for (const [rel, content] of Object.entries(files)) {
    const target = path.join(repoDir, rel);
    await mkdir(path.dirname(target), { recursive: true });
    await writeFile(target, content, "utf8");
  }
}

export async function restoreRepoSnapshot(repoDir: string, snapshot: Record<string, string>): Promise<void> {
  for (const [rel, content] of Object.entries(snapshot)) {
    const target = path.join(repoDir, rel);
    await mkdir(path.dirname(target), { recursive: true });
    await writeFile(target, content, "utf8");
  }
}

/** Snapshot all repo files under src/. Used to reject out-of-scope edits. */
export async function snapshotRepo(repoDir: string): Promise<Record<string, string>> {
  const result: Record<string, string> = {};
  const root = path.join(repoDir, "src");
  for (const name of await readdir(root)) {
    const full = path.join(root, name);
    result[`src/${name}`] = await readFile(full, "utf8");
  }
  return result;
}

function baseAssertions(fileUrl: string): string[] {
  return [
    `import assert from "node:assert/strict";`,
    `const mod = await import(${JSON.stringify(fileUrl)});`,
    `assert.equal(typeof mod.greet, "function", "greet export is missing");`,
    `assert.equal(mod.greet(" Alice "), "Hello, alice!");`,
    `assert.equal(mod.greet("BOB"), "Hello, bob!");`,
    `assert.throws(() => mod.greet("   "), /name is required/);`,
  ];
}

/**
 * Hidden verifier, cumulative per module.
 * a: greet; b: + farewell; c: + initials; d: + formatProfile.
 * Runs in a fresh Node process so ESM modules are reloaded after edits.
 */
export async function verifyTask(repoDir: string, moduleIndex: number, step: TaskStep): Promise<{ ok: boolean; detail: string }> {
  const fileUrl = pathToFileURL(path.join(repoDir, "src", `m${moduleIndex}.js`)).href;
  const lines = baseAssertions(fileUrl);
  if (step === "b" || step === "c" || step === "d") {
    lines.push(
      `assert.equal(typeof mod.farewell, "function", "farewell export is missing");`,
      `assert.equal(mod.farewell(" Alice "), "Bye, alice!");`,
      `assert.equal(mod.farewell("Bob", true), "Goodbye, bob.");`,
      `assert.equal(mod.farewell("CAROL"), "Bye, carol!");`,
      `assert.throws(() => mod.farewell("  "), /name is required/);`,
      `assert.throws(() => mod.farewell("  ", true), /name is required/);`,
      `assert.equal(mod.greet("Dave"), "Hello, dave!");`
    );
  }
  if (step === "c" || step === "d") {
    lines.push(
      `assert.equal(typeof mod.initials, "function", "initials export is missing");`,
      `assert.equal(mod.initials("Ada Lovelace"), "A.L.");`,
      `assert.equal(mod.initials("  grace   brewster   hopper "), "G.B.H.");`,
      `assert.equal(mod.initials("Mary-Jane Watson"), "M.J.W.");`,
      `assert.equal(mod.initials("Cher"), "C.");`,
      `assert.throws(() => mod.initials("   "), /name is required/);`,
      `assert.equal(mod.farewell("Ada Lovelace", true), "Goodbye, ada lovelace.");`
    );
  }
  if (step === "d") {
    lines.push(
      `assert.equal(typeof mod.formatProfile, "function", "formatProfile export is missing");`,
      `assert.deepEqual(mod.formatProfile("  ada   lovelace "), {`,
      `  display: "Ada Lovelace (A.L.)",`,
      `  initials: "A.L.",`,
      `  greeting: "Hello, ada lovelace!",`,
      `  farewell: "Bye, ada lovelace!",`,
      `});`,
      `assert.deepEqual(mod.formatProfile("Grace Hopper", { formal: true, badge: " lead " }), {`,
      `  display: "[LEAD] Grace Hopper (G.H.)",`,
      `  initials: "G.H.",`,
      `  greeting: "Hello, grace hopper!",`,
      `  farewell: "Goodbye, grace hopper.",`,
      `});`,
      `assert.deepEqual(mod.formatProfile("Cher", { badge: "   " }), {`,
      `  display: "Cher (C.)",`,
      `  initials: "C.",`,
      `  greeting: "Hello, cher!",`,
      `  farewell: "Bye, cher!",`,
      `});`,
      `assert.throws(() => mod.formatProfile("   "), /name is required/);`,
      `assert.equal(mod.initials("Mary-Jane Watson"), "M.J.W.");`,
      `assert.equal(mod.greet("Ada Lovelace"), "Hello, ada lovelace!");`
    );
  }
  lines.push(`console.log("verified");`);
  try {
    const { stdout } = await execFileAsync(process.execPath, ["--input-type=module", "-e", lines.join("\n")], {
      cwd: repoDir,
      timeout: 20_000,
      maxBuffer: 1024 * 1024,
    });
    return { ok: stdout.includes("verified"), detail: stdout.trim() || "verified" };
  } catch (err) {
    const e = err as { stderr?: string; stdout?: string; message?: string };
    return { ok: false, detail: (e.stderr || e.stdout || e.message || "verification failed").slice(0, 1000) };
  }
}

/**
 * After an attempt, only the allowed write file may differ from the snapshot.
 * Out-of-scope edits are restored to the snapshot and the attempt is failed.
 */
export async function enforceWriteScope(
  repoDir: string,
  before: Record<string, string>,
  allowedFile: string
): Promise<{ ok: boolean; detail: string }> {
  const after = await snapshotRepo(repoDir);
  const changed = [...new Set([...Object.keys(before), ...Object.keys(after)])].filter((rel) => before[rel] !== after[rel]);
  const disallowed = changed.filter((rel) => rel !== allowedFile);
  for (const rel of disallowed) {
    if (before[rel] === undefined) continue;
    await writeFile(path.join(repoDir, rel), before[rel]!, "utf8");
  }
  return {
    ok: disallowed.length === 0,
    detail: disallowed.length ? `out-of-scope edits: ${disallowed.join(", ")}` : "scope ok",
  };
}
