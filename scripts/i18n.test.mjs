import assert from "node:assert/strict";
import test from "node:test";
import { countedNoun, countedNouns, entryProblems, goMessageKeys } from "./i18n.mjs";

test("validates placeholders and plural forms of a translation", () => {
  assert.deepEqual(entryProblems("ui", "{count} hosts", { one: "{count} 台主机", other: "{count} 台主机" }), []);
  assert.notDeepEqual(entryProblems("ui", "{count} hosts", "主机"), []);
  assert.deepEqual(entryProblems("server", "Could not connect to %s: %v", "连接 %s 失败: %v"), []);
  assert.deepEqual(entryProblems("server", "No %s sessions in %s", "%[2]s 中没有 %[1]s 会话"), []);
  assert.notDeepEqual(entryProblems("server", "Could not connect to %s: %v", "连接失败: %v"), []);
});

test("collects the literal each msg call starts with, and skips comments and other calls", () => {
  const source = [
    "package demo",
    "",
    'import "github.com/Hello-CTF/NexTerm/internal/msg"',
    "",
    "// msg.T(\"In a comment\") is not a message.",
    "func run(name string, err error) error {",
    '\tlog("Not marked")',
    '\t_ = msg.T("Saved") + name',
    '\t_ = msg.Sprintf("%d hosts", 3)',
    '\t_ = msg.New(`Raw "quoted" text`)',
    '\treturn msg.Errorf("Could not connect to %s: %w\\n", name, err)',
    "}",
    "",
  ].join("\n");
  const { keys, problems } = goMessageKeys(source);
  assert.deepEqual(problems, []);
  assert.deepEqual(
    keys.map((key) => key.value),
    ["Saved", "%d hosts", 'Raw "quoted" text', "Could not connect to %s: %w\n"],
  );
});

test("reports a msg call whose first argument is not one literal", () => {
  const { keys, problems } = goMessageKeys(['_ = msg.T(text)', '_ = msg.T("a" + b)', '_ = msg.Errorf(format, x)'].join("\n"));
  assert.deepEqual(keys, []);
  assert.deepEqual(problems.map((problem) => problem.call), ["T", "T", "Errorf"]);
});

test("finds the ui keys that count something and need English plural forms", () => {
  assert.deepEqual(countedNoun("Deleted {count} files"), { name: "count", noun: "files" });
  assert.deepEqual(countedNoun("{length} running terminals will be moved"), { name: "length", noun: "terminals" });
  assert.equal(countedNoun("Connected to {name} hosts"), null);
  assert.equal(countedNoun("The value {value} exceeds the limit"), null);
  assert.equal(countedNoun("Each side needs {SPLIT_MIN_COLS} columns"), null);
  assert.deepEqual(countedNoun("{done} of {total} files"), { name: "total", noun: "files" });
  assert.equal(countedNoun("Took {durationMs} ms"), null);
});

test("finds every placeholder a ui key counts", () => {
  assert.deepEqual(countedNouns("{hosts} hosts selected · {keys} keys").map((entry) => entry.name), ["hosts", "keys"]);
  assert.deepEqual(countedNouns("Reconnecting (attempt {attempt}, retrying in {seconds} seconds)"), [{ name: "seconds", noun: "seconds" }]);
  assert.deepEqual(countedNouns("Deleted {count} files, {count} files kept"), [{ name: "count", noun: "files" }]);
});
