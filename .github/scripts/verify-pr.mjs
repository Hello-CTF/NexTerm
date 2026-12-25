#!/usr/bin/env node
// "task verify:pr": the suites that CI leaves out of a maintainer's pull request and the change can affect, by the
// rules of ci-plan.mjs, cheapest first and one at a time. It stops at the first failure and ends with a summary for the
// pull request. What this machine cannot run is named: a whole suite that cannot run makes the result INCOMPLETE and
// the exit code 2. The Taskfile sets the Go environment, so start it with task:
//
//   task verify:pr [-- --all | --list]
import { createHash } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath, pathToFileURL } from "node:url";
import { planLocal } from "./ci-plan.mjs";
import { DATABASES, databaseProblem } from "./dev-database.mjs";
import { relative, runsWithoutRace, weightOf } from "./go-shards.mjs";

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

// testEnvironment drops every NEXTERM_ variable of the caller: many point tests at a server, host, model or program, and
// NEXTERM_RELEASE_VERSION changes the builds. The database tasks set their own fixed ones.
export function testEnvironment(env) {
  return Object.fromEntries(Object.entries(env).filter(([name]) => !name.startsWith("NEXTERM_")));
}

// notCovered lists tests that skip on this machine although their suite runs.
export function notCovered(find = findCommand) {
  const left = [];
  if (!find("zsh")) left.push({ name: "zsh tests", why: "zsh is not installed; the nightly run has it" });
  if (!find("fish")) left.push({ name: "fish tests", why: "fish is not installed; CI does not have it either" });
  if (!find("sshd") && !find("sshd", ["/usr/sbin", "/usr/local/sbin"])) left.push({ name: "real sshd tests", why: "sshd is not installed; the nightly run has it" });
  return left;
}

// Database contracts of every package: the storage layer, its test tools and the servers themselves changed.
const DATABASE_FILES = /^(go\.(mod|sum)|Taskfile\.yml)$|^(internal\/(store|dbtest|db\/sqlitedriver)|scripts\/test-database|deploy\/dev)\/|^\.github\/scripts\/dev-database\.mjs$/;
// Packages that import a changed one are raced as well while their weights (seconds in CI) fit into this, lightest first.
const RACE_IMPORTER_BUDGET = 300;

// selectGo picks the Go packages of each run. packages is [{ dir, imports }] of the module, fixtures the packages with
// database contracts. A raced package is not tested again without the race detector.
export function selectGo({ files, all, packages, fixtures, weights }) {
  const dirs = new Set(packages.map(({ dir }) => dir));
  const changed = new Set();
  let everyDatabase = all;
  for (const file of files) {
    if (DATABASE_FILES.test(file)) everyDatabase = true;
    if (!/^(internal|cmd|scripts|build)\//.test(file) || !planLocal([file]).go) continue;
    let dir = path.posix.dirname(file);
    while (dir !== "." && !dirs.has(dir)) dir = path.posix.dirname(dir);
    if (dir !== ".") changed.add(dir);
    // A deleted package, or one this system does not compile.
    else if (file.startsWith("internal/")) everyDatabase = true;
  }
  const importers = (of) => packages.filter(({ dir, imports }) => !of.has(dir) && imports.some((name) => of.has(name))).map(({ dir }) => dir);
  const race = [...changed].filter((dir) => !runsWithoutRace(dir));
  const skippedImporters = [];
  let budget = RACE_IMPORTER_BUDGET;
  const weight = (dir) => weightOf(dir, weights, true);
  for (const dir of importers(new Set(race)).filter((name) => !runsWithoutRace(name)).sort((a, b) => weight(a) - weight(b) || a.localeCompare(b))) {
    budget -= weight(dir);
    if (budget >= 0) race.push(dir);
    else skippedImporters.push(dir);
  }
  const contracts = new Set(fixtures.filter((dir) => changed.has(dir)));
  for (const dir of importers(contracts)) if (fixtures.includes(dir)) contracts.add(dir);
  return {
    plain: planLocal(files).go || all ? [...dirs].filter((dir) => !race.includes(dir)) : [],
    race: race.sort(),
    skippedImporters,
    database: everyDatabase ? [...fixtures] : [...contracts].sort(),
  };
}

function output(command, ...args) {
  const result = spawnSync(command, args, { cwd: ROOT, encoding: "utf8", maxBuffer: 1 << 30, env: testEnvironment(process.env) });
  if (result.error || result.status !== 0) throw new Error(`${command} ${args.join(" ")}: ${result.error?.message ?? result.stderr.trim()}`);
  return result.stdout;
}

// changedFiles lists what differs from the merge base with origin/master, uncommitted and untracked files included.
function changedFiles() {
  const base = output("git", "merge-base", "HEAD", "origin/master").trim();
  // Without --no-renames a renamed file is listed only under its new name.
  const listed = output("git", "diff", "--name-only", "--no-renames", "-z", base) + output("git", "ls-files", "--others", "--exclude-standard", "-z");
  return { base, files: [...new Set(listed.split("\0").filter(Boolean))] };
}

function goPackages() {
  const listed = output("go", "list", "-f", '{{.ImportPath}}{{range .Imports}} {{.}}{{end}}', "./...").trim().split("\n");
  return listed.map((line) => {
    const [dir, ...imports] = line.split(" ").map(relative);
    return { dir, imports };
  });
}

// missingTools says what to do about the commands every run needs, or returns "".
export function missingTools(find = findCommand) {
  const missing = ["task", "go", "git", "pnpm"].filter((name) => !find(name));
  if (missing.length === 0) return "";
  return `${missing.join(", ")} not found on PATH; task doctor lists the versions${missing.includes("task") ? ', and "go install github.com/go-task/task/v3/cmd/task@v3.45.5" puts task into the Go bin folder: export PATH="$PATH:$(go env GOPATH)/bin"' : ""}`;
}

// The Node binary of CI's version: this one, or the one NEXTERM_CI_NODE names.
function ciNode() {
  const wanted = ciNodeVersion(fs.readFileSync(path.join(ROOT, ".github/workflows/ci.yml"), "utf8"));
  if (process.versions.node === wanted) return { wanted, binary: process.execPath, problem: "" };
  const binary = process.env.NEXTERM_CI_NODE ?? "";
  const version = binary ? spawnSync(binary, ["--version"], { encoding: "utf8" }).stdout?.trim() : "";
  const problem = version === `v${wanted}` ? "" : `set NEXTERM_CI_NODE to a Node ${wanted} binary (https://nodejs.org/dist/v${wanted}/)${binary ? `; ${binary} is ${version || "not runnable"}` : ""}`;
  return { wanted, binary, problem };
}

function plan({ all }) {
  const { base, files } = changedFiles();
  const suites = planLocal(files);
  // Some frontend tests read Go files by their path.
  suites.frontend ||= files.some((file) => /^(internal|cmd)\//.test(file) && spawnSync("git", ["grep", "-qF", `"${file}"`, "--", "src/test"], { cwd: ROOT }).status === 0);
  if (all) for (const key of Object.keys(suites)) suites[key] = true;
  const weights = JSON.parse(fs.readFileSync(path.join(ROOT, ".github/go-test-weights.json"), "utf8"));
  const packages = goPackages();
  const fixtures = output("go", "run", "./scripts/test-database", "--list").trim().split("\n").map((name) => name.replace("./", ""));
  const go = selectGo({ files, all, packages, fixtures, weights });
  const notes = [`${files.length} changed files against ${base.slice(0, 9)}${all ? ", every suite requested" : ""}`];
  const left = suites.go ? notCovered() : [];
  const node = (...args) => [process.execPath, ...args];
  const names = (list) => list.map((dir) => dir.replace("internal/", "")).join(", ");
  // Go links several test programs at the same time, about 1 GB each.
  const small = os.totalmem() < 16 * 2 ** 30;
  const plain = go.plain.filter((dir) => dir !== "scripts/installer" || !installerProblem());
  if (go.plain.length > plain.length) left.push({ name: "scripts/installer", why: installerProblem() });
  if (go.race.length > 0) {
    notes.push(`race detector: ${names(go.race)}${go.skippedImporters.length > 0 ? `; ${go.skippedImporters.length} more importers of the changed packages only without it (${names(go.skippedImporters)})` : ""}. The nightly run races every package`);
  }
  if (go.database.length > 0) notes.push(`database contracts: ${names(go.database)}. The containers keep running, another checkout may use them`);
  const frontend = ciNode();
  const dist = "--consume-dist=dist";
  const manifest = "--dist-manifest=target/dist-manifest.json";
  const server = (arch) => node("scripts/build.mjs", "server", "--release", "--os=linux", `--arch=${arch}`);
  // Every step runs alone: two suites at once slow each other into the time limits of the tests.
  const steps = [
    { name: "translations", needed: true, commands: [node("scripts/i18n.mjs", "check", "--strict")] },
    { name: "static checks: format, vet, workflows, generated files, bindings, scripts", needed: suites.any, commands: [["task", "check:ci-quality"], ...(suites.go ? [["task", "vet:cross"]] : [])] },
    { name: "lint", needed: suites.any, commands: [node("--max-old-space-size=4096", "node_modules/eslint/bin/eslint.js", ".", "--max-warnings", "0")] },
    {
      name: "frontend build and its embedding into the desktop",
      needed: suites.embed,
      commands: [
        node("scripts/build.mjs", "frontend", ...(suites.frontend ? ["--repro-check"] : [])),
        ["task", "test:production", "DIST_SOURCE=dist", "DIST_MANIFEST=target/dist-manifest.json"],
      ],
    },
    {
      name: "production server (amd64, arm64), agent, helpers and desktop, sync between two servers",
      needed: suites.builds,
      problem: process.platform === "linux" ? "" : "the built servers start only on Linux",
      commands: [
        server("amd64"), server("arm64"), node("scripts/build.mjs", "agent", "--release", "--os=linux", "--arch=amd64"),
        ["go", "run", "./scripts/e2e-harness", "sync", "--bin", `target/go-build/nexterm-server-linux-${HOST_ARCH}`, "--no-build"],
        node("scripts/build.mjs", "helpers", "--release"),
        node("scripts/build.mjs", "desktop", "--release", "--repro-check", dist, manifest),
      ],
    },
    {
      name: `frontend tests and coverage gate with Node ${frontend.wanted}`,
      needed: suites.frontend,
      problem: frontend.problem,
      commands: [[frontend.binary, "node_modules/vitest/vitest.mjs", "run", "--coverage"]],
    },
    { name: `Go tests (${plain.length} packages)`, needed: plain.length > 0, commands: [["go", "test", "-count=1", `-p=${small ? 3 : 4}`, ...plain.map((dir) => `./${dir}`)]] },
    ...Object.keys(DATABASES).map((backend) => ({
      name: `database contracts on ${backend} (${go.database.length} packages)`,
      needed: go.database.length > 0,
      problem: go.database.length > 0 ? databaseProblem(backend) : "",
      commands: [["task", `test:database:${backend}`, "--", ...go.database.map((dir) => `./${dir}`)]],
    })),
    {
      name: `Go tests with the race detector (${go.race.length} packages)`,
      needed: go.race.length > 0,
      commands: [
        ["task", "test:race", `RACE_PACKAGES=${go.race.map((dir) => `./${dir}`).join(" ")}`, `RACE_PACKAGE_PARALLELISM=${small ? 2 : 4}`],
        // These skip themselves under the race detector.
        ...(go.race.includes("internal/terminal") ? [["go", "test", "-count=1", "./internal/terminal", "-run", "^(TestThroughputAcceptanceWorkload|TestHighVolumeFeedMemoryBounded)$"]] : []),
      ],
    },
  ];
  return { steps, notes, left };
}

// The installer tests run the installers with stubs on PATH. A shell that wraps rm (some coding agents do) breaks them.
function installerProblem() {
  const rm = findCommand("rm");
  return /^(\/usr)?\/bin\/rm$/.test(rm) ? "" : `rm is the wrapper ${rm}; pull requests run it when an installer changes, or run "go test ./scripts/installer" in a plain shell`;
}

function runCommand([command, ...args]) {
  const result = spawnSync(command, args, { cwd: ROOT, env: testEnvironment(process.env), stdio: "inherit" });
  if (result.error) console.error(`verify:pr: ${command}: ${result.error.message}`);
  return result.status === 0;
}

// lock keeps two runs of this command in any checkout of the repository from running at once. It starts the command
// again below flock, whose lock ends with the process, and returns the exit code; null means go on in this process.
function lock() {
  if (process.env.VERIFY_PR_LOCKED || !findCommand("flock")) return null;
  const file = path.join(path.resolve(ROOT, output("git", "rev-parse", "--git-common-dir").trim()), "verify-pr.lock");
  if (spawnSync("flock", ["--nonblock", file, "true"]).status !== 0) console.log("verify:pr: waiting for a run in another checkout");
  const result = spawnSync("flock", [file, process.execPath, ...process.argv.slice(1)], { stdio: "inherit", env: { ...process.env, VERIFY_PR_LOCKED: "1" } });
  return result.status ?? 1;
}

// runSteps runs the steps in order until one fails. A step with a problem does not run.
export function runSteps(steps, run = runCommand, now = Date.now) {
  const results = [];
  let failed = false;
  for (const step of steps) {
    if (step.needed === false) {
      results.push({ name: step.name, status: "not needed for this change" });
    } else if (step.problem) {
      results.push({ name: step.name, status: "CANNOT RUN HERE", detail: step.problem });
    } else if (failed) {
      results.push({ name: step.name, status: "not started" });
    } else {
      console.log(`\nverify:pr: ${step.name}`);
      const start = now();
      failed = !step.commands.every((command) => run(command));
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
  const missing = missingTools();
  if (missing) {
    console.error(`verify:pr: ${missing}`);
    process.exitCode = 1;
    return;
  }
  const list = process.argv.includes("--list");
  const locked = list ? null : lock();
  if (locked !== null) {
    process.exitCode = locked;
    return;
  }
  const { steps, notes, left } = plan({ all: process.argv.includes("--all") });
  if (list) {
    for (const { name, needed, problem } of steps) console.log(`${name}${!needed ? ": not needed for this change" : problem ? `: CANNOT RUN HERE (${problem})` : ""}`);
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
