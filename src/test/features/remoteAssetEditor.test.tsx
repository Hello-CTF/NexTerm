/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    create: vi.fn(),
    update: vi.fn(),
    groupList: vi.fn(),
    listAssets: vi.fn(),
    listCredentials: vi.fn(),
    setCredential: vi.fn(),
    probe: vi.fn(),
    connect: vi.fn(),
    toast: vi.fn(),
  };
});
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
      list: mocks.listAssets,
      readKeyFile: vi.fn(),
      auditQuery: vi.fn(),
    },
    vaultApi: {
      listCredentials: mocks.listCredentials,
      setCredential: mocks.setCredential,
    },
    sessionApi: {
      probe: mocks.probe,
      connect: mocks.connect,
    },
    terminalApi: {},
  };
});

vi.mock("../../features/fleet/clients", () => ({
  fleetClient: () => ({
    devices: async () => ({
      devices: [
        { id: "d1", name: "build-box", revoked_at: 0 },
        { id: "d2", name: "old-box", revoked_at: 5 },
      ],
    }),
  }),
}));

import { AssetEditor } from "../../features/explorer/AssetTree";
import { useUi } from "../../app/store";
import type { Asset } from "../../ipc/commands";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.groupList.mockResolvedValue([]);
  mocks.listAssets.mockResolvedValue([]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.create.mockResolvedValue({ id: "saved-asset" });
  mocks.update.mockResolvedValue({ id: "saved-asset" });
  mocks.setCredential.mockResolvedValue({ id: "cred-1" });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function makeAsset(overrides: Partial<Asset> = {}): Asset {
  return {
    id: "db-1",
    groupId: null,
    kind: "postgres",
    name: "orders-db",
    host: "db.internal",
    port: 5432,
    username: "postgres",
    authKind: "password",
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 0,
    updatedAt: 0,
    deletedAt: null,
    builtin: false,
    ...overrides,
  };
}

function sshAsset(id: string, name: string): Asset {
  return makeAsset({
    id,
    kind: "ssh",
    name,
    host: `${id}.internal`,
    port: 22,
    username: "root",
  });
}

function mountEditor(initial?: Asset) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(AssetEditor, { kind: "asset", initial, onClose: vi.fn(), onSaved: vi.fn() }),
    ),
  );
}

function chooseKind(label: string): void {
  chooseSelectOption(mounted!.container, "Type", label);
}

function chooseVia(label: string): void {
  chooseSelectOption(mounted!.container, "Connect through a jump host", label);
}

function fillRequiredFields(name = "orders-db"): void {
  setInputValue(mounted!.container.querySelector("input.nx-input") as HTMLInputElement, name);
  setInputValue(mounted!.container.querySelector('input[placeholder="1.2.3.4"]') as HTMLInputElement, "db.internal");
}

async function save(): Promise<void> {
  const button = clickButton(mounted!.container, "Save");
  await flushUntil(() => button.textContent?.trim() === "Save" && !button.disabled);
}

function createdPayload(): Record<string, unknown> {
  expect(mocks.create).toHaveBeenCalledOnce();
  return mocks.create.mock.calls[0]![0] as Record<string, unknown>;
}

function updatedPayload(): Record<string, unknown> {
  expect(mocks.update).toHaveBeenCalledOnce();
  return mocks.update.mock.calls[0]![0] as Record<string, unknown>;
}


function field(label: string): HTMLInputElement {
  const input = mounted!.container.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
  if (!input) throw new Error(`field ${label} not found`);
  return input;
}

describe("AssetEditor remote desktop kinds", () => {
  it("fills in the RDP port and shows the RDP fields without the SSH-only ones", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    expect(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="1.2.3.4"]')).not.toBeNull();
    expect((mounted!.container.querySelector('input[type="number"]') as HTMLInputElement).value).toBe("3389");
    expect(field("Domain")).toBeTruthy();
    expect(field("Enter the password on every connection")).toBeTruthy();
    expect(field("Enable clipboard").checked).toBe(true);
    expect(field("Sync clipboard automatically").checked).toBe(true);
    expect(field("Treat Command as Ctrl on a Mac").checked).toBe(true);
    expect(mounted!.container.querySelector('button[aria-label="Authentication method"]')).toBeNull();
    expect(mounted!.container.textContent).not.toContain("Advanced options");
    expect(mounted!.container.querySelector('button[aria-label="Resolution"]')).not.toBeNull();
  });

  it("uses 5900 for VNC and offers no user name or domain", async () => {
    mountEditor();
    chooseKind("VNC");
    await flush();
    expect((mounted!.container.querySelector('input[type="number"]') as HTMLInputElement).value).toBe("5900");
    expect(mounted!.container.querySelector('input[aria-label="Domain"]')).toBeNull();
    expect(mounted!.container.textContent).not.toContain("Username");
    expect(field("Read-only by default").checked).toBe(false);
    expect(field("Treat Command as Ctrl on a Mac").checked).toBe(false);
    // Automatic sync is offered only while the clipboard is on.
    click(field("Enable clipboard"));
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Sync clipboard automatically"]')).toBeNull();
  });

  it("stores the clipboard sync and Command settings only when they differ from the defaults", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-02");
    click(field("Sync clipboard automatically"));
    click(field("Treat Command as Ctrl on a Mac"));
    await save();
    expect(createdPayload()).toMatchObject({ kind: "rdp", options: { clipboardAutoSync: false, commandAsCtrl: false } });
  });

  it("offers legacy TLS only for RDP, warns while it is on, and saves it", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win7");
    expect(field("Allow legacy TLS (1.0/1.1)").checked).toBe(false);
    expect(mounted!.container.querySelector('[role="note"]')).toBeNull();
    click(field("Allow legacy TLS (1.0/1.1)"));
    await flush();
    expect(mounted!.container.querySelector('[role="note"]')?.textContent).toContain("is no longer secure");
    await save();
    expect(createdPayload()).toMatchObject({ kind: "rdp", options: { legacyTLS: true } });
  });

  it("offers H.264 for RDP, on by default, and saves it turned off", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-h264");
    expect(field("H.264 graphics").checked).toBe(true);
    click(field("H.264 graphics"));
    await save();
    expect(createdPayload()).toMatchObject({ kind: "rdp", options: { h264: false } });
  });

  it("does not offer H.264 for VNC", async () => {
    mountEditor();
    chooseKind("VNC");
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="H.264 graphics"]')).toBeNull();
  });

  it("does not offer legacy TLS for VNC", async () => {
    mountEditor();
    chooseKind("VNC");
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Allow legacy TLS (1.0/1.1)"]')).toBeNull();
  });

  it("saves an RDP asset with its domain, fixed resolution and options", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-01");
    setInputValue(field("Domain"), "CORP");
    chooseSelectOption(mounted!.container, "Resolution", "Custom");
    await flush();
    setInputValue(field("Width"), "1600");
    setInputValue(field("Height"), "900");
    click(field("Enter the password on every connection"));
    await save();
    expect(createdPayload()).toMatchObject({
      kind: "rdp",
      port: 3389,
      options: { domain: "CORP", width: 1600, height: 900, promptPassword: true },
    });
  });

  it("saves a preset resolution as width and height, and follow stores none", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-01");
    chooseSelectOption(mounted!.container, "Resolution", "1366 x 768");
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Width"]')).toBeNull();
    await save();
    expect(createdPayload()).toMatchObject({ kind: "rdp", options: { width: 1366, height: 768 } });
  });

  it("keeps the custom inputs while a preset size is typed into them", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-01");
    chooseSelectOption(mounted!.container, "Resolution", "Custom");
    await flush();
    setInputValue(field("Width"), "1920");
    setInputValue(field("Height"), "1080");
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Width"]')).not.toBeNull();
    setInputValue(field("Width"), "1600");
    await flush();
    expect((field("Width") as HTMLInputElement).value).toBe("1600");
  });

  it("refuses a fixed resolution that is too small", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-01");
    chooseSelectOption(mounted!.container, "Resolution", "Custom");
    await flush();
    setInputValue(field("Width"), "100");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.create).not.toHaveBeenCalled();
    expect(mounted!.container.textContent).toContain("The resolution cannot be smaller than");
  });

  it("offers SSH assets and devices as the jump and saves the choice", async () => {
    // The asset list holds no devices: they come from the fleet, and revoked ones are not offered.
    mocks.listAssets.mockResolvedValue([sshAsset("ssh-a", "gateway-a")]);
    mountEditor();
    chooseKind("VNC");
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Connect through a jump host"]') !== null);
    const trigger = mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Connect through a jump host"]')!;
    click(trigger);
    await flushUntil(() => mounted!.container.querySelectorAll('[role="listbox"] [role="option"]').length === 3);
    const labels = [...mounted!.container.querySelectorAll('[role="listbox"] [role="option"]')].map((o) => o.textContent ?? "");
    click(trigger);
    expect(labels.some((label) => label.includes("gateway-a"))).toBe(true);
    expect(labels.some((label) => label.includes("build-box"))).toBe(true);
    expect(labels.some((label) => label.includes("old-box"))).toBe(false);
    chooseVia("build-box");
    fillRequiredFields("box");
    await save();
    expect(createdPayload()).toMatchObject({ kind: "vnc", options: { viaAssetId: "device/d1" } });
  });

  it("keeps unknown options and the jump when an existing RDP asset is edited", async () => {
    mocks.listAssets.mockResolvedValue([sshAsset("ssh-a", "gateway-a")]);
    mountEditor(makeAsset({ kind: "rdp", port: 3389, username: "admin", options: { viaAssetId: "ssh-a", domain: "OLD", futureOption: "keep", icon: "server" } }));
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Connect through a jump host"]')?.textContent?.includes("gateway-a") === true);
    expect(field("Domain").value).toBe("OLD");
    setInputValue(field("Domain"), "NEW");
    await save();
    expect(updatedPayload()).toMatchObject({ kind: "rdp", options: { viaAssetId: "ssh-a", domain: "NEW", futureOption: "keep", icon: "server" } });
  });

  it("stores no password when the password is asked at connect time", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-01");
    click(field("Enter the password on every connection"));
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Credential password"]')).toBeNull();
    await save();
    expect(mocks.setCredential).not.toHaveBeenCalled();
    expect(createdPayload().credId).toBeNull();
  });
});

describe("AssetEditor wake-on-LAN options", () => {
  it("saves the MAC, broadcast and port on an RDP asset", async () => {
    mountEditor();
    chooseKind("RDP");
    await flush();
    fillRequiredFields("win-01");
    setInputValue(field("Wake MAC address"), "AA-BB-CC-DD-EE-01");
    await flush();
    setInputValue(field("Wake broadcast address"), "192.168.1.255");
    setInputValue(field("Wake port"), "7");
    await save();
    expect(createdPayload()).toMatchObject({
      kind: "rdp",
      options: { wakeMac: "AA-BB-CC-DD-EE-01", wakeBroadcast: "192.168.1.255", wakePort: 7 },
    });
  });

  it("refuses to save a malformed MAC or broadcast address", async () => {
    mountEditor();
    chooseKind("VNC");
    await flush();
    fillRequiredFields("box");
    setInputValue(field("Wake MAC address"), "AABBCCDDEE01");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.create).not.toHaveBeenCalled();
    expect(mounted!.container.textContent).toContain("The MAC address format is invalid");

    setInputValue(field("Wake MAC address"), "AA:BB:CC:DD:EE:01");
    await flush();
    setInputValue(field("Wake broadcast address"), "localhost");
    clickButton(mounted!.container, "Save");
    await flush();
    expect(mocks.create).not.toHaveBeenCalled();
    expect(mounted!.container.textContent).toContain("The broadcast address must be an IPv4 address");
  });

  it("removes the wake options when the MAC is cleared and keeps other options", async () => {
    mountEditor(makeAsset({ kind: "rdp", port: 3389, username: "admin", options: { wakeMac: "AA:BB:CC:DD:EE:01", wakePort: 7, futureOption: "keep" } }));
    await flush();
    expect(field("Wake MAC address").value).toBe("AA:BB:CC:DD:EE:01");
    setInputValue(field("Wake MAC address"), "");
    await save();
    const options = updatedPayload().options as Record<string, unknown>;
    expect(options.futureOption).toBe("keep");
    expect(options).not.toHaveProperty("wakeMac");
    expect(options).not.toHaveProperty("wakePort");
  });

  it("is not offered for database kinds", async () => {
    mountEditor(makeAsset());
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Wake MAC address"]')).toBeNull();
  });
});

describe("AssetEditor telnet", () => {
  it("defaults to port 23, warns that the protocol is unencrypted and asks for no credentials", async () => {
    mountEditor();
    chooseKind("Telnet");
    await flush();
    expect((mounted!.container.querySelector('input[type="number"]') as HTMLInputElement).value).toBe("23");
    expect(mounted!.container.querySelector('[role="note"]')?.textContent).toContain("Telnet is unencrypted");
    const labels = [...mounted!.container.querySelectorAll("label.nx-label")].map((label) => label.textContent?.trim());
    expect(labels).not.toContain("Username");
    expect(labels).not.toContain("Password");
    expect(mounted!.container.querySelector('button[aria-label="Authentication method"]')).toBeNull();
    expect(mounted!.container.querySelector('button[aria-label="Password"]')).toBeNull();
    expect(mounted!.container.textContent).not.toContain("Advanced options");
    expect(mounted!.container.querySelector('button[aria-label="Terminal encoding"]')).not.toBeNull();
  });

  it("saves the host, port and encoding without credentials", async () => {
    mountEditor();
    chooseKind("Telnet");
    await flush();
    fillRequiredFields("core-switch");
    chooseSelectOption(mounted!.container, "Terminal encoding", "gbk");
    await save();
    expect(createdPayload()).toMatchObject({
      kind: "telnet",
      host: "db.internal",
      port: 23,
      username: "",
      authKind: "none",
      credId: null,
      options: { encoding: "gbk" },
    });
  });

  it("drops the SSH-only options of a host switched to Telnet and keeps its encoding", async () => {
    mountEditor({ ...sshAsset("sw-1", "edge-switch"), options: { startupCommand: "top", encoding: "big5" } });
    await flush();
    chooseKind("Telnet");
    await flush();
    await save();
    const payload = updatedPayload();
    expect(payload).toMatchObject({ kind: "telnet", port: 23, authKind: "none", credId: null });
    expect(payload.options).toEqual({ encoding: "big5" });
  });

  it("stores local echo and CR LF only when they differ from the defaults", async () => {
    mountEditor();
    chooseKind("Telnet");
    await flush();
    fillRequiredFields("smtp-test");
    chooseSelectOption(mounted!.container, "Local echo", "Always echo locally");
    click(field("Enter sends CR LF"));
    await save();
    expect(createdPayload().options).toEqual({ localEcho: "on", sendCrlf: true });

    mounted?.unmount();
    mocks.update.mockClear();
    mountEditor(makeAsset({ id: "sw-3", kind: "telnet", port: 23, username: "", authKind: "none", options: { localEcho: "off", sendCrlf: true } }));
    await flush();
    expect(field("Enter sends CR LF").checked).toBe(true);
    chooseSelectOption(mounted!.container, "Local echo", "Auto");
    click(field("Enter sends CR LF"));
    await save();
    expect(updatedPayload().options).toEqual({});
  });

  it("removes the stored encoding when it is set back to UTF-8", async () => {
    mountEditor(makeAsset({ id: "sw-2", kind: "telnet", port: 2323, username: "", authKind: "none", options: { encoding: "gbk" } }));
    await flush();
    chooseSelectOption(mounted!.container, "Terminal encoding", "utf-8");
    await save();
    expect(updatedPayload()).toMatchObject({ kind: "telnet", port: 2323, options: {} });
    expect((updatedPayload().options as Record<string, unknown>).encoding).toBeUndefined();
  });
});
