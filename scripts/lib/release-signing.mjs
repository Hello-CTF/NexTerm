// Pure release signing checks; must not import build-context.mjs (it reads the repo and env on import).
import crypto from "node:crypto";
import { parseReleaseVersion } from "./semver.mjs";

const KEYLESS_RELEASE_PROBLEMS = {
  agent: "agent release builds require NEXTERM_MINISIGN_PUBLIC_KEY: without it the agent refuses every self-upgrade",
  desktop: "desktop release builds require NEXTERM_MINISIGN_PUBLIC_KEY: without it the desktop refuses every in-app update",
};

export function releaseSigningKeyProblem({ kind, releaseVersion, publicKey }) {
  if (!Object.hasOwn(KEYLESS_RELEASE_PROBLEMS, kind)) return null;
  if (!releaseVersion || !parseReleaseVersion(releaseVersion)) return null;
  if (publicKey) return null;
  return KEYLESS_RELEASE_PROBLEMS[kind];
}

// minisign 2 marks its default SLH-DSA keys with "SL", in files of the same form and size.
const ED25519_KEYS_ONLY = 'is an SLH-DSA key, which minisign 2 creates by default, but every updater and agent reads Ed25519 keys only; create the key pair with "minisign -G -E -W"';

// Returns { key, problem }; empty input yields an empty key and no problem.
export function normalizeMinisignPublicKey(raw) {
  const configured = (raw || "").trim();
  if (!configured) return { key: "", problem: null };
  const lines = configured.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  if (lines.length === 2 && lines[0].startsWith("untrusted comment:")) lines.shift();
  if (lines.length !== 1) return { key: "", problem: "NEXTERM_MINISIGN_PUBLIC_KEY must be one Base64 public key or a two-line minisign public key file" };
  const encoded = lines[0];
  if (!/^[A-Za-z0-9+/]{56}$/.test(encoded)) return { key: "", problem: "NEXTERM_MINISIGN_PUBLIC_KEY must contain one 56-character Base64 minisign public key" };
  const decoded = Buffer.from(encoded, "base64");
  if (decoded.subarray(0, 2).toString() === "SL") return { key: "", problem: `NEXTERM_MINISIGN_PUBLIC_KEY ${ED25519_KEYS_ONLY}` };
  if (decoded.length !== 42 || decoded.subarray(0, 2).toString() !== "Ed" || decoded.toString("base64") !== encoded) {
    return { key: "", problem: "NEXTERM_MINISIGN_PUBLIC_KEY is not an Ed25519 minisign public key" };
  }
  return { key: encoded, problem: null };
}

// Finds only a key of the wrong kind; minisign itself judges the rest. The text never contains any part of the key.
export function minisignSecretKeyProblem(raw) {
  const encoded = (raw || "").trim().split(/\r?\n/).at(-1);
  return Buffer.from(encoded, "base64").subarray(0, 2).toString() === "SL" ? `NEXTERM_MINISIGN_PRIVATE_KEY ${ED25519_KEYS_ONLY}` : null;
}

export function minisignPublicKeyDigest(key) {
  return key ? crypto.createHash("sha256").update(key).digest("hex") : "";
}

export function agentManifestKeyProblems({ id, manifest, releaseVersion, expectedDigest }) {
  if (!id || !id.startsWith("agent-")) return [];
  const problems = [];
  const actual = manifest?.updater_public_key_sha256 || "";
  if (releaseVersion && parseReleaseVersion(releaseVersion)) {
    if (!expectedDigest) {
      problems.push("verifying an agent release binary requires NEXTERM_MINISIGN_PUBLIC_KEY");
      return problems;
    }
    if (!actual) problems.push("agent binary manifest records no updater public key SHA-256");
  }
  if (expectedDigest && actual && actual !== expectedDigest) {
    problems.push(`agent binary manifest updater public key SHA-256 ${JSON.stringify(actual)} does not match ${expectedDigest}`);
  }
  return problems;
}
