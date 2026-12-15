/** @vitest-environment jsdom */
// TranscriptShareMenu: the history panel's share entry is enabled only for a finished, synced transcript with content
// (and, outside the browser, a linked server account); it creates a link with the chosen expiry, shows and copies the
// URL once, lists the transcript's active links and revokes them.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, flushUntil, mount, type MountedView } from "./reactTestUtils";
import type { TranscriptSummary } from "../../ipc/commands";

const mocks = vi.hoisted(() => ({
  web: true,
  create: vi.fn(),
  list: vi.fn(),
  revoke: vi.fn(),
  linkGet: vi.fn(),
  copyText: vi.fn(),
}));

vi.mock("../../features/sharing/transcriptShareApi", () => ({
  createTranscriptLink: mocks.create,
  listTranscriptLinks: mocks.list,
  revokeTranscriptLink: mocks.revoke,
}));
vi.mock("../../ipc/commands", () => ({ syncApi: { linkGet: mocks.linkGet } }));
vi.mock("../../ipc/env", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/env")>()),
  get WEB() {
    return mocks.web;
  },
}));
vi.mock("../../ui/clipboard", () => ({ copyText: mocks.copyText }));

import { TranscriptShareMenu } from "../../features/sharing/TranscriptShareMenu";

const NOW = Date.now();
const URL = "https://nexterm.example/share/replay/tok#key";

function summary(overrides: Partial<TranscriptSummary> = {}): TranscriptSummary {
  return {
    id: "tr-1",
    sessionId: "s-1",
    assetId: "a-1",
    assetName: "web-1",
    assetKind: "ssh",
    assetDeleted: false,
    startedAt: NOW - 60_000,
    endedAt: NOW,
    bytes: 10,
    chunks: 2,
    truncated: false,
    active: false,
    syncOptIn: true,
    contentOmitted: false,
    ...overrides,
  };
}

let mounted: MountedView | undefined;

const trigger = () => mounted!.container.querySelector<HTMLButtonElement>('[data-testid="transcript-share"]')!;
const panel = () => mounted!.container.querySelector<HTMLElement>('[data-testid="transcript-share-panel"]');

async function openMenu() {
  await act(async () => {
    trigger().click();
    await flush();
  });
}

beforeEach(() => {
  mocks.web = true;
  mocks.create.mockResolvedValue(URL);
  mocks.list.mockResolvedValue([]);
  mocks.revoke.mockResolvedValue(undefined);
  mocks.linkGet.mockResolvedValue({ url: "https://nexterm.example", username: "alice", hasPassword: true });
  mocks.copyText.mockResolvedValue(undefined);
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.clearAllMocks();
});

describe("TranscriptShareMenu", () => {
  it("creates a 24 hour link by default, shows the URL and copies it", async () => {
    mounted = mount(createElement(TranscriptShareMenu, { summary: summary() }));
    expect(trigger().disabled).toBe(false);
    await openMenu();
    expect(panel()).not.toBeNull();
    await act(async () => {
      mounted!.container.querySelector<HTMLButtonElement>('[data-testid="transcript-share-create"]')!.click();
      await flush();
    });
    await flushUntil(() => mounted!.container.querySelector<HTMLInputElement>('[data-testid="transcript-share-url"]')?.value === URL);
    expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ id: "tr-1" }), 24 * 60 * 60_000);
    await act(async () => {
      mounted!.container.querySelector<HTMLButtonElement>('[data-testid="transcript-share-copy"]')!.click();
      await flush();
    });
    expect(mocks.copyText).toHaveBeenCalledWith(URL);
  });

  it("lists only this transcript's active links and revokes one", async () => {
    mocks.list.mockResolvedValue([
      { id: "l-live", transcript_id: "tr-1", created_at: NOW, expires_at: NOW + 3_600_000 },
      { id: "l-revoked", transcript_id: "tr-1", created_at: NOW, expires_at: NOW + 3_600_000, revoked_at: NOW },
      { id: "l-expired", transcript_id: "tr-1", created_at: NOW - 7_200_000, expires_at: NOW - 1 },
      { id: "l-other", transcript_id: "tr-2", created_at: NOW, expires_at: NOW + 3_600_000 },
    ]);
    mounted = mount(createElement(TranscriptShareMenu, { summary: summary() }));
    await openMenu();
    await flushUntil(() => mounted!.container.querySelector('[data-link-id="l-live"]') !== null);
    expect(mounted.container.querySelectorAll("[data-link-id]")).toHaveLength(1);
    expect(mocks.list).toHaveBeenCalledWith("tr-1");
    await act(async () => {
      mounted!.container.querySelector<HTMLButtonElement>('[data-link-id="l-live"] [data-testid="transcript-share-revoke"]')!.click();
      await flush();
    });
    expect(mocks.revoke).toHaveBeenCalledWith("l-live");
  });

  it("shows the create error", async () => {
    mocks.create.mockRejectedValue(new Error("The encrypted replay exceeds the 32 MiB limit and cannot be shared"));
    mounted = mount(createElement(TranscriptShareMenu, { summary: summary() }));
    await openMenu();
    await act(async () => {
      mounted!.container.querySelector<HTMLButtonElement>('[data-testid="transcript-share-create"]')!.click();
      await flush();
    });
    await flushUntil(() => panel()?.querySelector('[role="alert"]') != null);
    expect(panel()!.querySelector('[role="alert"]')!.textContent).toContain("32 MiB");
  });

  it.each([
    ["not synced", { syncOptIn: false }, "Turn on sync for this record before sharing it"],
    ["still recording", { endedAt: null, active: true }, "The record can be shared once it has ended"],
    ["metadata only", { contentOmitted: true }, "This record only synced its metadata and has no content to share"],
  ])("is disabled when %s", async (_name, overrides, reason) => {
    mounted = mount(createElement(TranscriptShareMenu, { summary: summary(overrides as Partial<TranscriptSummary>) }));
    await flush();
    expect(trigger().disabled).toBe(true);
    expect(trigger().title).toBe(reason);
  });

  it("is disabled on the desktop without a linked server account", async () => {
    mocks.web = false;
    mocks.linkGet.mockResolvedValue({ url: "", username: "", hasPassword: false });
    mounted = mount(createElement(TranscriptShareMenu, { summary: summary() }));
    await flushUntil(() => trigger().title === "Connect a server account to share replay links");
    expect(trigger().disabled).toBe(true);
  });

  it("is enabled on the desktop with a linked server account", async () => {
    mocks.web = false;
    mounted = mount(createElement(TranscriptShareMenu, { summary: summary() }));
    await flushUntil(() => !trigger().disabled);
    expect(mocks.linkGet).toHaveBeenCalled();
  });
});
