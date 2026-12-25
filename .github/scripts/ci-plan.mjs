#!/usr/bin/env node
import fs from "node:fs";
import { spawnSync } from "node:child_process";
import { pathToFileURL } from "node:url";
import { selectNativeMatrix } from "./helper-matrix.mjs";

// The Go tests are split into this many shards, each on its own runner. The race run costs about 3.5 times the plain
// run, so it gets more shards; see .github/go-test-weights.json and .github/scripts/go-shards.mjs.
export const PLAIN_UNIT_SHARDS = 3;
export const RACE_UNIT_SHARDS = 5;

// Script and workflow files whose change must build every native target: they drive the native jobs or the
// artifacts those jobs produce. Templates and the Go test weights do not.
const FULL_NATIVE_FILES = /^(build\/|\.github\/(workflows\/(ci|release)\.yml$|actions\/|native-matrix\.json$|scripts\/(build-native|helper-matrix|helper-metadata|verify-reused-binary|stage-server-evidence)\.mjs$|scripts\/(windows-real-tests\.ps1|macos-signing-check\.sh)$)|scripts\/(build|test-production)\.mjs$|scripts\/lib\/(build-|macos-signing)|scripts\/pack-)|(^|\/)(go\.mod|go\.sum)$/;
// Go files compiled only for some operating systems build those systems' native targets (both architectures).
// Fallback files for other systems (_other, _unsupported, _default, _stub) build every target.
const OS_FILES = [
  [/_windows(_test)?\.go$/, ["windows"]],
  [/_(darwin|apple)(_test)?\.go$/, ["darwin"]],
  [/_linux(_test)?\.go$/, ["linux"]],
  [/_(unix|nonwindows)(_test)?\.go$/, ["linux", "darwin"]],
];
const FALLBACK_OS_FILE = /_(other|unsupported|default|stub)(_test)?\.go$/;
// Node and shell tooling: script tests run in the quality job and native builds use the build scripts, so these
// changes skip the Go, database and frontend test suites. Scripts that feed other suites say so here.
const SCRIPT_FILE = /^(scripts|\.github\/scripts)\/.*\.(mjs|sh)$/;
const FRONTEND_SCRIPT = /^scripts\/(i18n\.mjs|lib\/(vite-watch-ignores|vite-pdfjs-assets|vite-older-engines|store-subscription-rule)\.mjs)$/;
const MOBILE_SCRIPT = /^scripts\/(mobile-source\.mjs|lib\/(mobile|mobile-helpers|semver)\.mjs)$|^\.github\/scripts\/ios-simulator-check\.mjs$/;
// The Android shell (Java, manifest, resources) is not Go, so changes to it assemble the debug app on PRs.
const ANDROID_APP_FILES = /^build\/android\/|^\.github\/workflows\/ci\.yml$/;
// The iOS compile runs on a macOS runner, so PRs run it only for changes that can break iOS specifically.
const IOS_FILES = /_(ios|darwin|apple)(_test)?\.go$|^build\/ios\/|(^|\/)(go\.mod|go\.sum)$/;


// The rules below are for pull requests of maintainers, who run "task verify:pr" before the push. Such a pull request
// runs only what the Linux development machine cannot: Windows, macOS, iOS and Android, one architecture each.
const DOC_FILES = [
  /^[^/]+\.md$|(^|\/)(README(?:_[^/]+)?|AGENTS)\.md$/,
  /^(docs\/|website\/|LICENSE$|\.gitignore$|\.github\/workflows\/pages\.yml$)/,
];
const FRONTEND_FILES = /^(src\/|package\.json$|pnpm-lock\.yaml$|tsconfig|vite\.|vitest\.|eslint\.)/;
// Only a run can check these, and they decide what a run checks, so a change to them gets the complete pull request set.
const CI_SETUP_FILES = /^\.github\/(workflows\/ci\.yml$|actions\/|native-matrix\.json$|scripts\/(ci-plan|go-shards|build-native|helper-matrix|helper-metadata)\.mjs$)/;
// The installer tests put stubs on PATH, which some development shells do not allow, so they stay on pull requests.
const INSTALLER_FILES = /^(deploy\/systemd\/|scripts\/installer\/|scripts\/pack-[^/]+\.sh$|public\/install-device\.)/;
const ALL_SYSTEMS = ["windows", "darwin", "android", "ios"];
// Rules for the other files, first match wins; a file without a rule can affect every system.
const SYSTEM_RULES = [
  [FRONTEND_FILES, []],
  [/^(index\.html$|public\/THIRD_PARTY_NOTICES\.txt$|deploy\/dev\/|testdata\/)|\/testdata\//, []],
  [/^build\/ios\/|_ios(_test)?\.(go|h|m)$/, ["ios"]],
  [/^build\/android\/|_android(_test)?\.go$/, ["android"]],
  [/^\.github\/scripts\/windows-real-tests\.ps1$/, ["windows"]],
  [/macos-signing/, ["darwin"]],
  [MOBILE_SCRIPT, ["android", "ios"]],
  [/_mobile(_test)?\.go$/, ["android", "ios"]],
  [/^Taskfile\.yml$/, ["android", "ios"]],
  [/^scripts\/(build\.mjs|test-production\.mjs|lib\/(build-[^/]*|spawn-spec|retry-busy|release-signing)\.mjs)$/, ["windows", "darwin"]],
  [SCRIPT_FILE, []],
  [/^\.github\//, []],
  [/_(unix|nonwindows|apple|other|unsupported|default|stub)(_test)?\.go$/, ALL_SYSTEMS],
];
// GOOS and GOARCH in a file name are build constraints for Go. GOOS=android also compiles _linux files, GOOS=ios _darwin.
const GO_SYSTEMS = { windows: ["windows"], darwin: ["darwin", "ios"], linux: ["android"] };
const GO_CONSTRAINT = /(?:_(windows|darwin|linux))?(?:_(amd64|arm64|arm|riscv64|loong64))?(?:_test)?\.(?:go|s|syso)$/;

// isTrusted tells whether a maintainer wrote the pull request from a branch of this repository. It reads only what
// GitHub puts into the event; anything missing or unknown means no, which selects the complete pull request set.
export function isTrusted({ headRepo, baseRepo, association, authorType, senderType }) {
  return Boolean(headRepo) && headRepo === baseRepo && ["OWNER", "MEMBER", "COLLABORATOR"].includes(association)
    && authorType === "User" && senderType === "User";
}

function planTrusted(files) {
  const systems = new Set();
  const archs = new Set();
  // Systems whose helper and agent are built as well, because the change names the system or the build.
  const everyKind = new Set();
  let linux = false;
  // Build scripts change how a system is built, not the code its tests run.
  let platformTests = false;
  let installer = false;
  let androidApp = false;
  for (const file of files) {
    if (DOC_FILES.some((pattern) => pattern.test(file))) continue;
    if (/^build\/android\//.test(file)) androidApp = true;
    if (INSTALLER_FILES.test(file)) {
      installer = true;
      continue;
    }
    const rule = SYSTEM_RULES.find(([pattern]) => pattern.test(file));
    if (!SCRIPT_FILE.test(file)) platformTests ||= !rule || rule[1].length > 0;
    if (rule) {
      for (const system of rule[1]) systems.add(system);
      if (rule[1].length < ALL_SYSTEMS.length) for (const system of rule[1]) everyKind.add(system);
      continue;
    }
    const [, goos, goarch] = GO_CONSTRAINT.exec(file) ?? [];
    const affected = GO_SYSTEMS[goos] ?? (/\.go$/.test(file) ? ["windows", "darwin", "android"] : ALL_SYSTEMS);
    for (const system of affected) systems.add(system);
    if (goos) everyKind.add(goos);
    if (goarch) for (const system of goos ? [goos] : ["windows", "darwin", "linux"]) archs.add(`${system}/${goarch === "arm" ? "armv7" : goarch}`);
    // A dependency can bring assembly for the architecture of the servers, which the development machine may not have.
    if (/(^|\/)go\.(mod|sum)$/.test(file)) linux = true;
  }
  const smokeArch = new Map(selectNativeMatrix({ isPR: true }).map((entry) => [entry.os, entry.arch]));
  const targets = selectNativeMatrix({ isPR: false }).filter((entry) => archs.has(`${entry.os}/${entry.arch}`)
    || (entry.arch === smokeArch.get(entry.os) && (entry.os === "linux" ? linux
      : systems.has(entry.os) && (entry.kind === "desktop" || everyKind.has(entry.os)))));
  const mobile = ["android", "ios"].filter((system) => systems.has(system));
  return {
    scope: {
      quality: false,
      unit: installer,
      race: false,
      platformTests,
      database: false,
      frontend: targets.length > 0 || mobile.length > 0,
      frontendRepro: false,
      frontendTests: false,
      native: targets.length > 0,
      mobile: mobile.length > 0,
      androidApp,
      packages: false,
      iosDist: false,
      repro: false,
    },
    targets,
    mobile,
    unit: [{ shard: 0, number: 1, count: 1, packages: "./scripts/installer" }],
  };
}

// planComplete is the whole suite: once a night ("complete"), and for a release tag, where the packages themselves
// replace the mobile compile checks and a green nightly run of the same commit (raced) the race detector. "task verify:pr" leaves the rest of every suite to it.
function planComplete({ release, iosSigning, raced }) {
  return {
    scope: {
      quality: true,
      unit: true,
      race: !(release && raced),
      platformTests: true,
      database: true,
      frontend: true,
      frontendRepro: true,
      frontendTests: true,
      native: true,
      mobile: !release,
      androidApp: !release,
      packages: release,
      iosDist: release && iosSigning,
      repro: true,
    },
    targets: selectNativeMatrix({ isPR: false }),
    mobile: ["android", "ios"],
  };
}

function planPullRequest({ files, full }) {
  let go = full;
  let frontend = full;
  let tooling = full;
  let mobile = full;
  let ios = full;
  let androidApp = full;
  let fullNative = full;
  const nativeOS = new Set();
  for (const file of files) {
    if (DOC_FILES.some((pattern) => pattern.test(file))) continue;
    if (FRONTEND_FILES.test(file)) {
      frontend = true;
      if (file.startsWith("src/ipc/")) tooling = true;
    } else if (/\.go$|(^|\/)(go\.mod|go\.sum)$/.test(file)) {
      go = mobile = true;
    } else if (SCRIPT_FILE.test(file)) {
      tooling = true;
      if (FRONTEND_SCRIPT.test(file)) frontend = true;
      if (MOBILE_SCRIPT.test(file)) mobile = ios = true;
    } else {
      // Unknown configuration and tooling changes get the complete PR gates.
      go = frontend = tooling = mobile = ios = true;
    }
    if (IOS_FILES.test(file)) ios = true;
    if (ANDROID_APP_FILES.test(file)) androidApp = true;
    if (FULL_NATIVE_FILES.test(file) || FALLBACK_OS_FILE.test(file)) fullNative = true;
    for (const [pattern, systems] of OS_FILES) if (pattern.test(file)) for (const os of systems) nativeOS.add(os);
  }
  const native = go || frontend || tooling;
  return {
    scope: {
      quality: go || tooling,
      unit: go,
      // The race detector multiplies test time, so ordinary PRs skip it; full-ci opts in.
      race: go && full,
      platformTests: go,
      database: go,
      frontend: native,
      frontendRepro: true,
      frontendTests: frontend,
      native,
      mobile,
      androidApp,
      packages: false,
      iosDist: false,
      repro: full,
    },
    targets: native ? selectNativeMatrix({ isPR: true, fullPR: fullNative, systems: nativeOS })
      .filter((entry) => go || tooling || entry.kind === "desktop") : [],
    mobile: ios ? ["android", "ios"] : ["android"],
  };
}

// Files under src that Go tests read: the IPC manifest, the backend catalogs and shared fixtures.
const GO_TEST_INPUTS = /^src\/(ipc\/|i18n\/locales\/[^/]+\/server\.json$|test\/fixtures\/)/;
// actionlint and the script tests check these, and "task verify:pr" always runs both; they reach no other suite.
const LINTED_FILES = /^\.github\/(workflows\/|actionlint\.yaml$|go-test-weights\.json$|[^/]+\.md$)/;

// planLocal selects the suites of "task verify:pr" with the rules of a pull request that CI checks completely, so a
// file without a rule selects every suite here as well.
export function planLocal(files) {
  const { scope } = planPullRequest({ files: files.filter((file) => !LINTED_FILES.test(file)), full: false });
  return {
    any: files.some((file) => !DOC_FILES.some((pattern) => pattern.test(file))),
    go: scope.unit || files.some((file) => GO_TEST_INPUTS.test(file)),
    frontend: scope.frontendTests,
    builds: scope.quality,
    embed: scope.native,
  };
}

// The scope that decides whether each job of ci.yml runs. ci-ok requires success from every job whose scope is on.
const JOB_SCOPES = {
  frontend: "frontend",
  "frontend-lint": "frontendTests",
  "frontend-test": "frontendTests",
  "frontend-coverage": "frontendTests",
  quality: "quality",
  unit: "unit",
  database: "database",
  native: "native",
  "mobile-compile": "mobile",
  "android-app": "androidApp",
  mobile: "packages",
  "ios-dist": "iosDist",
};

// planCI selects the checks of one run. mode is "pull_request", "release" (a tag) or "complete" (nightly, by hand).
export function planCI({ mode = "pull_request", files = [], labels = [], trusted = false, iosSigning = false, raced = false }) {
  if (!["pull_request", "release", "complete"].includes(mode)) throw new Error(`unknown CI mode ${mode}`);
  const full = labels.includes("full-ci");
  const plan = mode !== "pull_request" ? planComplete({ release: mode === "release", iosSigning, raced })
    : trusted && !full && !files.some((file) => CI_SETUP_FILES.test(file)) ? planTrusted(files) : planPullRequest({ files, full });
  const { scope } = plan;
  const groups = new Map();
  for (const target of plan.targets) {
    const key = `${target.os}/${target.arch}`;
    if (!groups.has(key)) groups.set(key, { runner: target.runner, os: target.os, arch: target.arch, kinds: [], representative: false });
    const group = groups.get(key);
    group.kinds.push(target.kind);
    group.representative ||= target.representative === true;
  }
  const shardCount = scope.race ? RACE_UNIT_SHARDS : PLAIN_UNIT_SHARDS;
  // number is the 1-based shard shown in the job name: workflow expressions cannot do arithmetic.
  const unitMatrix = { include: plan.unit ?? Array.from({ length: shardCount }, (_, shard) => ({ shard, number: shard + 1, count: shardCount })) };
  const mobileMatrix = { include: plan.mobile.map((platform) => ({ platform, runner: platform === "ios" ? "xcode-27" : "ubuntu-latest" })) };
  const required = Object.keys(JOB_SCOPES).filter((job) => scope[JOB_SCOPES[job]]);
  return { scope, matrix: { include: [...groups.values()] }, unitMatrix, mobileMatrix, required };
}

// rejectedJobs names the jobs that keep a run from being green: a required job that did not succeed, also when it was
// skipped, and any other job that neither succeeded nor was skipped.
export function rejectedJobs(needs, required) {
  const rejected = ["version", ...required].filter((job) => needs[job]?.result !== "success");
  for (const [job, { result }] of Object.entries(needs)) {
    if (result !== "success" && result !== "skipped" && !rejected.includes(job)) rejected.push(job);
  }
  return rejected.map((job) => `${job}=${needs[job]?.result ?? "missing"}`);
}

function verify() {
  const needs = JSON.parse(process.env.NEEDS);
  for (const [job, { result }] of Object.entries(needs)) console.log(`${job}: ${result}`);
  // Without a plan nothing is known to have run, so version alone already fails the check.
  const rejected = rejectedJobs(needs, JSON.parse(process.env.REQUIRED || "[]"));
  if (rejected.length === 0) return;
  console.error(`CI jobs failed, were cancelled or did not run: ${rejected.join(", ")}`);
  process.exitCode = 1;
}

function main() {
  if (process.argv[2] === "--verify") return verify();
  const { env } = process;
  const mode = env.CI_MODE;
  let files = [];
  if (mode === "pull_request") {
    if (!env.BASE_SHA) throw new Error("BASE_SHA is required for PR change detection");
    // Without --no-renames a renamed file is listed only under its new name.
    const diff = spawnSync("git", ["diff", "--name-only", "--no-renames", "-z", `${env.BASE_SHA}...HEAD`], { encoding: "utf8" });
    if (diff.status !== 0) throw new Error(diff.stderr || "git diff failed");
    files = diff.stdout.split("\0").filter(Boolean);
  }
  const trusted = isTrusted({
    headRepo: env.HEAD_REPO, baseRepo: env.BASE_REPO, association: env.AUTHOR_ASSOCIATION, authorType: env.AUTHOR_TYPE, senderType: env.SENDER_TYPE,
  });
  const plan = planCI({ mode, files, labels: JSON.parse(env.PR_LABELS || "null") ?? [], trusted, iosSigning: env.IOS_SIGNING === "true", raced: env.RACED === "true" });
  for (const [key, value] of Object.entries(plan)) fs.appendFileSync(env.GITHUB_OUTPUT, `${key}=${JSON.stringify(value)}\n`);
  const local = plan.scope.quality || mode !== "pull_request" ? "" : "\nChecks marked skip that this change can affect are run before the push with `task verify:pr`, and every night on master.\n";
  const summary = `## CI scope (${mode}${mode === "pull_request" ? `, maintainer branch: ${trusted ? "yes" : "no"}` : ""})\n\n${Object.entries(plan.scope).map(([key, value]) => `- ${key}: ${value ? "run" : "skip"}`).join("\n")}\n\nNative runner jobs: ${plan.matrix.include.length}\n${local}`;
  if (env.GITHUB_STEP_SUMMARY) fs.appendFileSync(env.GITHUB_STEP_SUMMARY, summary);
  process.stdout.write(summary);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
