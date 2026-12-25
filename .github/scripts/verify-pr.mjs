#!/usr/bin/env node
// "task verify:pr": everything that CI leaves out of a maintainer's pull request (see ci-plan.mjs), cheapest first. It
// stops at the first failure and ends with a summary for the pull request. What this machine cannot run is named: a
// whole suite that cannot run makes the result INCOMPLETE and the exit code 2.
//
//   node .github/scripts/verify-pr.mjs [--list]
import fs from "node:fs";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath, pathToFileURL } from "node:url";
import { DATABASES, databaseProblem } from "./dev-database.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const HOST_ARCH = process.arch === "x64" ? "amd64" : process.arch;

export function findCommand(name, dirs = (process.env.PATH ?? "").split(path.delimiter)) {
  return dirs.map((dir) => path.join(dir, name)).find((file) => fs.existsSync(file)) ?? "";
}

// The Node version of CI, from the workflow itself.
export function ciNodeVersion(workflow) {
  const versions = new Set([...workflow.matchAll(/node-version: (\d+\.\d+\.\d+)$/gm)].map((match) => match[1]));
  if (versions.size !== 1) throw new Error(`ci.yml names ${versions.size} Node versions, expected one`);
  return [...versions][0];
}

// notCovered lists tests that skip on this machine although their suite runs.
export function notCovered(find = findCommand) {
  const notes = [];
  if (!find("zsh")) notes.push("not covered: tests that start zsh (not installed; the nightly run has it)");
  if (!find("fish")) notes.push("not covered: tests that start fish (not installed; CI does not have it either)");
  if (!find("sshd") && !find("sshd", ["/usr/sbin", "/usr/local/sbin"])) notes.push("not covered: SSH tests against a real sshd (not installed; the nightly run has it)");
  return notes;
}

function plan() {
  const steps = [];
  const notes = notCovered();
  const node = (...args) => [process.execPath, ...args];
  const env = {};
  // The installer tests run the installers with stubs on PATH. A shell that wraps rm (some coding agents do) breaks them.
  const rm = findCommand("rm");
  if (!/^(\/usr)?\/bin\/rm$/.test(rm)) {
    env.SKIP_INSTALLER_TESTS = "true";
    notes.push(`not covered: scripts/installer (rm is the wrapper ${rm}; pull requests run it when an installer changes, or run "go test ./scripts/installer" in a plain shell)`);
  }
  steps.push({ name: "formatting and translations", commands: [["task", "fmt:check"], node("scripts/i18n.mjs", "check", "--strict")] });

  const wanted = ciNodeVersion(fs.readFileSync(path.join(ROOT, ".github/workflows/ci.yml"), "utf8"));
  if (process.versions.node === wanted) {
    notes.push(`no separate frontend run: this is the Node of CI (${wanted}), task verify covers it`);
  } else {
    const binary = process.env.NEXTERM_CI_NODE ?? "";
    const version = binary ? spawnSync(binary, ["--version"], { encoding: "utf8" }).stdout?.trim() : "";
    steps.push({
      name: `frontend tests with the Node of CI (${wanted}, here ${process.versions.node})`,
      problem: version === `v${wanted}` ? "" : `set NEXTERM_CI_NODE to a Node ${wanted} binary (https://nodejs.org/dist/v${wanted}/)${binary ? `; ${binary} is ${version || "not runnable"}` : ""}`,
      commands: [[binary, "node_modules/vitest/vitest.mjs", "run"]],
    });
  }

  const server = (arch) => node("scripts/build.mjs", "server", "--release", "--os=linux", `--arch=${arch}`);
  steps.push({
    name: "production server (amd64, arm64) and agent, sync between two servers",
    commands: [
      server("amd64"), server("arm64"), node("scripts/build.mjs", "agent", "--release", "--os=linux", "--arch=amd64"),
      ["go", "run", "./scripts/e2e-harness", "sync", "--bin", `target/go-build/nexterm-server-linux-${HOST_ARCH}`, "--no-build"],
    ],
    problem: process.platform === "linux" ? "" : "the built servers start only on Linux",
  });

  for (const backend of Object.keys(DATABASES)) {
    steps.push({ name: `database contracts on ${backend}`, problem: databaseProblem(backend), commands: [["task", `test:database:${backend}`]] });
  }
  notes.push("nothing stops the database containers afterwards: another checkout on this machine may use them");
  steps.push({ name: "task verify", commands: [["task", "verify"]], env });
  return { steps, notes };
}

function runCommand([command, ...args], env) {
  const result = spawnSync(command, args, { cwd: ROOT, env: { ...process.env, ...env }, stdio: "inherit" });
  if (result.error) console.error(`verify:pr: ${command}: ${result.error.message}`);
  return result.status === 0;
}

// runSteps runs the steps in order until one fails. A step with a problem does not run.
export function runSteps(steps, run = runCommand, now = Date.now) {
  const results = [];
  let failed = false;
  for (const step of steps) {
    if (step.problem) {
      results.push({ name: step.name, status: "CANNOT RUN HERE", detail: step.problem });
    } else if (failed) {
      results.push({ name: step.name, status: "not started" });
    } else {
      console.log(`\nverify:pr: ${step.name}`);
      const start = now();
      failed = !step.commands.every((command) => run(command, step.env));
      results.push({ name: step.name, status: failed ? "FAILED" : "passed", detail: `${Math.round((now() - start) / 1000)} s` });
    }
  }
  return results;
}

export function summarize(results, notes, commit) {
  const failed = results.some((result) => result.status === "FAILED");
  const incomplete = results.some((result) => result.status === "CANNOT RUN HERE");
  const lines = [`task verify:pr: ${failed ? "FAILED" : incomplete ? "INCOMPLETE" : "PASSED"} at ${commit}`];
  for (const { name, status, detail } of results) lines.push(`- ${name}: ${status}${detail ? ` (${detail})` : ""}`);
  for (const note of notes) lines.push(`- note: ${note}`);
  return { text: lines.join("\n"), exitCode: failed ? 1 : incomplete ? 2 : 0 };
}

const git = (...args) => spawnSync("git", args, { cwd: ROOT, encoding: "utf8" }).stdout.trim();
// The state of the tree, to notice an edit while the checks run.
const treeState = () => `${git("rev-parse", "--short", "HEAD")}${git("status", "--porcelain") ? " with uncommitted changes" : ""}`;

function main() {
  const { steps, notes } = plan();
  if (process.argv.includes("--list")) {
    for (const { name, problem } of steps) console.log(`${name}${problem ? `: CANNOT RUN HERE (${problem})` : ""}`);
    for (const note of notes) console.log(`note: ${note}`);
    return;
  }
  const before = treeState();
  const results = runSteps(steps);
  const after = treeState();
  const { text, exitCode } = summarize(results, notes, before === after ? before : `${before}, changed during the run to ${after}`);
  console.log(`\n${text}`);
  process.exitCode = exitCode;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
