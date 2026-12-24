/** @vitest-environment jsdom */

import { createElement } from "react";
import { describe, expect, it } from "vitest";
import { visibleParts } from "../../../features/e2ee/exactText";
import { reviewFieldText } from "../../../features/e2ee/reviewFields";
import { VisibleText } from "../../../features/e2ee/VisibleText";
import { mount } from "../reactTestUtils";

const marks = (text: string) => visibleParts(text).map((part) => ("text" in part ? part.text : `[${part.mark}${part.count > 1 ? ` x${part.count}` : ""}]`)).join("");

describe("a text that must not hide anything", () => {
  it.each([
    ["an ordinary command", "ssh -W %h:%p jump", "ssh -W %h:%p jump"],
    ["line breaks and tabs", "true\nrm -rf x\r\ty", "true[\\n]rm -rf x[\\r][\\t]y"],
    ["marks that turn the direction", "echo \u202Efdp\u2066", "echo [U+202E]fdp[U+2066]"],
    ["invisible characters", "a\u200Bb\uFEFF\u00AD\u3164", "a[U+200B]b[U+FEFF][U+00AD][U+3164]"],
    ["tag characters", "a\u{E0041}", "a[U+E0041]"],
    ["other spaces", "a\u00A0b\u3000", "a[U+00A0]b[U+3000]"],
    ["a run of spaces that moves the rest away", `a    b${" ".repeat(40)}c`, "a    b[space x40]c"],
    ["escape sequences", "\u001b[8m", "[U+001B][8m"],
    ["half of a character", "a\uD800b", "a[U+D800]b"],
    ["letters of other scripts", "echo 你好 שלום é", "echo 你好 שלום é"],
  ])("shows %s", (_, text, shown) => expect(marks(text)).toBe(shown));

  it("keeps the order of the characters and says that there are marks", () => {
    const view = mount(createElement(VisibleText, { text: "x\u202Ey", block: true }));
    expect(view.container.querySelector("code")!.getAttribute("dir")).toBe("ltr");
    expect(view.container.textContent).toContain("xU+202Ey");
    expect(view.container.textContent).toContain("normally invisible");
    view.unmount();
  });
});

describe("what a field can do", () => {
  // The names of internal/sync/e2ee_workspace_review.go that this version explains.
  it.each(["proxyCommand", "startupCommand", "initialCommand", "shell", "shellArgs", "env", "envText", "agentSocket", "forwardAgent", "autoAcceptUnknownHost",
    "acceptInvalidCerts", "tls.insecureSkipVerify", "tls.mode", "mode", "cwd", "PROXYCOMMAND", "legacyTLS", "aiRead", "pattern", "state", "keys", "description", "body", "disabled"])("explains %s", (field) => {
    expect(reviewFieldText(field)!.label).not.toBe(field);
    expect(reviewFieldText(field)!.effect).not.toBe("");
  });

  it("claims nothing about a name it does not know", () => {
    for (const field of ["future", "constructor", "tls.future"]) expect(reviewFieldText(field)).toBeNull();
  });
});
