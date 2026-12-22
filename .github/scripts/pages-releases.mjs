#!/usr/bin/env node
// Writes the release index the Pages site serves at /releases.json. The desktop updater and the download page read
// it when the anonymous GitHub API is rate limited, so it has the API's release list shape, limited to the fields
// they decode: published releases only, newest first, at most 100. The updater still verifies every package
// against the release's minisign-signed SHA256SUMS, so the index only says where to look.
//
// Usage: GITHUB_TOKEN=... GITHUB_REPOSITORY=owner/repo node .github/scripts/pages-releases.mjs <output file>
// Fails without writing when the API request fails or lists no published release, so a deploy never publishes an
// empty index.
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

export const MAX_RELEASES = 100;

// buildReleaseIndex keeps the published releases of an API listing, newest first, with only the decoded fields.
export function buildReleaseIndex(releases) {
  if (!Array.isArray(releases)) throw new Error("the releases response is not a JSON array");
  const published = releases
    .filter((release) => release && release.draft === false && typeof release.tag_name === "string" && release.published_at)
    .map((release, index) => ({ release, index, time: Date.parse(release.published_at) }))
    .sort((a, b) => (b.time - a.time) || (a.index - b.index))
    .slice(0, MAX_RELEASES)
    .map(({ release }) => ({
      tag_name: release.tag_name,
      name: release.name ?? "",
      body: release.body ?? "",
      html_url: release.html_url ?? "",
      published_at: release.published_at,
      draft: false,
      prerelease: release.prerelease === true,
      assets: (release.assets ?? []).map((asset) => ({
        name: asset.name,
        size: asset.size,
        browser_download_url: asset.browser_download_url,
      })),
    }));
  if (published.length === 0) throw new Error("the releases response lists no published release");
  return published;
}

async function main() {
  const [output] = process.argv.slice(2);
  if (!output) throw new Error("usage: pages-releases.mjs <output file>");
  const repository = process.env.GITHUB_REPOSITORY;
  if (!repository) throw new Error("GITHUB_REPOSITORY is required");
  const token = process.env.GITHUB_TOKEN || process.env.GH_TOKEN;
  if (!token) throw new Error("GITHUB_TOKEN or GH_TOKEN is required");
  const apiBase = (process.env.GITHUB_API_URL || "https://api.github.com").replace(/\/+$/, "");
  const response = await fetch(`${apiBase}/repos/${repository}/releases?per_page=${MAX_RELEASES}`, {
    headers: { Accept: "application/vnd.github+json", Authorization: `Bearer ${token}`, "X-GitHub-Api-Version": "2022-11-28" },
    signal: AbortSignal.timeout(60_000),
  });
  if (!response.ok) throw new Error(`GitHub Releases API returned ${response.status} ${response.statusText}`);
  const index = buildReleaseIndex(await response.json());
  fs.mkdirSync(path.dirname(path.resolve(output)), { recursive: true });
  fs.writeFileSync(output, `${JSON.stringify(index)}\n`);
  process.stdout.write(`pages-releases: wrote ${index.length} releases to ${output}, newest ${index[0].tag_name}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch((error) => {
    console.error(`pages-releases: ${error.message}`);
    process.exit(1);
  });
}
