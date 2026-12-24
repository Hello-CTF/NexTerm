/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, deferred, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  groupList: vi.fn(),
  listCredentials: vi.fn(),
  probe: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      create: mocks.create,
      update: mocks.update,
      groupList: mocks.groupList,
      groupCreate: vi.fn(),
      groupUpdate: vi.fn(),
      groupDelete: vi.fn(),
      list: vi.fn(),
      readKeyFile: vi.fn(),
      auditQuery: vi.fn(),
    },
    vaultApi: {
      listCredentials: mocks.listCredentials,
      setCredential: vi.fn(),
    },
    sessionApi: {
      probe: mocks.probe,
    },
    terminalApi: {},
  };
});

import { AssetEditor } from "../../features/explorer/AssetTree";
import { useUi } from "../../app/store";
import type { Asset } from "../../ipc/commands";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.groupList.mockResolvedValue([]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.create.mockResolvedValue({ id: "a1" });
  mocks.update.mockResolvedValue({ id: "a1" });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function text(): string {
  return mounted?.container.textContent ?? "";
}

function mountEditor() {
  const onClose = vi.fn();
  const onSaved = vi.fn();
  mounted = withClient(
    createElement(AssetEditor, { kind: "asset", onClose, onSaved }),
  );
  return { onClose, onSaved };
}

function fillName(name: string) {
  const input = mounted!.container.querySelector<HTMLInputElement>("input.nx-input");
  if (!input) throw new Error("name input not found");
  setInputValue(input, name);
}

function fillHost(host: string) {
  const input = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="1.2.3.4"]');
  if (!input) throw new Error("host input not found");
  setInputValue(input, host);
}

describe("AssetEditor duplicate-save prevention", () => {
  it("disables the save button and ignores repeated clicks while saving", async () => {
    const { onSaved } = mountEditor();
    await flush();
    const gate = deferred<{ id: string }>();
    mocks.create.mockImplementation(() => gate.promise);
    fillName("web-01");
    fillHost("10.0.0.8");
    const saveBtn = [...mounted!.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Save",
    ) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(false);
    click(saveBtn);
    await flushUntil(() => text().includes("Saving…"));
    expect(saveBtn.disabled).toBe(true);
    const cancelBtn = [...mounted!.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Cancel",
    ) as HTMLButtonElement;
    expect(cancelBtn.disabled).toBe(true);
    click(saveBtn);
    click(saveBtn);
    expect(mocks.create).toHaveBeenCalledTimes(1);
    gate.resolve({ id: "a1" });
    await flushUntil(() => onSaved.mock.calls.length > 0);
    expect(onSaved).toHaveBeenCalledOnce();
  });

  it("shows an inline error after a failed save and re-enables the button", async () => {
    mountEditor();
    await flush();
    mocks.create.mockRejectedValueOnce(new Error("name already exists"));
    fillName("web-01");
    fillHost("10.0.0.8");
    clickButton(mounted!.container, "Save");
    await flushUntil(() => text().includes("name already exists"));
    const saveBtn = [...mounted!.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Save",
    ) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(false);
    mocks.create.mockResolvedValueOnce({ id: "a1" });
    click(saveBtn);
    await flushUntil(() => !text().includes("name already exists") && !saveBtn.disabled);
    expect(mocks.create).toHaveBeenCalledTimes(2);
  });
});

describe("AssetEditor edits of a connected asset", () => {
  const initial: Asset = {
    id: "a1",
    groupId: null,
    kind: "ssh",
    name: "web-01",
    host: "10.0.0.8",
    port: 22,
    username: "root",
    authKind: "password",
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 1,
    updatedAt: 1,
    deletedAt: null,
    builtin: false,
    revision: "r1",
  };

  async function saveEdit(edit: () => void): Promise<void> {
    useUi.setState({
      toasts: [],
      pushToast: useUi.getInitialState().pushToast,
      sessions: [{ id: "s1", assetId: "a1", name: "web-01", kind: "ssh", status: "connected", tabs: [], createdAt: 0 }],
      workspaces: [{
        id: "ws1", kind: "session", title: "web-01", sessionId: "s1", assetId: "a1", assetKind: "ssh",
        panes: [{ id: "p1", tabs: [], activeTabId: null }], activePaneId: "p1", closable: true,
      }],
    });
    mocks.update.mockImplementation(async (input: Partial<Asset>) => ({ ...initial, ...input }));
    // The editor itself tells about the live connection, whichever entry point opened it.
    const onSaved = vi.fn();
    mounted = withClient(createElement(AssetEditor, { kind: "asset", initial, onClose: vi.fn(), onSaved }));
    await flush();
    edit();
    clickButton(mounted.container, "Save");
    await flushUntil(() => onSaved.mock.calls.length > 0);
  }

  it("stays quiet after a rename saved through the editor", async () => {
    await saveEdit(() => fillName("web-renamed"));
    expect(mocks.update.mock.calls[0][0]).toMatchObject({ name: "web-renamed", host: "10.0.0.8", openedRevision: "r1" });
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("says the live connection keeps the old settings after a host change", async () => {
    await saveEdit(() => fillHost("10.0.0.9"));
    expect(useUi.getState().toasts.map((toast) => toast.text)).toEqual(["Saved; the current connection still uses the old settings"]);
  });
});
