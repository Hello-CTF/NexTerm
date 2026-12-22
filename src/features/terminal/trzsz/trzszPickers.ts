import { DESKTOP } from "../../../ipc/env";
import { localFileApi } from "../../../ipc/commands";
import { openWailsFiles, openWailsFolder } from "../../../ipc/wails";
import { writeLocalBytes } from "../../../ipc/localFileWrite";
import { dropStaged, saveBrowserBlob } from "../../../ipc/webFiles";
import { ask } from "../../../ui/dialogs";
import { ANDROID_PUBLIC_FOLDER, isAndroidShell, mobileDownloadDir, publishAndroidFile } from "../../../ui/mobileDownload";
import { t } from "../../../i18n";
import { useUi } from "../../../app/store";
import { isWindows } from "../../../app/platform";
import { isCoarsePointerDevice } from "../SelectionActionBar";
import { installTrzszPickers, type TrzszFileDeps } from "./trzszFiles";
import { currentTrzszRequestContext, reportTrzszDeclined } from "./trzszSession";

// pickInputFiles opens the platform's file chooser through a file input; null when the user cancels.
export function pickInputFiles(directory: boolean): Promise<File[] | null> {
  return new Promise((resolve) => {
    const input = document.createElement("input");
    input.type = "file";
    input.multiple = true;
    if (directory) input.setAttribute("webkitdirectory", "");
    input.style.position = "fixed";
    input.style.left = "-9999px";
    document.body.appendChild(input);
    let settled = false;
    const finish = (files: File[] | null) => {
      if (settled) return;
      settled = true;
      window.removeEventListener("focus", onFocus);
      input.remove();
      resolve(files);
    };
    input.addEventListener("change", () => finish(input.files && input.files.length > 0 ? Array.from(input.files) : null));
    input.addEventListener("cancel", () => finish(null));
    const onFocus = () => {
      window.setTimeout(() => {
        if (!input.files || input.files.length === 0) finish(null);
        // A phone converts and copies the chosen photos after its picker closes, before the change event.
      }, isCoarsePointerDevice() ? 30_000 : 800);
    };
    window.addEventListener("focus", onFocus);
    input.click();
  });
}

// androidSaving receives files in a folder of their own below the app download directory and publishes each one,
// with its subfolders, to the shared Downloads folder. The outcome is reported once per transfer, not per file.
function androidSaving(): Pick<TrzszFileDeps, "fixedFolder" | "writeFile"> {
  const reported = new Set<string>();
  const report = (root: string, kind: "info" | "error", message: string) => {
    if (reported.has(root + kind)) return;
    reported.add(root + kind);
    useUi.getState().pushToast(kind, message);
  };
  const save = async (path: string, content: Uint8Array) => {
    const result = await writeLocalBytes(path, content);
    if (result.exists) return result;
    const base = `${await mobileDownloadDir()}/`;
    const [folder, ...segments] = path.slice(base.length).split("/");
    const share = await publishAndroidFile(path, segments.join("/"));
    if (share.published) report(folder, "info", t("Saved to {path}", { path: ANDROID_PUBLIC_FOLDER }));
    else report(folder, "error", t("Received files could not be copied to {folder}; they stay in the app folder {path}", { folder: ANDROID_PUBLIC_FOLDER, path: base + folder }));
    return result;
  };
  let last: Promise<unknown> = Promise.resolve();
  return {
    fixedFolder: {
      label: ANDROID_PUBLIC_FOLDER,
      open: async () => `${await mobileDownloadDir()}/trzsz-${Date.now()}`,
    },
    // One file at a time: trzsz.js starts the next file before the last one is saved, and publishing removes the
    // folder it leaves empty.
    writeFile: (path, content) => {
      const next = last.then(() => save(path, content));
      last = next.catch(() => undefined);
      return next;
    },
  };
}

export function installDefaultTrzszPickers(): void {
  installTrzszPickers(window as never, {
    desktop: DESKTOP,
    windows: isWindows(),
    ask: (message, options) => ask(message, options),
    notify: (kind, message) => useUi.getState().pushToast(kind, message),
    context: currentTrzszRequestContext,
    openFiles: openWailsFiles,
    openFolder: openWailsFolder,
    listFolder: (path) => localFileApi.listFolder(path),
    readRange: (path, offset, maxBytes) => localFileApi.readRange(path, offset, maxBytes),
    writeFile: writeLocalBytes,
    pathExists: async (path) => {
      try {
        await localFileApi.readRange(path, 0, 1);
        return true;
      } catch {
        return false;
      }
    },
    declined: reportTrzszDeclined,
    releaseFiles: (paths) => {
      for (const path of paths) void dropStaged(path).catch(() => undefined);
    },
    pickBrowserFiles: pickInputFiles,
    saveBlob: saveBrowserBlob,
    ...(isAndroidShell() ? androidSaving() : {}),
  });
}
