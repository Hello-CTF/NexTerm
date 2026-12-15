/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import { applyAwareness, resetAwarenessStore } from "../../app/sessionAwarenessStore";
import type { AppTab } from "../../app/store";
import type { TerminalAttentionEvent } from "../../ipc/events";
import { muteItem, stateMarkItems } from "../../features/session/stateMarkMenu";
import { isSessionMuted, setSessionMuted } from "../../app/mutedSessions";
import { onStateMarkRequest } from "../../features/session/stateMarkRequests";

const tab: AppTab = { id: "app-1", kind: "terminal", title: "agent", tabId: "backend-1", assetId: "A1", closable: true };

function attention(state: string, source: string): TerminalAttentionEvent {
  return { tabId: "backend-1", state, source, version: 1 } as TerminalAttentionEvent;
}

afterEach(() => resetAwarenessStore());

describe("state marking menu items", () => {
  it("opens the marking dialog for a helper tab with the shown state", () => {
    applyAwareness([attention("running", "helper")]);
    const items = stateMarkItems(tab, "backend-1");
    expect(items.map((item) => (item.kind === "item" ? item.label : ""))).toEqual(["Status is incorrect…", "Mark as needs attention…"]);
    const listener = vi.fn();
    const off = onStateMarkRequest(listener);
    const thisIsIt = items[1];
    if (thisIsIt.kind === "item") thisIsIt.onSelect?.();
    off();
    expect(listener).toHaveBeenCalledWith({ appTabId: "app-1", tabId: "backend-1", assetId: "A1", title: "agent", intent: "this_is_it", current: "running" });
  });

  it("shows the items disabled with a reason where rules cannot apply", () => {
    applyAwareness([attention("needs_me", "observed")]);
    const items = stateMarkItems(tab, "backend-1");
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({ kind: "item", label: "Status is incorrect…", disabled: true, hint: "Status rules only apply to persistent terminals" });
  });

  it("offers nothing for unknown states", () => {
    applyAwareness([attention("unknown", "helper")]);
    expect(stateMarkItems(tab, "backend-1")).toEqual([]);
    resetAwarenessStore();
    expect(stateMarkItems(tab, "backend-1")).toEqual([]);
  });
});

describe("mute menu item", () => {
  it("toggles the session's mute", async () => {
    const tabId = "e".repeat(32);
    const first = muteItem(tabId);
    expect(first).toMatchObject({ kind: "item", label: "Mute this session" });
    if (first.kind === "item") first.onSelect?.();
    await vi.waitFor(() => expect(isSessionMuted(tabId)).toBe(true));
    const second = muteItem(tabId);
    expect(second).toMatchObject({ kind: "item", label: "Unmute" });
    if (second.kind === "item") second.onSelect?.();
    await vi.waitFor(() => expect(isSessionMuted(tabId)).toBe(false));
    await setSessionMuted(tabId, false);
  });

  it("mutes a durable terminal, whose tab id is the 26-character backend id", async () => {
    const tabId = "01JCZ8Q4V7M3N5P6R8S9T0VWXY";
    const item = muteItem(tabId);
    if (item.kind === "item") item.onSelect?.();
    await vi.waitFor(() => expect(isSessionMuted(tabId)).toBe(true));
    await setSessionMuted(tabId, false);
    expect(isSessionMuted(tabId)).toBe(false);
  });

  it("rejects a tab id it cannot store instead of doing nothing", async () => {
    await expect(setSessionMuted("not-a-tab-id", true)).rejects.toThrow();
    expect(isSessionMuted("not-a-tab-id")).toBe(false);
  });
});
