#!/usr/bin/env node
// Starts the simulator app in an iPhone simulator and checks what only a linked app shows: it keeps running, the
// scene delegate methods of build/ios/main.m are called, and nexterm:// links arrive while it runs and when they start
// it. The app writes one "<pid> <event>" line per event into its temporary folder (nxCheckpoint in main.m).
//
//   node .github/scripts/ios-simulator-check.mjs boot <output directory>          starts to boot; run it in the background
//   node .github/scripts/ios-simulator-check.mjs <app bundle> <output directory>
import { execFile } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

const LINK = "nexterm://ci-check";
const SCHEME = "nexterm";
const APPROVALS = "com.apple.launchservices.schemeapproval";
const APPROVAL_SENDER = "com.apple.CoreSimulator.CoreSimulatorBridge";

// Longest work of the check, and longest wait for the "boot" run before it. With the last command and event after that
// and the reports of a failure, the check ends in less than 17 minutes, the limit of its CI step.
const WORK_SECONDS = 12 * 60;
const BOOT_RUN_SECONDS = 4 * 60;

const print = (line) => void process.stdout.write(`${line}\n`);

const compareVersions = (a, b) => a.localeCompare(b, "en", { numeric: true });

// pickSimulator returns the newest installed iOS runtime and the newest plain iPhone it supports.
export function pickSimulator(runtimes) {
  const usable = runtimes
    .filter((runtime) => runtime.isAvailable && /\.iOS-/.test(runtime.identifier))
    .sort((a, b) => compareVersions(b.version, a.version));
  for (const runtime of usable) {
    const phones = (runtime.supportedDeviceTypes ?? []).filter((type) => type.name.startsWith("iPhone"));
    const plain = phones.filter((type) => /^iPhone \d+$/.test(type.name)).sort((a, b) => compareVersions(b.name, a.name));
    const device = plain[0] ?? phones.at(-1);
    if (device) return { runtime: runtime.identifier, version: runtime.version, device: device.identifier, name: device.name };
  }
  throw new Error(`no installed iOS simulator runtime with an iPhone; found: ${runtimes.map((runtime) => runtime.name ?? runtime.identifier).join(", ") || "none"}`);
}

// pickDevice returns the id of an existing device of the chosen kind, or of another single-display iPhone with that
// runtime before falling back to any iPhone: the first boot of a new device takes minutes longer.
export function pickDevice(devices, choice) {
  const phones = (devices[choice.runtime] ?? []).filter((device) => device.isAvailable && device.name.startsWith("iPhone"));
  return phones.find((device) => device.deviceTypeIdentifier === choice.device)
    ?? phones.find((device) => !/Duo|Fold/i.test(device.name))
    ?? phones[0];
}

// takeScreenshot captures a simulator PNG, retrying with --display when a multi-display device (such as iPhone Duo)
// asks which display to capture.
export async function takeScreenshot(run, file) {
  try {
    return await run(["io", "UDID", "screenshot", file], "take a screenshot", 30);
  } catch (error) {
    const message = String(error?.message ?? "");
    if (!/Cannot choose between \d+ displays/i.test(message)) throw error;
    const primary = message.match(/--display=(\S+)[^\n]*\(primary\)/);
    const any = message.match(/--display=(\S+)/);
    const display = primary?.[1] ?? any?.[1];
    if (!display) throw error;
    return await run(["io", "UDID", "screenshot", `--display=${display}`, file], "take a screenshot", 30);
  }
}

// approveScheme keeps iOS from asking "Open in NexTerm?", which nobody answers. The setting is undocumented and the
// command can hang on a simulator that has just booted, so its failure decides nothing: the links do.
export async function approveScheme({ simctl, bundleID, warn }) {
  for (const seconds of [60, 120]) {
    try {
      await simctl(["spawn", "UDID", "defaults", "write", APPROVALS, `${APPROVAL_SENDER}-->${SCHEME}`, "-string", bundleID], "approve the link scheme", seconds);
      return true;
    } catch (error) {
      warn(error.message);
    }
  }
  warn("the link scheme is not approved; if no link arrives below, iOS probably asks whether to open it");
  return false;
}

// timed prints how long each command took and ends all of them at the deadline.
export function timed(run, { deadline = Infinity, log = print } = {}) {
  return async (command, args, { label, seconds }) => {
    const from = Date.now();
    const limit = Math.min(seconds, (deadline - from) / 1000);
    if (limit <= 0) throw new Error(`${label}: no time left for it`);
    let result = "failed after";
    try {
      const output = await run(command, args, { label, seconds: limit });
      result = "took";
      return output;
    } finally {
      log(`${label}: ${result} ${((Date.now() - from) / 1000).toFixed(1)} s`);
    }
  };
}

export function parseCheckpoints(text) {
  return text.split("\n").map((line) => line.match(/^(\d+) (\S+)$/)).filter(Boolean).map(([, pid, event]) => ({ pid: Number(pid), event }));
}

function readText(file) {
  try {
    return fs.readFileSync(file, "utf8");
  } catch {
    return "";
  }
}

export function execCommand(command, args, { label, seconds }) {
  return new Promise((resolve, reject) => {
    execFile(command, args, { timeout: seconds * 1000, killSignal: "SIGKILL", maxBuffer: 64 << 20 }, (error, stdout, stderr) => {
      if (!error) return resolve(stdout.trim());
      const reason = error.killed ? `no answer within ${Math.round(seconds * 10) / 10} s` : (stderr.trim() || error.message);
      reject(new Error(`${label}: ${reason}`));
    });
  });
}

export function processAlive(pid) {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return error.code === "EPERM";
  }
}

// checkApp runs the whole check on a booted simulator. Times are seconds.
export async function checkApp({ simctl, bundleID, screenshot, alive = processAlive, log = print, wait = 30, settle = 5, poll = 0.25 }) {
  const container = await simctl(["get_app_container", "UDID", bundleID, "data"], "find the data folder of the app", 30);
  const checkpoints = () => parseCheckpoints(readText(path.join(container, "tmp", "nexterm-checkpoints.log")));
  const appLog = path.join(container, "Library", "Application Support", "nexterm", "logs", "nexterm.log");

  const until = async (what, find, pid) => {
    const deadline = Date.now() + wait * 1000;
    for (;;) {
      const found = find();
      if (found) return found;
      const seen = checkpoints().map((entry) => `${entry.pid} ${entry.event}`).join(", ") || "none";
      if (pid && !alive(pid)) throw new Error(`${what}: the app (pid ${pid}) has ended, see its crash report; events so far: ${seen}`);
      if (Date.now() > deadline) throw new Error(`${what}: not seen within ${wait} s; events so far: ${seen}`);
      await sleep(poll * 1000);
    }
  };
  const event = (what, name, pid) => until(what, () => checkpoints().find((entry) => entry.event === name && entry.pid === pid), pid);
  const staysAlive = async (pid, when) => {
    await sleep(settle * 1000);
    if (!alive(pid)) throw new Error(`the app (pid ${pid}) ended within ${settle} s ${when}, see its crash report`);
  };

  const launched = await simctl(["launch", "UDID", bundleID], "launch the app", 90);
  const pid = Number(launched.match(/:\s*(\d+)\s*$/)?.[1]);
  if (!pid) throw new Error(`launch the app: no process id in the answer ${JSON.stringify(launched)}`);
  await event("the scene connects (scene:willConnectToSession:options:)", "connected", pid);
  await event("the scene becomes active (sceneDidBecomeActive:)", "active", pid);
  await until("Go starts and opens its log", () => fs.existsSync(appLog), pid);
  await staysAlive(pid, "after the start");
  log(`started as pid ${pid}; the scene connected and became active`);

  await simctl(["openurl", "UDID", LINK], "open a link in the running app", 60);
  await event("a link reaches the running app (scene:openURLContexts:)", "link", pid);
  await staysAlive(pid, "after a link");
  await screenshot("link-while-running");
  log("a link reached the running app");

  await simctl(["launch", "UDID", "com.apple.Preferences"], "open another app", 60);
  await event("the scene leaves the foreground (sceneWillResignActive:)", "inactive", pid);
  log("the scene resigned active");

  await simctl(["terminate", "UDID", bundleID], "end the app", 30);
  await until("the app ends", () => !alive(pid));
  await simctl(["openurl", "UDID", LINK], "start the app with a link", 90);
  const cold = await until("a link starts the app", () => checkpoints().find((entry) => entry.event === "connected" && entry.pid !== pid));
  await event("the link that started the app arrives (connectionOptions.URLContexts)", "link", cold.pid);
  await staysAlive(cold.pid, "after a start with a link");
  await screenshot("started-by-link");
  log(`a link started the app as pid ${cold.pid} and arrived`);
}

const readState = (out) => JSON.parse(readText(path.join(out, "simulator.json")) || "{}");

function simctlFor(exec, state) {
  return (args, label, seconds) => exec("xcrun", ["simctl", ...args.map((arg) => (arg === "UDID" ? state.udid : arg))], { label, seconds });
}

// startBoot picks a simulator and starts to boot it. simulator.json names this process and then the simulator.
async function startBoot(out) {
  fs.mkdirSync(out, { recursive: true });
  const state = { pid: process.pid };
  const save = () => fs.writeFileSync(path.join(out, "simulator.json"), JSON.stringify(state));
  save();
  const simctl = simctlFor(timed(execCommand), state);
  const list = await simctl(["list", "-j"], "list the simulators", 120);
  fs.writeFileSync(path.join(out, "simulators.json"), list);
  const { runtimes, devices } = JSON.parse(list);
  const choice = pickSimulator(runtimes);
  const device = pickDevice(devices, choice);
  const udid = device?.udid ?? await simctl(["create", "nexterm-check", choice.device, choice.runtime], "create a simulator", 60);
  Object.assign(state, { udid, created: !device });
  save();
  print(`${device ? "existing" : "new"} ${device?.name ?? choice.name} with iOS ${choice.version}: ${udid}`);
  if (device?.state !== "Booted") await simctl(["boot", "UDID"], "start the boot", 60);
  return state;
}

function copyEnd(from, to, bytes = 4 << 20) {
  if (!fs.existsSync(from)) return;
  const data = fs.readFileSync(from);
  fs.writeFileSync(to, data.subarray(Math.max(0, data.length - bytes)));
}

async function main([app, out]) {
  if (!app || !out) throw new Error("usage: ios-simulator-check.mjs boot|<app bundle> <output directory>");
  if (app === "boot") return void await startBoot(out);
  if (!fs.existsSync(app)) throw new Error(`${app} does not exist`);
  fs.mkdirSync(out, { recursive: true });
  const started = Date.now();
  let state = {};
  const exec = timed(execCommand, { deadline: started + WORK_SECONDS * 1000 });
  const simctl = (...args) => simctlFor(exec, state)(...args);
  // The reports of a failure have limits of their own, after the deadline too.
  const report = (...args) => simctlFor(timed(execCommand), state)(...args);
  const screenshot = (name, run = simctl) => takeScreenshot(run, path.resolve(out, `${name}.png`));
  const warn = (message) => console.warn(`warning: ${message}`);
  // Whatever goes wrong here must not hide the result.
  const attempt = async (action) => {
    try {
      return await action();
    } catch (error) {
      warn(error.message);
      return "";
    }
  };

  let bundleID = "";
  try {
    bundleID = await exec("plutil", ["-extract", "CFBundleIdentifier", "raw", path.join(app, "Info.plist")], { label: "read the bundle id", seconds: 30 });
    state = readState(out);
    while (state.pid && processAlive(state.pid) && Date.now() < started + BOOT_RUN_SECONDS * 1000) {
      await sleep(500);
      state = readState(out);
    }
    print(`waited ${Math.round((Date.now() - started) / 1000)} s for the boot that was started before`);
    const early = readText(path.join(out, "boot.log")).trim();
    if (early) print(early.replaceAll(/^/gm, "  "));
    if (!state.udid) state = await startBoot(out);
    await simctl(["bootstatus", "UDID", "-b"], "boot the simulator", 360);
    await approveScheme({ simctl, bundleID, warn });
    await simctl(["install", "UDID", app], "install the app", 180);
    await checkApp({ simctl, bundleID, screenshot });
  } catch (error) {
    // These two are files of the host, which are there even when the simulator does not answer.
    const logs = path.join(os.homedir(), "Library", "Logs");
    await attempt(() => copyEnd(path.join(logs, "CoreSimulator", "CoreSimulator.log"), path.join(out, "CoreSimulator.log")));
    if (state.udid) await attempt(() => copyEnd(path.join(logs, "CoreSimulator", state.udid, "system.log"), path.join(out, "simulator-system.log")));
    fs.writeFileSync(path.join(out, "simulators-at-failure.txt"), await attempt(() => report(["list"], "list the simulators", 30)));
    if (state.udid) {
      await attempt(() => screenshot("failure", report));
      const container = bundleID && await attempt(() => report(["get_app_container", "UDID", bundleID, "data"], "find the data folder of the app", 15));
      if (container) {
        const appLog = readText(path.join(container, "Library", "Application Support", "nexterm", "logs", "nexterm.log"));
        fs.writeFileSync(path.join(out, "nexterm.log"), appLog);
        if (appLog) console.error(`last lines of the app log:\n${appLog.trimEnd().split("\n").slice(-20).join("\n")}`);
      }
      const predicate = 'process == "nexterm" OR process == "SpringBoard" OR process == "lsd" OR messageType == error OR messageType == fault';
      const system = await attempt(() => report(["spawn", "UDID", "log", "show", "--last", "10m", "--style", "compact", "--predicate", predicate], "read the system log", 60));
      fs.writeFileSync(path.join(out, "system.log"), system || "the simulator did not return its log\n");
    }
    const reports = path.join(logs, "DiagnosticReports");
    for (const name of fs.existsSync(reports) ? fs.readdirSync(reports) : []) {
      const file = path.join(reports, name);
      if (!/^nexterm.*\.ips$/.test(name) || fs.statSync(file).mtimeMs < started) continue;
      fs.copyFileSync(file, path.join(out, name));
      console.error(`crash report: ${name} (in the artifact)`);
    }
    throw error;
  } finally {
    if (state.udid) {
      await attempt(() => report(["shutdown", "UDID"], "shut the simulator down", 30));
      if (state.created) await attempt(() => report(["delete", "UDID"], "delete the simulator", 15));
    }
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    await main(process.argv.slice(2));
  } catch (error) {
    const text = `iOS simulator check failed: ${error.message}`;
    console.error(process.env.GITHUB_ACTIONS ? `::error::${text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A")}` : text);
    process.exitCode = 1;
  }
}
