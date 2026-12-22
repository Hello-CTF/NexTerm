/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, mount, setInputValue, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  mobile: vi.fn(() => true),
  android: vi.fn(() => false),
  update: vi.fn(),
}));
vi.mock("../../app/phoneApp", () => ({ isPhoneApp: mocks.mobile }));
vi.mock("../../ui/mobileDownload", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/mobileDownload")>()),
  isAndroidShell: mocks.android,
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      create: vi.fn(), update: mocks.update, groupList: vi.fn(async () => []), groupCreate: vi.fn(), groupUpdate: vi.fn(),
      groupDelete: vi.fn(), list: vi.fn(async () => []), readKeyFile: vi.fn(), auditQuery: vi.fn(),
    },
    vaultApi: {
      listCredentials: vi.fn(async () => []), setCredential: vi.fn(),
      status: vi.fn(async () => ({ initialized: true, unlocked: true, mode: "master", autoLockMinutes: 0 })),
    },
    sessionApi: { probe: vi.fn() },
    terminalApi: {},
  };
});

import { AssetEditor } from "../../features/explorer/AssetTree";
import type { Asset } from "../../ipc/commands";

const HOST = {
  id: "a1", groupId: null, kind: "ssh", name: "office", host: "10.0.0.1", port: 22, username: "ops", authKind: "agent",
  keyPath: null, credId: null, options: { proxyCommand: "nc %h %p", forwardAgent: true, agentSocket: "/run/agent.sock" },
  tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 1, deletedAt: null, builtin: false,
} as Asset;

let mounted: MountedView | undefined;
beforeEach(() => {
  mocks.mobile.mockReturnValue(true);
  mocks.android.mockReturnValue(false);
  mocks.update.mockReset().mockResolvedValue(HOST);
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

async function openEditor() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(AssetEditor, { kind: "asset", initial: HOST, onClose: vi.fn(), onSaved: vi.fn() })));
  await flush();
  await flush();
  return mounted.container;
}
const field = (container: HTMLElement, label: string) => container.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!;

describe("SSH settings a phone cannot use", () => {
  it("are shown locked with the reason and saved unchanged on iOS", async () => {
    const container = await openEditor();
    expect(field(container, "ProxyCommand").disabled).toBe(true);
    expect(field(container, "ProxyCommand").value).toBe("nc %h %p");
    expect(field(container, "ssh-agent forwarding").disabled).toBe(true);
    expect(field(container, "ssh-agent forwarding").checked).toBe(true);
    expect(field(container, "Agent socket").disabled).toBe(true);
    const notes = [...container.querySelectorAll('[role="note"]')].map((note) => note.textContent ?? "");
    expect(notes.some((text) => text.includes("cannot sign in from here"))).toBe(true);
    expect(notes.some((text) => text.includes("cannot run a ProxyCommand"))).toBe(true);

    const name = [...container.querySelectorAll<HTMLInputElement>("input")].find((input) => input.value === "office")!;
    setInputValue(name, "office 2");
    click([...container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Save")!);
    await waitFor(() => expect(mocks.update).toHaveBeenCalled());
    expect(JSON.stringify(mocks.update.mock.calls[0])).toContain("office 2");
    const saved = mocks.update.mock.calls[0].find((arg: unknown) => typeof arg === "object" && arg !== null) as Record<string, unknown>;
    expect(saved).toMatchObject({ authKind: "agent", options: { proxyCommand: "nc %h %p", forwardAgent: true, agentSocket: "/run/agent.sock" } });
  });

  it("leaves ProxyCommand usable on Android, which can start programs", async () => {
    mocks.android.mockReturnValue(true);
    const container = await openEditor();
    expect(field(container, "ProxyCommand").disabled).toBe(false);
    expect(field(container, "ssh-agent forwarding").disabled).toBe(true);
  });

  it("does not limit the desktop app", async () => {
    mocks.mobile.mockReturnValue(false);
    const container = await openEditor();
    click([...container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Advanced options"))!);
    expect(field(container, "ProxyCommand").disabled).toBe(false);
    expect(field(container, "ssh-agent forwarding").disabled).toBe(false);
  });
});
