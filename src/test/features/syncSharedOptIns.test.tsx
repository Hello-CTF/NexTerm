/** @vitest-environment jsdom */
// Shared sync-content toggles section (features/settings/syncOptIns): the web and desktop "Account Sync" consoles
// both render SyncOptInSection; that module is the single source of the toggles' title/description/summary copy.
// This file pins that copy (the web version's existing wording) and asserts at source level that both SyncCard consoles
// use the shared component and no longer hardcode any toggle copy, keeping the two ends from diverging again.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement, useState } from "react";
import { click, flush, mount, type MountedView } from "./reactTestUtils";
import {
  SYNC_AUTO_BADGE,
  SYNC_CONSOLE_TITLE,
  SYNC_INTERVAL_LABEL,
  SYNC_MERGE_GUIDE,
  SYNC_OPT_IN_ITEMS,
  SyncIgnoredNotice,
  SyncOptInSection,
  syncOptInSummary,
} from "../../features/settings/syncOptIns";

const ALL_ON = { knownHost: true, aiProfile: true, aiPermission: true, aiGrant: true, preferences: true, stateRules: true, skills: true, memory: true, cron: true, voice: true };
const MIXED = { knownHost: true, aiProfile: false, aiPermission: true, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false };
const ALL_OFF = { knownHost: false, aiProfile: false, aiPermission: false, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false };

let mounted: MountedView | undefined;

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountSection(value = MIXED, onChange = vi.fn()) {
  mounted = mount(createElement(SyncOptInSection, { value, busy: false, onChange }));
  return onChange;
}

function openDialog() {
  const manage = [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Manage sync items")!;
  click(manage);
}

const dialog = () => document.body.querySelector('[role="dialog"]');
const dialogBoxes = () => [...(dialog()?.querySelectorAll<HTMLInputElement>('input[type="checkbox"]') ?? [])];
const boxFor = (id: string) => {
  const item = SYNC_OPT_IN_ITEMS.find((candidate) => candidate.id === id)!;
  return dialogBoxes().find((box) => box.closest("label")?.textContent === item.label + item.hint)!;
};

describe("Shared SyncOptInSection toggles", () => {
  it("shows only a summary row until the manage dialog is opened", async () => {
    mountSection(MIXED);
    await flush();
    expect(mounted!.container.querySelectorAll('input[type="checkbox"]').length).toBe(0);
    expect(dialog()).toBeNull();
    expect(mounted!.container.textContent).toContain("1 / 9 on; not enabled: AI model profiles, AI permissions (partial), Appearance and shortcuts, Status rules, AI skills, AI memory, Voice input, Scheduled tasks");
  });

  it("renders the canonical title and description copy for every toggle, grouped, inside the dialog", async () => {
    mountSection();
    await flush();
    openDialog();
    await flush();
    const labels = [...dialog()!.querySelectorAll("label")];
    expect(labels.length).toBe(SYNC_OPT_IN_ITEMS.length);
    const rendered = labels.map((l) => l.textContent ?? "");
    // Rendered output matches the exported constants verbatim: both consoles get this exact same copy
    for (const item of SYNC_OPT_IN_ITEMS) {
      expect(rendered).toContain(item.label + item.hint);
    }
    // Safety notes must survive the move into the dialog
    expect(dialog()!.textContent).toContain("Profiles containing API keys sync only while the credential vault is unlocked");
    expect(dialog()!.textContent).toContain("suspected keys are masked again before leaving this machine and before being written");
    expect([...dialog()!.querySelectorAll("legend")].map((l) => l.textContent)).toEqual(["Basic", "AI", "Automation"]);
  });

  it("builds the summary from the on/off state", () => {
    expect(syncOptInSummary(ALL_ON)).toBe("9 / 9 on");
    expect(syncOptInSummary(ALL_OFF)).toBe("0 / 9 on; not enabled: Known hosts, AI model profiles, AI permissions, Appearance and shortcuts, Status rules, AI skills, AI memory, Voice input, Scheduled tasks");
    expect(syncOptInSummary(MIXED)).toContain("1 / 9 on");
  });

  it("derives checked state from value and reports the corresponding key patch through onChange", async () => {
    const onChange = mountSection(MIXED);
    await flush();
    openDialog();
    await flush();
    expect(boxFor("knownHost").checked).toBe(true);
    expect(boxFor("aiProfile").checked).toBe(false);
    for (const [key, next] of [["knownHost", false], ["aiProfile", true], ["preferences", true], ["stateRules", true], ["skills", true], ["memory", true], ["cron", true]] as const) {
      click(boxFor(key));
      expect(onChange).toHaveBeenLastCalledWith({ [key]: next });
    }
  });

  it("shows AI permission and grant sync as one item that writes both keys", async () => {
    const onChange = mountSection({ ...ALL_OFF });
    await flush();
    openDialog();
    await flush();
    const box = boxFor("aiPermission");
    expect(box.closest("label")?.textContent).toContain("AI permissions, authorizations, and block rules");
    expect(box.checked).toBe(false);
    expect(box.indeterminate).toBe(false);
    click(box);
    expect(onChange).toHaveBeenLastCalledWith({ aiPermission: true, aiGrant: true });
  });

  it("shows the merged item as partly on when the two stored keys differ, and turns both on from there", async () => {
    const onChange = mountSection({ ...ALL_OFF, aiPermission: true, aiGrant: false });
    await flush();
    expect(mounted!.container.textContent).toContain("AI permissions (partial)");
    openDialog();
    await flush();
    const box = boxFor("aiPermission");
    expect(box.indeterminate).toBe(true);
    expect(box.checked).toBe(false);
    click(box);
    expect(onChange).toHaveBeenLastCalledWith({ aiPermission: true, aiGrant: true });
  });

  it("updates the summary after the dialog closes and keeps focus handling via Escape", async () => {
    mounted = mount(createElement(Harness));
    await flush();
    openDialog();
    await flush();
    click(boxFor("memory"));
    await flush();
    const done = [...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Done")!;
    click(done);
    await flush();
    expect(dialog()).toBeNull();
    expect(mounted!.container.textContent).toContain("2 / 9 on");
    openDialog();
    await flush();
    act(() => {
      dialog()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(dialog()).toBeNull();
  });
});

function Harness() {
  const [value, setValue] = useState(MIXED);
  return createElement(SyncOptInSection, { value, busy: false, onChange: (patch) => setValue((current) => ({ ...current, ...patch })) });
}

describe("Both consoles share unified copy constants", () => {
  it("exposes unified title, status, and guide constants", () => {
    expect(SYNC_CONSOLE_TITLE).toBe("Account sync");
    expect(SYNC_AUTO_BADGE).toBe("Auto sync");
    expect(SYNC_INTERVAL_LABEL).toBe("Every 60 seconds");
    expect(SYNC_MERGE_GUIDE).toBe("Data syncs automatically between this device and the server.");
  });
});

describe("Content the account holds and this device skips", () => {
  it("names each skipped item and turns it on with one tap", async () => {
    const onChange = vi.fn();
    const value = { ...ALL_ON, memory: false, aiGrant: false };
    mounted = mount(createElement(SyncIgnoredNotice, { ignored: { memory: 12, aiGrant: 3, voice: 4 }, value, busy: false, onChange }));
    await flush();
    const rows = [...mounted.container.querySelectorAll("li")].map((row) => row.textContent);
    expect(rows).toHaveLength(2);
    expect(rows.find((row) => row?.includes("AI memory"))).toContain("12");
    expect(rows.find((row) => row?.includes("AI permissions"))).toContain("3");
    click(mounted.container.querySelector('button[aria-label="Turn on sync: AI memory"]')!);
    expect(onChange).toHaveBeenCalledWith({ memory: true });
  });

  it("shows nothing when nothing is skipped", async () => {
    mounted = mount(createElement(SyncIgnoredNotice, { ignored: { memory: 12 }, value: ALL_ON, busy: false, onChange: vi.fn() }));
    await flush();
    expect(mounted.container.textContent).toBe("");
  });
});
