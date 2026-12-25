#!/usr/bin/env node
// "task verify:pr": everything that CI leaves out of a maintainer's pull request (see ci-plan.mjs), cheapest first. It
// stops at the first failure and ends with a summary for the pull request. What this machine cannot run is named: a
// whole suite that cannot run makes the result INCOMPLETE and the exit code 2.
//
//   node .github/scripts/verify-pr.mjs [--list]
import { createHash } from "node:crypto";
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

// testEnvironment drops the variables that point tests at a server, host, model or program of the caller, such as
// NEXTERM_TEST_DB_DSN: a check must not work on them. The database tasks set their own fixed ones.
export function testEnvironment(env) {
  return Object.fromEntries(Object.entries(env).filter(([name]) => !/^NEXTERM_\w*TEST/.test(name)));
}

// notCovered lists tests that skip on this machine although their suite runs.
export function notCovered(find = findCommand) {
  const left = [];
  if (!find("zsh")) left.push({ name: "zsh tests", why: "zsh is not installed; the nightly run has it" });
  if (!find("fish")) left.push({ name: "fish tests", why: "fish is not installed; CI does not have it either" });
  if (!find("sshd") && !find("sshd", ["/usr/sbin", "/usr/local/sbin"])) left.push({ name: "real sshd tests", why: "sshd is not installed; the nightly run has it" });
  return left;
}

function plan() {
  const steps = [];
  const notes = [];
  const left = notCovered();
  const node = (...args) => [process.execPath, ...args];
  const env = {};
  // The installer tests run the installers with stubs on PATH. A shell that wraps rm (some coding agents do) breaks them.
  const rm = findCommand("rm");
  if (!/^(\/usr)?\/bin\/rm$/.test(rm)) {
    env.SKIP_INSTALLER_TESTS = "true";
    left.push({ name: "scripts/installer", why: `rm is the wrapper ${rm}; pull requests run it when an installer changes, or run "go test ./scripts/installer" in a plain shell` });
  }
  steps.push({ name: "formatting, workflows and translations", commands: [["task", "fmt:check"], ["task", "check:workflows"], node("scripts/i18n.mjs", "check", "--strict")] });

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
  return { steps, notes, left };
}

function runCommand([command, ...args], env) {
  const result = spawnSync(command, args, { cwd: ROOT, env: { ...testEnvironment(process.env), ...env }, stdio: "inherit" });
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

// before and after are the tree at the start and the end: { name, hash }. Checks of a tree that changed prove nothing.
export function summarize(results, { notes = [], left = [], before, after }) {
  const failed = results.some((result) => result.status === "FAILED");
  const changed = before.hash !== after.hash;
  const incomplete = changed || results.some((result) => result.status === "CANNOT RUN HERE");
  const except = left.length > 0 ? ` except ${left.map(({ name }) => name).join(", ")}` : "";
  const lines = [`task verify:pr: ${failed ? "FAILED" : incomplete ? "INCOMPLETE" : "PASSED"}${failed ? "" : except} at ${before.name}`];
  if (changed) lines.push(`- the tree changed during the run (now ${after.name}): run the checks again`);
  for (const { name, status, detail } of results) lines.push(`- ${name}: ${status}${detail ? ` (${detail})` : ""}`);
  for (const { name, why } of left) lines.push(`- left out: ${name} (${why})`);
  for (const note of notes) lines.push(`- note: ${note}`);
  return { text: lines.join("\n"), exitCode: failed ? 1 : incomplete ? 2 : 0 };
}

const git = (...args) => spawnSync("git", args, { cwd: ROOT, encoding: "utf8", maxBuffer: 1 << 30 }).stdout.trim();

// treeState names the commit and hashes it with every uncommitted change, also the content of untracked files.
function treeState() {
  const hash = createHash("sha256");
  const changes = git("diff", "--binary", "HEAD");
  const untracked = git("ls-files", "--others", "--exclude-standard", "-z").split("\0").filter(Boolean);
  hash.update(git("rev-parse", "HEAD")).update(changes);
  for (const file of untracked) {
    const full = path.join(ROOT, file);
    const stat = fs.lstatSync(full, { throwIfNoEntry: false });
    hash.update(`\0${file}\0`);
    if (stat?.isFile()) hash.update(fs.readFileSync(full));
    else if (stat?.isSymbolicLink()) hash.update(fs.readlinkSync(full));
  }
  return { name: `${git("rev-parse", "--short", "HEAD")}${changes || untracked.length > 0 ? " with uncommitted changes" : ""}`, hash: hash.digest("hex") };
}

function main() {
  const { steps, notes, left } = plan();
  if (process.argv.includes("--list")) {
    for (const { name, problem } of steps) console.log(`${name}${problem ? `: CANNOT RUN HERE (${problem})` : ""}`);
    for (const { name, why } of left) console.log(`left out: ${name} (${why})`);
    for (const note of notes) console.log(`note: ${note}`);
    return;
  }
  const before = treeState();
  const results = runSteps(steps);
  const { text, exitCode } = summarize(results, { notes, left, before, after: treeState() });
  console.log(`\n${text}`);
  process.exitCode = exitCode;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
