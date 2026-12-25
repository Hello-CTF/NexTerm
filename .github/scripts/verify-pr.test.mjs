import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { databaseProblem } from "./dev-database.mjs";
import { ciNodeVersion, goReaders, missingTools, notCovered, pathPatterns, runSteps, selectFrontend, selectGo, summarize, testEnvironment } from "./verify-pr.mjs";

const tree = { name: "abc", hash: "1" };
const step = (name, problem = "") => ({ name, problem, commands: [[name]] });

test("the checks stop at the first failure and still name what cannot run", async () => {
  const ran = [];
  const results = await runSteps([step("a"), step("b"), step("c"), step("d", "no docker")], ([name]) => ran.push(name) && (name === "b" ? 1 : 0), () => 0);
  assert.deepEqual(ran, ["a", "b"]);
  assert.deepEqual(results.map((result) => result.status), ["passed", "FAILED", "not started", "CANNOT RUN HERE"]);
  const { text, exitCode } = summarize(results, { notes: ["zsh"], before: tree, after: tree });
  assert.equal(exitCode, 1);
  assert.match(text, /FAILED at abc/);
  assert.match(text, /no docker/);
  assert.match(text, /note: zsh/);
});

test("a suite that cannot run makes the result incomplete, not passed", async () => {
  const run = async (...steps) => summarize(await runSteps(steps, () => 0, () => 0), { before: tree, after: tree });
  assert.equal((await run(step("a"))).exitCode, 0);
  assert.match((await run(step("a"))).text, /PASSED/);
  assert.equal((await run(step("a"), step("b", "missing"))).exitCode, 2);
  assert.match((await run(step("a"), step("b", "missing"))).text, /INCOMPLETE/);
});

test("a tree that changed during the run is incomplete, and the result line names what was left out", async () => {
  const results = await runSteps([step("a")], () => 0, () => 0);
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

test("a step the change does not need is neither run nor left out", async () => {
  const results = await runSteps([{ ...step("a", "no docker"), needed: false }, step("b")], () => 0, () => 0);
  const { text, exitCode } = summarize(results, { nightly: ["race", "MySQL"], before: tree, after: tree });
  assert.match(text, /- left to the nightly run: race; MySQL$/);
  assert.equal(exitCode, 0);
  assert.match(text, /PASSED at abc\n- a: not needed for this change/);
});

test("the Go runs follow the changed packages", () => {
  const packages = [
    ["internal/store", []], ["internal/sync", ["internal/store"]], ["internal/account", ["internal/store"]], ["internal/app/production", ["internal/sync", "internal/msg"]],
    ["internal/msg", []], ["internal/heavy", []], ["scripts/tool", ["internal/msg"]],
  ].map(([dir, imports]) => ({ dir, imports }));
  const fixtures = ["internal/store", "internal/sync", "internal/account", "internal/app/production"];
  const weights = { "internal/sync": [1, 1], "internal/account": [1, 200], "internal/heavy": [1, 200] };
  const query = 'import "github.com/Hello-CTF/NexTerm/internal/store/query"';
  const select = (files, more = {}) => selectGo({ files, packages, fixtures, weights, read: () => "", readers: () => [], ...more });

  const leaf = select(["internal/msg/x.go"]);
  assert.deepEqual([leaf.race, leaf.plain], [["internal/msg"], ["internal/app/production", "scripts/tool"]], "changed ones raced, importers not, none twice");
  assert.equal(leaf.servers, "none");

  const sync = select(["internal/sync/testdata/a.json", "internal/sync/gone/x.go"]);
  assert.deepEqual([sync.race, sync.notRaced], [[], ["internal/sync"]]);
  assert.deepEqual(sync.plain, ["internal/app/production", "internal/sync"], "what is not raced still runs");
  assert.equal(sync.servers, "none", "no database code changed");

  const queries = select(["internal/sync/x.go", "internal/msg/x.go"], { read: () => query });
  assert.deepEqual([queries.contracts, queries.servers], [["internal/sync"], "postgres"]);
  assert.deepEqual(select(["internal/sync/x.go"], { read: () => null }).contracts, ["internal/sync"], "a deleted file may have held queries");

  assert.equal(select(["internal/store/assets.go"]).servers, "postgres");
  for (const file of ["internal/store/model/x.go", "scripts/test-database/main.go", "deploy/dev/compose.yml"]) assert.equal(select([file]).servers, "all", file);
  const migration = select(["internal/account/x.go"], { read: () => `${query}\ndb.AutoMigrate()` });
  assert.deepEqual([migration.contracts, migration.servers], [["internal/account", "internal/store"], "all"]);

  assert.deepEqual(select(["internal/account/x.go", "internal/heavy/x.go"]).notRaced, ["internal/heavy"], "the budget ends");

  const modules = select(["go.mod"], { readers: goReaders });
  assert.deepEqual([modules.plain.length, modules.race.length, modules.servers], [packages.length, 0, "none"]);
  assert.equal(select(["go.sum"], { readers: () => ["internal/msg"] }).plain.length, packages.length, "whoever names it");
  assert.equal(select(["go.mod"], { driverChanged: true }).servers, "all");
  assert.equal(select(["internal/deleted/x.go"]).plain.length, packages.length);

  const frontend = select(["src/app/x.tsx"]);
  assert.deepEqual([frontend.plain, frontend.race, frontend.servers], [[], [], "none"]);
  assert.deepEqual(select(["src/i18n/locales/ja/server.json"], { readers: () => ["internal/msg"] }).race, ["internal/msg"], "the package that reads the file");

  const everything = select(["src/app/x.tsx"], { all: true });
  assert.deepEqual([everything.plain, everything.race.length, everything.servers, everything.contracts], [["scripts/tool"], 6, "all", fixtures]);
});

test("the frontend runs the related tests, and all of them for the setup", () => {
  const naming = {
    "internal/account/preferences.go": ["src/test/keys.test.ts"], "src/i18n/locales": ["src/test/i18n.test.ts"],
    "src/test/fixtures/a.json": ["src/test/a.test.ts"], "src/app/gone": ["src/test/gone.test.ts", "src/test/deleted.test.ts"],
  };
  const select = (...files) => selectFrontend({ files, testsNaming: (text) => naming[text] ?? [] });
  assert.deepEqual(select("src/app/x.tsx", "src/test/features/y.test.tsx"), ["src/app/x.tsx", "src/test/features/y.test.tsx"]);
  assert.deepEqual(select("internal/account/preferences.go", "internal/account/x.go"), ["src/test/keys.test.ts"]);
  assert.deepEqual(select("src/i18n/locales/ja/ui.json", "src/test/fixtures/a.json"), ["src/test/a.test.ts", "src/test/i18n.test.ts"]);
  const gone = selectFrontend({ files: ["src/app/gone.tsx"], testsNaming: (file) => naming[file] ?? [], exists: (file) => !/gone.tsx|deleted/.test(file) });
  assert.deepEqual(gone, ["src/test/gone.test.ts"], "a deleted file selects the tests that name it and still exist");
  assert.deepEqual(select("README.md", "eslint.config.js", "scripts/check-semver.mjs"), []);
  for (const file of ["package.json", "vite.config.ts", "src/i18n/index.ts", "src/test/setup.ts", "src/test/helpers/x.ts", "some-new-file"]) {
    assert.equal(select("src/app/x.tsx", file), "all", file);
  }
});

test("a path is found as one text, as joined parts, below a glob and by its folder", () => {
  const matches = (file, text) => pathPatterns(file).findIndex((pattern) => new RegExp(pattern).test(text));
  assert.equal(matches("src/ipc/generated/manifest.json", 'Join("..", "src", "ipc", "generated", "manifest.json")'), 0);
  assert.equal(matches("src/i18n/locales/ja/server.json", '"../../src/i18n/locales/*/server.json"'), 0);
  assert.equal(matches("testdata/sshconfig/conf.d/extra.conf", 'Join("..", "..", "testdata", "sshconfig")'), 2);
  assert.equal(matches("build/config.yml", '//go:build linux\nwrite("config.yml")'), -1);
});

test("test data at the root selects the package that reads it", () => {
  assert.ok(goReaders("testdata/sshconfig/conf.d/extra.conf").includes("internal/sshconfig"));
  assert.ok(!goReaders("build/config.yml").includes("internal/fs/local"));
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
