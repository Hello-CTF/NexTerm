#!/usr/bin/env node
// "task verify:pr": the checks that CI leaves out of a maintainer's pull request, reduced to what the change can affect,
// cheapest first and one at a time. It stops at the first failure and ends with a summary for the pull request, which
// names what is left to the nightly run (nightly.yml runs everything). A selected suite that this machine cannot run
// makes the result INCOMPLETE and the exit code 2. The Taskfile sets the Go environment, so start it with task:
//
//   task verify:pr [-- --all | --list]
import { createHash } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { spawn, spawnSync } from "node:child_process";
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

// Changes that the three servers can answer differently: tables, migrations, dialect code, the servers of the tests.
const DIALECT_FILES = /^(internal\/(store\/model|dbtest)|scripts\/test-database)\/|^deploy\/dev\/compose\.yml$|^\.github\/scripts\/dev-database\.mjs$/;
const DIALECT_CODE = /\b(Dialector|AutoMigrate|Migrator\(\))/;
const DATABASE_CODE = /"(gorm\.io\/|[^"]*\/internal\/(store|dbtest)\b)/;
// Their race runs take 10 minutes and more on a development machine.
const RACE_AT_NIGHT = new Set(["internal/sync", "internal/server", "internal/app/production"]);
// The other changed packages are raced lightest first until their weights (seconds in CI) reach this.
const RACE_BUDGET = 300;

// selectGo picks the Go packages of each run.
//   packages      [{ dir, imports }] of the module, imports of its tests included
//   fixtures      the packages with database contracts
//   driverChanged a database driver or GORM changed in go.mod
//   read          returns the text of a changed file, null when it is deleted
//   readers       returns the packages whose tests read a file outside of the Go packages
export function selectGo({ files, all = false, packages, fixtures, weights, driverChanged = false, read, readers }) {
  const dirs = packages.map(({ dir }) => dir);
  if (all) {
    const race = dirs.filter((dir) => !runsWithoutRace(dir));
    return { plain: dirs.filter(runsWithoutRace), race, notRaced: [], contracts: [...fixtures], servers: "all" };
  }
  const known = new Set(dirs);
  const changed = new Set();
  const contracts = new Set();
  let everyPackage = false;
  let dialect = driverChanged;
  for (const file of files) {
    if (DIALECT_FILES.test(file)) dialect = true;
    if (!planLocal([file]).go) continue;
    let dir = path.posix.dirname(file);
    while (dir !== "." && !known.has(dir)) dir = path.posix.dirname(dir);
    if (dir === ".") {
      const found = /\.go$|^go\.(mod|sum)$/.test(file) ? [] : readers(file).filter((reader) => known.has(reader));
      for (const reader of found) changed.add(reader);
      everyPackage ||= found.length === 0;
      continue;
    }
    changed.add(dir);
    if (!file.endsWith(".go")) continue;
    const text = read(file);
    if (text !== null && !file.endsWith("_test.go") && DIALECT_CODE.test(text)) dialect = true;
    if (fixtures.includes(dir) && (dir === "internal/store" || text === null || DATABASE_CODE.test(text))) contracts.add(dir);
  }
  if (dialect) contracts.add("internal/store");
  const importers = packages.filter(({ dir, imports }) => !changed.has(dir) && imports.some((name) => changed.has(name))).map(({ dir }) => dir);
  const race = [];
  let budget = RACE_BUDGET;
  const candidates = [...changed].filter((dir) => !runsWithoutRace(dir)).sort((a, b) => weightOf(a, weights, true) - weightOf(b, weights, true) || a.localeCompare(b));
  for (const dir of candidates) {
    if (RACE_AT_NIGHT.has(dir) || weightOf(dir, weights, true) > budget) continue;
    budget -= weightOf(dir, weights, true);
    race.push(dir);
  }
  const selected = everyPackage ? dirs : [...changed, ...importers].sort();
  return {
    plain: selected.filter((dir) => !race.includes(dir)),
    race: race.sort(),
    notRaced: candidates.filter((dir) => !race.includes(dir)),
    contracts: [...contracts].sort(),
    servers: contracts.size === 0 ? "none" : dialect ? "all" : "postgres",
  };
}

// A change to the test setup, the i18n runtime or a shared test helper can affect every frontend test.
const FRONTEND_SETUP = /^src\/(i18n\/[^/]+\.ts$|test\/(helpers|coverage)\/|test\/(?![^/]*\.test\.)[^/]+\.tsx?$)/;

// selectFrontend returns the arguments for "vitest related", or "all". testsNaming returns the tests that name a path.
export function selectFrontend({ files, testsNaming, exists = () => true }) {
  const related = new Set();
  for (const file of files) {
    if (/^(internal|cmd)\//.test(file)) for (const test of testsNaming(file)) related.add(test);
    else if (file.startsWith("src/i18n/locales/")) for (const test of testsNaming("src/i18n/locales")) related.add(test);
    else if (!planLocal([file]).frontend || file === "eslint.config.js") continue;
    else if (!file.startsWith("src/") || FRONTEND_SETUP.test(file)) return "all";
    else if (/\.(tsx?|css)$/.test(file) && exists(file)) related.add(file);
    // Vitest does not see who reads a data file or imported a deleted one.
    else for (const test of testsNaming(file.replace(/\.tsx?$/, ""))) related.add(test);
  }
  return [...related].filter(exists).sort();
}

// The production server and two of them that sync.
const SERVER_FILES = /^(internal\/(sync|server|account)|cmd\/nexterm-server|scripts\/(e2e-harness|syncv2-helper))\/|^go\.(mod|sum)$/;
const BUILD_FILES = /^(scripts\/(build\.mjs|test-production\.mjs|lib\/build-[^/]+\.mjs)|build\/config\.yml|go\.(mod|sum))$/;

function output(command, ...args) {
  const result = spawnSync(command, args, { cwd: ROOT, encoding: "utf8", maxBuffer: 1 << 30, env: testEnvironment(process.env) });
  if (result.error || result.status !== 0) throw new Error(`${command} ${args.join(" ")}: ${result.error?.message ?? result.stderr.trim()}`);
  return result.stdout;
}

// changedFiles lists what differs from the merge base with origin/master, uncommitted and untracked files included.
function changedFiles() {
  // The shared remote ref can be old; without a network the comparison uses what is there.
  const fetched = spawnSync("git", ["fetch", "--quiet", "origin", "master"], { cwd: ROOT, timeout: 30_000, env: { ...process.env, GIT_TERMINAL_PROMPT: "0" } }).status === 0;
  const base = output("git", "merge-base", "HEAD", "origin/master").trim();
  // Without --no-renames a renamed file is listed only under its new name.
  const listed = output("git", "diff", "--name-only", "--no-renames", "-z", base) + output("git", "ls-files", "--others", "--exclude-standard", "-z");
  const behind = Number(output("git", "rev-list", "--count", "HEAD..origin/master"));
  const notes = [];
  if (!fetched) notes.push(`git fetch failed: compared with origin/master of ${output("git", "log", "-1", "--format=%cs", "origin/master").trim()}`);
  if (behind > 0) notes.push(`${behind} commits behind origin/master: these results do not cover the merge with them`);
  return { base, notes, files: [...new Set(listed.split("\0").filter(Boolean))] };
}

function goPackages() {
  const listed = output("go", "list", "-f", '{{.ImportPath}}{{range .Imports}} {{.}}{{end}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}', "./...").trim().split("\n");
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

// pathPatterns returns regular expressions that find a path in the source of a test: its last two
// parts as one path or as arguments of filepath.Join, then the same for each folder above, because a test may name only
// the folder of its data. A glob can stand for the upper part.
export function pathPatterns(file) {
  const parts = file.split("/").map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  const patterns = [];
  for (let end = parts.length; end >= 2; end -= 1) patterns.push(`(^|[^A-Za-z0-9_.-])(${parts[end - 2]}|\\*)(/|", *")${parts[end - 1]}($|[^A-Za-z0-9_-])`);
  return patterns;
}

// The tracked files among the pathspecs that match the pattern.
function filesMatching(pattern, ...where) {
  return spawnSync("git", ["grep", "-lE", "-e", pattern, "--", ...where], { cwd: ROOT, encoding: "utf8" }).stdout.split("\n").filter(Boolean);
}

// goReaders returns the packages whose tests name the file or a folder above it. All of them count: the name alone can
// belong to a temporary file of another test.
export function goReaders(file) {
  return [...new Set(pathPatterns(file).flatMap((pattern) => filesMatching(pattern, "*_test.go")).map((name) => path.posix.dirname(name)))];
}

const readText = (file) => (fs.existsSync(path.join(ROOT, file)) ? fs.readFileSync(path.join(ROOT, file), "utf8") : null);

function plan({ all }) {
  const { base, files, notes: baseNotes } = changedFiles();
  const any = all || planLocal(files).any;
  const present = files.filter((file) => fs.existsSync(path.join(ROOT, file)));
  const packages = goPackages();
  const go = selectGo({
    files,
    all,
    packages,
    fixtures: output("go", "run", "./scripts/test-database", "--list").trim().split("\n").map((name) => name.replace("./", "")),
    weights: JSON.parse(fs.readFileSync(path.join(ROOT, ".github/go-test-weights.json"), "utf8")),
    driverChanged: files.includes("go.mod") && /^[+-]\s.*(gorm\.io\/|go-sql-driver|jackc\/pgx)/m.test(output("git", "diff", base, "--", "go.mod")),
    read: readText,
    readers: goReaders,
  });
  const related = all ? "all" : selectFrontend({
    files,
    testsNaming: (file) => filesMatching(pathPatterns(file)[0], "src/test/*.test.ts", "src/test/*.test.tsx"),
    exists: (file) => present.includes(file) || !files.includes(file),
  });
  const server = all || files.some((file) => SERVER_FILES.test(file));
  const builds = all || files.some((file) => BUILD_FILES.test(file));
  const frontendBuild = all || builds || planLocal(files).frontend;
  const servers = Object.keys(DATABASES).filter((backend) => go.servers === "all" || go.servers === backend);

  const node = (...args) => [process.execPath, ...args];
  const names = (list) => list.map((dir) => dir.replace("internal/", "")).join(", ");
  const paths = (list) => list.map((dir) => `./${dir}`);
  // Go links several test programs at the same time, about 1 GB each.
  const small = os.totalmem() < 16 * 2 ** 30;
  const frontend = ciNode();
  const plain = go.plain.filter((dir) => dir !== "scripts/installer" || !installerProblem());
  const left = go.plain.length + go.race.length > 0 ? notCovered() : [];
  if (go.plain.length > plain.length) left.push({ name: "scripts/installer", why: installerProblem() });
  const lintable = present.filter((file) => /\.(tsx?|m?js)$/.test(file));
  const lintAll = all || files.some((file) => /^(eslint\.config\.js|scripts\/lib\/store-subscription-rule\.mjs|package\.json|pnpm-lock\.yaml|tsconfig.*)$/.test(file));

  const nightly = [];
  if (any && !all) {
    if (go.plain.length + go.race.length < packages.length) nightly.push("Go packages that do not import a changed one");
    nightly.push(go.notRaced.length > 0 ? `the race detector for ${names(go.notRaced)} and all unchanged packages` : "the race detector for unchanged packages");
    if (servers.length < 3) nightly.push(servers.length === 0 ? "the three real databases" : "MySQL and MariaDB");
    if (!server) nightly.push("the sync between two servers");
    if (!builds) nightly.push("the Linux production builds");
    if (related !== "all") nightly.push("the coverage gate and unrelated frontend tests");
  }
  const notes = [`${files.length} changed files against ${base.slice(0, 9)}${all ? ", everything requested" : ""}`, ...baseNotes];
  if (related.length === 0 && planLocal(files).frontend) notes.push("no frontend test names the changed files, 0 ran");
  if (go.race.length > 0 && !all) notes.push(`race detector: ${names(go.race)}`);
  if (servers.length > 0) notes.push(`database contracts: ${names(go.contracts)}; the containers keep running, another checkout may use them`);

  const production = (kind, arch) => node("scripts/build.mjs", kind, "--release", "--os=linux", `--arch=${arch}`);
  // Every step runs alone: two suites at once slow each other into the time limits of the tests.
  const steps = [
    { name: "translations", needed: true, commands: [node("scripts/i18n.mjs", "check", "--strict")] },
    {
      name: `lint (${lintAll ? "everything" : `${lintable.length} files`})`,
      needed: lintAll || lintable.length > 0,
      commands: [node("--max-old-space-size=4096", "node_modules/eslint/bin/eslint.js", "--max-warnings", "0", "--no-warn-ignored", ...(lintAll ? ["."] : lintable))],
    },
    {
      name: "static checks: format, vet, workflows, generated files, bindings, scripts",
      needed: any,
      commands: [["task", "check:ci-quality"], ...(all || planLocal(files).go ? [["task", "vet:cross"]] : [])],
    },
    { name: "frontend type check and build", needed: frontendBuild, commands: [node("scripts/build.mjs", "frontend", ...(all ? ["--repro-check"] : []))] },
    {
      name: "production server and sync between two servers",
      needed: server,
      problem: process.platform === "linux" ? "" : "the built server starts only on Linux",
      commands: [production("server", HOST_ARCH), ["go", "run", "./scripts/e2e-harness", "sync", "--bin", `target/go-build/nexterm-server-linux-${HOST_ARCH}`, "--no-build"]],
    },
    {
      name: `frontend tests with Node ${frontend.wanted} (${related === "all" ? "everything, coverage gate" : `related to ${related.length} files`})`,
      needed: related === "all" || related.length > 0,
      problem: frontend.problem,
      commands: [[frontend.binary, "node_modules/vitest/vitest.mjs", ...(related === "all" ? ["run", "--coverage"] : ["related", "--run", "--passWithNoTests", ...related])]],
    },
    { name: `Go tests (${plain.length} packages)`, needed: plain.length > 0, commands: [["go", "test", "-count=1", `-p=${small ? 3 : 4}`, ...paths(plain)]] },
    {
      name: "Linux production builds: embedding, server, agent, helpers, desktop",
      needed: builds,
      problem: process.platform === "linux" ? "" : "the Linux desktop builds only on Linux",
      commands: [
        ["task", "test:production", "DIST_SOURCE=dist", "DIST_MANIFEST=target/dist-manifest.json"],
        production("server", "amd64"), production("server", "arm64"), production("agent", "amd64"),
        node("scripts/build.mjs", "helpers", "--release"),
        node("scripts/build.mjs", "desktop", "--release", "--repro-check", "--consume-dist=dist", "--dist-manifest=target/dist-manifest.json"),
      ],
    },
    ...Object.keys(DATABASES).map((backend) => ({
      name: `database contracts on ${backend} (${go.contracts.length} packages)`,
      needed: servers.includes(backend),
      problem: servers.includes(backend) ? databaseProblem(backend) : "",
      commands: [["task", `test:database:${backend}`, "--", ...paths(go.contracts)]],
    })),
    {
      name: `Go tests with the race detector (${go.race.length} packages)`,
      needed: go.race.length > 0,
      commands: [
        ["task", "test:race", `RACE_PACKAGES=${paths(go.race).join(" ")}`, `RACE_PACKAGE_PARALLELISM=${small ? 2 : 4}`],
        // These skip themselves under the race detector.
        ...(go.race.includes("internal/terminal") ? [["go", "test", "-count=1", "./internal/terminal", "-run", "^(TestThroughputAcceptanceWorkload|TestHighVolumeFeedMemoryBounded)$"]] : []),
      ],
    },
  ];
  return { steps, notes, left, nightly };
}

// The installer tests run the installers with stubs on PATH. A shell that wraps rm (some coding agents do) breaks them.
function installerProblem() {
  const rm = findCommand("rm");
  return /^(\/usr)?\/bin\/rm$/.test(rm) ? "" : `rm is the wrapper ${rm}; pull requests run it when an installer changes, or run "go test ./scripts/installer" in a plain shell`;
}

// runCommand resolves to the exit code. The command gets a process group of its own, so that a signal to this process ends
// all of it: a surviving test run would go on working and keep the lock.
function runCommand([command, ...args], env = testEnvironment(process.env)) {
  return new Promise((resolve) => {
    const child = spawn(command, args, { cwd: ROOT, env, stdio: ["ignore", "inherit", "inherit"], detached: true });
    let stopped = 0;
    const signalGroup = (signal) => {
      try {
        process.kill(-child.pid, signal);
      } catch {
        // The group is gone.
      }
    };
    const handlers = Object.entries({ SIGINT: 130, SIGTERM: 143, SIGHUP: 129 }).map(([signal, code]) => [signal, () => {
      stopped = code;
      signalGroup("SIGTERM");
      setTimeout(() => signalGroup("SIGKILL"), 10_000).unref();
    }]);
    for (const [signal, handler] of handlers) process.on(signal, handler);
    const finish = (code) => {
      for (const [signal, handler] of handlers) process.off(signal, handler);
      if (!stopped) return resolve(code);
      signalGroup("SIGKILL");
      console.error("verify:pr: stopped");
      process.exit(stopped);
    };
    child.on("error", (error) => {
      console.error(`verify:pr: ${command}: ${error.message}`);
      finish(1);
    });
    child.on("exit", (code) => finish(code ?? 1));
  });
}

// lock keeps two runs of this command in any checkout of the repository from running at once. It starts the command
// again below flock, whose lock ends with the process, and returns the exit code; null means go on in this process.
async function lock() {
  if (process.env.VERIFY_PR_LOCKED || !findCommand("flock")) return null;
  const file = path.join(path.resolve(ROOT, output("git", "rev-parse", "--git-common-dir").trim()), "verify-pr.lock");
  if (spawnSync("flock", ["--nonblock", file, "true"]).status !== 0) console.log("verify:pr: waiting for a run in another checkout");
  return runCommand(["flock", file, process.execPath, ...process.argv.slice(1)], { ...process.env, VERIFY_PR_LOCKED: "1" });
}

// runSteps runs the steps in order until one fails. A step with a problem does not run.
export async function runSteps(steps, run = runCommand, now = Date.now) {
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
      for (const command of step.commands) {
        failed = (await run(command)) !== 0;
        if (failed) break;
      }
      results.push({ name: step.name, status: failed ? "FAILED" : "passed", detail: `${Math.round((now() - start) / 1000)} s` });
    }
  }
  return results;
}

// before and after are the tree at the start and the end: { name, hash }. Checks of a tree that changed prove nothing.
export function summarize(results, { notes = [], left = [], nightly = [], before, after }) {
  const failed = results.some((result) => result.status === "FAILED");
  const changed = before.hash !== after.hash;
  const incomplete = changed || results.some((result) => result.status === "CANNOT RUN HERE");
  const except = left.length > 0 ? ` except ${left.map(({ name }) => name).join(", ")}` : "";
  const lines = [`task verify:pr: ${failed ? "FAILED" : incomplete ? "INCOMPLETE" : "PASSED"}${failed ? "" : except} at ${before.name}`];
  if (changed) lines.push(`- the tree changed during the run (now ${after.name}): run the checks again`);
  for (const { name, status, detail } of results) lines.push(`- ${name}: ${status}${detail ? ` (${detail})` : ""}`);
  for (const { name, why } of left) lines.push(`- left out: ${name} (${why})`);
  if (nightly.length > 0) lines.push(`- left to the nightly run: ${nightly.join("; ")}`);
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

async function main() {
  const missing = missingTools();
  if (missing) {
    console.error(`verify:pr: ${missing}`);
    process.exitCode = 1;
    return;
  }
  const list = process.argv.includes("--list");
  const locked = list ? null : await lock();
  if (locked !== null) {
    process.exitCode = locked;
    return;
  }
  const { steps, notes, left, nightly } = plan({ all: process.argv.includes("--all") });
  if (list) {
    for (const { name, needed, problem } of steps) console.log(`${name}${!needed ? ": not needed for this change" : problem ? `: CANNOT RUN HERE (${problem})` : ""}`);
    for (const { name, why } of left) console.log(`left out: ${name} (${why})`);
    if (nightly.length > 0) console.log(`left to the nightly run: ${nightly.join("; ")}`);
    for (const note of notes) console.log(`note: ${note}`);
    return;
  }
  const before = treeState();
  const results = await runSteps(steps);
  const { text, exitCode } = summarize(results, { notes, left, nightly, before, after: treeState() });
  console.log(`\n${text}`);
  process.exitCode = exitCode;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) await main();
