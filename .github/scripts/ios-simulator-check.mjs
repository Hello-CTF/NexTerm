#!/usr/bin/env node
// Starts the simulator app in a new iPhone simulator and checks what only a linked app shows: it keeps running, the
// scene delegate methods of build/ios/main.m are called, and nexterm:// links arrive while it runs and when they start
// it. The app writes one "<pid> <event>" line per event into its temporary folder (nxCheckpoint in main.m).
//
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
      const reason = error.killed ? `no answer within ${seconds} s` : (stderr.trim() || error.message);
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

async function main([app, out]) {
  if (!app || !out) throw new Error("usage: ios-simulator-check.mjs <app bundle> <output directory>");
  if (!fs.existsSync(app)) throw new Error(`${app} does not exist`);
  fs.mkdirSync(out, { recursive: true });
  const started = Date.now();
  const step = async (text, action) => {
    const from = Date.now();
    const result = await action();
    print(`${text} (${Math.round((Date.now() - from) / 1000)} s)`);
    return result;
  };
  let udid = "";
  const simctl = (args, label, seconds) =>
    execCommand("xcrun", ["simctl", ...args.map((arg) => (arg === "UDID" ? udid : arg))], { label, seconds });
  const screenshot = (name) => simctl(["io", "UDID", "screenshot", path.resolve(out, `${name}.png`)], "take a screenshot", 60);
  // Whatever goes wrong here must not hide the result.
  const attempt = async (action) => {
    try {
      return await action();
    } catch (error) {
      console.warn(`warning: ${error.message}`);
      return "";
    }
  };

  let bundleID = "";
  try {
    bundleID = await execCommand("plutil", ["-extract", "CFBundleIdentifier", "raw", path.join(app, "Info.plist")], { label: "read the bundle id", seconds: 30 });
    const { runtimes } = JSON.parse(await simctl(["list", "-j", "runtimes"], "list the simulator runtimes", 120));
    const choice = pickSimulator(runtimes);
    udid = await simctl(["create", "nexterm-check", choice.device, choice.runtime], "create a simulator", 120);
    await step(`booted ${choice.name} with iOS ${choice.version}`, () => simctl(["bootstatus", "UDID", "-b"], "boot the simulator", 360));
    // Otherwise iOS asks "Open in NexTerm?" and nobody answers.
    await simctl(["spawn", "UDID", "defaults", "write", APPROVALS, `${APPROVAL_SENDER}-->${SCHEME}`, "-string", bundleID], "approve the link scheme", 60);
    await step("installed the app", () => simctl(["install", "UDID", app], "install the app", 120));
    await step("checked the app", () => checkApp({ simctl, bundleID, screenshot }));
  } catch (error) {
    if (udid) {
      await attempt(() => screenshot("failure"));
      const container = bundleID && await attempt(() => simctl(["get_app_container", "UDID", bundleID, "data"], "find the data folder of the app", 30));
      if (container) {
        const appLog = readText(path.join(container, "Library", "Application Support", "nexterm", "logs", "nexterm.log"));
        fs.writeFileSync(path.join(out, "nexterm.log"), appLog);
        if (appLog) console.error(`last lines of the app log:\n${appLog.trimEnd().split("\n").slice(-20).join("\n")}`);
      }
      const system = await attempt(() => simctl(["spawn", "UDID", "log", "show", "--last", "5m", "--style", "compact", "--predicate", 'process == "nexterm"'], "read the system log", 60));
      fs.writeFileSync(path.join(out, "system.log"), system);
      const reports = path.join(os.homedir(), "Library", "Logs", "DiagnosticReports");
      for (const name of fs.existsSync(reports) ? fs.readdirSync(reports) : []) {
        const file = path.join(reports, name);
        if (!/^nexterm.*\.ips$/.test(name) || fs.statSync(file).mtimeMs < started) continue;
        fs.copyFileSync(file, path.join(out, name));
        console.error(`crash report: ${name} (in the artifact)`);
      }
    }
    throw error;
  } finally {
    if (udid) {
      await attempt(() => simctl(["shutdown", "UDID"], "shut the simulator down", 60));
      await attempt(() => simctl(["delete", "UDID"], "delete the simulator", 60));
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
