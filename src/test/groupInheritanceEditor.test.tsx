/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, clickButton, flush, mount, setInputValue, waitForRendered, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  groupList: vi.fn(),
  groupCreate: vi.fn(),
  groupUpdate: vi.fn(),
  listAssets: vi.fn(),
  listCredentials: vi.fn(),
  inheritancePreview: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      create: mocks.create,
      update: mocks.update,
      groupList: mocks.groupList,
      groupCreate: mocks.groupCreate,
      groupUpdate: mocks.groupUpdate,
      groupDelete: vi.fn(),
      list: mocks.listAssets,
      readKeyFile: vi.fn(),
      inheritancePreview: mocks.inheritancePreview,
    },
    vaultApi: { listCredentials: mocks.listCredentials, setCredential: vi.fn() },
    sessionApi: { probe: vi.fn() },
    terminalApi: {},
  };
});

import { AssetEditor } from "../features/explorer/AssetTree";
import { editedGroupDefaults } from "../features/explorer/groupInheritance";
import { useUi } from "../app/store";
import type { Asset, AssetGroup } from "../ipc/commands";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.groupList.mockResolvedValue([{ id: "g1", parentId: null, name: "Production environment", sort: 0, createdAt: 1, updatedAt: 1 }]);
  mocks.listAssets.mockResolvedValue([
    { id: "jump-1", kind: "ssh", name: "bastion", host: "10.0.0.2", port: 22, options: {} },
  ]);
  mocks.listCredentials.mockResolvedValue([
    { id: "pw-1", name: "prod-password", kind: "password", usedBy: [] },
    { id: "key-1", name: "prod-key", kind: "private_key", source: "vault", usedBy: [] },
  ]);
  mocks.inheritancePreview.mockResolvedValue({ fields: [], error: "" });
  mocks.groupCreate.mockResolvedValue({ id: "g2" });
  mocks.groupUpdate.mockResolvedValue({ id: "g1" });
  mocks.create.mockResolvedValue({ id: "a1" });
  mocks.update.mockResolvedValue({ id: "a1" });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountEditor(props: Record<string, unknown>) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(AssetEditor, { onClose: vi.fn(), onSaved: vi.fn(), ...props } as never),
    ),
  );
}

describe("group editor connection defaults", () => {
  it("saves username, authentication and jump host with a new group", async () => {
    mountEditor({ kind: "group" });
    await flush();
    const name = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Production environment"]')!;
    setInputValue(name, "预发");
    clickButton(mounted!.container, "Connection defaults");
    const username = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Leave empty to leave unset"]')!;
    setInputValue(username, "deploy");
    chooseSelectOption(mounted!.container, "Default authentication", "Password");
    await flush();
    chooseSelectOption(mounted!.container, "Default credential", "prod-password");
    chooseSelectOption(mounted!.container, "Default jump host", "bastion");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.groupCreate).toHaveBeenCalledWith("预发", undefined, {
      username: "deploy", authKind: "password", keyPath: "", credId: "pw-1", jumpAssetId: "jump-1",
    });
  });

  it("edits the defaults of an existing group and can clear them", async () => {
    const group: AssetGroup = {
      id: "g1", parentId: null, name: "Production environment", sort: 0, createdAt: 1, updatedAt: 1, revision: "r1",
      defaultUsername: "deploy", defaultAuthKind: "key", defaultKeyPath: "~/.ssh/id", defaultCredId: null, defaultJumpAssetId: "jump-1",
    };
    mocks.groupList.mockResolvedValue([group]);
    mountEditor({ kind: "group", initialGroup: group });
    await flush();
    expect(mounted!.container.textContent).toContain("Edit group");
    const username = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Leave empty to leave unset"]')!;
    expect(username.value).toBe("deploy");
    expect(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Default private key path"]')!.value).toBe("~/.ssh/id");
    setInputValue(username, "");
    chooseSelectOption(mounted!.container, "Default jump host", "(don't set)");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.groupUpdate).toHaveBeenCalledWith("g1", "Production environment", undefined, {
      username: "", authKind: "key", keyPath: "~/.ssh/id", credId: "", jumpAssetId: "",
    }, "r1");
  });

  it("keeps defaults that arrive by sync while another one is edited", async () => {
    const group = { id: "g1", parentId: null, name: "Production environment", sort: 0, createdAt: 1, updatedAt: 1, revision: "r1", defaultUsername: "deploy", defaultAuthKind: "password", defaultCredId: null } as unknown as AssetGroup;
    mocks.groupList.mockResolvedValue([group]);
    mountEditor({ kind: "group", initialGroup: group });
    await flush();
    mocks.groupList.mockResolvedValue([{ ...group, revision: "r2", defaultCredId: "pw-1", defaultJumpAssetId: "jump-1" }]);
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Leave empty to leave unset"]')!, "root");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.groupUpdate).toHaveBeenCalledWith("g1", "Production environment", undefined, {
      username: "root", authKind: "password", keyPath: "", credId: "pw-1", jumpAssetId: "jump-1",
    }, undefined);
  });

  it("clears the credential it showed when the authentication method is changed or removed", () => {
    const opened = { username: "", authKind: "password", keyPath: "", credId: "pw-1", jumpAssetId: "" };
    expect(editedGroupDefaults(opened, { ...opened, authKind: "agent", credId: "" }, opened)).toEqual({ ...opened, authKind: "agent", credId: "" });
    const unseen = { ...opened, credId: "" };
    expect(editedGroupDefaults(unseen, { ...unseen, authKind: "agent" }, opened)).toEqual({ ...opened, authKind: "agent" });
    expect(editedGroupDefaults(unseen, { ...unseen, authKind: "" }, opened)).toEqual({ ...unseen, authKind: "" });
  });

  // A parent or a default may arrive by sync while the editor is open.
  it("does not send a parent and defaults that were not changed", async () => {
    mountEditor({ kind: "group", initialGroup: { id: "g1", parentId: null, name: "Production environment", sort: 0, createdAt: 1, updatedAt: 1 } as AssetGroup });
    await flush();
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.groupUpdate).toHaveBeenCalledWith("g1", "Production environment", undefined, undefined, undefined);
  });
});

describe("asset editor inherited values", () => {
  const member = {
    id: "a1", kind: "ssh", name: "web", groupId: "g1", host: "10.0.0.1", port: 22, username: null,
    authKind: null, keyPath: null, credId: null, options: {}, tags: "", note: "",
  } as unknown as Asset;

  it("shows the inherited value with its source group for every empty field", async () => {
    mocks.inheritancePreview.mockResolvedValue({
      error: "",
      fields: [
        { field: "username", applied: true, value: "deploy", groupId: "g1", groupName: "Production environment", reason: "" },
        { field: "auth", applied: true, value: "Password · prod-password", groupId: "g1", groupName: "Production environment", reason: "" },
        { field: "jump", applied: true, value: "bastion", groupId: "g1", groupName: "Production environment", reason: "" },
      ],
    });
    mountEditor({ kind: "asset", initial: member });
    await flush();
    await flush();
    expect(mocks.inheritancePreview).toHaveBeenCalledWith(expect.objectContaining({
      assetId: "a1", kind: "ssh", groupId: "g1", username: "", authKind: "", credId: "", jumpAssetId: "",
    }));
    const username = mounted!.container.querySelector<HTMLInputElement>('input[placeholder^="deploy"]');
    expect(username?.placeholder).toBe("deploy (inherited from Production environment)");
    expect(mounted!.container.querySelector('[data-testid="inherit-username"]')?.textContent).toContain("Leave empty to inherit from Production environment: deploy");
    expect(mounted!.container.querySelector('[data-testid="inherit-auth"]')?.textContent).toContain("Leave empty to inherit from Production environment: Password · prod-password");
    expect(mounted!.container.querySelector('button[aria-label="Authentication method"]')?.textContent).toContain("(inherited from Production environment)");
  });

  it("explains a skipped default instead of showing it as inherited", async () => {
    const rdp = { ...member, kind: "rdp", port: 3389 } as Asset;
    mocks.inheritancePreview.mockResolvedValue({
      error: "",
      fields: [{ field: "auth", applied: false, value: "", groupId: "g1", groupName: "Production environment", reason: "RDP supports password credentials only; the group's default private key credential was skipped" }],
    });
    mountEditor({ kind: "asset", initial: rdp });
    await flush();
    await flush();
    const skipped = mounted!.container.querySelector('[data-testid="inherit-skipped-auth"]');
    expect(skipped?.textContent).toContain("Skipped the default from Production environment");
    expect(skipped?.textContent).toContain("private key credential");
    expect(mounted!.container.querySelector('[data-testid="inherit-auth"]')).toBeNull();
  });

  it("does not claim inheritance for a field the asset sets itself", async () => {
    mocks.inheritancePreview.mockResolvedValue({
      error: "",
      fields: [{ field: "username", applied: true, value: "deploy", groupId: "g1", groupName: "Production environment", reason: "" }],
    });
    mountEditor({ kind: "asset", initial: { ...member, username: "alice" } });
    await flush();
    await flush();
    expect(mounted!.container.querySelector('[data-testid="inherit-username"]')).toBeNull();
  });

  it("keeps inheriting on save: unset username and authentication stay unset (NULL), not rewritten to empty", async () => {
    mountEditor({ kind: "asset", initial: member });
    await flush();
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.update).toHaveBeenCalledWith(expect.objectContaining({
      id: "a1", username: null, authKind: null, keyPath: null,
    }));
    // Not sent, because the credential may have arrived by sync since the editor opened.
    expect(mocks.update.mock.calls[0]![0]).not.toHaveProperty("credId");
  });

  it("sends a credential only when it showed one or chose one, also when the authentication method changes", async () => {
    for (const credId of [null, "pw-1"]) {
      mocks.update.mockClear();
      mountEditor({ kind: "asset", initial: { ...member, authKind: "password", credId } });
      await flush();
      chooseSelectOption(mounted!.container, "Authentication method", "SSH Agent");
      await flush();
      clickButton(mounted!.container, "Save");
      await flush();
      const sent = mocks.update.mock.calls[0]![0] as Record<string, unknown>;
      expect(sent.authKind).toBe("agent");
      expect("credId" in sent).toBe(credId !== null);
      mounted!.unmount();
    }
  });

  it("shows a group default that cannot be used as an error naming the group", async () => {
    mocks.inheritancePreview.mockResolvedValue({ fields: [], error: "The default credential of group \"Production environment\" does not exist. Select one again in the group connection defaults." });
    mountEditor({ kind: "asset", initial: member });
    await flush();
    await flush();
    expect(mounted!.container.querySelector('[role="alert"]')?.textContent).toContain("Production environment");
  });
});

describe("asset editor never invents connection values", () => {
  const rdp = (extra: Record<string, unknown> = {}) => ({
    id: "r1", kind: "rdp", name: "win", groupId: "g1", host: "10.0.0.5", port: 3389, username: null,
    authKind: null, keyPath: null, credId: null, options: {}, tags: "", note: "", ...extra,
  }) as unknown as Asset;

  it("a new RDP asset saved before the preview answers stores no username", async () => {
    mocks.inheritancePreview.mockReturnValue(new Promise(() => undefined));
    mountEditor({ kind: "asset", presetGroupId: "g1" });
    // The group list loads asynchronously; pick from it only once the preset group is shown.
    await waitForRendered(() => expect(mounted!.container.querySelector('button[aria-label="Group"]')?.textContent).toContain("Production environment"));
    chooseSelectOption(mounted!.container, "Group", "Production environment");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="web-01"]')!, "win");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="1.2.3.4"]')!, "10.0.0.5");
    chooseSelectOption(mounted!.container, "Type", "RDP");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ kind: "rdp", username: "" }));
  });

  it("a new SSH asset also keeps the username empty", async () => {
    mocks.inheritancePreview.mockResolvedValue({ fields: [], error: "" });
    mountEditor({ kind: "asset", presetGroupId: "g1" });
    await flush();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="web-01"]')!, "web");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="1.2.3.4"]')!, "10.0.0.5");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ kind: "ssh", username: "" }));
  });

  it("choosing No password stores the explicit none authentication", async () => {
    mountEditor({ kind: "asset", initial: rdp() });
    await flush();
    chooseSelectOption(mounted!.container, "Password", "No password");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.update).toHaveBeenCalledWith(expect.objectContaining({ id: "r1", authKind: "none" }));
  });

  it("an RDP asset stored as none opens with No password selected and previews as its own authentication", async () => {
    mountEditor({ kind: "asset", initial: rdp({ authKind: "none" }) });
    await flush();
    await flush();
    expect(mounted!.container.querySelector('button[aria-label="Password"]')?.textContent).toContain("No password");
    expect(mocks.inheritancePreview).toHaveBeenCalledWith(expect.objectContaining({ kind: "rdp", authKind: "none" }));
  });

  it("a prompting RDP asset tells the preview it asks for the password itself", async () => {
    mountEditor({ kind: "asset", initial: rdp({ options: { promptPassword: true } }) });
    await flush();
    await flush();
    expect(mocks.inheritancePreview).toHaveBeenCalledWith(expect.objectContaining({ promptPassword: true }));
  });

  it("an unrelated save keeps NULL username and authKind NULL and the credential of an SSH asset without authKind", async () => {
    const ssh = {
      id: "s1", kind: "ssh", name: "web", groupId: "g1", host: "10.0.0.1", port: 22, username: null,
      authKind: null, keyPath: null, credId: "pw-1", options: {}, tags: "", note: "",
    } as unknown as Asset;
    mountEditor({ kind: "asset", initial: ssh });
    await flush();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="web-01"]')!, "web-2");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.update).toHaveBeenCalledWith(expect.objectContaining({
      id: "s1", username: null, authKind: null, credId: "pw-1",
    }));
  });
});

describe("asset editor changing an asset's kind", () => {
  it("an SSH asset switched to RDP saves the new kind without its SSH key and options", async () => {
    const ssh = {
      id: "s1", kind: "ssh", name: "win", groupId: null, host: "10.0.0.5", port: 22, username: "admin",
      authKind: "key", keyPath: null, credId: "key-1",
      options: { jumpAssetId: "jump-1", env: { A: "1" }, terminalMode: "persistent", icon: "windows" },
      tags: "", note: "",
    } as unknown as Asset;
    mountEditor({ kind: "asset", initial: ssh });
    await flush();
    await flush();
    chooseSelectOption(mounted!.container, "Type", "RDP");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.update).toHaveBeenCalledTimes(1);
    const saved = mocks.update.mock.calls[0]![0] as Record<string, unknown>;
    expect(saved).toMatchObject({ id: "s1", kind: "rdp", port: 3389, authKind: "password", keyPath: null, credId: null });
    expect(saved.options).toEqual({ icon: "windows" });
  });

  it("an RDP asset switched to SSH drops its remote desktop options", async () => {
    const rdp = {
      id: "r1", kind: "rdp", name: "win", groupId: null, host: "10.0.0.5", port: 3389, username: "admin",
      authKind: "password", keyPath: null, credId: "pw-1",
      options: { domain: "CORP", width: 1280, height: 720, viaAssetId: "jump-1" }, tags: "", note: "",
    } as unknown as Asset;
    mountEditor({ kind: "asset", initial: rdp });
    await flush();
    await flush();
    chooseSelectOption(mounted!.container, "Type", "SSH");
    clickButton(mounted!.container, "Save");
    await flush();
    const saved = mocks.update.mock.calls[0]![0] as Record<string, unknown>;
    expect(saved).toMatchObject({ id: "r1", kind: "ssh", port: 22, credId: "pw-1" });
    expect(saved.options).toEqual({});
  });
});
