/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { flush, mount, setInputValue, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  // Temporary connections are a desktop capability.
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    list: vi.fn(),
    groupList: vi.fn(),
    listCredentials: vi.fn(),
    probeBatch: vi.fn(),
    sessionConnectQuick: vi.fn(),
    quickConnectDefaultUser: vi.fn(),
    assetCreate: vi.fn(),
    vaultStatus: vi.fn(),
    promptText: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: { list: mocks.list, groupList: mocks.groupList, probeBatch: mocks.probeBatch, create: mocks.assetCreate },
    sessionApi: { connectQuick: mocks.sessionConnectQuick, quickConnectDefaultUser: mocks.quickConnectDefaultUser },
    vaultApi: { status: mocks.vaultStatus, listCredentials: mocks.listCredentials },
    terminalApi: {},
  };
});

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, promptText: mocks.promptText };
});

// The editor itself is covered by assetEditorSshDraft.test.tsx; here it only shows the draft the palette hands it.
vi.mock("../../features/explorer/AssetTree", () => ({
  AssetEditor: (props: { draft?: unknown }) =>
    createElement("div", { "data-testid": "asset-editor-draft" }, JSON.stringify(props.draft ?? null)),
}));

import { JumpPalette } from "../../app/JumpPalette";
import { useUi } from "../../app/store";
import { useAssetReachability } from "../../features/explorer/assetReachability";
import type { Asset } from "../../ipc/commands";

function assetOf(extra: Partial<Asset> & { id: string; name: string }): Asset {
  return {
    groupId: null, kind: "ssh", host: "10.0.0.8", port: 22, username: "root", authKind: "password", keyPath: null,
    credId: null, options: {}, tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 1, deletedAt: null,
    builtin: false, ...extra,
  };
}

const BASTION = assetOf({ id: "a-bastion", name: "bastion", host: "10.0.0.1", port: 22, username: "ops" });

const QUICK_SESSION = {
  id: "s-quick", assetId: null, name: "deploy@10.0.0.5:2222", kind: "ssh", status: "connected" as const, tabs: [], createdAt: 0,
};

const views: MountedView[] = [];

async function mountPalette(onClose = vi.fn()): Promise<MountedView> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = mount(
    createElement(QueryClientProvider, { client }, createElement(JumpPalette, { onClose, scope: "hosts" })),
  );
  views.push(view);
  await waitFor(() => expect(options(view.container).length).toBeGreaterThan(0));
  return view;
}

function options(container: HTMLElement): HTMLButtonElement[] {
  return [...container.querySelectorAll<HTMLButtonElement>('[role="option"]')];
}

function input(container: HTMLElement): HTMLInputElement {
  return container.querySelector<HTMLInputElement>('[role="combobox"]')!;
}

function statusTexts(container: HTMLElement): string[] {
  return [...container.querySelectorAll('[role="status"]')].map((node) => node.textContent ?? "");
}

function pressEnter(target: EventTarget) {
  act(() => {
    target.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  mocks.list.mockResolvedValue([BASTION]);
  mocks.groupList.mockResolvedValue([]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.probeBatch.mockResolvedValue({ results: [] });
  mocks.sessionConnectQuick.mockResolvedValue(QUICK_SESSION);
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true, mode: "master", autoLockMinutes: 0 });
  mocks.promptText.mockResolvedValue("secret");
  useAssetReachability.setState({ entries: {}, batchError: null });
  useUi.setState({
    sessions: [], workspaces: [], activeWorkspaceId: null, connectingAssetIds: [], workspaceRuntime: {},
    connectionProblems: {}, pushToast: mocks.toast,
  });
});

afterEach(() => {
  for (const view of views.splice(0)) view.unmount();
  useUi.setState({ workspaces: [], activeWorkspaceId: null, connectingAssetIds: [], workspaceRuntime: {} });
});

describe("pasting an ssh command into the jump palette", () => {
  it("connects temporarily with the key, without asking for a password", async () => {
    const onClose = vi.fn();
    const view = await mountPalette(onClose);
    setInputValue(input(view.container), "ssh -p 2222 -i ~/.ssh/id_ed25519 deploy@10.0.0.5");
    await flush();

    const rows = options(view.container);
    expect(rows[0]?.textContent).toContain("Temporary connection deploy@10.0.0.5:2222");
    expect(rows[1]?.textContent).toContain("Save as asset and connect deploy@10.0.0.5:2222");
    expect(statusTexts(view.container).some((text) => text.includes("Not used from the ssh command"))).toBe(false);

    pressEnter(input(view.container));
    await waitFor(() =>
      expect(mocks.sessionConnectQuick).toHaveBeenCalledWith({
        host: "10.0.0.5", port: 2222, username: "deploy", authKind: "key", keyPath: "~/.ssh/id_ed25519",
      }),
    );
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(mocks.promptText).not.toHaveBeenCalled();
  });

  it("lists the options it does not use and dials through a saved jump asset", async () => {
    const view = await mountPalette();
    setInputValue(input(view.container), "ssh -J ops@10.0.0.1 -L 8080:localhost:80 -A web@10.0.0.9 uptime");
    await flush();

    const notes = statusTexts(view.container);
    expect(notes.some((text) => text.includes("-L 8080:localhost:80") && text.includes("uptime"))).toBe(true);
    expect(notes.some((text) => text.includes("bastion"))).toBe(true);

    pressEnter(input(view.container));
    await waitFor(() =>
      expect(mocks.sessionConnectQuick).toHaveBeenCalledWith({
        host: "10.0.0.9", port: 22, username: "web", authKind: "password", password: "secret",
        forwardAgent: true, jumpAssetId: "a-bastion",
      }),
    );
  });

  it("shows a pasted proxy command before it runs", async () => {
    const view = await mountPalette();
    setInputValue(input(view.container), `ssh -o "ProxyCommand nc -X 5 %h %p" web@10.0.0.9`);
    await flush();
    expect(statusTexts(view.container).some((text) => text.includes("nc -X 5 %h %p"))).toBe(true);
  });

  it("leaves a search or a question that starts with ssh to the palette", async () => {
    const view = await mountPalette();
    setInputValue(input(view.container), "ssh how do I add a key");
    await flush();
    expect(options(view.container).some((row) => row.textContent?.includes("Temporary connection"))).toBe(false);
  });

  it("warns about an unknown jump host and offers only saving, which opens the editor prefilled", async () => {
    const view = await mountPalette();
    setInputValue(input(view.container), "ssh -J gateway.example.com -i /keys/id root@10.0.0.7");
    await flush();

    const rows = options(view.container);
    expect(rows.some((row) => row.textContent?.includes("Temporary connection"))).toBe(false);
    expect(rows[0]?.textContent).toContain("Save as asset and connect root@10.0.0.7");
    expect(statusTexts(view.container).some((text) => text.includes("gateway.example.com") && text.includes("not a saved SSH asset"))).toBe(true);

    pressEnter(input(view.container));
    await flush();
    const draft = view.container.querySelector('[data-testid="asset-editor-draft"]');
    expect(JSON.parse(draft?.textContent ?? "null")).toEqual({
      kind: "ssh", name: "root@10.0.0.7", host: "10.0.0.7", port: 22, username: "root", authKind: "key",
      keyPath: "/keys/id", options: {},
    });
    expect(mocks.assetCreate).not.toHaveBeenCalled();
    expect(mocks.sessionConnectQuick).not.toHaveBeenCalled();
  });
});
