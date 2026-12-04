/** @vitest-environment jsdom */

import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { installCompiledCSS } from "./lib/cssom";

let installed: HTMLStyleElement;

beforeAll(async () => {
  installed = await installCompiledCSS("src/styles.css");
});

afterAll(() => installed?.remove());

afterEach(() => document.body.replaceChildren());

function place(html: string): HTMLElement {
  const host = document.createElement("div");
  host.innerHTML = html;
  document.body.append(host);
  return host;
}

// user-select is not inherited: a descendant without its own rule computes to auto and follows its parent, so the
// assertions read the element that carries the rule.
function selectable(host: HTMLElement, selector: string): string {
  return getComputedStyle(host.querySelector(selector)!).getPropertyValue("user-select");
}

describe("text selection in the app chrome", () => {
  it("keeps tabs, toolbar controls, tree rows and menus from being selected like page text", () => {
    const host = place(`
      <div class="nx-tabstrip" role="tablist"><button class="nx-tab" role="tab" id="tab"><span>prod</span></button></div>
      <div class="nx-toolbar" id="toolbar"><span>Files</span><button class="nx-btn" id="save">Save</button></div>
      <div class="nx-row" id="row"><span class="nx-row-name">a.txt</span></div>
      <div class="nx-menu" role="menu"><div role="menuitem" id="item">Copy</div></div>
      <div class="nx-panel-head" id="panel-head">AI</div>
      <div class="nx-segment" id="segment"><span>CPU</span></div>
      <nav id="nav"><span>Settings</span></nav>
    `);
    for (const selector of ["#tab", "#toolbar", "#save", "#row", "#item", "#panel-head", "#segment", "#nav"]) {
      expect(selectable(host, selector), selector).toBe("none");
    }
  });

  it("keeps a toolbar path, a standalone hint and edit fields selectable inside the chrome", () => {
    const host = place(`
      <div class="nx-toolbar">
        <span class="nx-toolbar-title" id="path">/etc/nginx/nginx.conf</span>
        <input id="field" />
      </div>
      <p class="nx-hint" id="hint">curl -fsSL https://example.test/install.sh | sh</p>
      <button class="nx-btn"><span class="nx-hint" id="button-hint">hint</span></button>
    `);
    expect(selectable(host, "#path")).toBe("text");
    expect(selectable(host, "#field")).toBe("text");
    expect(selectable(host, "#hint")).toBe("text");
    expect(selectable(host, "#button-hint")).not.toBe("text");
  });

  it("leaves content such as AI replies and table cells at the default", () => {
    const host = place(`
      <div class="nx-md" id="reply"><p>answer</p></div>
      <table class="nx-table"><thead id="head"><tr><th>id</th></tr></thead><tbody><tr><td id="cell">42</td></tr></tbody></table>
    `);
    expect(selectable(host, "#reply")).not.toBe("none");
    expect(selectable(host, "#cell")).not.toBe("none");
    expect(selectable(host, "#head")).toBe("none");
  });
});
