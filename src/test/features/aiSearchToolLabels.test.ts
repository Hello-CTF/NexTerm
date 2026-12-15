import { describe, expect, it } from "vitest";
import { toolLabel } from "../../features/ai/panel/aiConfirmLabels";
import { toolCategory } from "../../features/ai/toolGroups";

describe("search tool labels", () => {
  it("names the search tools in words instead of raw tool names", () => {
    expect(toolLabel("find_files")).toBe("Find files");
    expect(toolLabel("grep_files")).toBe("Search file contents");
    expect(toolLabel("unknown_tool")).toBe("unknown_tool");
  });

  it("groups every search tool under search", () => {
    for (const name of ["find_files", "grep_files"]) expect(toolCategory(name)).toBe("search");
  });
});
