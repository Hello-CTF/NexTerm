/** @vitest-environment jsdom */
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { flush, mount, type MountedView } from "./reactTestUtils";

const shown = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return { sync: undefined as boolean | undefined, exposure: undefined as boolean | undefined };
});
vi.mock("../../features/settings/SyncCard", () => ({
  SyncCard: ({ visible }: { visible?: boolean }) => { shown.sync = visible; return null; },
}));
vi.mock("../../features/settings/LocalHelperExposureSettings", () => ({
  LocalHelperExposureSettings: ({ visible }: { visible?: boolean }) => { shown.exposure = visible; return null; },
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    aiApi: { getPermission: async () => ({ mode: "read_write", dangerRules: [] }), setPermission: vi.fn() },
    vaultApi: { ...actual.vaultApi, status: async () => ({ initialized: true, mode: "dpapi", unlocked: true, autoLockMinutes: 0 }) },
  };
});
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { SettingsView } from "../../features/settings/SettingsView";
import { showSettingsSection } from "../../features/settings/settingsNavigation";

let mounted: MountedView | undefined;
let visibility: DocumentVisibilityState = "visible";

beforeEach(() => {
  localStorage.clear();
  Element.prototype.scrollIntoView = vi.fn();
  visibility = "visible";
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.restoreAllMocks();
});

const expectShown = (value: boolean) => expect(shown).toEqual({ sync: value, exposure: value });
const setPage = (state: DocumentVisibilityState) =>
  act(() => {
    visibility = state;
    document.dispatchEvent(new Event("visibilitychange"));
  });

it("tells the account cards whether they are on screen", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = (active: boolean) => createElement(QueryClientProvider, { client }, createElement(SettingsView, { active }));
  mounted = mount(view(true));
  await flush();
  expectShown(false);

  act(() => showSettingsSection("settings-account"));
  await flush();
  expectShown(true);

  setPage("hidden");
  expectShown(false);
  setPage("visible");
  expectShown(true);

  act(() => mounted!.root.render(view(false)));
  await flush();
  expectShown(false);
});
