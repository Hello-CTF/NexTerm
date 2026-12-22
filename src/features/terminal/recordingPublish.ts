// A recording on Android is written into the app download directory, which file managers cannot show. It is published
// once it ends, however that happens: the stop action, a write failure, or its terminal closing.

import { useUi } from "../../app/store";
import { terminalApi } from "../../ipc/commands";
import { announceMobileSave } from "../../ui/dialogs";
import { ANDROID_PUBLIC_FOLDER, isAndroidShell, publishRecordedFile, shareAction } from "../../ui/mobileDownload";
import { t } from "../../i18n";

type UiState = ReturnType<typeof useUi.getState>;

const RECHECK_MS = 5000;

function tabOpen(state: UiState, tabId: string): boolean {
  return state.workspaces.some((workspace) => workspace.panes.some((pane) => pane.tabs.some((tab) => tab.tabId === tabId)));
}

// startRecordingTo starts a recording; on Android it also publishes the file when the recording ends.
export async function startRecordingTo(tabId: string, path: string, name: string): Promise<void> {
  const before = useUi.getState().recordings[tabId]?.generation ?? 0;
  await terminalApi.recordStart(tabId, path);
  if (!isAndroidShell()) return;
  // A late answer about an earlier recording must not end this one, so its own generation is asked for.
  let first = before + 1;
  try {
    first = (await terminalApi.recordingStatus(tabId)).generation;
  } catch {
    // The tab may have closed meanwhile; the checks below find that out.
  }
  // The terminal keeps showing the path of a failed recording, so that file stays where it was written.
  publishWhenEnded(tabId, first, (failed) => void announceMobileSave(path, name, { keepPrivate: failed })).start();
}

// resumeRecordingPublish publishes a recording an earlier page started, once it has ended. The backend knows whether
// it still runs; this page has not heard of it yet.
export function resumeRecordingPublish(tabId: string, path: string, name: string): void {
  publishWhenEnded(tabId, 1, () => {
    void publishRecordedFile(path, name).then((share) => {
      const { pushToast } = useUi.getState();
      if (share.published) pushToast("success", t("Saved to {path}", { path: ANDROID_PUBLIC_FOLDER }), shareAction(share));
      else pushToast("error", t("Not copied to {folder}; still in the app folder: {names}", { names: name, folder: ANDROID_PUBLIC_FOLDER }), shareAction(share));
    });
  }).ask();
}

function publishWhenEnded(tabId: string, first: number, publish: (failed: boolean) => void): { start: () => void; ask: () => void } {
  let done = false;
  let checking = false;
  const finish = (failed: boolean) => {
    if (done) return;
    done = true;
    unsubscribe();
    publish(failed);
  };
  // The view of the terminal is gone. The backend forgets a closed tab after it closed the recording file; a tab it
  // still knows (detached, or another view has it) keeps recording and is asked again.
  const checkClosed = async () => {
    if (done || checking) return;
    checking = true;
    let state: string | null = null;
    try {
      const status = await terminalApi.recordingStatus(tabId);
      state = status.generation >= first ? status.state : null;
    } catch (error) {
      if ((error as { code?: unknown } | null)?.code === "not_found") state = "stopped";
    }
    if (state === "stopped" || state === "failed") {
      finish(state === "failed");
      return;
    }
    // checking stays set until then, so store updates in between start no further requests.
    window.setTimeout(() => {
      checking = false;
      if (!done) check(useUi.getState());
    }, RECHECK_MS);
  };
  const check = (state: UiState) => {
    const status = state.recordings[tabId];
    if (status && status.generation >= first && (status.state === "stopped" || status.state === "failed")) finish(status.state === "failed");
    else if (!tabOpen(state, tabId)) void checkClosed();
  };
  const unsubscribe = useUi.subscribe(check);
  return { start: () => check(useUi.getState()), ask: () => void checkClosed() };
}
