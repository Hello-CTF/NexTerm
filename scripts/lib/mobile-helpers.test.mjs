import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import zlib from "node:zlib";
import { fileURLToPath } from "node:url";
import { helperTargets } from "../../.github/scripts/helper-matrix.mjs";
import { requiresHelperExecutionEvidence } from "../../.github/scripts/helper-metadata.mjs";
import { createBinaryManifest } from "./build-manifest.mjs";
import { MOBILE_HELPER_BUNDLE_PATH, stageMobileHelpers } from "./mobile-helpers.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const RELEASE = { version: "1.2.3", commit: "a".repeat(40) };
const PROTOCOL = 3;

// A root of its own keeps the test away from a bundle staged in the working tree; the packer runs from the sources.
function fixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "nexterm-helpers-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  for (const name of ["go.mod", "go.sum", "internal", "scripts"]) {
    if (name !== "internal") fs.symlinkSync(path.join(ROOT, name), path.join(root, name));
  }
  fs.mkdirSync(path.join(root, "internal/helperbundle"), { recursive: true });
  for (const name of fs.readdirSync(path.join(ROOT, "internal/helperbundle"))) {
    if (name.endsWith(".go")) fs.copyFileSync(path.join(ROOT, "internal/helperbundle", name), path.join(root, "internal/helperbundle", name));
  }
  fs.symlinkSync(path.join(ROOT, "internal/atomicfile"), path.join(root, "internal/atomicfile"));
  const helpersDir = path.join(root, "helpers");
  fs.mkdirSync(helpersDir);
  for (const target of helperTargets()) writeHelper(helpersDir, target);
  return { root, helpersDir, out: path.join(root, MOBILE_HELPER_BUNDLE_PATH) };
}

function writeHelper(helpersDir, target, overrides = {}) {
  const file = path.join(helpersDir, target.name);
  fs.writeFileSync(file, `helper ${target.name} `.repeat(500));
  const manifest = createBinaryManifest({
    file, id: `helper-${target.os}-${target.arch}`, goos: target.os, goarch: target.arch, goarm: target.goarm,
    tags: ["production"], cgo: "0", stripped: true, ...RELEASE, source_date_epoch: 1, ...overrides,
  });
  Object.assign(manifest, requiresHelperExecutionEvidence(target.os, target.arch)
    ? { protocol: PROTOCOL, sha256: manifest.artifact.sha256, binary_metadata_verified: true, metadata_host: { os: target.os, arch: target.arch } }
    : { binary_metadata_verified: false, metadata_status: "not-run", cross_compiled: true, untested: true });
  fs.writeFileSync(`${file}.manifest.json`, JSON.stringify(manifest));
}

function stage({ root, helpersDir }, options = {}) {
  const warnings = [];
  const size = stageMobileHelpers({ root, helpersDir, ...RELEASE, protocol: PROTOCOL, required: true, warn: (text) => warnings.push(text), ...options });
  return { size, warnings };
}

// storedZip is a ZIP with one uncompressed entry and its sizes in the local header, as Android packages have them.
function storedZip(name, content) {
  const fields = Buffer.alloc(26);
  fields.writeUInt16LE(20, 0);
  fields.writeUInt32LE(zlib.crc32(content), 10);
  fields.writeUInt32LE(content.length, 14);
  fields.writeUInt32LE(content.length, 18);
  fields.writeUInt16LE(name.length, 22);
  const local = Buffer.concat([Buffer.from("PK\x03\x04"), fields, Buffer.from(name), content]);
  const central = Buffer.concat([Buffer.from("PK\x01\x02\x14\x00"), fields, Buffer.alloc(14), Buffer.from(name)]);
  const end = Buffer.alloc(22);
  end.write("PK\x05\x06", "latin1");
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(central.length, 12);
  end.writeUInt32LE(local.length, 16);
  return Buffer.concat([local, central, end]);
}

function evidence(file, id) {
  const result = spawnSync("go", ["run", "./scripts/mobile-evidence", file, id], {
    cwd: ROOT, encoding: "utf8", env: { ...process.env, NEXTERM_RELEASE_VERSION: RELEASE.version, GITHUB_SHA: RELEASE.commit },
  });
  const report = JSON.parse(fs.readFileSync(`${file}.artifact.json`, "utf8"));
  return { status: result.status, assertion: report.assertions.find((item) => item.id === "helper-bundle") };
}

test("the staged bundle is reproducible and satisfies the release check of a package that embeds it", (t) => {
  const work = fixture(t);
  assert.ok(stage(work).size > 0);
  const first = fs.readFileSync(work.out);
  stage(work);
  assert.deepEqual(fs.readFileSync(work.out), first);

  const pack = (name, content) => {
    const file = path.join(work.root, name);
    fs.writeFileSync(file, storedZip("lib/arm64-v8a/libwails.so", Buffer.from(content)));
    return file;
  };
  assert.equal(evidence(pack("with.apk", Buffer.concat([Buffer.from("app code"), first])), "mobile-android").assertion.status, "passed");
  const without = evidence(pack("without.apk", "app code"), "mobile-android");
  assert.equal(without.assertion.status, "failed");
  assert.notEqual(without.status, 0);
});

test("a release refuses missing, foreign and changed helpers", (t) => {
  const work = fixture(t);
  const [first] = helperTargets();
  const file = path.join(work.helpersDir, first.name);
  const rejected = (pattern) => {
    assert.throws(() => stage(work), pattern);
    assert.equal(fs.existsSync(work.out), false, "no bundle may be left for the app build");
  };
  fs.rmSync(file);
  rejected(new RegExp(`${first.name} is missing`));
  writeHelper(work.helpersDir, first, { version: "1.2.2" });
  rejected(/version "1\.2\.2" does not match 1\.2\.3/);
  writeHelper(work.helpersDir, first, { commit: "b".repeat(40) });
  rejected(/commit .* does not match/);
  writeHelper(work.helpersDir, first);
  fs.appendFileSync(file, "x");
  rejected(/sha256 mismatch/);
  writeHelper(work.helpersDir, first);
  fs.rmSync(`${file}.manifest.json`);
  rejected(new RegExp(first.name));
});

test("a local build without helpers gets an empty bundle and a warning", (t) => {
  const work = fixture(t);
  stage(work);
  fs.rmSync(work.helpersDir, { recursive: true });
  const { size, warnings } = stage(work, { required: false });
  assert.equal(size, 0);
  assert.equal(fs.readFileSync(work.out, "utf8"), "");
  assert.match(warnings.join("\n"), /will not include the persistent terminal component/);
});
