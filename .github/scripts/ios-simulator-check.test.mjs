import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { checkApp, execCommand, parseCheckpoints, pickSimulator } from "./ios-simulator-check.mjs";

const phone = (name) => ({ name, identifier: `type.${name}` });

test("the newest usable runtime and the newest plain iPhone are taken", () => {
  const runtimes = [
    { identifier: "com.apple.CoreSimulator.SimRuntime.iOS-26-4", version: "26.4", isAvailable: true, supportedDeviceTypes: [phone("iPhone 17")] },
    { identifier: "com.apple.CoreSimulator.SimRuntime.iOS-27-1", version: "27.1", isAvailable: true, supportedDeviceTypes: [phone("iPhone 9"), phone("iPhone 18"), phone("iPhone 18 Pro"), phone("iPad Air")] },
    { identifier: "com.apple.CoreSimulator.SimRuntime.iOS-28-0", version: "28.0", isAvailable: false, supportedDeviceTypes: [phone("iPhone 19")] },
    { identifier: "com.apple.CoreSimulator.SimRuntime.watchOS-30-0", version: "30.0", isAvailable: true, supportedDeviceTypes: [] },
  ];
  const choice = pickSimulator(runtimes);
  assert.equal(choice.version, "27.1");
  assert.equal(choice.name, "iPhone 18");
  assert.throws(() => pickSimulator([]), /no installed iOS simulator runtime/);
});

test("only complete checkpoint lines count", () => {
  assert.deepEqual(parseCheckpoints("12 connected\n12 active\n13 li nk\n14"), [{ pid: 12, event: "connected" }, { pid: 12, event: "active" }]);
});

test("a command that hangs ends with its name", async () => {
  await assert.rejects(execCommand(process.execPath, ["-e", "setTimeout(() => {}, 60000)"], { label: "boot the simulator", seconds: 0.3 }), /boot the simulator: no answer within/);
});

// A simulator whose app writes the events of main.m; `drop` leaves one out and `crashAfter` ends the app at one.
async function run(t, { drop, crashAfter } = {}) {
  const container = fs.mkdtempSync(path.join(os.tmpdir(), "nexterm-sim-"));
  t.after(() => fs.rmSync(container, { recursive: true, force: true }));
  const logs = path.join(container, "Library", "Application Support", "nexterm", "logs");
  fs.mkdirSync(path.join(container, "tmp"));
  fs.mkdirSync(logs, { recursive: true });
  let pid = 0;
  let next = 100;
  const emit = (event, name = event) => {
    if (!pid || drop === name) return;
    fs.appendFileSync(path.join(container, "tmp", "nexterm-checkpoints.log"), `${pid} ${event}\n`);
    if (crashAfter === name) pid = 0;
  };
  const start = () => {
    pid = next++;
    fs.writeFileSync(path.join(logs, "nexterm.log"), "started\n");
    emit("connected");
  };
  const simctl = async ([command, , target]) => {
    if (command === "get_app_container") return container;
    if (command === "launch" && target === "com.apple.Preferences") emit("inactive");
    else if (command === "launch") {
      start();
      const launched = pid || next - 1;
      emit("active");
      return `${target}: ${launched}`;
    } else if (command === "terminate") pid = 0;
    else if (command === "openurl" && pid) emit("link", "warm link");
    else if (command === "openurl") {
      start();
      emit("link", "cold link");
      emit("active");
    }
    return "";
  };
  const shots = [];
  await checkApp({
    simctl, bundleID: "app", screenshot: async (name) => shots.push(name), alive: (id) => id === pid, log: () => {}, wait: 0.2, settle: 0.02, poll: 0.01,
  });
  return shots;
}

test("an app that starts, keeps running and gets both links passes", async (t) => {
  assert.deepEqual(await run(t), ["link-while-running", "started-by-link"]);
});

for (const [drop, message] of [
  ["connected", /willConnectToSession.*not seen/],
  ["active", /sceneDidBecomeActive.*events so far: 100 connected/],
  ["inactive", /sceneWillResignActive.*not seen/],
  ["warm link", /openURLContexts.*not seen/],
  ["cold link", /URLContexts.*not seen/],
]) {
  test(`a missing "${drop}" event fails with its name`, async (t) => {
    await assert.rejects(run(t, { drop }), message);
  });
}

test("a crash after the start is reported as a crash", async (t) => {
  await assert.rejects(run(t, { crashAfter: "active" }), /pid 100\).*crash report/);
  await assert.rejects(run(t, { crashAfter: "warm link" }), /ended within .* after a link/);
});
