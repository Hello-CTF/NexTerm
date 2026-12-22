/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TrzszFileDeps } from "../features/terminal/trzsz/trzszFiles";

const mocks = vi.hoisted(() => ({
  install: vi.fn(),
  listFolder: vi.fn(),
  readRange: vi.fn(),
  write: vi.fn(),
  drop: vi.fn(async () => undefined),
  ask: vi.fn(),
  pushToast: vi.fn(),
  declined: vi.fn(),
  context: vi.fn(),
  openFiles: vi.fn(),
  openFolder: vi.fn(),
  saveBlob: vi.fn(),
  android: vi.fn(() => false),
  publish: vi.fn(),
}));

vi.mock("../features/terminal/trzsz/trzszFiles", () => ({ installTrzszPickers: mocks.install }));
vi.mock("../features/terminal/trzsz/trzszSession", () => ({
  currentTrzszRequestContext: mocks.context,
  reportTrzszDeclined: mocks.declined,
}));
vi.mock("../ipc/env", () => ({ DESKTOP: true }));
vi.mock("../app/platform", () => ({ isWindows: () => true }));
vi.mock("../ipc/commands", () => ({
  localFileApi: { listFolder: mocks.listFolder, readRange: mocks.readRange },
}));
vi.mock("../ipc/wails", () => ({ openWailsFiles: mocks.openFiles, openWailsFolder: mocks.openFolder }));
vi.mock("../ipc/localFileWrite", () => ({ writeLocalBytes: mocks.write }));
vi.mock("../ipc/webFiles", () => ({ dropStaged: mocks.drop, saveBrowserBlob: mocks.saveBlob }));
vi.mock("../ui/dialogs", () => ({ ask: mocks.ask }));
vi.mock("../ui/mobileDownload", () => ({
  ANDROID_PUBLIC_FOLDER: "Downloads/NexTerm",
  isAndroidShell: mocks.android,
  mobileDownloadDir: async () => "/ext/Download",
  publishAndroidFile: mocks.publish,
}));
vi.mock("../app/store", () => ({ useUi: { getState: () => ({ pushToast: mocks.pushToast }) } }));

import { installDefaultTrzszPickers } from "../features/terminal/trzsz/trzszPickers";

function installed(): TrzszFileDeps {
  installDefaultTrzszPickers();
  expect(mocks.install).toHaveBeenCalledTimes(1);
  const [win, deps] = mocks.install.mock.calls[0] as [unknown, TrzszFileDeps];
  expect(win).toBe(window);
  return deps;
}

beforeEach(() => vi.clearAllMocks());
afterEach(() => {
  vi.useRealTimers();
  document.body.innerHTML = "";
});

const bytes = new Uint8Array([97]);

describe("installDefaultTrzszPickers", () => {
  it("passes the platform flags and forwards the dialog, toast and folder calls", async () => {
    const deps = installed();
    expect(deps.desktop).toBe(true);
    expect(deps.windows).toBe(true);
    expect(deps.context).toBe(mocks.context);
    expect(deps.declined).toBe(mocks.declined);
    expect(deps.openFiles).toBe(mocks.openFiles);
    expect(deps.openFolder).toBe(mocks.openFolder);
    expect(deps.saveBlob).toBe(mocks.saveBlob);
    deps.releaseFiles?.(["/a", "/b"]);
    expect(mocks.drop.mock.calls).toEqual([["/a"], ["/b"]]);

    mocks.ask.mockResolvedValue(true);
    await expect(deps.ask("go?", { title: "t", kind: "warning" })).resolves.toBe(true);
    expect(mocks.ask).toHaveBeenCalledWith("go?", { title: "t", kind: "warning" });

    deps.notify("error", "boom");
    expect(mocks.pushToast).toHaveBeenCalledWith("error", "boom");

    const listing = { name: "d", files: [], emptyDirs: [] };
    mocks.listFolder.mockResolvedValue(listing);
    await expect(deps.listFolder("/d")).resolves.toBe(listing);
    expect(mocks.listFolder).toHaveBeenCalledWith("/d");

    mocks.readRange.mockResolvedValue({ size: 3, contentBase64: "YWJj" });
    await expect(deps.readRange("/f", 1, 2)).resolves.toEqual({ size: 3, contentBase64: "YWJj" });
    expect(mocks.readRange).toHaveBeenCalledWith("/f", 1, 2);

    mocks.write.mockResolvedValue({ exists: true });
    await expect(deps.writeFile("/f", bytes)).resolves.toEqual({ exists: true });
    expect(mocks.write).toHaveBeenCalledWith("/f", bytes);
  });

  it("reports pathExists from whether a one-byte read succeeds", async () => {
    const deps = installed();
    mocks.readRange.mockResolvedValueOnce({ size: 1, contentBase64: "YQ==" });
    await expect(deps.pathExists("/there")).resolves.toBe(true);
    expect(mocks.readRange).toHaveBeenCalledWith("/there", 0, 1);
    mocks.readRange.mockRejectedValueOnce(new Error("missing"));
    await expect(deps.pathExists("/gone")).resolves.toBe(false);
  });

  it("has no fixed folder outside Android", () => {
    expect(installed().fixedFolder).toBeUndefined();
  });

  it("saves into the app download directory on Android and publishes one file at a time", async () => {
    mocks.android.mockReturnValueOnce(true);
    const deps = installed();
    expect(deps.fixedFolder?.label).toBe("Downloads/NexTerm");
    const root = await deps.fixedFolder!.open();
    expect(root).toMatch(/^\/ext\/Download\/trzsz-\d+$/);
    expect(mocks.openFolder).not.toHaveBeenCalled();

    mocks.write.mockResolvedValue({ exists: false });
    let publishing = 0;
    mocks.publish.mockImplementation(async () => {
      publishing += 1;
      expect(publishing).toBe(1);
      await Promise.resolve();
      publishing -= 1;
      return { source: "content://1", mime: "", published: true };
    });
    await Promise.all([deps.writeFile(`${root}/a.txt`, bytes), deps.writeFile(`${root}/docs/b.txt`, bytes)]);
    expect(mocks.publish.mock.calls).toEqual([[`${root}/a.txt`, "a.txt"], [`${root}/docs/b.txt`, "docs/b.txt"]]);
    expect(mocks.pushToast.mock.calls).toEqual([["info", "Saved to Downloads/NexTerm"]]);

    mocks.publish.mockResolvedValue({ source: "x", mime: "", published: false });
    await deps.writeFile(`${root}/c.txt`, bytes);
    expect(mocks.pushToast).toHaveBeenLastCalledWith("error", expect.stringContaining(root));

    mocks.publish.mockClear();
    mocks.write.mockRejectedValueOnce(new Error("disk full"));
    await expect(deps.writeFile(`${root}/d.txt`, bytes)).rejects.toThrow("disk full");
    mocks.write.mockResolvedValue({ exists: true });
    await expect(deps.writeFile(`${root}/e.txt`, bytes)).resolves.toEqual({ exists: true });
    expect(mocks.publish).not.toHaveBeenCalled();
  });

  describe("pickBrowserFiles", () => {
    function pending(directory: boolean) {
      const promise = installed().pickBrowserFiles(directory);
      const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
      expect(input).not.toBeNull();
      return { promise, input };
    }
    function setFiles(input: HTMLInputElement, files: File[]) {
      Object.defineProperty(input, "files", { configurable: true, value: files });
    }

    it("resolves with the chosen files and removes the input", async () => {
      const { promise, input } = pending(false);
      expect(input.multiple).toBe(true);
      expect(input.hasAttribute("webkitdirectory")).toBe(false);
      const file = new File(["a"], "a.txt");
      setFiles(input, [file]);
      input.dispatchEvent(new Event("change"));
      await expect(promise).resolves.toEqual([file]);
      expect(document.querySelector('input[type="file"]')).toBeNull();
    });

    it("marks the input as a directory picker when asked", async () => {
      const { promise, input } = pending(true);
      expect(input.hasAttribute("webkitdirectory")).toBe(true);
      input.dispatchEvent(new Event("cancel"));
      await expect(promise).resolves.toBeNull();
    });

    it("resolves null when change fires with no files", async () => {
      const { promise, input } = pending(false);
      setFiles(input, []);
      input.dispatchEvent(new Event("change"));
      await expect(promise).resolves.toBeNull();
    });

    it("resolves null when the window regains focus without a selection", async () => {
      vi.useFakeTimers();
      const { promise, input } = pending(false);
      setFiles(input, []);
      window.dispatchEvent(new Event("focus"));
      await vi.advanceTimersByTimeAsync(800);
      await expect(promise).resolves.toBeNull();
      expect(document.querySelector('input[type="file"]')).toBeNull();
    });

    it("keeps waiting after focus when files were chosen and settles only once", async () => {
      vi.useFakeTimers();
      const { promise, input } = pending(false);
      const file = new File(["b"], "b.txt");
      setFiles(input, [file]);
      window.dispatchEvent(new Event("focus"));
      await vi.advanceTimersByTimeAsync(800);
      input.dispatchEvent(new Event("change"));
      await expect(promise).resolves.toEqual([file]);
      input.dispatchEvent(new Event("cancel"));
    });
  });
});
