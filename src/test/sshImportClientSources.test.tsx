/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, flush, mount, setInputValue, waitFor, waitForRendered, type MountedView } from "./features/reactTestUtils";
import type { SshImportPreviewDto } from "../ipc/types";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    preview: vi.fn(),
    apply: vi.fn(),
    groupList: vi.fn(),
    openFile: vi.fn(),
    openFolder: vi.fn(),
    discard: vi.fn(async () => undefined),
    toast: vi.fn(),
  };
});
const platformMocks = vi.hoisted(() => ({ windows: false, mobile: false }));
vi.mock("../app/platform", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../app/platform")>();
  return { ...actual, isMac: () => false, isWindows: () => platformMocks.windows, isMobile: () => platformMocks.mobile };
});
vi.mock("../ipc/wails", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/wails")>();
  return { ...actual, openWailsFile: mocks.openFile, openWailsFolder: mocks.openFolder };
});
vi.mock("../ui/dialogs", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ui/dialogs")>()),
  discardStaged: mocks.discard,
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    assetApi: { ...actual.assetApi, groupList: mocks.groupList },
    sshImportApi: { preview: mocks.preview, apply: mocks.apply },
  };
});
vi.mock("../features/credentials/useVaultInitGate", () => ({
  useVaultInitGate: () => ({
    ensureVaultInit: vi.fn().mockResolvedValue(true),
    vaultInitGate: null,
    vaultStatus: { initialized: true, unlocked: true },
  }),
}));

import { SshImportDialog } from "../features/explorer/SshImportDialog";
import { useUi } from "../app/store";

const PREVIEW: SshImportPreviewDto = {
  source: "xshell",
  path: "C:/Users/alice/Documents/NetSarang Computer/7/Xshell/Sessions",
  hosts: [
    {
      id: "h0",
      alias: "db01",
      hostname: "db01.example.com",
      port: 2200,
      username: "dba",
      identityFiles: [],
      keyName: "",
      keyFingerprint: "",
      proxyJump: "",
      authMethod: "password",
      group: "生产/数据库",
      source: "db01.xsh",
      action: "add",
      warnings: [],
    },
  ],
  keys: [],
  diagnostics: [{ code: "password-not-imported", source: "Xshell", message: "Xshell passwords are not imported" }],
  truncated: false,
};

let mounted: MountedView | undefined;

function mountDialog(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(
    createElement(QueryClientProvider, { client }, createElement(SshImportDialog, { onClose: () => undefined })),
  );
}

function button(container: ParentNode, label: string): HTMLButtonElement {
  const found = [...container.querySelectorAll<HTMLButtonElement>("button")].find(
    (candidate) => candidate.textContent?.trim() === label,
  );
  if (!found) throw new Error(`Button not found: ${label}`);
  return found;
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  platformMocks.windows = false;
  platformMocks.mobile = false;
  useUi.setState({ pushToast: mocks.toast, appDialog: null });
  mocks.groupList.mockResolvedValue([]);
  mocks.preview.mockResolvedValue(PREVIEW);
  mocks.apply.mockResolvedValue({
    assetsCreated: 1,
    assetsUpdated: 0,
    credentialsCreated: 0,
    credentialsUpdated: 0,
    groupsCreated: 2,
    skipped: 0,
    warnings: [],
  });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("SSH import from other clients", () => {
  it("offers every client source on desktop", async () => {
    mounted = mountDialog();
    await flush();
    for (const label of ["PuTTY", "MobaXterm", "Xshell", "SecureCRT"]) {
      expect(button(mounted.container, label).disabled).toBe(false);
    }
  });

  it("picks a session folder for Xshell, previews it and shows the folder group", async () => {
    mocks.openFolder.mockResolvedValue("/home/alice/Xshell/Sessions");
    mounted = mountDialog();
    await flush();
    clickButton(mounted.container, "Xshell");
    expect(button(mounted.container, "Preview").disabled).toBe(true);
    clickButton(mounted.container, "Choose folder…");
    await waitForRendered(() => expect(button(mounted!.container, "Preview").disabled).toBe(false));
    expect(mocks.openFolder).toHaveBeenCalledTimes(1);
    expect(mocks.openFile).not.toHaveBeenCalled();
    clickButton(mounted.container, "Preview");
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("db01.example.com"));
    expect(mocks.preview).toHaveBeenCalledWith({ source: "xshell", path: "/home/alice/Xshell/Sessions" });
    expect(mounted.container.textContent).toContain("生产/数据库");
    expect(mounted.container.textContent).toContain("Passwords not imported");

    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalledTimes(1));
    expect(mocks.apply.mock.calls[0][0]).toMatchObject({
      source: "xshell",
      path: "/home/alice/Xshell/Sessions",
      hosts: [{ id: "h0", action: "import" }],
    });
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("Groups created 2"));
  });

  it("picks a .reg file for PuTTY and clears the path when the client changes", async () => {
    mocks.openFile.mockResolvedValue("/home/alice/putty.reg");
    mounted = mountDialog();
    await flush();
    clickButton(mounted.container, "PuTTY");
    clickButton(mounted.container, "Choose file…");
    await waitForRendered(() => expect(button(mounted!.container, "Preview").disabled).toBe(false));
    expect(mocks.openFile).toHaveBeenCalledWith([{ name: "PuTTY session export (.reg)", extensions: ["reg"] }]);
    const input = mounted.container.querySelector<HTMLInputElement>("input.font-mono");
    expect(input?.value).toBe("/home/alice/putty.reg");

    clickButton(mounted.container, "MobaXterm");
    expect(mounted.container.querySelector<HTMLInputElement>("input.font-mono")?.value).toBe("");
    expect(button(mounted.container, "Preview").disabled).toBe(true);
  });

  it("previews the PuTTY registry without a file on Windows", async () => {
    platformMocks.windows = true;
    mounted = mountDialog();
    await flush();
    clickButton(mounted.container, "PuTTY");
    expect(button(mounted.container, "Preview").disabled).toBe(false);
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalledTimes(1));
    expect(mocks.preview).toHaveBeenCalledWith({ source: "putty", path: undefined });
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("db01.example.com"));
  });

  it("previews a client's default session location without a path where the platform has one", async () => {
    platformMocks.windows = true;
    mounted = mountDialog();
    await flush();
    clickButton(mounted.container, "Xshell");
    expect(mounted.container.querySelector<HTMLInputElement>("input.font-mono")?.placeholder).toBe("Leave empty to look in the default location automatically");
    expect(button(mounted.container, "Preview").disabled).toBe(false);
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalledTimes(1));
    expect(mocks.preview).toHaveBeenCalledWith({ source: "xshell", path: undefined });
  });

  it("picks an OpenSSH config file on desktop", async () => {
    mocks.openFile.mockResolvedValue("/home/alice/exported_config");
    mounted = mountDialog();
    await flush();
    clickButton(mounted.container, "Choose file…");
    await waitForRendered(() =>
      expect(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')?.value).toBe(
        "/home/alice/exported_config",
      ),
    );
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalledTimes(1));
    expect(mocks.preview).toHaveBeenCalledWith({ source: "ssh-config", path: "/home/alice/exported_config" });
  });

  it("accepts a typed path", async () => {
    mounted = mountDialog();
    await flush();
    clickButton(mounted.container, "SecureCRT");
    const input = mounted.container.querySelector<HTMLInputElement>("input.font-mono");
    if (!input) throw new Error("path input missing");
    setInputValue(input, "  /srv/crt/Sessions  ");
    await flush();
    click(button(mounted.container, "Preview"));
    await waitFor(() => expect(mocks.preview).toHaveBeenCalledTimes(1));
    expect(mocks.preview).toHaveBeenCalledWith({ source: "securecrt", path: "/srv/crt/Sessions" });
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("db01.example.com"));
  });
});

describe("SSH import in the phone apps", () => {
  const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X)";
  const ANDROID = "Mozilla/5.0 (Linux; Android 15; Pixel 9)";
  afterEach(() => vi.restoreAllMocks());
  const openOn = async (userAgent: string) => {
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
    platformMocks.mobile = true;
    mounted = mountDialog();
    await flush();
    return mounted.container;
  };

  it("offers the clients whose sessions the platform can hand over", async () => {
    let container = await openOn(ANDROID);
    expect(["PuTTY", "MobaXterm", "Xshell", "SecureCRT"].map((label) => button(container, label).disabled)).toEqual([false, false, true, true]);
    expect(container.textContent).toContain("cannot be chosen on Android");
    mounted!.unmount();
    container = await openOn(IPHONE);
    expect(["PuTTY", "MobaXterm", "Xshell", "SecureCRT"].map((label) => button(container, label).disabled)).toEqual([false, false, false, false]);
    expect(container.textContent).not.toContain("Termius");
  });

  it("deletes the picked copy when it is replaced and when the dialog closes, not before the preview", async () => {
    mocks.openFile.mockResolvedValueOnce("/cache/wails-picker/1/a.reg").mockResolvedValueOnce("/cache/wails-picker/2/b.reg");
    const container = await openOn(ANDROID);
    clickButton(container, "PuTTY");
    clickButton(container, "Choose file…");
    await waitForRendered(() => expect(button(container, "Preview").disabled).toBe(false));
    clickButton(container, "Choose file…");
    await waitFor(() => expect(mocks.discard.mock.calls).toEqual([["/cache/wails-picker/1/a.reg"]]));
    clickButton(container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalledWith(expect.objectContaining({ source: "putty", path: "/cache/wails-picker/2/b.reg" })));
    expect(mocks.discard).toHaveBeenCalledTimes(1);
    mounted!.unmount();
    mounted = undefined;
    expect(mocks.discard).toHaveBeenLastCalledWith("/cache/wails-picker/2/b.reg");
  });

  it("chooses an ssh config file with the picker", async () => {
    mocks.openFile.mockResolvedValue("/cache/wails-picker/3/config");
    const container = await openOn(IPHONE);
    clickButton(container, "File path");
    clickButton(container, "Choose file…");
    await waitForRendered(() => expect(container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')?.value).toBe("/cache/wails-picker/3/config"));
  });
});
