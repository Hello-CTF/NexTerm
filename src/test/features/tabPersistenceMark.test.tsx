/** @vitest-environment jsdom */

import { afterEach, describe, expect, it } from "vitest";
import { createElement } from "react";
import { mount, type MountedView } from "./reactTestUtils";
import { TabPersistenceMark, tabTooltip } from "../../app/workspace/tabStrip";
import type { AppTab } from "../../app/store";

const mounted: MountedView[] = [];

afterEach(() => {
  while (mounted.length) mounted.pop()?.unmount();
});

function terminal(patch: Partial<AppTab> = {}): AppTab {
  return { id: "t1", kind: "terminal", title: "终端 1", sessionId: "s1", closable: true, ...patch };
}

function mark(tab: AppTab): Element | null {
  const view = mount(createElement(TabPersistenceMark, { tab }));
  mounted.push(view);
  return view.container.querySelector('[role="img"]');
}

describe("tab persistence mark", () => {
  it("marks only a live terminal that is explicitly not durable", () => {
    const icon = mark(terminal({ durable: false }));
    expect(icon?.getAttribute("aria-label")).toBe("Temporary terminal: the process ends when the tab is closed or the connection drops");
    expect(icon?.textContent).toBe("Temporary");
    expect(mark(terminal({ durable: false, exited: true }))).toBeNull();
    expect(mark(terminal({ durable: false, dead: true }))).toBeNull();
  });

  it("leaves durable, unknown and non-terminal tabs unmarked", () => {
    expect(mark(terminal({ durable: true }))).toBeNull();
    expect(mark(terminal())).toBeNull();
    expect(mark(terminal({ regularReason: "Persistent terminal component unavailable: failed to create a persistent terminal, using a temporary terminal instead" }))).toBeNull();
    expect(mark({ id: "f1", kind: "files", title: "Files", closable: true, durable: false })).toBeNull();
  });

  it("keeps the full regular reason in the tab tooltip", () => {
    expect(tabTooltip(terminal({ regularReason: "Persistent terminal component unavailable: failed to create a persistent terminal, using a temporary terminal instead" }), false)).toBe(
      "终端 1 (Temporary terminal: Persistent terminal component unavailable: failed to create a persistent terminal, using a temporary terminal instead)",
    );
    expect(tabTooltip(terminal({ durable: true }), false)).toContain("Persistent terminal");
    expect(tabTooltip(terminal({ durable: false }), false)).toContain("Temporary terminal");
    expect(tabTooltip(terminal(), false)).toBe("终端 1");
  });

  it("prefers the pane's live note and names a dismissed failure", () => {
    const tab = terminal({ regularReason: "Preparing persistent terminal component" });
    expect(tabTooltip(tab, false, { note: "Temporary terminal: the persistent terminal is ready; new terminals will be persistent terminals" })).toBe(
      "终端 1 (Temporary terminal: the persistent terminal is ready; new terminals will be persistent terminals)",
    );
    const failed = tabTooltip(tab, false, { note: "Temporary terminal: Persistent terminal component unavailable: x", failureMark: "This tab is a temporary terminal (Persistent terminal component unavailable: x). Its processes end when it disconnects." });
    expect(failed).toContain("This tab is a temporary terminal (Persistent terminal component unavailable: x)");
    expect(failed).not.toContain("Preparing persistent terminal component");
  });
});
