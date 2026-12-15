import { describe, expect, it } from "vitest";
import { describeForwardError } from "../../features/forward/forwardErrors";
import { regexErrorNotice } from "../../features/logs/mergedLog";

describe("describeForwardError", () => {
  it("explains an occupied port and keeps the original text", () => {
    const text = describeForwardError(new Error("listen tcp 127.0.0.1:8080: bind: address already in use"), 8080);
    expect(text).toContain("Port 8080 is already in use by another program. Choose a different port.");
    expect(text).toContain("address already in use");
  });
  it("explains a permission problem", () => {
    expect(describeForwardError(new Error("bind: permission denied"), 80)).toContain("No permission to use Port 80");
  });
  it("passes other errors through", () => {
    expect(describeForwardError(new Error("boom"), 1)).toBe("boom");
  });
});

describe("regexErrorNotice", () => {
  it("leads with plain words and ends with the detail", () => {
    const text = regexErrorNotice("Unterminated group");
    expect(text.startsWith("The regular expression is invalid")).toBe(true);
    expect(text).toContain("Unterminated group");
  });
});
