// Stages the nine SSH helpers for the mobile apps, which embed them as one compressed bundle (internal/helperbundle).
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { helperTargets } from "../../.github/scripts/helper-matrix.mjs";
import { readHostHelperProtocolMetadata } from "../../.github/scripts/helper-metadata.mjs";
import { requiredSignatureProblems } from "./macos-signing.mjs";
import { binaryManifestProblems, helperMetadataManifestProblems, loadManifest } from "./build-manifest.mjs";

export const MOBILE_HELPER_BUNDLE_PATH = "internal/helperbundle/helpers.bundle";

// The helpers must come from the same version and commit as the app: a release app presents them as its own release.
export function helperProblems({ helpersDir, version, commit, protocol }) {
  const problems = [];
  for (const target of helperTargets()) {
    const file = path.join(helpersDir, target.name);
    if (!fs.existsSync(file)) {
      problems.push(`${target.name} is missing`);
      continue;
    }
    let manifest;
    try {
      manifest = loadManifest(`${file}.manifest.json`);
    } catch (error) {
      problems.push(`${target.name}: ${error.message}`);
      continue;
    }
    const expect = {
      id: `helper-${target.os}-${target.arch}`, goos: target.os, goarch: target.arch, goarm: target.goarm,
      tags: ["production"], cgo: "0", stripped: true, version, commit,
    };
    problems.push(...[
      ...binaryManifestProblems({ manifest, file, expect }),
      ...helperMetadataManifestProblems({ manifest, goos: target.os, goarch: target.arch, protocol }),
      ...requiredSignatureProblems({ file, kind: "helper", goos: target.os }),
    ].map((problem) => `${target.name}: ${problem}`));
  }
  return problems;
}

// stageMobileHelpers writes the bundle and returns its size. Without usable helpers a required bundle is an error;
// otherwise an empty one is staged, so the app compiles and reports that it includes no component.
export function stageMobileHelpers({ root, helpersDir, version, commit, required, protocol, warn = console.warn }) {
  const out = path.join(root, MOBILE_HELPER_BUNDLE_PATH);
  fs.rmSync(out, { force: true });
  let problems = helperTargets().filter((target) => !fs.existsSync(path.join(helpersDir, target.name))).map((target) => `${target.name} is missing`);
  if (problems.length === 0) {
    problems = helperProblems({ helpersDir, version, commit, protocol: protocol ?? readHostHelperProtocolMetadata({ cwd: root }).protocol });
  }
  if (problems.length > 0) {
    const detail = `helpers in ${helpersDir} cannot be bundled:\n${problems.map((problem) => `  - ${problem}`).join("\n")}`;
    if (required) throw new Error(detail);
    warn(`mobile helpers: ${detail}\nThis build will not include the persistent terminal component; run "node scripts/build.mjs helpers --release" first to include it.`);
    fs.writeFileSync(out, "");
    return 0;
  }
  // The packer runs on this host even when the caller is set up to cross-compile the app.
  const env = { ...process.env, CGO_ENABLED: "0" };
  for (const name of ["GOOS", "GOARCH", "GOARM"]) delete env[name];
  const files = helperTargets().map((target) => path.join(helpersDir, target.name));
  const result = spawnSync("go", ["run", "./scripts/helper-bundle", out, version, commit, ...files], { cwd: root, env, encoding: "utf8" });
  if (result.error || result.status !== 0) throw new Error(`cannot pack the helpers: ${result.error?.message || result.stderr}`);
  return fs.statSync(out).size;
}
