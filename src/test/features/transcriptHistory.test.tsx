/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import {
  click,
  deferred,
  flush,
  flushUntil,
  mount,
  setInputValue,
  chooseSelectOption,
  waitFor,
  waitForRendered,
  type MountedView,
} from "./reactTestUtils";
import { chosenOptionLabels, optionLabels, selectedLabel } from "./selectProbe";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  transcriptHosts: vi.fn(),
  transcriptList: vi.fn(),
  transcriptRead: vi.fn(),
  transcriptSearch: vi.fn(),
  transcriptRemove: vi.fn(),
  transcriptSyncOptIn: vi.fn(),
  transcriptExportCast: vi.fn(),
  transcriptExportText: vi.fn(),
  transcriptStar: vi.fn(),
  transcriptExportArchive: vi.fn(),
  transcriptExportArchiveProgress: vi.fn(),
  transcriptCancelArchive: vi.fn(),
  addTab: vi.fn(),
  pickSavePath: vi.fn(),
  finishSave: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
  copyText: vi.fn(),
  web: true,
  updateTab: vi.fn(),
  uiState: {
    pushToast: null as unknown,
    updateTab: null as unknown,
    addTab: null as unknown,
    workspaces: [] as { id: string; assetId?: string }[],
    activeWorkspaceId: null as string | null,
  },
}));

vi.mock("../../ipc/commands", () => ({
  assetApi: { list: mocks.assetList },
  call: vi.fn(),
  syncApi: { linkGet: vi.fn(async () => ({ url: "", username: "", hasPassword: false })) },
  transcriptApi: {
    hosts: mocks.transcriptHosts,
    list: mocks.transcriptList,
    read: mocks.transcriptRead,
    search: mocks.transcriptSearch,
    remove: mocks.transcriptRemove,
    syncOptIn: mocks.transcriptSyncOptIn,
    exportCast: mocks.transcriptExportCast,
    exportText: mocks.transcriptExportText,
    star: mocks.transcriptStar,
    exportArchive: mocks.transcriptExportArchive,
    exportArchiveProgress: mocks.transcriptExportArchiveProgress,
    cancelArchive: mocks.transcriptCancelArchive,
  },
  sessionApi: {},
  terminalApi: {},
}));
vi.mock("../../ui/dialogs", () => ({
  ask: mocks.ask,
  pickSavePath: mocks.pickSavePath,
  finishSave: mocks.finishSave,
}));
vi.mock("../../ipc/env", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/env")>()),
  get WEB() {
    return mocks.web;
  },
}));
vi.mock("../../ui/clipboard", () => ({ copyText: mocks.copyText }));
vi.mock("../../app/store", () => {
  mocks.uiState.pushToast = mocks.toast;
  mocks.uiState.updateTab = mocks.updateTab;
  mocks.uiState.addTab = mocks.addTab;
  const useUi = (selector: (state: typeof mocks.uiState) => unknown) => selector(mocks.uiState);
  useUi.getState = () => mocks.uiState;
  return { useUi };
});

import { TranscriptHistoryPanel } from "../../features/terminal/TranscriptHistoryPanel";
import {
  chunkToText,
  createTranscriptDecoder,
  formatTranscriptBytes,
  stripAnsi,
} from "../../features/terminal/transcriptText";

// hostCount is the number of hosts the picker offers; its placeholder is not an option.
const hostCount = (): number => {
  return document.querySelector('button[aria-label="Choose hosts"]') ? optionLabels(document.body, "Choose hosts").length : -1;
};

const ASSET = {
  id: "01J0NEXTERMLOCALDEVICE0001",
  groupId: null,
  kind: "local" as const,
  name: "当前设备",
  host: null,
  port: null,
  username: null,
  authKind: null,
  keyPath: null,
  credId: null,
  options: {},
  tags: "",
  note: "",
  sort: 0,
  createdAt: 1,
  updatedAt: 1,
  deletedAt: null,
  builtin: true,
};

function summary(overrides: Record<string, unknown> = {}) {
  return {
    id: "01JTRANSCRIPTSEED000000001",
    sessionId: "session-1",
    assetId: ASSET.id,
    assetName: "当前设备",
    assetKind: "local",
    assetDeleted: false,
    startedAt: 1700000000000,
    endedAt: 1700000060000,
    bytes: 42,
    chunks: 2,
    truncated: false,
    active: false,
    ...overrides,
  };
}

function readResult(chunks: { seq: number; dataBase64: string }[], done = true) {
  return {
    chunks: chunks.map((chunk) => ({ seq: chunk.seq, tabId: "tab-1", ts: 1700000000000 + chunk.seq, dataBase64: chunk.dataBase64 })),
    nextSeq: chunks.length ? chunks[chunks.length - 1].seq + 1 : 0,
    done,
    totalBytes: 42,
  };
}

function b64(text: string): string {
  return btoa(String.fromCharCode(...new TextEncoder().encode(text)));
}

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.assetList.mockResolvedValue([ASSET]);
  mocks.transcriptHosts.mockResolvedValue([]);
  mocks.transcriptList.mockResolvedValue([]);
  mocks.transcriptRead.mockResolvedValue(readResult([]));
  mocks.transcriptSearch.mockResolvedValue({ matches: [], truncated: false });
  mocks.ask.mockResolvedValue(true);
  mocks.copyText.mockResolvedValue(undefined);
  mocks.web = true;
  mocks.uiState.workspaces = [];
  mocks.uiState.activeWorkspaceId = null;
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("TranscriptHistoryPanel", () => {
  it("requires an explicit host choice for a generic history open", async () => {
    const other = { ...ASSET, id: "01J0OTHERHOST0000000001", name: "other-host", builtin: false };
    mocks.assetList.mockResolvedValue([other, ASSET]);
    mocks.uiState.workspaces = [{ id: "ws-1", assetId: ASSET.id }];
    mocks.uiState.activeWorkspaceId = "ws-1";
    mounted = mount(createElement(TranscriptHistoryPanel, { workspaceId: "ws-1" }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Choose a host to view terminal history"));
    expect(mocks.transcriptList).not.toHaveBeenCalled();
    expect(selectedLabel(mounted.container, "Choose hosts")).toBe("Choose a host");
    chooseSelectOption(mounted.container, "Choose hosts", "other-host");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("No terminal history for this host"));
    expect(mocks.transcriptList).toHaveBeenCalledWith(other.id);
    expect(mocks.transcriptList).not.toHaveBeenCalledWith(ASSET.id);
  });

  it("shows no host selector and lists only the fixed host's history when scoped", async () => {
    mounted = mount(
      createElement(TranscriptHistoryPanel, { workspaceId: "ws-1", assetId: ASSET.id, fixedHost: true }),
    );
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("No terminal history for this host"));
    expect(mounted.container.querySelector('button[aria-label="Choose hosts"]')).toBeNull();
    expect(mocks.transcriptList).toHaveBeenCalledWith(ASSET.id);
    expect(mocks.assetList).not.toHaveBeenCalled();
  });

  it("uses an explicit assetId even when its source workspace is gone", async () => {
    const other = { ...ASSET, id: "01J0OTHERHOST0000000001", name: "other-host", builtin: false };
    mocks.assetList.mockResolvedValue([other, ASSET]);
    mocks.uiState.workspaces = [{ id: "ws-tools" }];
    mocks.uiState.activeWorkspaceId = "ws-tools";
    mounted = mount(
      createElement(TranscriptHistoryPanel, { workspaceId: "ws-tools", assetId: ASSET.id }),
    );
    await flushUntil(
      () =>
        hostCount() === 2 &&
        (mounted!.container.textContent ?? "").includes("No terminal history for this host"),
    );
    expect(mocks.transcriptList).toHaveBeenCalledWith(ASSET.id);
    expect(mocks.transcriptList).not.toHaveBeenCalledWith(other.id);
  });

  it("persists a manual filter for ordinary opens and applies a later explicit assetId", async () => {
    const hostA = { ...ASSET, id: "01J0HOSTAAAAAAAAAAAA0001", name: "host-a", builtin: false };
    const hostB = { ...ASSET, id: "01J0HOSTBBBBBBBBBBBB0001", name: "host-b", builtin: false };
    mocks.assetList.mockResolvedValue([hostA, hostB, ASSET]);
    mocks.uiState.workspaces = [{ id: "ws-1", assetId: hostA.id }];
    mocks.uiState.activeWorkspaceId = "ws-1";
    mounted = mount(
      createElement(TranscriptHistoryPanel, { workspaceId: "ws-tools", assetId: hostA.id, visible: false }),
    );
    await flushUntil(
      () =>
        hostCount() === 3 &&
        (mounted!.container.textContent ?? "").includes("No terminal history for this host"),
    );
    expect(mocks.transcriptList).toHaveBeenLastCalledWith(hostA.id);

    const rerender = (visible: boolean, assetId?: string) =>
      act(() => {
        mounted!.root.render(
          createElement(TranscriptHistoryPanel, { workspaceId: "ws-tools", assetId, visible }),
        );
      });

    chooseSelectOption(mounted.container, "Choose hosts", "host-b");
    await flushUntil(
      () =>
        mocks.transcriptList.mock.calls.some((call) => call[0] === hostB.id) &&
        (mounted!.container.textContent ?? "").includes("No terminal history for this host"),
    );
    expect(mocks.updateTab).toHaveBeenCalledWith("history", { assetId: hostB.id });
    const hostACalls = mocks.transcriptList.mock.calls.filter((call) => call[0] === hostA.id).length;

    mocks.uiState.workspaces = [{ id: "ws-1", assetId: hostA.id }];
    rerender(false, hostB.id);
    rerender(true, hostB.id);
    await flush();
    expect(chosenOptionLabels(mounted.container, "Choose hosts")).toEqual(["host-b"]);
    expect(mocks.transcriptList.mock.calls.filter((call) => call[0] === hostA.id)).toHaveLength(hostACalls);

    rerender(true, ASSET.id);
    await flushUntil(
      () =>
        chosenOptionLabels(mounted!.container, "Choose hosts").join() === ASSET.name &&
        mocks.transcriptList.mock.calls.some((call) => call[0] === ASSET.id) &&
        (mounted!.container.textContent ?? "").includes("No terminal history for this host"),
    );
    expect(chosenOptionLabels(mounted.container, "Choose hosts")).toEqual([ASSET.name]);
  });

  it("shows empty state when the host has no transcripts", async () => {
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(
      () =>
        hostCount() === 1 &&
        (mounted!.container.textContent ?? "").includes("No terminal history for this host"),
    );
    expect(mounted.container.textContent).toContain("No terminal history for this host");
    expect(mocks.transcriptList).toHaveBeenCalledWith(ASSET.id);
  });

  it("shows host error state when asset list fails", async () => {
    mocks.assetList.mockRejectedValue(new Error("boom"));
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Could not read the host list"));
  });

  it("shows session error state when transcript list fails", async () => {
    mocks.transcriptList.mockRejectedValue(new Error("db down"));
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Could not read terminal history"));
  });

  it("lists sessions chronologically with honest badges", async () => {
    mocks.transcriptList.mockResolvedValue([
      summary({ id: "01JTRANSCRIPTSEED000000002", active: true, endedAt: null }),
      summary({ id: "01JTRANSCRIPTSEED000000003", endedAt: null, active: false }),
      summary({ id: "01JTRANSCRIPTSEED000000004", truncated: true }),
    ]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length >= 3);
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("In progress");
    expect(text).toContain("Ended abnormally");
    expect(text).toContain("Ended");
    expect(text).toContain("Truncated");
  });

  it("marks deleted hosts on session rows", async () => {
    mocks.transcriptList.mockResolvedValue([summary({ assetDeleted: true })]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes(" · Host deleted"));
  });

  it("reads output and strips ansi escapes for display", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue(
      readResult([
        { seq: 0, dataBase64: b64("\u001b[31mred text\u001b[0m\r\n") },
        { seq: 1, dataBase64: b64("plain\r\n") },
      ]),
    );
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    const row = mounted.container.querySelector("tbody tr");
    expect(row).not.toBeNull();
    click(row!);
    await waitFor(() => expect(mocks.transcriptRead).toHaveBeenCalledWith(summary().id, 0, 524288));
    const pre = mounted.container.querySelector("pre");
    expect(pre?.textContent).toContain("red text");
    expect(pre?.textContent).toContain("plain");
    expect(pre?.textContent).not.toContain("\u001b[31m");
  });

  it("paginates with load-more until done", async () => {
    mocks.transcriptList.mockResolvedValue([summary({ chunks: 3 })]);
    mocks.transcriptRead
      .mockResolvedValueOnce(readResult([{ seq: 0, dataBase64: b64("one\r\n") }], false))
      .mockResolvedValueOnce(
        readResult([
          { seq: 1, dataBase64: b64("two\r\n") },
          { seq: 2, dataBase64: b64("three\r\n") },
        ]),
      );
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => (mounted!.container.querySelector("pre")?.textContent ?? "").includes("one"));
    const more = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Load more"));
    expect(more).not.toBeUndefined();
    click(more!);
    await flushUntil(() => {
      const text = mounted!.container.querySelector("pre")?.textContent ?? "";
      return text.includes("two") && text.includes("three");
    });
    expect(mocks.transcriptRead).toHaveBeenLastCalledWith(summary().id, 1, 524288);
  });

  it("searches the selected transcript and jumps to matches", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue(readResult([{ seq: 0, dataBase64: b64("needle here\r\n") }]));
    mocks.transcriptSearch.mockResolvedValue({ matches: [{ seq: 0, ts: 1700000000000, preview: "needle here" }], truncated: false });
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(
      () =>
        hostCount() === 1 &&
        (mounted!.container.textContent ?? "").includes("Ended"),
    );
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => mounted!.container.querySelector("pre") !== null);

    const input = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Search terminal records"]');
    expect(input).not.toBeNull();
    setInputValue(input!, "needle");
    const searchButton = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Search");
    click(searchButton!);
    await flushUntil(() => mounted!.container.querySelector('button[title="needle here"]') !== null);
    expect(mocks.transcriptSearch).toHaveBeenCalledWith(summary().id, "needle");
  });

  async function searchSelected(result: unknown, expectedText: string) {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue(readResult([{ seq: 0, dataBase64: b64("data\r\n") }]));
    mocks.transcriptSearch.mockResolvedValue(result);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => mounted!.container.querySelector("pre") !== null);
    const input = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Search terminal records"]');
    setInputValue(input!, "x");
    const searchButton = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Search");
    click(searchButton!);
    await flushUntil(() => (mounted!.container.textContent ?? "").includes(expectedText));
  }

  it("says the search limit was reached instead of reporting no matches", async () => {
    await searchSelected({ matches: [], truncated: true, truncatedReason: "scan_limit" }, "search limit reached");
    expect(mounted!.container.textContent).not.toContain("No matching content");
  });

  it("warns that results are partial when the match cap was reached", async () => {
    await searchSelected(
      { matches: [{ seq: 0, ts: 1700000000000, preview: "needle here" }], truncated: true, truncatedReason: "matches" },
      "Search limit reached",
    );
    expect(mounted!.container.querySelector('button[title="needle here"]')).not.toBeNull();
  });

  it("keeps the plain no-match message when the search was complete", async () => {
    await searchSelected({ matches: [], truncated: false }, "No matching content");
    expect(mounted!.container.textContent).not.toMatch(/search limit reached/i);
  });

  it("shows search error state", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue(readResult([{ seq: 0, dataBase64: b64("data\r\n") }]));
    mocks.transcriptSearch.mockRejectedValue(new Error("search exploded"));
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => mounted!.container.querySelector("pre") !== null);
    const input = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Search terminal records"]');
    setInputValue(input!, "x");
    const searchButton = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Search");
    click(searchButton!);
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Search failed"));
  });

  it("deletes a transcript after confirmation and reloads", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRemove.mockResolvedValue(undefined);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    const deleteButton = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Delete this record"]');
    expect(deleteButton).not.toBeNull();
    click(deleteButton!);
    await waitFor(() => expect(mocks.transcriptRemove).toHaveBeenCalledWith(summary().id));
    await waitFor(() => expect(mocks.transcriptList.mock.calls.length).toBeGreaterThanOrEqual(2));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Terminal record deleted");
  });

  it("keeps the transcript when deletion is not confirmed", async () => {
    mocks.ask.mockResolvedValue(false);
    mocks.transcriptList.mockResolvedValue([summary()]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Delete this record"]')!);
    await flush();
    expect(mocks.transcriptRemove).not.toHaveBeenCalled();
  });

  it("keeps sync enabled and skips the sync API when disabling is cancelled", async () => {
    const synced = summary({ syncOptIn: true });
    mocks.transcriptList.mockResolvedValue([synced]);
    mocks.ask.mockResolvedValue(false);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Sync turned on"));
    const listCalls = mocks.transcriptList.mock.calls.length;
    const syncButton = mounted.container.querySelector<HTMLButtonElement>(
      'button[aria-label="Turn off sync for this record"]',
    );
    expect(syncButton).not.toBeNull();
    expect(syncButton?.title).toBe(
      "Account sync is on for this record. If you turn it off, synced copies on other devices will be deleted and the record on this device is kept.",
    );

    click(syncButton!);
    await waitFor(() => expect(mocks.ask).toHaveBeenCalledTimes(1));
    await flush();

    expect(mocks.ask).toHaveBeenCalledWith(
      "Turn off account sync for this record?\n\nSynced copies on other devices will be deleted and the local record is kept.",
      { title: "Turn off account sync", kind: "warning" },
    );
    expect(mocks.transcriptSyncOptIn).not.toHaveBeenCalled();
    expect(mocks.transcriptList.mock.calls.length).toBe(listCalls);
    expect(synced).toMatchObject({ syncOptIn: true });
    expect(syncButton?.textContent?.trim()).toBe("Sync turned on");
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("enables sync with an explicit true opt-in and reloads without confirmation", async () => {
    const unsynced = summary();
    mocks.transcriptList
      .mockResolvedValueOnce([unsynced])
      .mockResolvedValue([summary({ syncOptIn: true })]);
    mocks.transcriptSyncOptIn.mockResolvedValue({});
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Turn on sync for this record"]') !== null);

    click(mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Turn on sync for this record"]')!);

    await waitFor(() => expect(mocks.transcriptSyncOptIn).toHaveBeenCalledWith(unsynced.id, true));
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Turn off sync for this record"]') !== null);
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.transcriptList.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Sync turned on for this record");
  });

  it("stars a recording and reloads the list", async () => {
    const plain = summary();
    mocks.transcriptList.mockResolvedValueOnce([plain]).mockResolvedValue([summary({ starred: true })]);
    mocks.transcriptStar.mockResolvedValue(undefined);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Star this recording"]') !== null);

    click(mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Star this recording"]')!);

    await waitFor(() => expect(mocks.transcriptStar).toHaveBeenCalledWith(plain.id, true));
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Unstar this recording"]') !== null);
    expect(mounted.container.querySelector('button[aria-label="Unstar this recording"]')?.getAttribute("aria-pressed")).toBe("true");
  });

  it("lists only starred recordings when the filter is on", async () => {
    mocks.transcriptList.mockImplementation(async (_assetId: string, starredOnly?: boolean) =>
      starredOnly ? [] : [summary()],
    );
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => mounted!.container.querySelector('button[aria-label="Star this recording"]') !== null);
    const filter = [...mounted.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Starred only"))!;

    click(filter);

    await waitFor(() => expect(mocks.transcriptList).toHaveBeenLastCalledWith(ASSET.id, true));
    await flushUntil(() => mounted!.container.textContent?.includes("This host has no starred recordings") === true);
    expect(filter.getAttribute("aria-pressed")).toBe("true");
  });

  it("disables sync and reloads only after confirmation", async () => {
    const synced = summary({ syncOptIn: true });
    const confirmation = deferred<boolean>();
    mocks.transcriptList
      .mockResolvedValueOnce([synced])
      .mockResolvedValue([summary({ syncOptIn: false })]);
    mocks.transcriptSyncOptIn.mockResolvedValue(undefined);
    mocks.ask.mockReturnValue(confirmation.promise);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Sync turned on"));
    const syncButton = mounted.container.querySelector<HTMLButtonElement>(
      'button[aria-label="Turn off sync for this record"]',
    );
    expect(syncButton).not.toBeNull();

    click(syncButton!);
    await waitFor(() => expect(mocks.ask).toHaveBeenCalledTimes(1));
    expect(mocks.transcriptSyncOptIn).not.toHaveBeenCalled();

    confirmation.resolve(true);
    await waitFor(() => expect(mocks.transcriptSyncOptIn).toHaveBeenCalledWith(synced.id, false));
    await flushUntil(
      () => mounted!.container.querySelector('button[aria-label="Turn on sync for this record"]') !== null,
    );

    expect(mocks.transcriptList.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Sync turned off for this record");
  });

  it("lists soft-deleted hosts from transcript snapshots", async () => {
    mocks.assetList.mockResolvedValue([]);
    mocks.transcriptHosts.mockResolvedValue([
      {
        assetId: "01J0NEXTERMLOCALDEVICE0001",
        assetName: "当前设备",
        assetKind: "local",
        assetDeleted: true,
        transcripts: 2,
        lastStartedAt: 1700000000000,
      },
    ]);
    mocks.transcriptList.mockResolvedValue([summary({ assetDeleted: true })]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes(" · Host deleted"));
    expect(chosenOptionLabels(mounted.container, "Choose hosts")).toEqual([`${ASSET.name}(deleted)`]);
    const options = optionLabels(mounted.container, "Choose hosts");
    expect(options.some((text) => text?.includes("当前设备") && text?.includes("(deleted)"))).toBe(true);
    expect(mocks.transcriptList).toHaveBeenCalledWith(ASSET.id);
  });

  it("decodes the reader as a continuous stream across chunks", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    const nihao = new TextEncoder().encode("你好");
    const chunk0 = new Uint8Array([...new TextEncoder().encode("say "), nihao[0]]);
    const chunk1 = new Uint8Array([
      ...[nihao[1], nihao[2]],
      ...new TextEncoder().encode("好\r\nerr\u001b[3"),
    ]);
    const chunk2 = new TextEncoder().encode("1mor\u001b[0m done\r\n");
    mocks.transcriptRead.mockResolvedValue(
      readResult(
        [
          { seq: 0, dataBase64: btoa(String.fromCharCode(...chunk0)) },
          { seq: 1, dataBase64: btoa(String.fromCharCode(...chunk1)) },
          { seq: 2, dataBase64: btoa(String.fromCharCode(...chunk2)) },
        ],
        true,
      ),
    );
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => {
      const text = mounted!.container.querySelector("pre")?.textContent ?? "";
      return text.includes("error done");
    });
    const text = mounted.container.querySelector("pre")?.textContent ?? "";
    expect(text).toContain("say 你好");
    expect(text).toContain("error done");
    expect(text).not.toContain("\u001b");
    expect(text).not.toContain("�");
  });

  it("renders only output chunks; input and resize never enter the text stream", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue({
      chunks: [
        { seq: 0, tabId: "tab-1", ts: 1700000000000, kind: 0, dataBase64: b64("before\r\n") },
        { seq: 1, tabId: "tab-1", ts: 1700000000001, kind: 1, dataBase64: b64("secret-input\u001b[3") },
        { seq: 2, tabId: "tab-1", ts: 1700000000002, kind: 2, dataBase64: b64('{"cols":120,"rows":40}') },
        { seq: 3, tabId: "tab-1", ts: 1700000000003, kind: 0, dataBase64: b64("1mafter\r\n") },
      ],
      nextSeq: 4,
      done: true,
      totalBytes: 42,
    });
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => (mounted!.container.querySelector("pre")?.textContent ?? "").includes("1mafter"));
    const text = mounted.container.querySelector("pre")?.textContent ?? "";
    expect(text).toContain("before");
    expect(text).toContain("1mafter");
    expect(text).not.toContain("secret");
    expect(text).not.toContain("cols");
    expect(text).not.toContain("\u001b");
    expect(text).not.toContain("�");
  });

  it("keeps search jump targets on rendered output chunks", async () => {
    Element.prototype.scrollIntoView = vi.fn();
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue({
      chunks: [
        { seq: 0, tabId: "tab-1", ts: 1700000000000, kind: 1, dataBase64: b64("typed-but-hidden\r") },
        { seq: 1, tabId: "tab-1", ts: 1700000000001, kind: 0, dataBase64: b64("needle here\r\n") },
      ],
      nextSeq: 2,
      done: true,
      totalBytes: 42,
    });
    mocks.transcriptSearch.mockResolvedValue({ matches: [{ seq: 1, ts: 1700000000001, preview: "needle here" }], truncated: false });
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => mounted!.container.querySelector("pre") !== null);
    const input = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Search terminal records"]');
    setInputValue(input!, "needle");
    const searchButton = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Search");
    click(searchButton!);
    await flushUntil(() =>
      [...mounted!.container.querySelectorAll("button")].some((b) => b.textContent?.includes("#2")),
    );
    const matchButton = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("needle here"));
    expect(matchButton).not.toBeUndefined();
    click(matchButton!);
    await flush();
    const target = mounted.container.querySelector('[data-chunk-seq="1"]');
    expect(target).not.toBeNull();
    expect(target?.textContent).toContain("needle here");
  });

  it("does not let stale record-list responses overwrite manual refresh results", async () => {
    const first = deferred<ReturnType<typeof summary>[]>();
    const second = deferred<ReturnType<typeof summary>[]>();
    mocks.transcriptList.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(
      () =>
        mocks.transcriptList.mock.calls.length === 1 &&
        hostCount() === 1,
    );
    const refresh = [...mounted.container.querySelectorAll("button")].find(
      (button) => button.textContent?.trim() === "Refresh",
    );
    click(refresh!);
    await flushUntil(() => mocks.transcriptList.mock.calls.length === 2);

    second.resolve([summary({ bytes: 2048 })]);
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("2.0 KB"));
    first.resolve([summary({ bytes: 1024 })]);
    await flush();

    expect(mounted.container.textContent).toContain("2.0 KB");
    expect(mounted.container.textContent).not.toContain("1.0 KB");
  });

  it("displays compressed storage size when available", async () => {
    mocks.transcriptList.mockResolvedValue([summary({ bytes: 2048, storedBytes: 512 })]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("512 B"));
    expect(mounted.container.textContent).not.toContain("2.0 KB");
  });

  it("does not let stale content responses overwrite the newly selected record", async () => {
    const first = summary({ id: "first" });
    const second = summary({ id: "second" });
    const firstRead = deferred<ReturnType<typeof readResult>>();
    const secondRead = deferred<ReturnType<typeof readResult>>();
    mocks.transcriptList.mockResolvedValue([first, second]);
    mocks.transcriptRead.mockImplementation((id: string) =>
      id === first.id ? firstRead.promise : secondRead.promise,
    );
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length === 2);
    const rows = mounted.container.querySelectorAll("tbody tr");
    click(rows[0]);
    await flushUntil(() => mocks.transcriptRead.mock.calls.length === 1);
    click(rows[1]);
    await flushUntil(() => mocks.transcriptRead.mock.calls.length === 2);

    secondRead.resolve(readResult([{ seq: 0, dataBase64: b64("new output") }]));
    await flushUntil(() => (mounted!.container.querySelector("pre")?.textContent ?? "").includes("new output"));
    firstRead.resolve(readResult([{ seq: 0, dataBase64: b64("old output") }]));
    await flush();

    expect(mounted.container.querySelector("pre")?.textContent).toContain("new output");
    expect(mounted.container.querySelector("pre")?.textContent).not.toContain("old output");
  });

  it("does not let stale search responses overwrite a newer search", async () => {
    const first = deferred<{ matches: { seq: number; ts: number; preview: string }[]; truncated: boolean }>();
    const second = deferred<{ matches: { seq: number; ts: number; preview: string }[]; truncated: boolean }>();
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptSearch
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => mounted!.container.querySelector("pre") !== null);
    const input = mounted.container.querySelector<HTMLInputElement>(
      'input[aria-label="Search terminal records"]',
    )!;
    const search = [...mounted.container.querySelectorAll("button")].find(
      (button) => button.textContent?.trim() === "Search",
    )!;
    setInputValue(input, "old");
    click(search);
    await flushUntil(() => mocks.transcriptSearch.mock.calls.length === 1);
    setInputValue(input, "new");
    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flushUntil(() => mocks.transcriptSearch.mock.calls.length === 2);

    second.resolve({ matches: [{ seq: 0, ts: 1, preview: "new match" }], truncated: false });
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("new match"));
    first.resolve({ matches: [{ seq: 0, ts: 1, preview: "old match" }], truncated: false });
    await flush();

    expect(mounted.container.textContent).toContain("new match");
    expect(mounted.container.textContent).not.toContain("old match");
  });

  it("reloads the current record content when refreshing", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead
      .mockResolvedValueOnce(readResult([{ seq: 0, dataBase64: b64("old output") }]))
      .mockResolvedValueOnce(readResult([{ seq: 0, dataBase64: b64("new output") }]));
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flushUntil(() => (mounted!.container.querySelector("pre")?.textContent ?? "").includes("old output"));

    const refresh = [...mounted.container.querySelectorAll("button")].find(
      (button) => button.textContent?.trim() === "Refresh",
    );
    click(refresh!);
    await flushUntil(() => (mounted!.container.querySelector("pre")?.textContent ?? "").includes("new output"));

    expect(mocks.transcriptRead).toHaveBeenCalledTimes(2);
    expect(mocks.transcriptRead).toHaveBeenLastCalledWith(summary().id, 0, 524288);
  });

  it("shows metadata only for contentOmitted with a complete sync status explanation", async () => {
    mocks.transcriptList.mockResolvedValue([
      summary({ contentOmitted: true, syncOptIn: true }),
    ]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Sync turned on"));
    click(mounted.container.querySelector("tbody tr")!);
    await flush();

    expect(mocks.transcriptRead).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("Only record information is kept; there is no output content");
    expect(mounted.container.textContent).not.toContain("(this record has no output)");
    expect(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Search terminal records"]')?.disabled,
    ).toBe(true);
    const sync = mounted.container.querySelector<HTMLButtonElement>(
      'button[aria-label="Turn off sync for this record"]',
    );
    expect(sync?.textContent?.trim()).toBe("Sync turned on");

    const replay = [...mounted.container.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find(
      (button) => button.textContent === "Replay",
    );
    click(replay!);
    await flush();
    expect(mocks.transcriptRead).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("Only record information is kept; there is no output content");
    expect(mounted.container.textContent).not.toContain("This record has nothing to replay");
  });
});

describe("TranscriptHistoryPanel asciicast export", () => {
  const exportButton = () =>
    mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Export asciicast"]');

  async function openRecord(overrides: Record<string, unknown> = {}) {
    mocks.transcriptList.mockResolvedValue([summary(overrides)]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flush();
  }

  it("picks a path, exports, finishes the save and reports it", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/out.cast");
    mocks.transcriptExportCast.mockResolvedValue({ path: "/tmp/out.cast", bytes: 10, events: 2, timingEstimated: false });
    mocks.finishSave.mockResolvedValue("/tmp/out.cast");
    await openRecord();
    expect(exportButton()!.title).toContain("without keyboard input");
    click(exportButton()!);
    await waitFor(() => expect(mocks.finishSave).toHaveBeenCalled());
    const name = mocks.pickSavePath.mock.calls[0][0] as string;
    expect(name).toMatch(/\.cast$/);
    // The name carries the local start time and the end of the transcript id, so each transcript saves under its own name.
    const started = new Date(summary().startedAt);
    const pad = (value: number) => String(value).padStart(2, "0");
    const stamp = `${started.getFullYear()}-${pad(started.getMonth() + 1)}-${pad(started.getDate())}-` +
      `${pad(started.getHours())}${pad(started.getMinutes())}${pad(started.getSeconds())}`;
    expect(name).toBe(`当前设备-${stamp}-000001.cast`);
    expect(name).not.toMatch(/[\\/:*?"<>|]/);
    expect(mocks.transcriptExportCast).toHaveBeenCalledWith(summary().id, "/tmp/out.cast");
    expect(mocks.finishSave).toHaveBeenCalledWith("/tmp/out.cast", name);
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("/tmp/out.cast"));
    expect(mocks.toast).not.toHaveBeenCalledWith(expect.anything(), expect.stringContaining("estimated"));
  });

  it("does not export when the save dialog is cancelled", async () => {
    mocks.pickSavePath.mockResolvedValue(null);
    await openRecord();
    click(exportButton()!);
    await flush();
    expect(mocks.pickSavePath).toHaveBeenCalledTimes(1);
    expect(mocks.transcriptExportCast).not.toHaveBeenCalled();
    expect(mocks.finishSave).not.toHaveBeenCalled();
  });

  it("mentions estimated timestamps", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/out.cast");
    mocks.transcriptExportCast.mockResolvedValue({ path: "/tmp/out.cast", bytes: 10, events: 2, timingEstimated: true });
    mocks.finishSave.mockResolvedValue("/tmp/out.cast");
    await openRecord();
    click(exportButton()!);
    await waitFor(() => expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("estimated at a fixed interval")));
  });

  it("reports an export failure", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/out.cast");
    mocks.transcriptExportCast.mockRejectedValue(new Error("disk full"));
    await openRecord();
    click(exportButton()!);
    await waitFor(() => expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("disk full")));
    expect(mocks.finishSave).not.toHaveBeenCalled();
  });

  it("disables the button for a record without content", async () => {
    await openRecord({ contentOmitted: true });
    expect(exportButton()!.disabled).toBe(true);
    expect(exportButton()!.title).toContain("has no output");
    click(exportButton()!);
    await flush();
    expect(mocks.pickSavePath).not.toHaveBeenCalled();
  });
});

describe("TranscriptHistoryPanel text export", () => {
  const exportButton = () =>
    mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Export text"]');
  const menuItem = (label: string) =>
    Array.from(document.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')).find(
      (item) => item.textContent === label,
    );

  async function openRecord(overrides: Record<string, unknown> = {}) {
    mocks.transcriptList.mockResolvedValue([summary(overrides)]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await flush();
  }

  it("exports plain text without timestamps and reports omitted full-screen output", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/out.txt");
    mocks.transcriptExportText.mockResolvedValue({ path: "/tmp/out.txt", bytes: 10, lines: 2, fullScreenSegments: 2 });
    mocks.finishSave.mockResolvedValue("/tmp/out.txt");
    await openRecord();
    click(exportButton()!);
    await flush();
    click(menuItem("Plain text")!);
    await waitFor(() => expect(mocks.finishSave).toHaveBeenCalled());
    const name = mocks.pickSavePath.mock.calls[0][0] as string;
    expect(name).toMatch(/-000001\.txt$/);
    expect(name).not.toMatch(/[\\/:*?"<>|]/);
    expect(mocks.transcriptExportText).toHaveBeenCalledWith(summary().id, "/tmp/out.txt", {
      timestamps: false,
      timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone,
      utcOffsetMinutes: -new Date().getTimezoneOffset(),
    });
    expect(mocks.finishSave).toHaveBeenCalledWith("/tmp/out.txt", name);
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("/tmp/out.txt"));
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("2 full-screen program sessions"));
  });

  it("asks for per-line timestamps from the menu", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/out.txt");
    mocks.transcriptExportText.mockResolvedValue({ path: "/tmp/out.txt", bytes: 10, lines: 2, fullScreenSegments: 0 });
    mocks.finishSave.mockResolvedValue("/tmp/out.txt");
    await openRecord();
    click(exportButton()!);
    await flush();
    click(menuItem("Plain text with a timestamp on each line")!);
    await waitFor(() => expect(mocks.finishSave).toHaveBeenCalled());
    expect(mocks.transcriptExportText).toHaveBeenCalledWith(summary().id, "/tmp/out.txt", expect.objectContaining({ timestamps: true }));
  });

  it("leaves the time zone to the desktop backend", async () => {
    mocks.web = false;
    mocks.pickSavePath.mockResolvedValue("/tmp/out.txt");
    mocks.transcriptExportText.mockResolvedValue({ path: "/tmp/out.txt", bytes: 10, lines: 2, fullScreenSegments: 0 });
    mocks.finishSave.mockResolvedValue("/tmp/out.txt");
    await openRecord();
    click(exportButton()!);
    await flush();
    click(menuItem("Plain text with a timestamp on each line")!);
    await waitFor(() => expect(mocks.finishSave).toHaveBeenCalled());
    expect(mocks.transcriptExportText).toHaveBeenCalledWith(summary().id, "/tmp/out.txt", { timestamps: true });
    expect(mocks.toast).not.toHaveBeenCalledWith(expect.anything(), expect.stringContaining("full-screen program"));
  });

  it("does not export when the save dialog is cancelled and reports failures", async () => {
    mocks.pickSavePath.mockResolvedValueOnce(null);
    await openRecord();
    click(exportButton()!);
    await flush();
    click(menuItem("Plain text")!);
    await flush();
    expect(mocks.transcriptExportText).not.toHaveBeenCalled();

    mocks.pickSavePath.mockResolvedValue("/tmp/out.txt");
    mocks.transcriptExportText.mockRejectedValue(new Error("disk full"));
    click(exportButton()!);
    await flush();
    click(menuItem("Plain text")!);
    await waitFor(() => expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("disk full")));
    expect(mocks.finishSave).not.toHaveBeenCalled();
  });

  it("disables the button for a record without content", async () => {
    await openRecord({ contentOmitted: true });
    expect(exportButton()!.disabled).toBe(true);
    expect(exportButton()!.title).toContain("has no output");
  });
});

describe("TranscriptHistoryPanel on narrow screens", () => {
  async function openFirstRecord() {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mocks.transcriptRead.mockResolvedValue(
      readResult([{ seq: 0, dataBase64: b64("line one\r\n") }, { seq: 1, dataBase64: b64("line two\r\n") }]),
    );
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(mounted.container.querySelector("tbody tr")!);
    await waitFor(() => expect(mocks.transcriptRead).toHaveBeenCalled());
    await waitFor(() => expect(mounted!.container.querySelector("pre")?.textContent).toContain("line two"));
  }

  it("shows the record list first and hides the detail pane below the md breakpoint", async () => {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mounted = mount(createElement(TranscriptHistoryPanel, { assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    const detail = mounted.container.querySelector('[data-testid="transcript-detail"]')!;
    expect(detail.classList.contains("max-md:hidden")).toBe(true);
    const list = mounted.container.querySelector("table")!.parentElement!.parentElement!;
    expect(list.classList.contains("max-md:hidden")).toBe(false);
  });

  it("drills into the detail pane and returns to the list with the back button", async () => {
    await openFirstRecord();
    const detail = mounted!.container.querySelector('[data-testid="transcript-detail"]')!;
    const list = mounted!.container.querySelector("table")!.parentElement!.parentElement!;
    expect(detail.classList.contains("max-md:hidden")).toBe(false);
    expect(list.classList.contains("max-md:hidden")).toBe(true);
    const back = mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Back to record list"]')!;
    expect(back.parentElement!.classList.contains("md:hidden")).toBe(true);
    click(back);
    await flush();
    expect(detail.classList.contains("max-md:hidden")).toBe(true);
    expect(list.classList.contains("max-md:hidden")).toBe(false);
  });

  it("copies the loaded output", async () => {
    await openFirstRecord();
    click(mounted!.container.querySelector('button[aria-label="Copy loaded output"]')!);
    await waitFor(() => expect(mocks.copyText).toHaveBeenCalledWith("line one\nline two\n"));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Output copied");
  });

  it("reports a failed copy", async () => {
    mocks.copyText.mockRejectedValue(new Error("denied"));
    await openFirstRecord();
    click(mounted!.container.querySelector('button[aria-label="Copy loaded output"]')!);
    await waitFor(() => expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Copy failed")));
  });

  it("configures the search box for a soft keyboard", async () => {
    await openFirstRecord();
    const input = mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Search terminal records"]')!;
    expect(input.getAttribute("enterkeyhint")).toBe("search");
    expect(input.getAttribute("autocapitalize")).toBe("off");
  });
});

describe("transcriptText", () => {
  it("decodes base64 chunks as utf-8", () => {
    expect(chunkToText(b64("你好\r\n"))).toBe("你好\r\n");
  });

  it("strips ansi escape sequences", () => {
    expect(stripAnsi("\u001b[1;31mred\u001b[0m plain")).toBe("red plain");
    expect(stripAnsi("no escapes")).toBe("no escapes");
  });

  it("formats byte sizes", () => {
    expect(formatTranscriptBytes(512)).toBe("512 B");
    expect(formatTranscriptBytes(2048)).toBe("2.0 KB");
    expect(formatTranscriptBytes(3 * 1024 * 1024)).toBe("3.0 MB");
  });

  it("streams utf-8 characters split across chunks", () => {
    const decoder = createTranscriptDecoder();
    const nihao = new TextEncoder().encode("你好");
    const first = new Uint8Array([...new TextEncoder().encode("say "), nihao[0]]);
    const second = new Uint8Array([nihao[1], nihao[2], ...new TextEncoder().encode("好")]);
    let text = decoder.push(btoa(String.fromCharCode(...first)));
    text += decoder.push(btoa(String.fromCharCode(...second)));
    text += decoder.flush();
    expect(text).toBe("say 你好");
    expect(text).not.toContain("�");
  });

  it("strips ansi sequences split across chunks", () => {
    const decoder = createTranscriptDecoder();
    const first = new TextEncoder().encode("err\u001b[3");
    const second = new TextEncoder().encode("1mor\u001b[0m done");
    let text = decoder.push(btoa(String.fromCharCode(...first)));
    text += decoder.push(btoa(String.fromCharCode(...second)));
    text += decoder.flush();
    expect(text).toBe("error done");
  });

  it("consumes charset designation sequences whole", () => {
    const decoder = createTranscriptDecoder();
    const first = new TextEncoder().encode("hel\u001b(");
    const second = new TextEncoder().encode("Blo visible");
    let text = decoder.push(btoa(String.fromCharCode(...first)));
    expect(text).toBe("hel");
    text += decoder.push(btoa(String.fromCharCode(...second)));
    text += decoder.flush();
    expect(text).toBe("hello visible");
  });

  it("treats lone carriage returns as line overwrites for repainting shells", () => {
    const decoder = createTranscriptDecoder();
    let text = decoder.push(btoa("PS C:\\> G\rPS C:\\> Ge\rPS C:\\> Get\r\ndone\r\n"));
    text += decoder.flush();
    expect(text).toBe("PS C:\\> Get\ndone\n");
  });

  it("keeps CRLF newlines and defers a trailing CR across chunks", () => {
    const decoder = createTranscriptDecoder();
    let text = decoder.push(btoa("line1\r\nline2\r"));
    text += decoder.push(btoa("\nline3"));
    text += decoder.flush();
    expect(text).toBe("line1\nline2\nline3");
  });

  it("strips DCS and APC control strings including split payloads", () => {
    const decoder = createTranscriptDecoder();
    const first = new TextEncoder().encode("hel\u001bP1;2|not-visible-payload");
    const second = new TextEncoder().encode("\u001b\\lo apc\u001b_secret\u001b\\done");
    let text = decoder.push(btoa(String.fromCharCode(...first)));
    expect(text).toBe("hel");
    text += decoder.push(btoa(String.fromCharCode(...second)));
    text += decoder.flush();
    expect(text).toBe("hello apcdone");
    expect(text).not.toContain("not-visible-payload");
    expect(text).not.toContain("secret");
  });

  it("strips SOS PM and C1 control strings", () => {
    const decoder = createTranscriptDecoder();
    const input = new TextEncoder().encode(
      "sos\u001bXsecret-sos\u001b\\done pm\u001b^secret-pm\u001b\\done c1\u0090secret-c1\u009cdone",
    );
    let text = decoder.push(btoa(String.fromCharCode(...input)));
    text += decoder.flush();
    expect(text).toBe("sosdone pmdone c1done");
  });

  it("strips raw single-byte C1 like the Go matcher", () => {
    const decoder = createTranscriptDecoder();
    const raw = new Uint8Array([
      ...new TextEncoder().encode("hel"),
      0x90,
      ...new TextEncoder().encode("secret-c1"),
      0x9c,
      ...new TextEncoder().encode("lo visible"),
    ]);
    let text = decoder.push(btoa(String.fromCharCode(...raw)));
    text += decoder.flush();
    expect(text).toBe("hello visible");
    expect(text).not.toContain("secret-c1");
    expect(text).not.toContain("\ufffd");
  });

  it("keeps raw C1 and UTF-8 C1 golden parity across chunk splits", () => {
    const rawC1 = new Uint8Array([
      ...new TextEncoder().encode("hel"),
      0x90,
      ...new TextEncoder().encode("pay"),
    ]);
    const utf8C1 = new Uint8Array([
      ...new TextEncoder().encode("hel"),
      0xc2,
      0x90,
      ...new TextEncoder().encode("pay"),
    ]);
    for (const input of [rawC1, utf8C1]) {
      const decoder = createTranscriptDecoder();
      let text = decoder.push(btoa(String.fromCharCode(...input)));
      expect(text).toBe("hel");
      text += decoder.push(btoa(String.fromCharCode(...new TextEncoder().encode("load\u001b\\lo"))));
      text += decoder.flush();
      expect(text).toBe("hello");
    }
  });

  it("completes a trailing incomplete escape on flush", () => {
    const decoder = createTranscriptDecoder();
    const first = new TextEncoder().encode("plain\u001b]0;title");
    let text = decoder.push(btoa(String.fromCharCode(...first)));
    expect(text).toBe("plain");
    text += decoder.flush();
    expect(text).toBe("plain");
  });
});

describe("TranscriptHistoryPanel batch export and global history", () => {
  const archiveResult = (overrides: Record<string, unknown> = {}) => ({
    path: "",
    matched: 4,
    exported: 2,
    skipped: { contentOmitted: 1 },
    partial: 1,
    files: 2,
    bytes: 0,
    estimatedBytes: 2048,
    fullScreenSegments: 0,
    timingEstimated: 0,
    ...overrides,
  });
  const dialog = () => document.querySelector<HTMLElement>('[data-testid="transcript-archive-dialog"]');
  const button = (scope: ParentNode, text: string) =>
    Array.from(scope.querySelectorAll<HTMLButtonElement>("button")).find((candidate) => candidate.textContent?.trim() === text);
  const lastDryRun = () => {
    const calls = mocks.transcriptExportArchive.mock.calls.filter(([request]) => request.dryRun);
    return calls[calls.length - 1]?.[0] as Record<string, unknown> | undefined;
  };

  async function openDialog(props: Record<string, unknown>) {
    mocks.transcriptList.mockResolvedValue([summary()]);
    mounted = mount(createElement(TranscriptHistoryPanel, { workspaceId: "ws-1", assetId: ASSET.id, ...props }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Ended"));
    click(button(mounted.container, "Batch export")!);
    await flushUntil(() => (dialog()?.textContent ?? "").includes("4 records match"));
  }

  beforeEach(() => {
    mocks.transcriptExportArchive.mockImplementation(async (request: { dryRun?: boolean }) =>
      archiveResult(request.dryRun ? {} : { path: "/tmp/history.zip", bytes: 900 }),
    );
    mocks.transcriptExportArchiveProgress.mockImplementation(async (taskId: string) => ({
      taskId, running: false, transcripts: 0, doneTranscripts: 0, bytes: 0, doneBytes: 0,
    }));
    mocks.transcriptCancelArchive.mockResolvedValue(true);
  });

  const exportRequest = () =>
    mocks.transcriptExportArchive.mock.calls.find(([request]) => request.path)?.[0] as Record<string, unknown> | undefined;

  it("opens the global history with this host from a host workspace tab", async () => {
    mounted = mount(createElement(TranscriptHistoryPanel, { workspaceId: "ws-1", assetId: ASSET.id, fixedHost: true }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("No terminal history for this host"));
    const jump = button(mounted.container, "All history")!;
    expect(jump.title).toContain("tools workspace");
    click(jump);
    expect(mocks.addTab).toHaveBeenCalledWith(expect.objectContaining({ id: "history", kind: "history", assetId: ASSET.id, closable: true }));
  });

  it("does not offer the global history button in the global tab", async () => {
    mounted = mount(createElement(TranscriptHistoryPanel, { workspaceId: "ws-tools", assetId: ASSET.id }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("No terminal history for this host"));
    expect(button(mounted.container, "All history")).toBeUndefined();
  });

  it("offers all hosts only in the global tab and counts the selected host by default", async () => {
    await openDialog({});
    expect(dialog()!.querySelector('button[aria-label="Export scope"]')).not.toBeNull();
    expect(lastDryRun()).toMatchObject({ assetId: ASSET.id, format: "zip", content: "cast", dryRun: true });
    chooseSelectOption(document.body, "Export scope", "All hosts");
    await waitFor(() => expect(lastDryRun()).not.toHaveProperty("assetId"));
    mounted!.unmount();
    mounted = undefined;
    document.body.replaceChildren();
    await openDialog({ fixedHost: true });
    expect(dialog()!.querySelector('button[aria-label="Export scope"]')).toBeNull();
    expect(lastDryRun()).toMatchObject({ assetId: ASSET.id });
  });

  it("sets the range from the quick picks and shows what will be skipped", async () => {
    await openDialog({ fixedHost: true });
    expect(dialog()!.textContent).toContain("1 records will be skipped: 1 with only synced metadata");
    expect(dialog()!.textContent).toContain("1 still recording; exported up to when the export started");
    click(button(dialog()!, "Last 30 days")!);
    const now = new Date();
    const from = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 29);
    const pad = (value: number) => String(value).padStart(2, "0");
    const fromInput = dialog()!.querySelector<HTMLInputElement>('input[aria-label="Start date"]')!;
    expect(fromInput.value).toBe(`${from.getFullYear()}-${pad(from.getMonth() + 1)}-${pad(from.getDate())}`);
    await waitFor(() => expect(lastDryRun()).toMatchObject({
      startedFrom: from.getTime(),
      startedBefore: new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1).getTime(),
    }));
    click(button(dialog()!, "All")!);
    await waitFor(() => {
      expect(lastDryRun()).not.toHaveProperty("startedFrom");
      expect(lastDryRun()).not.toHaveProperty("startedBefore");
    });
    expect(fromInput.value).toBe("");
  });

  it("exports the archive and reports the skipped transcripts", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/history.zip");
    mocks.finishSave.mockResolvedValue("/tmp/history.zip");
    await openDialog({ fixedHost: true });
    chooseSelectOption(document.body, "Archive format", "tar.gz");
    await waitFor(() => expect(lastDryRun()).toMatchObject({ format: "tar.gz" }));
    click(button(dialog()!, "Export")!);
    await waitFor(() => expect(mocks.toast).toHaveBeenCalled());
    const name = mocks.pickSavePath.mock.calls[0][0] as string;
    expect(name).toMatch(/^nexterm-history-当前设备-\d{8}-\d{8}\.tar\.gz$/);
    expect(mocks.transcriptExportArchive).toHaveBeenCalledWith(expect.objectContaining({ path: "/tmp/history.zip", format: "tar.gz", assetId: ASSET.id }));
    expect(exportRequest()).not.toHaveProperty("dryRun");
    expect(exportRequest()?.taskId).toEqual(expect.any(String));
    expect(mocks.finishSave).toHaveBeenCalledWith("/tmp/history.zip", name);
    const [kind, message] = mocks.toast.mock.calls[0] as [string, string];
    expect(kind).toBe("success");
    expect(message).toContain("Exported 2 records");
    expect(message).toContain("Skipped 1 records");
    expect(message).toContain("1 with only synced metadata");
    expect(message).toContain("1 still recording, exported only up to when the export started");
    await waitFor(() => expect(dialog()).toBeNull());
  });

  it("shows the export progress in the open dialog until the result toast", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/history.zip");
    mocks.finishSave.mockResolvedValue("/tmp/history.zip");
    const running = deferred<ReturnType<typeof archiveResult>>();
    mocks.transcriptExportArchive.mockImplementation((request: { dryRun?: boolean }) =>
      request.dryRun ? Promise.resolve(archiveResult()) : running.promise,
    );
    mocks.transcriptExportArchiveProgress.mockImplementation(async (taskId: string) => ({
      taskId, running: true, transcripts: 2, doneTranscripts: 1, bytes: 2048, doneBytes: 1024,
      current: "当前设备/当前设备-2023-11-14-221320-000001",
    }));
    await openDialog({ fixedHost: true });
    click(button(dialog()!, "Export")!);
    const bar = () => dialog()?.querySelector<HTMLElement>('[role="progressbar"][aria-label="Export progress"]');
    await waitForRendered(() => expect(bar()?.getAttribute("aria-valuenow")).toBe("50"));
    const progress = dialog()!.querySelector('[data-testid="transcript-archive-progress"]')!.textContent ?? "";
    expect(progress).toContain("1 / 2 records");
    expect(progress).toContain("Exporting: 当前设备/当前设备-2023-11-14-221320-000001");
    expect(mocks.transcriptExportArchiveProgress).toHaveBeenCalledWith(exportRequest()?.taskId);
    expect(button(dialog()!, "Cancel export")).toBeDefined();
    expect(mocks.toast).not.toHaveBeenCalled();
    running.resolve(archiveResult({ path: "/tmp/history.zip", bytes: 900 }));
    await waitForRendered(() => expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Exported 2 records")));
    await waitForRendered(() => expect(dialog()).toBeNull());
  });

  it("cancels a running export and keeps the dialog open", async () => {
    mocks.pickSavePath.mockResolvedValue("/tmp/history.zip");
    const running = deferred<ReturnType<typeof archiveResult>>();
    mocks.transcriptExportArchive.mockImplementation((request: { dryRun?: boolean }) =>
      request.dryRun ? Promise.resolve(archiveResult()) : running.promise,
    );
    mocks.transcriptCancelArchive.mockImplementation(async () => {
      running.reject(Object.assign(new Error("Export cancelled"), { code: "cancelled" }));
      return true;
    });
    await openDialog({ fixedHost: true });
    click(button(dialog()!, "Export")!);
    await waitForRendered(() => expect(button(dialog()!, "Cancel export")).toBeDefined());
    // Until the first poll answers, the bar starts from the dry run's totals.
    expect(dialog()!.querySelector('[data-testid="transcript-archive-progress"]')!.textContent).toContain("0 / 2 records");
    click(button(dialog()!, "Cancel export")!);
    await waitForRendered(() => expect(mocks.toast).toHaveBeenCalledWith("info", "Export cancelled; no file was saved"));
    expect(mocks.transcriptCancelArchive).toHaveBeenCalledWith(exportRequest()?.taskId);
    expect(mocks.finishSave).not.toHaveBeenCalled();
    expect(dialog()).not.toBeNull();
    await waitForRendered(() => expect(button(dialog()!, "Export")?.disabled).toBe(false));
    expect(dialog()!.querySelector('[data-testid="transcript-archive-progress"]')).toBeNull();
  });
});
