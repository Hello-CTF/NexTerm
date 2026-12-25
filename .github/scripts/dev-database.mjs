#!/usr/bin/env node
// Starts one development database for the "task test:database:*" legs: with Docker Compose, or, on a machine without
// the Compose plugin, by starting the container that Compose created there earlier.
//
//   node .github/scripts/dev-database.mjs <postgres|mysql|mariadb>
import path from "node:path";
import { spawnSync } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath, pathToFileURL } from "node:url";

const COMPOSE_FILE = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../deploy/dev/compose.yml");
// The health checks of deploy/dev/compose.yml; a container made by hand may have none of its own.
export const DATABASES = {
  postgres: "pg_isready -h 127.0.0.1 -U nexterm -d nexterm_test",
  mysql: "mysqladmin ping --silent -h 127.0.0.1",
  mariadb: "healthcheck.sh --connect --innodb_initialized",
};

const containerName = (backend) => `nexterm-dev-${backend}`;

function docker(...args) {
  const result = spawnSync("docker", args, { encoding: "utf8" });
  return { ok: !result.error && result.status === 0, output: (result.error?.message ?? `${result.stdout}${result.stderr}`).trim() };
}

const isRunning = (backend) => docker("inspect", "--format", "{{.State.Running}}", containerName(backend)).output === "true";

// databaseProblem says why this machine cannot start the database, or returns "".
export function databaseProblem(backend, run = docker) {
  const daemon = run("version", "--format", "{{.Server.Version}}");
  if (!daemon.ok) return `Docker does not answer: ${daemon.output.split("\n")[0]}`;
  if (run("compose", "version").ok || run("container", "inspect", containerName(backend)).ok) return "";
  return `neither the Docker Compose plugin nor a container ${containerName(backend)} exists`;
}

async function start(backend) {
  const problem = databaseProblem(backend);
  if (problem) throw new Error(problem);
  const compose = docker("compose", "version").ok;
  const started = compose ? docker("compose", "-f", COMPOSE_FILE, "up", "-d", "--wait", backend) : docker("start", containerName(backend));
  if (!started.ok) throw new Error(started.output);
  if (compose) return;
  for (let attempt = 0; attempt < 60; attempt += 1) {
    if (docker("exec", containerName(backend), "sh", "-c", DATABASES[backend]).ok) return;
    if (!isRunning(backend)) break;
    await sleep(2000);
  }
  throw new Error(`${containerName(backend)} did not become ready:\n${docker("logs", "--tail", "20", containerName(backend)).output}`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const backend = process.argv[2];
  if (!Object.hasOwn(DATABASES, backend ?? "")) throw new Error("usage: dev-database.mjs <postgres|mysql|mariadb>");
  await start(backend).catch((error) => {
    console.error(`dev-database: ${backend}: ${error.message}`);
    process.exitCode = 1;
  });
}
