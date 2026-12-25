import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { databaseProblem } from "./dev-database.mjs";
import { ciNodeVersion, missingTools, notCovered, runSteps, selectGo, summarize, testEnvironment } from "./verify-pr.mjs";

const tree = { name: "abc", hash: "1" };
const step = (name, problem = "") => ({ name, problem, commands: [[name]] });

test("the checks stop at the first failure and still name what cannot run", () => {
  const ran = [];
  const results = runSteps([step("a"), step("b"), step("c"), step("d", "no docker")], ([name]) => ran.push(name) && name !== "b", () => 0);
  assert.deepEqual(ran, ["a", "b"]);
  assert.deepEqual(results.map((result) => result.status), ["passed", "FAILED", "not started", "CANNOT RUN HERE"]);
  const { text, exitCode } = summarize(results, { notes: ["zsh"], before: tree, after: tree });
  assert.equal(exitCode, 1);
  assert.match(text, /FAILED at abc/);
  assert.match(text, /no docker/);
  assert.match(text, /note: zsh/);
});

test("a suite that cannot run makes the result incomplete, not passed", () => {
  const run = (...steps) => summarize(runSteps(steps, () => true, () => 0), { before: tree, after: tree });
  assert.equal(run(step("a")).exitCode, 0);
  assert.match(run(step("a")).text, /PASSED/);
  assert.equal(run(step("a"), step("b", "missing")).exitCode, 2);
  assert.match(run(step("a"), step("b", "missing")).text, /INCOMPLETE/);
});

test("a tree that changed during the run is incomplete, and the result line names what was left out", () => {
  const results = runSteps([step("a")], () => true, () => 0);
  const left = [{ name: "scripts/installer", why: "rm" }, { name: "zsh tests", why: "none" }];
  const changed = summarize(results, { before: tree, after: { ...tree, hash: "2" } });
  assert.equal(changed.exitCode, 2);
  assert.match(changed.text, /^task verify:pr: INCOMPLETE at abc\n- the tree changed/);
  const partial = summarize(results, { left, before: tree, after: tree });
  assert.equal(partial.exitCode, 0);
  assert.match(partial.text, /^task verify:pr: PASSED except scripts\/installer, zsh tests at abc\n/);
});

test("the checks do not inherit the test servers of the caller", () => {
  const env = {
    PATH: "/bin", NEXTERM_CI_NODE: "/node", NEXTERM_TEST_DB_BACKEND: "mysql", NEXTERM_TEST_DB_DSN: "x", NEXTERM_TEST_POSTGRES_DSN: "x",
    NEXTERM_TEST_SERVER_BINARY: "x", NEXTERM_SSH_TEST_HOST: "x", NEXTERM_DOCKER_TEST_CONTAINER: "x",
    NEXTERM_WINRM_INTEGRATION: "1", NEXTERM_K8S_E2E: "1", NEXTERM_RELEASE_VERSION: "v1.0.0",
  };
  assert.deepEqual(testEnvironment(env), { PATH: "/bin" });
});

test("a step the change does not need is neither run nor left out", () => {
  const results = runSteps([{ ...step("a", "no docker"), needed: false }, step("b")], () => true, () => 0);
  const { text, exitCode } = summarize(results, { before: tree, after: tree });
  assert.equal(exitCode, 0);
  assert.match(text, /PASSED at abc\n- a: not needed for this change/);
});

test("the Go runs follow the changed packages", () => {
  const packages = [
    ["internal/store", []], ["internal/sync", ["internal/store"]], ["internal/account", ["internal/store"]], ["internal/app", ["internal/sync", "internal/msg"]],
    ["internal/big", ["internal/sync"]], ["internal/msg", []], ["scripts/tool", ["internal/msg"]],
  ].map(([dir, imports]) => ({ dir, imports }));
  const fixtures = ["internal/store", "internal/sync", "internal/account", "internal/app"];
  const weights = { "internal/app": [1, 200], "internal/big": [1, 200], "internal/sync": [1, 1000] };
  const select = (files, all = false) => selectGo({ files, all, packages, fixtures, weights });

  const sync = select(["internal/sync/testdata/a.json", "internal/sync/gone/x.go"]);
  assert.deepEqual(sync.race, ["internal/app", "internal/sync"], "the changed package, whatever it costs, and an importer within the budget");
  assert.deepEqual(sync.skippedImporters, ["internal/big"]);
  assert.deepEqual(sync.plain, ["internal/store", "internal/account", "internal/big", "internal/msg", "scripts/tool"], "no package twice");
  assert.deepEqual(sync.database, ["internal/app", "internal/sync"], "changed contracts and those of its importers");

  assert.deepEqual(select(["internal/msg/x.go"]).database, [], "a package without contracts needs no database");
  assert.deepEqual(select(["scripts/tool/main.go"]).race, []);
  for (const file of ["internal/store/model/x.go", "go.mod", "scripts/test-database/main.go", "deploy/dev/compose.yml", "internal/deleted/x.go"]) {
    assert.deepEqual(select([file]).database, fixtures, file);
  }
  const frontend = select(["src/app/x.tsx"]);
  assert.deepEqual([frontend.plain, frontend.race, frontend.database], [[], [], []]);
  const everything = select(["src/app/x.tsx"], true);
  assert.equal(everything.plain.length, packages.length);
  assert.deepEqual(everything.database, fixtures);
});

test("a missing command is explained", () => {
  assert.equal(missingTools(() => "/bin/x"), "");
  assert.match(missingTools((name) => (name === "task" ? "" : "/bin/x")), /^task not found on PATH.*go install.*export PATH/);
});

test("a database needs Docker and either Compose or its container", () => {
  const docker = (...works) => (...args) => ({ ok: works.includes(args[0]), output: "down" });
  assert.match(databaseProblem("mysql", docker()), /does not answer/);
  assert.match(databaseProblem("mysql", docker("version")), /nexterm-dev-mysql/);
  assert.equal(databaseProblem("mysql", docker("version", "compose")), "");
  assert.equal(databaseProblem("mysql", docker("version", "container")), "");
});

test("the Node version comes from the CI workflow and missing shells are named", () => {
  assert.match(ciNodeVersion(fs.readFileSync(new URL("../workflows/ci.yml", import.meta.url), "utf8")), /^\d+\.\d+\.\d+$/);
  assert.throws(() => ciNodeVersion("node-version: 1.2.3\nnode-version: 1.2.4\n"));
  assert.deepEqual(notCovered(() => "/bin/x"), []);
  assert.equal(notCovered(() => "").length, 3);
});
