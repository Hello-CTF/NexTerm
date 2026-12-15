/** @vitest-environment jsdom */
// Shared compare row component: summary stats, status badges (including the desktop-only "undecryptable"),
// collapse interaction, read placeholders and hidden errors, empty-state text, no type badge rendered when kind is missing.
import { afterEach, describe, expect, it } from "vitest";
import { createElement } from "react";
import { clickButton, flush, mount, type MountedView } from "./features/reactTestUtils";
import { CompareDetails, compareRowTitle, compareSummary, type CompareRowView } from "../features/settings/syncCompareRows";

let mounted: MountedView | undefined;

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  document.body.replaceChildren();
});

const ROWS: CompareRowView[] = [
  { id: "a1", kind: "asset", name: "web-01", state: "remote-newer" },
  { id: "g1", kind: "group", name: "Production environment", state: "local-only" },
  { id: "c1", kind: "credential", name: "root 密码", state: "same" },
  { id: "u1", kind: "", name: "01ARZ3NDEKTSV4RRFFQ69G5FAV", state: "remote-undecryptable" },
];

function text(): string {
  return mounted?.container.textContent ?? "";
}

describe("compareSummary summary statistics", () => {
  it("covers loading, empty, different, and fully synchronized states", () => {
    expect(compareSummary(null)).toBe("Reading…");
    expect(compareSummary([])).toBe("Neither this device nor the server has anything to sync");
    expect(compareSummary(ROWS)).toBe("Assets 1 · Group 1 · Credentials 1 · Unrecognized data 1 — 3 differences");
    expect(compareSummary([{ id: "x", kind: "asset", name: "a", state: "same" }])).toBe("Assets 1 — All identical");
  });

  it("groups matching rows by category and hides internal tombstones when they match", () => {
    const rows: CompareRowView[] = [
      { id: "a1", kind: "asset", name: "web-01", state: "same" },
      { id: "a2", kind: "asset", name: "web-02", state: "same" },
      { id: "h1", kind: "known_host", name: "10.0.0.1:22", state: "same" },
      { id: "t1", kind: "tombstone", name: "01M4ZHMP33G12RV4KW43GPZZA1", state: "same" },
    ];
    const summary = compareSummary(rows);
    expect(summary).toBe("Assets 2 · Known hosts 1 — All identical");
    expect(summary).not.toContain("Deletion markers");
  });

  it("describes a differing tombstone plainly", () => {
    const summary = compareSummary([{ id: "t1", kind: "tombstone", name: "t1", state: "remote-deleted" }]);
    expect(summary).toBe("Deleted items 1 — 1 differences");
  });
});

describe("compareRowTitle", () => {
  it("demotes ids and internal keys to secondary text", () => {
    expect(compareRowTitle({ id: "a", kind: "asset", name: "web-01", state: "same" })).toEqual({ title: "web-01" });
    expect(compareRowTitle({ id: "01J0NEXTERMLOCALDEVICE0001", kind: "ai_grant", name: "01J0NEXTERMLOCALDEVICE0001 exec_commands", state: "local-only" }))
      .toEqual({ title: "AI authorizations", secondary: "01J0NEXTERMLOCALDEVICE0001 exec_commands" });
    expect(compareRowTitle({ id: "01M4ZHMP33G12RV4KW43GPZZA1", kind: "tombstone", name: "01M4ZHMP33G12RV4KW43GPZZA1", state: "remote-deleted" }))
      .toEqual({ title: "Deleted items", secondary: "01M4ZHMP33G12RV4KW43GPZZA1" });
    expect(compareRowTitle({ id: "01ARZ3NDEKTSV4RRFFQ69G5FAV", kind: "", name: "01ARZ3NDEKTSV4RRFFQ69G5FAV", state: "remote-undecryptable" }))
      .toEqual({ title: "Unrecognized data", secondary: "01ARZ3NDEKTSV4RRFFQ69G5FAV" });
    expect(compareRowTitle({ id: "k1", kind: "known_host", name: "103.164.32.105:10022", state: "local-only" }))
      .toEqual({ title: "103.164.32.105:10022" });
  });
});

describe("CompareDetails row rendering", () => {
  it("shows only the summary when collapsed and lists only differing rows after expanding", async () => {
    mounted = mount(createElement(CompareDetails, { rows: ROWS }));
    expect(text()).toContain("3 differences");
    expect(text()).not.toContain("web-01");

    clickButton(mounted.container, "Comparison details");
    await flush();
    expect(text()).toContain("web-01");
    expect(text()).toContain("Server is newer");
    expect(text()).toContain("Production environment");
    expect(text()).toContain("This machine only");
    expect(text()).toContain("Cannot decrypt");
    expect(text()).not.toContain("root 密码");
    expect(text()).not.toContain("In sync");
    expect(text()).toContain("Assets");
    expect(text()).toContain("Group");
  });

  it("lists no rows when everything matches", async () => {
    const rows: CompareRowView[] = [
      { id: "a1", kind: "asset", name: "web-01", state: "same" },
      { id: "t1", kind: "tombstone", name: "01M4ZHMP33G12RV4KW43GPZZA1", state: "same" },
    ];
    mounted = mount(createElement(CompareDetails, { rows }));
    clickButton(mounted.container, "Comparison details");
    await flush();
    expect(text()).toContain("Assets 1 — All identical");
    expect(text()).toContain("This device and the server are fully in sync. Nothing to do.");
    expect(text()).not.toContain("web-01");
    expect(text()).not.toContain("01M4ZHMP33G12RV4KW43GPZZA1");
    expect(mounted.container.querySelectorAll("div.border-b").length).toBe(0);
  });

  it("shows ids only as secondary text for differing internal objects", async () => {
    const rows: CompareRowView[] = [
      { id: "01M4ZHMP33G12RV4KW43GPZZA1", kind: "tombstone", name: "01M4ZHMP33G12RV4KW43GPZZA1", state: "remote-deleted" },
    ];
    mounted = mount(createElement(CompareDetails, { rows }));
    clickButton(mounted.container, "Comparison details");
    await flush();
    const row = mounted.container.querySelector<HTMLElement>("div.border-b");
    expect(row?.firstElementChild?.firstChild?.textContent).toBe("Deleted items");
    expect(row?.textContent).toContain("01M4ZHMP33G12RV4KW43GPZZA1");
  });

  it("does not render a type badge for rows with an empty kind (undecryptable cloud objects)", async () => {
    mounted = mount(createElement(CompareDetails, { rows: ROWS }));
    clickButton(mounted.container, "Comparison details");
    await flush();
    const undecryptable = [...mounted.container.querySelectorAll<HTMLElement>("div.border-b")].find((d) =>
      d.textContent?.includes("01ARZ3NDEKTSV4RRFFQ69G5FAV"),
    );
    if (!undecryptable) throw new Error("undecryptable row not found");
    expect(undecryptable.textContent).not.toContain("Assets");
    expect(undecryptable.title).toContain("Does not match the current data key");
  });

  it("shows a loading placeholder for null rows and hides it on error", async () => {
    mounted = mount(createElement(CompareDetails, { rows: null }));
    expect(text()).toContain("Reading…");
    clickButton(mounted.container, "Comparison details");
    await flush();
    expect(text()).toContain("Reading data from this device and the server…");

    mounted.unmount();
    mounted = mount(createElement(CompareDetails, { rows: null, error: true }));
    clickButton(mounted.container, "Comparison details");
    await flush();
    expect(text()).not.toContain("Reading data from this device and the server…");
  });

  it("shows the empty-state message after expanding an empty row array", async () => {
    mounted = mount(createElement(CompareDetails, { rows: [] }));
    clickButton(mounted.container, "Comparison details");
    await flush();
    expect(text()).toContain("Neither this device nor the server has anything to sync.");
  });
});
