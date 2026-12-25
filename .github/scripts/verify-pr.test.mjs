import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { databaseProblem } from "./dev-database.mjs";
import { ciNodeVersion, notCovered, runSteps, summarize } from "./verify-pr.mjs";

const step = (name, problem = "") => ({ name, problem, commands: [[name]] });

test("the checks stop at the first failure and still name what cannot run", () => {
  const ran = [];
  const results = runSteps([step("a"), step("b"), step("c"), step("d", "no docker")], ([name]) => ran.push(name) && name !== "b", () => 0);
  assert.deepEqual(ran, ["a", "b"]);
  assert.deepEqual(results.map((result) => result.status), ["passed", "FAILED", "not started", "CANNOT RUN HERE"]);
  const { text, exitCode } = summarize(results, ["zsh"], "abc");
  assert.equal(exitCode, 1);
  assert.match(text, /FAILED at abc/);
  assert.match(text, /no docker/);
  assert.match(text, /note: zsh/);
});

test("a suite that cannot run makes the result incomplete, not passed", () => {
  const run = (...steps) => summarize(runSteps(steps, () => true, () => 0), [], "abc");
  assert.equal(run(step("a")).exitCode, 0);
  assert.match(run(step("a")).text, /PASSED/);
  assert.equal(run(step("a"), step("b", "missing")).exitCode, 2);
  assert.match(run(step("a"), step("b", "missing")).text, /INCOMPLETE/);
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
