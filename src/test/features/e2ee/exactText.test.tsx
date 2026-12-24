/** @vitest-environment jsdom */

import { createElement } from "react";
import { describe, expect, it } from "vitest";
import { exactName, punycode, visibleParts } from "../../../features/e2ee/exactText";
import { reviewFieldText } from "../../../features/e2ee/reviewFields";
import { itemName } from "../../../features/e2ee/serverData";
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

describe("names and addresses", () => {
  it("marks what is invisible inside a sentence as well", () => {
    expect(exactName("db\u202E\nprod")).toBe("db[U+202E][\\n]prod");
    const item = { kind: "hosts", id: "1", hash: "h", name: "a\u200Bb" };
    expect(itemName(item)).toBe("a[U+200B]b");
    expect(itemName({ ...item, name: "你好" })).toBe("你好");
  });

  it.each([
    ["example.com", ""], ["10.0.0.1:22", ""], ["[::1]:22", ""], ["not a host é", ""],
    ["ex\u0430mple.com", "xn--exmple-4nf.com"], ["münchen.example:2222", "xn--mnchen-3ya.example"],
    ["https://me@münchen.example:8443/v1?q=é", "xn--mnchen-3ya.example"], ["https://example.com/é", ""], ["gate é (gate.example:22)", ""], ["gate (münchen.example:22)", "xn--mnchen-3ya.example"],
  ])("shows how %s is looked up", (address, looked) => expect(punycode(address)).toBe(looked));

  it("adds the form that is looked up to a known host", () => {
    expect(itemName({ kind: "known_hosts", id: "1", hash: "h", name: "münchen.example" })).toBe("münchen.example (xn--mnchen-3ya.example)");
  });
});

describe("what a field can do", () => {
  // The names of internal/sync/e2ee_workspace_review.go that this version explains.
  it.each(["proxyCommand", "startupCommand", "initialCommand", "shell", "shellArgs", "env", "envText", "agentSocket", "forwardAgent", "autoAcceptUnknownHost",
    "acceptInvalidCerts", "insecureSkipVerify", "caCert", "caData", "caFile", "serverName", "tlsServerName", "tls-server-name", "tls", "auth", "exec", "exec.env", "auth-provider", "certificate-authority", "tokenFile", "client-certificate", "client-key", "as", "insecure-skip-tls-verify", "cwd", "PROXYCOMMAND", "legacyTLS", "aiRead", "pattern", "state", "keys", "description", "body", "disabled"])("explains %s", (field) => {
    expect(reviewFieldText(field)!.label).not.toBe("");
    expect(reviewFieldText(field)!.effect).not.toBe("");
  });

  it("claims nothing about a name it does not know", () => {
    for (const field of ["future", "constructor", "tls.future"]) expect(reviewFieldText(field)).toBeNull();
  });
});
