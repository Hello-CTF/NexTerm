import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { DARWIN_TOOL_IDENTIFIER, darwinToolSignArgs, readMachOSignature, requiredSignatureProblems } from "./macos-signing.mjs";

const root = fs.mkdtempSync(path.join(os.tmpdir(), "nexterm-macos-signing-"));
test.after(() => fs.rmSync(root, { recursive: true, force: true }));

// machO builds a Mach-O header with one LC_CODE_SIGNATURE and the given signature slots.
function machO(name, { identifier, flags, cmsBytes }) {
  const text = Buffer.from(`${identifier}\0`);
  const directory = Buffer.alloc(44 + text.length);
  directory.writeUInt32BE(0xfade0c02, 0);
  directory.writeUInt32BE(directory.length, 4);
  directory.writeUInt32BE(flags, 12);
  directory.writeUInt32BE(44, 20);
  text.copy(directory, 44);
  const blobs = [[0, directory]];
  if (cmsBytes !== undefined) {
    const cms = Buffer.alloc(8 + cmsBytes);
    cms.writeUInt32BE(0xfade0b01, 0);
    cms.writeUInt32BE(cms.length, 4);
    blobs.push([0x10000, cms]);
  }
  const index = Buffer.alloc(12 + blobs.length * 8);
  index.writeUInt32BE(0xfade0cc0, 0);
  index.writeUInt32BE(blobs.length, 8);
  let offset = index.length;
  blobs.forEach(([slot, blob], position) => {
    index.writeUInt32BE(slot, 12 + position * 8);
    index.writeUInt32BE(offset, 16 + position * 8);
    offset += blob.length;
  });
  const header = Buffer.alloc(48);
  header.writeUInt32LE(0xfeedfacf, 0);
  header.writeUInt32LE(1, 16);
  header.writeUInt32LE(0x1d, 32);
  header.writeUInt32LE(16, 36);
  header.writeUInt32LE(48, 40);
  const file = path.join(root, name);
  fs.writeFileSync(file, Buffer.concat([header, index, ...blobs.map(([, blob]) => blob)]));
  return file;
}

const required = { NEXTERM_MACOS_SIGNING: "true" };
const problems = (file, extra = {}) => requiredSignatureProblems({ file, kind: "agent", goos: "darwin", env: required, ...extra });

test("a certificate signature with the fixed identifier passes", () => {
  const file = machO("signed", { identifier: DARWIN_TOOL_IDENTIFIER, flags: 0, cmsBytes: 64 });
  assert.deepEqual(readMachOSignature(file), { adhoc: false, identifier: DARWIN_TOOL_IDENTIFIER, cms: true });
  assert.deepEqual(problems(file), []);
});

test("the Go linker's signature is refused when release signing is on", () => {
  const file = machO("linker", { identifier: "a.out", flags: 0x20002 });
  assert.equal(problems(file).length, 2);
  assert.deepEqual(problems(file, { env: {} }), []);
  assert.deepEqual(problems(file, { goos: "linux" }), []);
  assert.deepEqual(problems(file, { kind: "desktop" }), []);
});

test("an ad-hoc signature is refused even with the fixed identifier", () => {
  assert.equal(problems(machO("adhoc", { identifier: DARWIN_TOOL_IDENTIFIER, flags: 0x2, cmsBytes: 0 })).length, 1);
});

test("a file that is not Mach-O is refused", () => {
  const file = path.join(root, "text");
  fs.writeFileSync(file, "x".repeat(64));
  assert.equal(problems(file).length, 1);
});

test("both programs are signed with the same identifier", () => {
  assert.deepEqual(darwinToolSignArgs("", "f"), ["--force", "--sign", "-", "--identifier", DARWIN_TOOL_IDENTIFIER, "f"]);
  assert.deepEqual(darwinToolSignArgs("Cert", "f"), ["--force", "--sign", "Cert", "--identifier", DARWIN_TOOL_IDENTIFIER, "--timestamp", "f"]);
});
