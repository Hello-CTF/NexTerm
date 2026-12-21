/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, mount, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  groupList: vi.fn(),
  listAssets: vi.fn(),
  listCredentials: vi.fn(),
  setCredential: vi.fn(),
  vaultStatus: vi.fn(),
  onSaved: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      create: mocks.create,
      update: vi.fn(),
      groupList: mocks.groupList,
      groupCreate: vi.fn(),
      groupUpdate: vi.fn(),
      groupDelete: vi.fn(),
      list: mocks.listAssets,
      readKeyFile: vi.fn(),
      auditQuery: vi.fn(),
    },
    vaultApi: { listCredentials: mocks.listCredentials, setCredential: mocks.setCredential, status: mocks.vaultStatus },
    sessionApi: { probe: vi.fn() },
    terminalApi: {},
  };
});

import { AssetEditor } from "../../features/explorer/AssetTree";
import { useUi } from "../../app/store";
import type { Asset } from "../../ipc/commands";

const BASTION = {
  id: "a-bastion", groupId: null, kind: "ssh", name: "bastion", host: "10.0.0.1", port: 22, username: "ops",
  authKind: "agent", keyPath: null, credId: null, options: {}, tags: "", note: "", sort: 0, createdAt: 1,
  updatedAt: 1, deletedAt: null, builtin: false,
} as Asset;

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.groupList.mockResolvedValue([]);
  mocks.listAssets.mockResolvedValue([BASTION]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.create.mockResolvedValue({ id: "a-new" });
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true, mode: "master", autoLockMinutes: 0 });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("AssetEditor drafted from a pasted ssh command", () => {
  it("starts with the key as a file reference and the advanced options shown, and saves them", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(
      createElement(
        QueryClientProvider,
        { client },
        createElement(AssetEditor, {
          kind: "asset",
          draft: {
            kind: "ssh",
            name: "deploy@10.0.0.5:2222",
            host: "10.0.0.5",
            port: 2222,
            username: "deploy",
            authKind: "key",
            keyPath: "~/.ssh/id_ed25519",
            options: { jumpAssetId: "a-bastion", forwardAgent: true, proxyCommand: "" },
          },
          onClose: vi.fn(),
          onSaved: mocks.onSaved,
        }),
      ),
    );
    await flush();
    await flush();
    const keyInput = [...mounted.container.querySelectorAll<HTMLInputElement>("input")].find(
      (input) => input.value === "~/.ssh/id_ed25519",
    );
    expect(keyInput).toBeTruthy();
    const advanced = [...mounted.container.querySelectorAll<HTMLButtonElement>("button")].find((button) =>
      button.textContent?.includes("Advanced options"),
    );
    expect(advanced?.getAttribute("aria-expanded")).toBe("true");

    const save = [...mounted.container.querySelectorAll<HTMLButtonElement>("button")].find(
      (button) => button.textContent?.trim() === "Save",
    );
    if (!save) throw new Error("save button not found");
    click(save);
    await waitFor(() => expect(mocks.create).toHaveBeenCalled());
    const created = mocks.create.mock.calls[0][0];
    expect(created).toMatchObject({
      kind: "ssh",
      host: "10.0.0.5",
      port: 2222,
      username: "deploy",
      authKind: "key",
      keyPath: "~/.ssh/id_ed25519",
      credId: null,
    });
    expect(created.options).toMatchObject({ jumpAssetId: "a-bastion", forwardAgent: true });
    expect(mocks.setCredential).not.toHaveBeenCalled();
  });
});
