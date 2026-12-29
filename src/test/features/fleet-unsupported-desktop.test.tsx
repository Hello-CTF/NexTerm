/** @vitest-environment jsdom */
// Desktop device management - logged out: the entry is visible, clicking through shows the "log in to a server account to use" onboarding view
// (the button opens "Settings" and scrolls to the "Account Sync" section), no requests fired.
import { afterEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flushUntil, mountWithClient, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return { fetch: vi.fn(), status: vi.fn() };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    syncApi: { ...actual.syncApi, status: mocks.status },
  };
});

import { DevicesView } from "../../features/fleet/DevicesView";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  useUi.setState({ workspaces: [], activeWorkspaceId: null });
  vi.unstubAllGlobals();
});

describe("Device management - desktop logged out", () => {
  it("renders the login guide with zero requests and opens Settings > Account Sync", async () => {
    vi.stubGlobal("fetch", mocks.fetch);
    mocks.status.mockResolvedValue({ configured: false, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "" });
    Element.prototype.scrollIntoView = vi.fn();
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("Available after signing in to a server account") ?? false);

    expect(document.body.textContent).toContain("Account and sync");
    expect(mocks.fetch).not.toHaveBeenCalled();

    const guide = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Open Account and sync"));
    expect(guide).toBeTruthy();
    click(guide as HTMLButtonElement);
    const tabs = useUi.getState().workspaces.flatMap((w) => w.panes.flatMap((p) => p.tabs));
    expect(tabs.some((t) => t.id === "settings" && t.kind === "settings")).toBe(true);
  });
});
