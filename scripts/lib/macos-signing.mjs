// macOS code signatures of the standalone command-line programs (device agent and persistent terminal component).
//
// macOS remembers a granted permission (files, Full Disk Access, local network) for a program's code requirement. The
// signature the Go linker writes is ad-hoc: its requirement is the hash of that one build, so every update looks like
// another program, the grant stops matching, and a prompt nobody can answer blocks the remote terminal. One
// certificate and one fixed identifier keep the requirement the same across updates.
//
// The checks parse the Mach-O file directly, so they also run on the Linux jobs that package the programs.
// Must not import build-context.mjs (it reads the repo and env on import).
import fs from "node:fs";

// Shared by both programs: the helper store may start either one from the same path, and a grant names path and
// requirement together. Changing it makes every user grant the permissions again.
export const DARWIN_TOOL_IDENTIFIER = "com.nexterm.agent";
export const DARWIN_TOOL_KINDS = ["agent", "helper"];

const LC_CODE_SIGNATURE = 0x1d;
const CS_ADHOC = 0x2;
const SLOT_CODE_DIRECTORY = 0;
const SLOT_CMS = 0x10000;
const MAGIC_SUPERBLOB = 0xfade0cc0;
const MAGIC_CODE_DIRECTORY = 0xfade0c02;

// macSigningRequired reports whether this build must carry the release certificate.
export function macSigningRequired(env = process.env) {
  return env.NEXTERM_MACOS_SIGNING === "true";
}

// No hardened runtime: terminals run as children of these programs, and a hardened program without the matching
// entitlements makes macOS refuse automation, camera and microphone to those children without asking.
export function darwinToolSignArgs(identity, file) {
  const args = ["--force", "--sign", identity || "-", "--identifier", DARWIN_TOOL_IDENTIFIER];
  if (identity && identity !== "-") args.push("--timestamp");
  return [...args, file];
}

// readMachOSignature returns { adhoc, identifier, cms } of a thin 64-bit Mach-O file, or null when it is unsigned.
export function readMachOSignature(file) {
  const data = fs.readFileSync(file);
  if (data.length < 32 || data.readUInt32LE(0) !== 0xfeedfacf) throw new Error(`${file} is not a 64-bit Mach-O file`);
  let offset = 32;
  let start = 0;
  for (let index = data.readUInt32LE(16); index > 0; index -= 1) {
    if (data.readUInt32LE(offset) === LC_CODE_SIGNATURE) start = data.readUInt32LE(offset + 8);
    offset += data.readUInt32LE(offset + 4);
  }
  if (!start) return null;
  if (data.readUInt32BE(start) !== MAGIC_SUPERBLOB) throw new Error(`${file} has a malformed code signature`);
  const signature = { adhoc: true, identifier: "", cms: false };
  for (let index = data.readUInt32BE(start + 8) - 1; index >= 0; index -= 1) {
    const slot = data.readUInt32BE(start + 12 + index * 8);
    const blob = start + data.readUInt32BE(start + 16 + index * 8);
    if (slot === SLOT_CODE_DIRECTORY) {
      if (data.readUInt32BE(blob) !== MAGIC_CODE_DIRECTORY) throw new Error(`${file} has a malformed code directory`);
      signature.adhoc = (data.readUInt32BE(blob + 12) & CS_ADHOC) !== 0;
      const name = blob + data.readUInt32BE(blob + 20);
      signature.identifier = data.toString("utf8", name, data.indexOf(0, name));
    }
    // codesign writes an empty CMS wrapper (8 bytes) for ad-hoc signatures.
    if (slot === SLOT_CMS) signature.cms = data.readUInt32BE(blob + 4) > 8;
  }
  return signature;
}

// darwinToolSignatureProblems lists why file would lose its macOS permissions on the next update.
export function darwinToolSignatureProblems(file) {
  let signature;
  try {
    signature = readMachOSignature(file);
  } catch (error) {
    return [error.message];
  }
  if (!signature) return [`${file} has no code signature`];
  const problems = [];
  if (signature.identifier !== DARWIN_TOOL_IDENTIFIER) problems.push(`code signature identifier ${JSON.stringify(signature.identifier)} is not ${DARWIN_TOOL_IDENTIFIER}`);
  if (signature.adhoc || !signature.cms) problems.push("code signature is ad-hoc; macOS would drop granted permissions on every update");
  return problems;
}

// requiredSignatureProblems is darwinToolSignatureProblems for the files it applies to when release signing is on.
export function requiredSignatureProblems({ file, kind, goos, env = process.env }) {
  if (goos !== "darwin" || !DARWIN_TOOL_KINDS.includes(kind) || !macSigningRequired(env)) return [];
  return darwinToolSignatureProblems(file);
}
