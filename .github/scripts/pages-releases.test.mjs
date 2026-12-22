import assert from "node:assert/strict";
import test from "node:test";
import { buildReleaseIndex, MAX_RELEASES } from "./pages-releases.mjs";

const asset = (name) => ({ id: 1, name, size: 10, browser_download_url: `https://github.com/o/r/releases/download/v1/${name}`, uploader: {} });
const release = (tag, publishedAt, extra = {}) => ({
  id: 1, tag_name: tag, name: tag, body: "notes", html_url: `https://github.com/o/r/releases/tag/${tag}`,
  draft: false, prerelease: tag.includes("-rc."), published_at: publishedAt, author: {}, assets: [asset("SHA256SUMS")], ...extra,
});

test("keeps published releases newest first with only the decoded fields", () => {
  const index = buildReleaseIndex([
    release("v1.0.0", "2026-01-01T00:00:00Z"),
    release("v1.2.0-rc.1", "2026-03-01T00:00:00Z"),
    release("v1.1.0", "2026-02-01T00:00:00Z"),
  ]);
  assert.deepEqual(index.map((entry) => entry.tag_name), ["v1.2.0-rc.1", "v1.1.0", "v1.0.0"]);
  assert.deepEqual(Object.keys(index[0]).sort(), ["assets", "body", "draft", "html_url", "name", "prerelease", "published_at", "tag_name"]);
  assert.deepEqual(index[1].assets, [{ name: "SHA256SUMS", size: 10, browser_download_url: "https://github.com/o/r/releases/download/v1/SHA256SUMS" }]);
  assert.equal(index[0].prerelease, true);
  assert.equal(index[1].prerelease, false);
});

test("drops drafts and unpublished entries", () => {
  const index = buildReleaseIndex([
    release("v2.0.0", null, { draft: true }),
    release("v1.9.0", "2026-05-01T00:00:00Z", { draft: true }),
    release("v1.0.0", "2026-01-01T00:00:00Z"),
  ]);
  assert.deepEqual(index.map((entry) => entry.tag_name), ["v1.0.0"]);
});

test("caps the index", () => {
  const releases = Array.from({ length: MAX_RELEASES + 5 }, (_, i) => release(`v1.0.${i}`, new Date(Date.UTC(2026, 0, 1) + i * 1000).toISOString()));
  const index = buildReleaseIndex(releases);
  assert.equal(index.length, MAX_RELEASES);
  assert.equal(index[0].tag_name, `v1.0.${MAX_RELEASES + 4}`);
});

test("refuses an empty or malformed listing", () => {
  assert.throws(() => buildReleaseIndex([]), /no published release/);
  assert.throws(() => buildReleaseIndex([release("v1.0.0", null, { draft: true })]), /no published release/);
  assert.throws(() => buildReleaseIndex({ message: "Bad credentials" }), /not a JSON array/);
});
