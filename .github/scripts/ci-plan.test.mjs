import assert from "node:assert/strict";
import test from "node:test";
import { isTrusted, planCI, planLocal, rejectedJobs } from "./ci-plan.mjs";

// Without trusted: the complete pull request set of forks, bots and "full-ci".
const pr = (...files) => planCI({ files }).scope;

test("lockfile and package.json only changes run frontend tests and desktop builds, not the quality job", () => {
  for (const file of ["pnpm-lock.yaml", "package.json"]) {
    const { scope, matrix } = planCI({ files: [file] });
    assert.equal(scope.quality, false, file);
    assert.equal(scope.frontendTests, true, file);
    assert.ok(matrix.include.length > 0, file);
    for (const group of matrix.include) assert.deepEqual(group.kinds, ["desktop"], file);
  }
});

test("frontend source only changes skip the quality job", () => {
  const scope = pr("src/app/foo.tsx");
  assert.equal(scope.quality, false);
  assert.equal(scope.frontendTests, true);
});

test("documentation only changes skip quality and unit tests", () => {
  const scope = pr("README.md");
  assert.equal(scope.quality, false);
  assert.equal(scope.unit, false);
});

test("Go changes run quality and unit tests", () => {
  const scope = pr("internal/server/x.go");
  assert.equal(scope.quality, true);
  assert.equal(scope.unit, true);
});

const targets = (...files) => planCI({ files }).matrix.include.map((group) => `${group.os}/${group.arch}`).sort();
const mobilePlatforms = (...files) => planCI({ files }).mobileMatrix.include.map((entry) => entry.platform);
const SMOKE = ["darwin/amd64", "linux/amd64", "windows/amd64"];

test("an ordinary Go change builds only the smoke targets and compiles Android but not iOS", () => {
  assert.deepEqual(targets("internal/server/x.go"), SMOKE);
  assert.deepEqual(mobilePlatforms("internal/server/x.go"), ["android"]);
  assert.equal(pr("internal/server/x.go").mobile, true);
});

test("operating-system specific Go files add both architectures of those systems only", () => {
  assert.deepEqual(targets("internal/pty/x_windows.go"), [...SMOKE, "windows/arm64"].sort());
  assert.deepEqual(targets("internal/pty/x_darwin_test.go"), [...SMOKE, "darwin/arm64"].sort());
  const linux = targets("internal/pty/x_linux.go");
  assert.ok(linux.includes("linux/arm64") && linux.includes("linux/riscv64"));
  assert.ok(!linux.includes("windows/arm64") && !linux.includes("darwin/arm64"));
  const unix = targets("internal/pty/x_unix.go");
  assert.ok(unix.includes("linux/arm64") && unix.includes("darwin/arm64") && !unix.includes("windows/arm64"));
});

test("fallback platform files, modules and build configuration build every native target", () => {
  const all = targets("go.mod");
  assert.ok(all.length > SMOKE.length);
  for (const file of ["internal/pty/x_other.go", "go.sum", "build/config.yml", ".github/workflows/ci.yml", ".github/native-matrix.json", ".github/actions/go-toolchain/action.yml", "scripts/lib/build-package.mjs", "scripts/pack-linux-server.sh"]) {
    assert.deepEqual(targets(file), all, file);
  }
});

test("templates, test weights and release-only scripts keep the smoke native targets", () => {
  for (const file of [".github/pull_request_template.md", ".github/go-test-weights.json", ".github/scripts/release-notes.mjs"]) {
    assert.deepEqual(targets(file), SMOKE, file);
  }
});

test("script-only changes run the quality job and native smoke builds but not the Go, database or frontend suites", () => {
  for (const file of ["scripts/check-semver.mjs", ".github/scripts/release-notes.mjs", "scripts/lib/retry-busy.test.mjs"]) {
    const scope = pr(file);
    assert.equal(scope.quality, true, file);
    assert.equal(scope.native, true, file);
    assert.equal(scope.unit, false, file);
    assert.equal(scope.database, false, file);
    assert.equal(scope.frontendTests, false, file);
    assert.equal(scope.mobile, false, file);
  }
});

test("scripts that feed other suites keep those suites", () => {
  assert.equal(pr("scripts/i18n.mjs").frontendTests, true);
  assert.equal(pr("scripts/lib/store-subscription-rule.mjs").frontendTests, true);
  assert.equal(pr("scripts/lib/vite-pdfjs-assets.mjs").frontendTests, true);
  assert.equal(pr("scripts/lib/vite-older-engines.mjs").frontendTests, true);
  assert.deepEqual(mobilePlatforms("scripts/mobile-source.mjs"), ["android", "ios"]);
  assert.deepEqual(mobilePlatforms(".github/scripts/ios-simulator-check.mjs"), ["android", "ios"]);
  assert.equal(pr("scripts/lib/mobile.mjs").mobile, true);
  assert.equal(pr("scripts/lib/mobile-helpers.mjs").mobile, true);
  assert.equal(pr("build/android/app/src/main/java/com/wails/app/MainActivity.java").androidApp, true);
  assert.equal(pr("internal/server/x.go").androidApp, false);
  assert.equal(planCI({ mode: "release" }).scope.androidApp, false);
  // Go code under scripts/ still runs the Go suites.
  assert.equal(pr("scripts/test-database/main.go").unit, true);
});

test("iOS compiles for iOS, Darwin and module changes, unknown configuration and full-ci", () => {
  for (const file of ["internal/app/x_ios.go", "internal/app/x_darwin.go", "build/ios/Taskfile.yml", "go.sum", "Taskfile.yml"]) {
    assert.deepEqual(mobilePlatforms(file), ["android", "ios"], file);
  }
  assert.deepEqual(planCI({ files: ["README.md"], labels: ["full-ci"] }).mobileMatrix.include.map((entry) => entry.platform), ["android", "ios"]);
});

const maintainer = { headRepo: "o/r", baseRepo: "o/r", association: "MEMBER", authorType: "User", senderType: "User" };

test("only a person with write access on a branch of this repository is trusted", () => {
  for (const association of ["OWNER", "MEMBER", "COLLABORATOR"]) assert.equal(isTrusted({ ...maintainer, association }), true, association);
  for (const change of [
    { headRepo: "fork/r" }, { headRepo: "" }, { headRepo: undefined, baseRepo: undefined }, { headRepo: "", baseRepo: "" },
    { association: "CONTRIBUTOR" }, { association: "FIRST_TIME_CONTRIBUTOR" }, { association: "NONE" }, { association: "" }, { association: undefined },
    { authorType: "Bot" }, { authorType: undefined }, { senderType: "Bot" }, { senderType: "" },
  ]) assert.equal(isTrusted({ ...maintainer, ...change }), false, JSON.stringify(change));
  assert.equal(isTrusted({}), false);
});

// jobs lists what a maintainer's pull request runs: the required jobs with their matrix legs.
function jobs(...files) {
  const { required, matrix, mobileMatrix, unitMatrix } = planCI({ files, trusted: true });
  return required.filter((job) => job !== "frontend").flatMap((job) => {
    if (job === "native") return matrix.include.map((group) => `${group.os}/${group.arch}`).sort();
    if (job === "mobile-compile") return mobileMatrix.include.map((entry) => entry.platform);
    return job === "unit" ? unitMatrix.include.map((entry) => entry.packages) : [job];
  });
}

test("a maintainer's pull request runs only the systems the change can affect", () => {
  const goSystems = ["darwin/amd64", "windows/amd64", "android"];
  const all = [...goSystems, "ios"];
  for (const [file, expected] of [
    ["internal/server/x.go", goSystems],
    ["internal/ai/privacy/rules.json", all],
    ["go.mod", ["darwin/amd64", "linux/amd64", "windows/amd64", "android", "ios"]],
    ["src/app/foo.tsx", []],
    ["pnpm-lock.yaml", []],
    ["README.md", []],
    ["website/src/x.tsx", []],
    ["internal/pty/x_windows.go", ["windows/amd64"]],
    ["internal/pty/x_windows_test.go", ["windows/amd64"]],
    ["internal/pty/x_windows_arm64.go", ["windows/amd64", "windows/arm64"]],
    ["internal/pty/x_darwin.go", ["darwin/amd64", "ios"]],
    ["internal/pty/x_linux.go", ["android"]],
    ["internal/pty/x_ios.go", ["ios"]],
    ["internal/pty/x_ios.m", ["ios"]],
    ["internal/pty/x_android.go", ["android"]],
    ["internal/pty/x_mobile.go", ["android", "ios"]],
    ["internal/pty/x_other.go", all],
    ["internal/pty/x_unix.go", all],
    ["internal/pty/x_arm64.go", ["darwin/amd64", "darwin/arm64", "linux/arm64", "windows/amd64", "windows/arm64", "android"]],
    ["build/ios/main.m", ["ios"]],
    ["build/android/app/build.gradle", ["android", "android-app"]],
    ["scripts/lib/build-binary.mjs", ["darwin/amd64", "windows/amd64"]],
    ["scripts/mobile-source.mjs", ["android", "ios"]],
    ["scripts/check-semver.mjs", []],
    [".github/scripts/windows-real-tests.ps1", ["windows/amd64"]],
    [".github/scripts/macos-signing-check.sh", ["darwin/amd64"]],
    [".github/workflows/release.yml", []],
    [".github/pull_request_template.md", []],
    ["deploy/systemd/install.sh", ["./scripts/installer"]],
    ["public/install-device.sh", ["./scripts/installer"]],
    ["scripts/installer/device_test.go", ["./scripts/installer"]],
    ["some-new-file", all],
  ]) assert.deepEqual(jobs(file).sort(), [...expected].sort(), file);
});

test("a maintainer's pull request leaves out what task verify:pr runs", () => {
  const { scope, matrix } = planCI({ files: ["internal/server/x.go"], trusted: true });
  for (const key of ["quality", "unit", "race", "database", "frontendTests", "frontendRepro", "repro", "packages"]) assert.equal(scope[key], false, key);
  assert.equal(scope.platformTests, true, "the real Windows tests and the macOS test build stay");
  for (const group of matrix.include) assert.deepEqual(group.kinds, ["desktop"]);
  assert.equal(planCI({ files: ["scripts/build.mjs"], trusted: true }).scope.platformTests, false);
});

test("the macOS signing check gets its helper when the signing changes", () => {
  const { matrix } = planCI({ files: ["scripts/lib/macos-signing.mjs"], trusted: true });
  assert.ok(matrix.include[0].kinds.includes("helper"));
});

test("full-ci and changes to the CI setup give maintainers the complete pull request set", () => {
  assert.deepEqual(planCI({ files: ["README.md"], labels: ["full-ci"], trusted: true }), planCI({ files: ["README.md"], labels: ["full-ci"] }));
  assert.equal(planCI({ files: ["README.md"], labels: ["full-ci"], trusted: true }).scope.race, true);
  for (const file of [".github/workflows/ci.yml", ".github/actions/go-toolchain/action.yml", ".github/scripts/ci-plan.mjs", ".github/native-matrix.json"]) {
    const files = ["src/app/foo.tsx", file];
    assert.deepEqual(planCI({ files, trusted: true }), planCI({ files }), file);
  }
});

test("task verify:pr selects by the rules of the complete pull request set", () => {
  const all = { any: true, go: true, frontend: true, builds: true, embed: true };
  for (const [file, expected] of [
    ["README.md", { any: false, go: false, frontend: false, builds: false, embed: false }],
    [".github/workflows/release.yml", { any: true, go: false, frontend: false, builds: false, embed: false }],
    ["internal/server/x.go", { ...all, frontend: false }],
    ["go.mod", { ...all, frontend: false }],
    ["src/app/foo.tsx", { ...all, go: false, builds: false }],
    ["src/i18n/locales/ja/ui.json", { ...all, go: false, builds: false }],
    ["src/i18n/locales/ja/server.json", { ...all, builds: false }],
    ["scripts/build.mjs", { ...all, go: false, frontend: false }],
    ["internal/sync/testdata/a.json", all],
    ["some-new-file", all],
  ]) assert.deepEqual(planLocal([file]), expected, file);
});

const SUITES = ["frontend", "frontend-lint", "frontend-test", "frontend-coverage", "quality", "unit", "database", "native"];

test("the complete run and a release require every suite and every native target", () => {
  const complete = planCI({ mode: "complete" });
  const release = planCI({ mode: "release", iosSigning: true });
  assert.deepEqual(complete.required, [...SUITES, "mobile-compile", "android-app"]);
  assert.deepEqual(release.required, [...SUITES, "mobile", "ios-dist"]);
  assert.ok(!planCI({ mode: "release" }).required.includes("ios-dist"));
  for (const { scope, matrix } of [complete, release]) {
    assert.equal(scope.race && scope.platformTests && scope.repro && scope.frontendRepro, true);
    assert.equal(matrix.include.length, 9);
    assert.ok(matrix.include.some(({ os, kinds }) => os === "linux" && kinds.includes("server")), "the server job runs the sync between two servers");
  }
  const raced = planCI({ mode: "release", raced: true });
  assert.deepEqual([raced.scope.race, raced.scope.unit], [false, true], "a release after a green nightly run of its commit still runs the Go tests");
  assert.equal(planCI({ mode: "complete", raced: true }).scope.race, true);
  assert.throws(() => planCI({ mode: "" }), /unknown CI mode/);
});

test("a job runs exactly when its matrix has entries", () => {
  for (const files of [["README.md"], ["src/a.ts"], ["a.go"], ["x_ios.go"], ["x_windows.go"], ["go.mod"], ["scripts/a.mjs"], ["deploy/systemd/install.sh"]]) {
    for (const trusted of [true, false]) {
      const { scope, matrix, mobileMatrix } = planCI({ files, trusted });
      assert.equal(scope.native, matrix.include.length > 0, `${files} native`);
      if (scope.mobile) assert.ok(mobileMatrix.include.length > 0, `${files} mobile`);
      assert.ok(scope.frontend || (!scope.native && !scope.mobile), `${files}: the builds need the frontend`);
    }
  }
});

test("ci-ok rejects a required job that failed, was cancelled, skipped or is missing", () => {
  const ok = { version: { result: "success" }, unit: { result: "success" }, database: { result: "skipped" } };
  assert.deepEqual(rejectedJobs(ok, ["unit"]), []);
  assert.deepEqual(rejectedJobs(ok, ["unit", "database"]), ["database=skipped"]);
  assert.deepEqual(rejectedJobs(ok, ["quality"]), ["quality=missing"]);
  for (const result of ["failure", "cancelled"]) {
    assert.deepEqual(rejectedJobs({ ...ok, unit: { result } }, ["unit"]), [`unit=${result}`]);
    assert.deepEqual(rejectedJobs({ ...ok, database: { result } }, ["unit"]), [`database=${result}`]);
  }
  assert.deepEqual(rejectedJobs({ version: { result: "failure" }, unit: { result: "skipped" } }, []), ["version=failure"]);
});
