import { readdirSync } from "node:fs";
import { expect, it } from "vitest";

function files(folder: string): string[] {
  return readdirSync(folder, { withFileTypes: true }).flatMap((entry) => {
    const path = `${folder}/${entry.name}`;
    return entry.isDirectory() ? files(path) : [path];
  });
}

// macOS and Windows file systems ignore case, so "./Voice" and "./voice" resolve to the same module there and the
// build fails, while Linux CI keeps them apart.
it("has no two modules whose paths differ only in case", () => {
  const seen = new Map<string, string>();
  const clashes: string[] = [];
  for (const file of files("src")) {
    if (!/\.tsx?$/.test(file)) continue;
    const module = file.replace(/(\.d)?\.tsx?$/, "");
    const other = seen.get(module.toLowerCase());
    if (other && other !== module) clashes.push(`${other} / ${module}`);
    seen.set(module.toLowerCase(), module);
  }
  expect(clashes).toEqual([]);
});
