import assert from "node:assert/strict";
import test from "node:test";
import { entryProblems, goMessageKeys } from "./i18n.mjs";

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
