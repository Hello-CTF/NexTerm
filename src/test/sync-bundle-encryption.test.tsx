/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, flush, flushUntil, mount, setInputValue, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    digest: vi.fn(),
    exportAssets: vi.fn(),
    importBundle: vi.fn(),
    readBundleFile: vi.fn(),
    writeBundleFile: vi.fn(),
    pickBundleBuffer: vi.fn(),
    saveBundleBytes: vi.fn(),
    openWailsFile: vi.fn(),
    pickSavePath: vi.fn(),
    announceMobileSave: vi.fn(),
    promptText: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  sessionApi: {},
  terminalApi: {},
  vaultApi: {},
  syncApi: {
    digest: mocks.digest,
    exportAssets: mocks.exportAssets,
    importBundle: mocks.importBundle,
    readBundleFile: mocks.readBundleFile,
    writeBundleFile: mocks.writeBundleFile,
  },
}));
vi.mock("../ipc/bundleFiles", () => ({
  pickBundleBuffer: mocks.pickBundleBuffer,
  saveBundleBytes: mocks.saveBundleBytes,
}));
vi.mock("../ipc/wails", () => ({
  openWailsFile: mocks.openWailsFile,
}));
vi.mock("../ui/dialogs", () => ({
  promptText: mocks.promptText,
  pickSavePath: mocks.pickSavePath,
  announceMobileSave: mocks.announceMobileSave,
  discardStaged: async () => undefined,
}));

import { SyncBundleCard } from "../features/settings/SyncBundleCard";
import { useUi } from "../app/store";

const DIGEST = {
  origin: "local",
  protocol: 1,
  appVersion: "test",
  desktop: true,
  assets: [
    { id: "a1", name: "web-01", kind: "ssh", host: "10.0.0.1", username: "deploy", updatedAt: 100, deletedAt: null, hasCred: true, groupId: null },
  ],
};

const EXPORTED_BUNDLE = {
  protocol: 1,
  origin: "local",
  exportedAt: Date.now(),
  groups: [],
  assets: [{ id: "a1" }],
  creds: [],
  warnings: [],
};

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  mocks.digest.mockResolvedValue(DIGEST);
  mocks.exportAssets.mockResolvedValue(EXPORTED_BUNDLE);
  mocks.pickSavePath.mockResolvedValue("/home/user/nexterm-assets.nxbm");
  mocks.writeBundleFile.mockResolvedValue({ encrypted: true });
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

async function mountCard() {
  mounted = withClient(createElement(SyncBundleCard));
  clickButton(mounted!.container, "Export asset bundle");
  await flushUntil(() => text().includes("web-01"));
}

function openImport() {
  clickButton(mounted!.container, "Import asset bundle");
}

function exportRow(name: string): HTMLElement {
  const row = [...mounted!.container.querySelectorAll("label")].find((l) => l.textContent?.includes(name));
  if (!row) throw new Error(`row ${name} not found`);
  return row;
}

function exportButton(): HTMLButtonElement {
  const btn = [...mounted!.container.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === "Export asset bundle (.nxbm)",
  ) as HTMLButtonElement | undefined;
  if (!btn) throw new Error("export button not found");
  return btn;
}

describe("SyncBundleCard single .nxbm export format", () => {
  it("enables export after selecting assets without offering a format choice", async () => {
    await mountCard();
    expect(exportButton().disabled).toBe(true);
    click(exportRow("web-01").querySelector('input[type="checkbox"]')!);
    expect(exportButton().disabled).toBe(false);
    expect(text()).toContain("No passphrase set");
    expect(mounted!.container.querySelector("#bundle-password")).not.toBeNull();
  });

  it("disables export for mismatched passphrases and enables it once they match", async () => {
    await mountCard();
    click(exportRow("web-01").querySelector('input[type="checkbox"]')!);
    setInputValue(mounted!.container.querySelector<HTMLInputElement>("#bundle-password")!, "correct-horse");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>("#bundle-password2")!, "battery-staple");
    expect(text()).toContain("The two export passphrases do not match");
    expect(exportButton().disabled).toBe(true);

    setInputValue(mounted!.container.querySelector<HTMLInputElement>("#bundle-password2")!, "correct-horse");
    await flushUntil(() => !exportButton().disabled);
  });

  it("writes password-protected exports as .nxbm with the password and marks the summary as encrypted", async () => {
    await mountCard();
    click(exportRow("web-01").querySelector('input[type="checkbox"]')!);
    setInputValue(mounted!.container.querySelector<HTMLInputElement>("#bundle-password")!, "correct-horse");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>("#bundle-password2")!, "correct-horse");
    click(exportButton());
    await flushUntil(() => text().includes("Exported with encryption"));

    expect(mocks.pickSavePath).toHaveBeenCalledOnce();
    expect(String(mocks.pickSavePath.mock.calls[0]?.[0])).toContain(".nxbm");
    expect(mocks.writeBundleFile).toHaveBeenCalledOnce();
    const [path, content, password] = mocks.writeBundleFile.mock.calls[0] as [string, string, string];
    expect(path).toBe("/home/user/nexterm-assets.nxbm");
    expect(JSON.parse(content).protocol).toBe(1);
    expect(password).toBe("correct-horse");
    expect(mocks.announceMobileSave).toHaveBeenCalledWith(path, mocks.pickSavePath.mock.calls[0]?.[0]);
    expect(mocks.saveBundleBytes).not.toHaveBeenCalled();
    expect(mounted!.container.querySelector<HTMLInputElement>("#bundle-password")!.value).toBe("");
  });

  it("exports an unencrypted .nxbm container when the passphrase is blank", async () => {
    await mountCard();
    click(exportRow("web-01").querySelector('input[type="checkbox"]')!);
    click(exportButton());
    await flushUntil(() => text().includes("Exported"));

    expect(mocks.writeBundleFile).toHaveBeenCalledOnce();
    const [, content, password] = mocks.writeBundleFile.mock.calls[0] as [string, string, string];
    expect(JSON.parse(content).protocol).toBe(1);
    expect(password).toBe("");
    expect(text()).toContain("Exported");
  });
});

describe("SyncBundleCard encrypted import", () => {
  it("prompts for a passphrase after reading an encrypted bundle on desktop and rereads the same file with it", async () => {
    mocks.openWailsFile.mockResolvedValue("/home/user/backup.nxbm");
    mocks.readBundleFile
      .mockRejectedValueOnce({ code: "bad_param", message: "The asset bundle is encrypted. Provide the passphrase." })
      .mockResolvedValue(
        JSON.stringify({ protocol: 1, origin: "other", exportedAt: Date.now(), groups: [], assets: [], creds: [] }),
      );
    mocks.promptText.mockResolvedValue("correct-horse");
    await mountCard();
    openImport();
    clickButton(mounted!.container, "Choose asset bundle file…");
    await flushUntil(() => text().includes("Confirm import of 0 assets"));

    expect(mocks.promptText).toHaveBeenCalledOnce();
    expect(mocks.openWailsFile).toHaveBeenCalledOnce();
    expect(mocks.readBundleFile).toHaveBeenCalledTimes(2);
    expect(mocks.readBundleFile).toHaveBeenLastCalledWith("/home/user/backup.nxbm", "correct-horse");
    expect(text()).toContain("backup.nxbm");
  });

  it("shows the decryption failure reason for an incorrect passphrase", async () => {
    mocks.openWailsFile.mockResolvedValue("/home/user/backup.nxbm");
    mocks.readBundleFile
      .mockRejectedValueOnce({ code: "bad_param", message: "The asset bundle is encrypted. Provide the passphrase." })
      .mockRejectedValue({ code: "decrypt", message: "Asset bundle decryption failed: the passphrase is wrong or the data has been tampered with" });
    mocks.promptText.mockResolvedValue("wrong-password");
    await mountCard();
    openImport();
    clickButton(mounted!.container, "Choose asset bundle file…");
    await flushUntil(() => text().includes("the passphrase is wrong or the data has been tampered with"));
    expect(mocks.importBundle).not.toHaveBeenCalled();
  });

  it("returns quietly when passphrase entry is canceled without reporting an error or importing", async () => {
    mocks.openWailsFile.mockResolvedValue("/home/user/backup.nxbm");
    mocks.readBundleFile.mockRejectedValue({ code: "bad_param", message: "The asset bundle is encrypted. Provide the passphrase." });
    mocks.promptText.mockResolvedValue(null);
    await mountCard();
    openImport();
    clickButton(mounted!.container, "Choose asset bundle file…");
    await flush();
    expect(text()).not.toContain("the passphrase is wrong");
    expect(mocks.readBundleFile).toHaveBeenCalledTimes(1);
    expect(mocks.importBundle).not.toHaveBeenCalled();
  });

  it("mentions only .nxbm in the desktop import hint", async () => {
    await mountCard();
    openImport();
    await flushUntil(() => text().includes("Choose asset bundle file"));
    expect(text()).toContain("Only .nxbm asset bundles are supported");
    expect(text()).not.toContain(".json");
  });
});

describe("SyncBundleCard passphrase row responsive layout", () => {
  it("stacks the passphrase label above its input on narrow widths and lets the input shrink", async () => {
    await mountCard();
    const row = mounted!.container.querySelector('label[for="bundle-password"]')!.parentElement!;
    expect(row.className).toContain("flex-col");
    expect(row.className).toContain("sm:flex-row");
    const item = mounted!.container.querySelector<HTMLInputElement>("#bundle-password")!.closest(".nx-field")!.parentElement!;
    expect(item.parentElement).toBe(row);
    expect(item.className).toContain("min-w-0");
    const label = mounted!.container.querySelector('label[for="bundle-password"]')!;
    expect(label.className).toContain("sm:shrink-0");
  });
});
