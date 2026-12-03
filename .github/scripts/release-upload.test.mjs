import { test } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { releaseArtifacts } from "./release-artifacts.mjs";

const script = path.join(path.dirname(fileURLToPath(import.meta.url)), "release-upload.mjs");
const version = "9.9.9-rc.1";
const tag = `v${version}`;
const names = [...releaseArtifacts(version).keys(), "SHA256SUMS", "SHA256SUMS.minisig", "SHA256SUMS.minisign.pub"];

// fakeGitHub keeps one draft release. Each asset in `flaky` is stored on its first POST, which then answers 502 (as a
// gateway timeout that still lands the upload), and the asset it stored stays out of listings for `listLag` list calls.
function fakeGitHub({ flaky, listLag }) {
  const assets = new Map();
  let nextId = 1;
  const seenPost = new Set();
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://localhost");
    const json = (status, body) => {
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(body === undefined ? "" : JSON.stringify(body));
    };
    const chunks = [];
    req.on("data", (chunk) => chunks.push(chunk));
    req.on("end", () => {
      const base = `http://127.0.0.1:${server.address().port}`;
      const release = { id: 1, draft: true, prerelease: true, tag_name: tag, upload_url: `${base}/upload/1/assets{?name,label}` };
      if (req.method === "GET" && url.pathname === `/repos/o/r/releases/tags/${tag}`) return json(404, { message: "Not Found" });
      if (req.method === "GET" && url.pathname === "/repos/o/r/releases") return json(200, [release]);
      if (req.method === "POST" && url.pathname === "/repos/o/r/releases") return json(201, release);
      if (req.method === "PATCH" && url.pathname === "/repos/o/r/releases/1") return json(200, release);
      if (req.method === "GET" && url.pathname === "/repos/o/r/releases/1") return json(200, release);
      if (req.method === "GET" && url.pathname === "/repos/o/r/releases/1/assets") {
        const visible = [];
        for (const asset of assets.values()) {
          if (asset.hiddenLists > 0) asset.hiddenLists -= 1;
          else visible.push({ id: asset.id, name: asset.name, state: "uploaded" });
        }
        return json(200, visible);
      }
      const deleted = url.pathname.match(/^\/repos\/o\/r\/releases\/assets\/(\d+)$/);
      if (req.method === "DELETE" && deleted) {
        for (const [name, asset] of assets) if (asset.id === Number(deleted[1])) assets.delete(name);
        return json(204);
      }
      if (req.method === "POST" && url.pathname === "/upload/1/assets") {
        const name = url.searchParams.get("name");
        if (assets.has(name)) return json(422, { message: "Validation Failed", errors: [{ resource: "ReleaseAsset", code: "already_exists", field: "name" }] });
        if (flaky.has(name) && !seenPost.has(name)) {
          seenPost.add(name);
          assets.set(name, { id: nextId++, name, hiddenLists: listLag });
          return json(502, { message: "Bad Gateway" });
        }
        assets.set(name, { id: nextId++, name, hiddenLists: 0 });
        return json(201, { id: assets.get(name).id, name });
      }
      json(404, { message: `unhandled ${req.method} ${url.pathname}` });
    });
  });
  return { server, assets };
}

function runUpload(apiBase, directory) {
  return new Promise((resolve) => {
    const child = spawn(process.execPath, [script, directory, "--retry-base-ms", "1", "--concurrency", "4"], {
      env: {
        ...process.env,
        NEXTERM_RELEASE_VERSION: version,
        GITHUB_REF_NAME: tag,
        GITHUB_REPOSITORY: "o/r",
        GITHUB_TOKEN: "test-token",
        GITHUB_API_URL: apiBase,
      },
    });
    let output = "";
    child.stdout.on("data", (chunk) => { output += chunk; });
    child.stderr.on("data", (chunk) => { output += chunk; });
    child.on("close", (code) => resolve({ code, output }));
  });
}

test("an upload stored behind a 5xx and hidden by a lagging asset list still completes", async () => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "release-upload-"));
  try {
    for (const name of names) fs.writeFileSync(path.join(directory, name), `content of ${name}`);
    fs.writeFileSync(path.join(directory, "release-body.md"), "notes\n");
    const flaky = new Set(names.slice(0, 4));
    const { server, assets } = fakeGitHub({ flaky, listLag: 2 });
    await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
    try {
      const { code, output } = await runUpload(`http://127.0.0.1:${server.address().port}`, directory);
      assert.equal(code, 0, output);
      assert.deepEqual([...assets.keys()].sort(), [...names].sort());
    } finally {
      server.close();
    }
  } finally {
    fs.rmSync(directory, { recursive: true, force: true });
  }
});
