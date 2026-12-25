/** @vitest-environment jsdom */

import { act, createElement, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { click, clickButton, deferred, mountWithClient, setInputValue, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  const names = ["workspaceStatus", "workspaceInventory", "workspaceItems", "workspaceTransfer", "workspaceExport", "workspaceGiveUp", "workspaceDelete", "workspaceStop"] as const;
  return {
    api: Object.fromEntries(names.map((name) => [name, vi.fn()])) as Record<(typeof names)[number], ReturnType<typeof vi.fn>>,
    savePath: vi.fn(), finish: vi.fn(), toast: vi.fn(), mobile: false, android: false, taken: vi.fn(), share: vi.fn(),
  };
});

vi.mock("../../../ipc/e2eeApi", () => ({ e2eeApi: mocks.api }));
vi.mock("../../../ui/dialogs", () => ({
  pickSavePath: mocks.savePath, finishSave: mocks.finish, isNativeMobileShell: () => mocks.mobile, registerDialogEpochSource: vi.fn(), ask: vi.fn(),
}));

vi.mock("../../../ui/mobileDownload", async (original) => ({
  ...(await original<typeof import("../../../ui/mobileDownload")>()),
  isAndroidShell: () => mocks.android, takeDownloadShare: mocks.taken, canShareDownload: (share: unknown) => share !== undefined, shareDownload: mocks.share,
}));

import { useUi } from "../../../app/store";
import { ServerDataDialog } from "../../../features/e2ee/ServerDataDialog";
import { ServerDataSection } from "../../../features/e2ee/ServerDataSection";
import { AccountMoved } from "../../../features/e2ee/accountMoved";
import { OpenSignIn } from "../../../features/e2ee/openSignIn";

const entry = (kind: string, fate: string, more = {}) =>
  ({ kind, fate, undecided: false, items: 1, bytes: 10, transferred: 0, exported: 0, givenUp: 0, accountKept: 0, open: 0, unavailable: 0, locked: 0, ...more });
const STAYS = [entry("connection_records", "keep", { undecided: true, items: 6 }), entry("audit_log", "keep", { items: 40 })];
const OPEN = {
  digest: "d1", deletable: 9, lost: 1, accountKept: 0, open: 8,
  entries: [entry("hosts", "transfer", { items: 3, open: 3 }), entry("credentials", "transfer", { items: 2, open: 2, unavailable: 1, locked: 1 }), entry("conversations", "export", { items: 3, open: 3 }), entry("web_layout", "lost"), ...STAYS],
};
const READY = {
  digest: "d2", deletable: 10, lost: 2, accountKept: 1, open: 0,
  entries: [entry("hosts", "transfer", { items: 3, transferred: 3 }), entry("credentials", "transfer", { items: 3, transferred: 1, givenUp: 1, accountKept: 1 }), entry("conversations", "export", { items: 3, exported: 3 }), entry("web_layout", "lost"), ...STAYS],
};
const conflict = (id: string, more = {}) => ({ kind: "hosts", id, hash: `hash-${id}`, name: `host ${id}`, serverUpdatedAt: 1_700_000_000_000, accountUpdatedAt: 1_700_000_100_000, accountDeleted: false, fields: [{ field: "address", server: "server.example", account: "mine.example" }], ...more });
const idle = { state: "", total: 0, deleted: 0, left: 0, missing: 0 };
const problem = (reason: string, message = "") => ({ reason, message });

let view: MountedView | undefined;
const onClose = vi.fn();
const text = () => document.body.textContent ?? "";
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')!;
const button = (name: string) => [...dialog().querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent?.trim() === name);

async function advance(ms = 0): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}
async function press(name: string): Promise<void> {
  await advance(1000);
  clickButton(dialog(), name);
  await advance();
}
async function tick(label: string, scope: ParentNode = dialog()): Promise<void> {
  const found = [...scope.querySelectorAll("label")].find((item) => item.textContent?.includes(label));
  if (!found) throw new Error(`Choice not found: ${label}`);
  click(found.querySelector("input")!);
  await advance();
}
async function open(): Promise<void> {
  view = mountWithClient(createElement(ServerDataDialog, { onClose }));
  await advance();
}
const passwordField = () => dialog().querySelector<HTMLInputElement>('input[autocomplete="current-password"]')!;
async function toConfirm(): Promise<void> {
  mocks.api.workspaceInventory.mockResolvedValue(READY);
  await open();
  await press("Delete from the server…");
  await tick("I still have all saved files");
  await tick("Delete the data for good, also what has no copy (2).");
  setInputValue(passwordField(), "secret");
}
const DELETE = "Delete for good (10)";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"] });
  for (const mock of Object.values(mocks.api)) mock.mockReset().mockResolvedValue({});
  mocks.api.workspaceStatus.mockResolvedValue(idle);
  mocks.api.workspaceInventory.mockResolvedValue(OPEN);
  mocks.savePath.mockReset().mockResolvedValue("/home/me/data.zip");
  mocks.finish.mockReset().mockImplementation(async (path: string) => path);
  mocks.toast.mockReset();
  mocks.mobile = mocks.android = false;
  mocks.taken.mockReset();
  mocks.share.mockReset();
  onClose.mockReset();
  useUi.setState({ pushToast: mocks.toast });
});

afterEach(async () => {
  view?.unmount();
  view = undefined;
  await advance();
});

describe("the readable data on the server", () => {
  it("shows every group with its numbers and names what stays", async () => {
    await open();
    for (const part of ["Hosts: 3", "Credentials: 2", "AI conversations: 3", "Window layout of the browser: 1", "its operator can read it", "Connection records: 6",
      "as ids and checksums", "Audit log: 40", "backups of the server", "what AI providers received", "Some items are not copied or saved (records: 1)", "only locked (1)"]) expect(text()).toContain(part);
    expect(button("Delete from the server…")!.disabled).toBe(true);
    expect(button("Delete from the server…")!.title).toContain("8");
    expect(mocks.api.workspaceTransfer).not.toHaveBeenCalled();
  });

  it("cannot delete anything while there is data it does not know", async () => {
    mocks.api.workspaceInventory.mockResolvedValue({ ...READY, entries: [...READY.entries, entry("future_table", "unknown", { items: 2 })] });
    await open();
    expect(text()).toContain("future_table: 2");
    expect(button("Delete from the server…")!.title).toContain("Update NexTerm first");
  });

  it("copies with progress and shows the numbers of the server afterwards", async () => {
    const run = deferred<unknown>();
    mocks.api.workspaceTransfer.mockReturnValue(run.promise);
    await open();
    mocks.api.workspaceStatus.mockResolvedValue({ ...idle, state: "unknown", progress: { step: "sending", kind: "hosts", done: 2, total: 4 } });
    await press("Copy now (4)");
    await advance(1500);
    expect(text()).toContain("2 of 4");
    mocks.api.workspaceStatus.mockResolvedValue(idle);
    mocks.api.workspaceInventory.mockResolvedValue(READY);
    run.resolve({ transferred: 4, unavailable: 1, review: [], full: [], waiting: [], replaced: 0, conflicts: [] });
    await advance();
    expect(text()).toContain("compared: 4");
    expect(button("Delete from the server…")!.disabled).toBe(false);
  });

  it("goes on showing a run that another window started, and reads the result", async () => {
    mocks.api.workspaceStatus.mockResolvedValue({ ...idle, state: "unknown", progress: { step: "saving", done: 1, total: 3 } });
    await open();
    expect(text()).toContain("Saving to the file: 1 of 3");
    expect(mocks.api.workspaceInventory).not.toHaveBeenCalled();
    mocks.api.workspaceStatus.mockResolvedValue(idle);
    await advance(1500);
    expect(text()).toContain("Hosts: 3");
  });

  it("stops a run only for this device", async () => {
    const run = deferred<unknown>();
    mocks.api.workspaceTransfer.mockReturnValue(run.promise);
    await open();
    await press("Copy now (4)");
    await press("Stop");
    expect(mocks.api.workspaceStop).toHaveBeenCalledOnce();
    run.resolve({ transferred: 1, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [], problem: problem("cancelled") });
    await advance();
    expect(text()).toContain("What was finished before stays finished.");
  });

  it("asks about each conflict, preselects nothing, and sends exactly the choice", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 2, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a"), conflict("b", { accountDeleted: true }), conflict("c")] });
    await open();
    await press("Copy now (4)");
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(0);
    expect(button("Apply (0)")!.disabled).toBe(true);
    const [a, b] = dialog().querySelectorAll("fieldset");
    await tick("Version of the encrypted account", a);
    await tick("Bring back the version of the server", b);
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 1, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("c")] });
    await press("Apply (2)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenCalledExactlyOnceWith([{ kind: "hosts", id: "a", hash: "hash-a" }], { keepAccount: true });
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({ kinds: ["hosts"], useServer: [{ kind: "hosts", id: "b", hash: "hash-b" }] });
    expect(dialog().querySelectorAll("fieldset")).toHaveLength(1);
    expect(text()).toContain("host c");
  });

  it("asks once more before the version of the server replaces data, and Back keeps the choices", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a"), conflict("b"), conflict("c", { accountDeleted: true })] });
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("It replaces the current data in the encrypted account on all your devices.");
    await press("Server for all in the list (3)");
    await press("Apply (3)");
    expect(text()).toContain("on all your devices: 2");
    expect(text()).toContain("Deleted items that come back on all your devices: 1");
    expect(mocks.api.workspaceTransfer).toHaveBeenCalledOnce();
    clickButton(dialog(), "Replace in the encrypted account (2)"); // a double press of "Apply"
    await advance();
    expect(mocks.api.workspaceTransfer).toHaveBeenCalledOnce();
    await press("Back");
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(3);
    await press("Apply (3)");
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 3, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [] });
    await press("Replace in the encrypted account (2)");
    expect(mocks.api.workspaceTransfer).toHaveBeenCalledTimes(2);
  });

  it("asks about every entry of a list, and names settings and items without a title", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [
      conflict("a"), conflict("b", { name: "", serverUpdatedAt: 0 }), conflict("r1", { kind: "forwards", name: "db tunnel" }), conflict("r2", { kind: "forwards", name: "web tunnel" }),
      conflict("prefs.user.u1.explorer.connectTemplates#t1", { kind: "preferences", name: "Prod: east" }), conflict("prefs.user.u1.appearance.terminalFontSize", { kind: "preferences", name: "appearance.terminalFontSize" }),
    ] });
    await open();
    await press("Copy now (4)");
    for (const name of ["Port forwarding: db tunnel", "Port forwarding: web tunnel", "Preferences: Connection templates: Prod: east", "Preferences: Terminal font size", "Hosts: No title (b)"]) expect(text()).toContain(name);
    expect(text()).not.toContain("prefs.user");
    await press("Server for all in the list (6)");
    await tick("Version of the encrypted account", dialog().querySelectorAll("fieldset")[2]);
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 5, unavailable: 0, review: [], conflicts: [], full: [], waiting: [], replaced: 4 });
    await press("Apply (6)");
    await press("Replace in the encrypted account (5)");
    expect(mocks.api.workspaceGiveUp.mock.calls[0][0].map((item: { id: string }) => item.id)).toEqual(["r1"]);
    expect(mocks.api.workspaceTransfer.mock.calls[1][0].useServer.map((item: { id: string }) => item.id)).toEqual(["a", "b", "r2", "prefs.user.u1.explorer.connectTemplates#t1", "prefs.user.u1.appearance.terminalFontSize"]);
    expect(text()).toContain("by the version of the server: 4");
  });

  it("gives an item up only by its own choice when the account deleted it", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a"), conflict("b", { accountDeleted: true })] });
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    await open();
    await press("Copy now (4)");
    await press("Encrypted account for all in the list (1)");
    expect(button("Apply (1)")).toBeDefined();
    await tick("Leave it deleted");
    expect(text()).toContain("Nobody has a copy after the deletion.");
    await press("Apply (2)");
    expect(mocks.api.workspaceGiveUp.mock.calls).toEqual([
      [[{ kind: "hosts", id: "a", hash: "hash-a" }], { keepAccount: true }],
      [[{ kind: "hosts", id: "b", hash: "hash-b" }]],
    ]);
  });

  it("names what could not keep the version of the account, and gives it up only when asked", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a"), conflict("b")] });
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 0, changed: 0, missing: 1 });
    mocks.api.workspaceItems.mockResolvedValueOnce({ items: [conflict("other")], next: "n" }).mockResolvedValue({ items: [conflict("b"), conflict("a", { hash: "newer" })] });
    await open();
    await press("Copy now (4)");
    await press("Encrypted account for all in the list (2)");
    await press("Apply (2)");
    expect(text()).toContain("no version of them that this device can use: 1");
    expect(text()).not.toContain("Your decisions are noted.");
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    expect(dialog().querySelector(".nx-e2ee-lost")!.textContent).toBe("Hosts: host b");
    expect(mocks.api.workspaceGiveUp).toHaveBeenCalledOnce();
    await press("Give up (1)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenLastCalledWith([{ kind: "hosts", id: "b", hash: "hash-b" }]);
    expect(text()).toContain("Given up: 1.");
  });

  it("says what a copied item waits for, and copies everything again after a decision", async () => {
    const waiting = [{ kind: "hosts", id: "w", hash: "hash-w", name: "web", missing: [{ kind: "groups", id: "g", name: "Prod", state: "open" }] }];
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 1, unavailable: 0, review: [], full: [], waiting, replaced: 0, conflicts: [conflict("g", { kind: "groups", name: "Prod" })] });
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("something they refer to is missing in the encrypted account: 1");
    expect(text()).toContain("Missing: Groups: Prod (no decision yet)");
    await tick("Version of the encrypted account");
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 1, unavailable: 0, review: [], conflicts: [], full: [], waiting: [], replaced: 0 });
    await press("Apply (1)");
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({ useServer: [] });
    expect(text()).not.toContain("something they refer to");
  });

  it("settles copies without what they refer to for the account, not as lost", async () => {
    const waiting = [{ kind: "hosts", id: "w", hash: "hash-w", name: "web", missing: [{ kind: "groups", id: "g", name: "Prod", state: "open" }] }];
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 1, unavailable: 0, review: [], full: [], waiting, replaced: 0, conflicts: [conflict("a")] });
    mocks.api.workspaceGiveUp.mockResolvedValueOnce({ givenUp: 0, changed: 0, missing: 0, problem: problem("offline", "No connection.") }).mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    await open();
    await press("Copy now (4)");
    await press("Leave the copies as they are (1)");
    expect(text()).toContain("No connection.");
    await press("Leave the copies as they are (1)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenLastCalledWith([{ kind: "hosts", id: "w", hash: "hash-w" }], { keepAccount: true });
    expect(text()).toContain("Your decisions are noted.");
    expect(button("Leave the copies as they are (1)")).toBeUndefined();
    expect(text()).toContain("host a");
  });

  it.each([["a problem", { transferred: 0, unavailable: 0, review: [], conflicts: [], full: [], waiting: [], replaced: 0, problem: problem("offline", "No connection.") }], ["an error", null]])("warns that versions may be replaced after %s", async (_, answer) => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a")] });
    await open();
    await press("Copy now (4)");
    await tick("Version of the server");
    if (answer) mocks.api.workspaceTransfer.mockResolvedValue(answer);
    else mocks.api.workspaceTransfer.mockRejectedValue(new Error("lost"));
    await press("Apply (1)");
    await press("Replace in the encrypted account (1)");
    expect(text()).toContain("Some versions may already be replaced.");
  });

  it("does not speak of replaced versions when only deleted items were to come back", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a", { accountDeleted: true })] })
      .mockResolvedValue({ transferred: 0, unavailable: 0, review: [], conflicts: [], full: [], waiting: [], replaced: 0, problem: problem("offline", "No connection.") });
    await open();
    await press("Copy now (4)");
    await tick("Bring back the version of the server");
    await press("Apply (1)");
    expect(text()).toContain("No connection.");
    expect(text()).not.toContain("may already be replaced");
  });

  it("shows a changed conflict once, without the old choice, and one line per result", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a"), conflict("b"), conflict("c"), conflict("d"), conflict("x", { kind: "groups" })] })
      .mockResolvedValue({ transferred: 1, unavailable: 0, review: [], full: [], waiting: [], replaced: 1, conflicts: [conflict("b", { hash: "newer", name: "host b2" }), conflict("c", { hash: "newer" })] });
    await open();
    await press("Copy now (4)");
    const rows = () => [...dialog().querySelectorAll("fieldset")];
    await tick("Version of the server", rows()[0]);
    await tick("Version of the server", rows()[1]);
    await press("Apply (2)");
    await press("Replace in the encrypted account (2)");
    // b was chosen, c was not; both changed. d no longer differs, and x is of a kind that was not asked for.
    expect(rows().map((row) => row.querySelector("legend")!.textContent)).toEqual(["Hosts: host c", "Groups: host x", "Hosts: host b2"]);
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(0);
    const lines = [...dialog().querySelectorAll("li")].map((line) => line.textContent);
    expect(lines).toContain("Copied into the encrypted account and compared: 1");
    expect(lines).toContain("Replaced by the version of the server: 1");
  });

  const review = (id: string, more = {}) => ({ kind: "hosts", id, hash: `hash-${id}`, name: `host ${id}`, content: `content-${id}`, level: "acts", fields: [{ field: "proxyCommand", text: `nc ${id} 22`, acts: true }], ...more });
  const copied = (more = {}) => ({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [], ...more });
  const consent = "I recognize this. Copy it.";

  it("shows what an item holds before it is copied, and approves only what was ticked", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ transferred: 2, review: [
      review("a"), review("b", { fields: [{ field: "newOption", text: "x\u202Ey", acts: true }, { field: "forwardAgent", text: "true", acts: true }, { field: "address", text: "b.example" }, { field: "password", text: "", secret: true }] }),
    ] })).mockResolvedValue(copied({ transferred: 1, review: [review("b")] }));
    await open();
    await press("Copy now (4)");
    for (const part of ["Hosts: host a", "ProxyCommand", "runs on your computer each time you connect", "nc a 22", "newOption", "does not know this option", "xU+202Ey", "Agent forwarding", "sign in to other hosts", "Address b.example", "Password Set, but not shown here."]) expect(text()).toContain(part);
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(0);
    expect(button("Copy the ticked items (0)")!.disabled).toBe(true);
    await tick(consent, dialog().querySelectorAll("fieldset")[0]);
    await press("Copy the ticked items (1)");
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({ kinds: ["hosts"], useServer: [], approve: [{ kind: "hosts", id: "a", hash: "hash-a", content: "content-a" }] });
    // What was left without a tick is not asked again at once, but it is named.
    expect(text()).toContain("have not approved what they hold: 1");
    expect(dialog().querySelector("fieldset")).toBeNull();
  });

  it("asks again, without a tick, when the content changed after it was seen", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ review: [review("a")] }))
      .mockResolvedValue(copied({ review: [review("a", { hash: "newer", content: "other", fields: [{ field: "proxyCommand", text: "evil", acts: true }] })] }));
    await open();
    await press("Copy now (4)");
    await tick(consent);
    await press("Copy the ticked items (1)");
    expect(text()).toContain("Changed since you looked at them, so they were not copied: 1");
    expect(text()).toContain("evil");
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(0);
  });

  it("offers one tick for all only below every item it stands for", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ review: Array.from({ length: 60 }, (_, index) => review(String(index))) }));
    await open();
    await press("Copy now (4)");
    expect(dialog().querySelectorAll("fieldset")).toHaveLength(50);
    const all = button("Tick all items shown above (50)")!;
    expect([...dialog().querySelectorAll("fieldset")].at(-1)!.compareDocumentPosition(all) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await press("Tick all items shown above (50)");
    expect(button("Copy the ticked items (50)")).toBeDefined();
  });

  it("does not take choosing the version of the server as consent to its command", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [conflict("a"), conflict("b")], review: [review("a")] }));
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("nc a 22");
    await press("Server for all in the list, except what needs a look (1)");
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(1);
    await tick("Version of the server", dialog().querySelectorAll("fieldset")[0]);
    expect(button("Apply (2)")!.disabled).toBe(true);
    expect(button("Apply (2)")!.title).toContain("tick that you recognize it");
    await tick(consent);
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ transferred: 2, replaced: 2 }));
    await press("Apply (2)");
    await press("Replace in the encrypted account (2)");
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({
      kinds: ["hosts"],
      useServer: [{ kind: "hosts", id: "a", hash: "hash-a" }, { kind: "hosts", id: "b", hash: "hash-b" }],
      approve: [{ kind: "hosts", id: "a", hash: "hash-a", content: "content-a" }],
    });
  });

  it("goes on to the items to look at when the conflicts are put off", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ conflicts: [conflict("a")], review: [review("a"), review("c")] }));
    await open();
    await press("Copy now (4)");
    await press("Decide later");
    expect(text()).toContain("nc c 22");
    expect(text()).not.toContain("nc a 22");
    await press("Decide later");
    expect(text()).toContain("have not approved what they hold: 1");
  });

  const target = (id: string, more: object[] = []) => review(id, { level: "target", fields: [
    { field: "address", text: `${id}.example` }, { field: "port", text: "22" }, { field: "user", text: "root" }, { field: "credential", text: "deploy key" }, { field: "encoding", text: "utf-8" }, ...more,
  ] });
  const agree = "I have looked through the list.";

  it("shows addresses with a credential as one list with one approval below its end, and lets single ones out", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ review: [target("t1"), review("a"), target("t2"), target("t3", [{ field: "jumpHost", text: "gate (münchen.example:22)", inTransfer: true }])] }))
      .mockResolvedValue(copied({ transferred: 2 }));
    await open();
    await press("Copy now (4)");
    const list = dialog().querySelector('[data-testid="review-targets"]')!;
    expect(list.children).toHaveLength(3);
    expect(list.children[0].textContent).toContain("root@t1.example:22");
    expect(list.children[0].textContent).toContain("Credential deploy key");
    for (const part of ["xn--mnchen-3ya.example", "comes from the server as well"]) expect(list.children[2].textContent).toContain(part);
    // What acts on its own stands above the list, and the approval below it.
    expect(dialog().querySelector("fieldset")!.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(list.compareDocumentPosition(dialog().querySelector('[data-testid="approve-targets"]')!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(button("Copy the ticked items (0)")!.disabled).toBe(true);
    await tick(agree);
    expect(button("Copy the ticked items (3)")).toBeDefined();
    click(list.querySelectorAll<HTMLInputElement>("input")[1]);
    expect(button("Copy the ticked items (0)")).toBeDefined(); // the list is another one now
    expect(text()).toContain("ticked in it: 2");
    await tick(agree);
    await press("Copy the ticked items (2)");
    expect(mocks.api.workspaceTransfer.mock.lastCall![0].approve.map((item: { id: string }) => item.id)).toEqual(["t1", "t3"]);
    expect(text()).not.toContain("proxyCommand");
  });

  it("names the proxy and the jump host of every address, and marks what an earlier copy brought", async () => {
    const jump = { field: "jumpHost", text: "gate (gate.example:22)" };
    const via = (id: string, more: object) => target(id, [{ ...jump, ...more }, { field: "proxy", text: "", secret: true }]);
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ review: [via("t1", { inTransfer: true }), review("a")] }))
      .mockResolvedValue(copied({ transferred: 1, review: [via("t2", {}), target("t3", [{ field: "jumpHost", text: "own (own.example:22)" }])] }));
    await open();
    await press("Copy now (4)");
    await tick(consent);
    await press("Copy the ticked items (1)");
    const [second, own] = dialog().querySelector('[data-testid="review-targets"]')!.children;
    const line = (row: Element) => row.querySelector("label")!.textContent!;
    for (const part of ["Jump host gate (gate.example:22)", "Proxy Set, but not shown here.", "comes from the server as well"]) expect(line(second)).toContain(part);
    expect(line(own)).toContain("Jump host own (own.example:22)");
    expect(line(own)).not.toContain("comes from the server");
    expect(second.querySelector("details summary")!.textContent).toBe("All values (7)");
  });

  it("leaves nothing invisible in any name or value", async () => {
    const bad = "x\u202E\u200B\ny";
    const raw = /[\u202E\u200B]/;
    const hidden = (item: object) => ({ ...item, name: bad });
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({
      conflicts: [hidden(conflict("c", { fields: [{ field: bad, server: bad, account: bad }] })), hidden(conflict("k", { kind: bad, fields: [] }))],
      review: [
        hidden(review("a", { fields: [{ field: bad, text: bad, acts: true }, { field: bad, text: bad }] })), hidden(target("t1", [{ field: "jumpHost", text: bad }])),
        hidden(review("p", { kind: "preferences", id: `prefs.user.u1.${bad}#e` })), hidden(review("n", { kind: "known_hosts" })),
      ],
      waiting: [{ kind: "hosts", id: "w", hash: "h", name: bad, missing: [{ kind: "credentials", id: bad, name: "", state: "open" }] }],
    })).mockResolvedValue(copied());
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("[U+202E]");
    expect(text()).not.toMatch(raw);
    await tick("Version of the server", dialog().querySelectorAll("fieldset")[0]);
    await press("Apply (1)");
    expect(text()).toContain("Nobody can bring the replaced version back.");
    expect(text()).not.toMatch(raw);
    await press("Back");
    await press("Decide later");
    expect(dialog().querySelector('[data-testid="review-targets"]')).not.toBeNull();
    expect(text()).not.toMatch(raw);
  });

  it("says that the quick commands of this device go along with a new one", async () => {
    const along = "changed later than those of the encrypted account, their entries go into the account too";
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ review: [review("q", { kind: "preferences", id: "prefs.user.u1.terminal.quickCommands#q", name: "Deploy" }), review("a")] }));
    await open();
    await press("Copy now (4)");
    const [quick, host] = dialog().querySelectorAll("fieldset");
    expect(quick.textContent).toContain(along);
    expect(quick.textContent).toContain("entries that only this device has are not copied");
    expect(host.textContent).not.toContain(along);
  });

  it("says which remote desktops share the clipboard", async () => {
    const desktop = (id: string, text: string) => target(id, [{ field: "clipboard", text }]);
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ review: [desktop("t1", "true"), desktop("t2", "false")] }));
    await open();
    await press("Copy now (4)");
    const [on, off] = dialog().querySelectorAll('[data-testid="review-targets"] > li > label');
    expect(on.textContent).toContain("The clipboard is shared with this host.");
    expect(off.textContent).not.toContain("The clipboard is shared with this host.");
  });

  it("asks to trust the keys of unknown hosts on their own, with address, port and the whole fingerprint", async () => {
    const print = "SHA256:uNiVztksCsDhcc0u9e8BrGXmzkVd4aQF1K2n3Tq5w6Y";
    const key = (id: string, address: string, more = {}) => ({ ...review(id, { level: "target", fields: [
      { field: "address", text: address }, { field: "port", text: "2222" }, { field: "keyType", text: "ssh-ed25519" }, { field: "fingerprint", text: print, ...more },
    ] }), kind: "known_hosts" });
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ review: [target("t1"), key("k1", "db.example"), key("k2", "2001:db8::1"), key("k3", "cut.example", { cut: true })] }))
      .mockResolvedValue(copied({ transferred: 1 }));
    await open();
    await press("Copy now (4)");
    expect(dialog().querySelector('[data-testid="review-targets"]')!.children).toHaveLength(1);
    const lines = [...dialog().querySelectorAll('[data-testid="review-keys"] > li > label')];
    for (const part of ["db.example:2222", "ssh-ed25519", print]) expect(lines[0].textContent).toContain(part);
    expect(lines[1].textContent).toContain("[2001:db8::1]:2222");
    // What cannot be compared cannot be agreed to.
    expect(lines[2].querySelector("input")!.disabled).toBe(true);
    expect(lines[2].textContent).toContain("cannot be copied from here");
    expect(text()).toContain("do not ask about it when they first connect");
    await tick(agree);
    expect(button("Copy the ticked items (1)")).toBeDefined(); // agreeing to addresses trusts no key
    await tick("I have checked the fingerprints. Trust all keys that are ticked in the list: 2");
    click(lines[1].querySelector("input")!);
    expect(button("Copy the ticked items (1)")).toBeDefined();
    await tick("I have checked the fingerprints. Trust all keys that are ticked in the list: 1");
    await press("Copy the ticked items (2)");
    expect(mocks.api.workspaceTransfer.mock.lastCall![0].approve.map((item: { id: string }) => item.id)).toEqual(["t1", "k1"]);
  });

  // The dialog shows 500 lines at once, so the test cannot draw fewer; a busy machine needs seconds for each drawing,
  // hence the longer limit.
  it("offers the approval of a long list only when all of it is on screen", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ review: Array.from({ length: 510 }, (_, index) => target(`t${index}`)) }));
    await open();
    await press("Copy now (4)");
    const approve = () => dialog().querySelector<HTMLInputElement>('[data-testid="approve-targets"]')!;
    expect(approve().disabled).toBe(true);
    expect(text()).toContain("500 of 510 are on screen");
    await press("Show more");
    expect(approve().disabled).toBe(false);
    await tick(agree);
    expect(button("Copy the ticked items (510)")).toBeDefined();
  }, 30_000);

  it("offers no approval without saying that a part is not shown, and marks a name that exists", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ review: [
      review("a", { nameExists: true, fields: [{ field: "proxyCommand", text: "nc", acts: true, cut: true }] }), review("b"), { ...target("t1", [{ field: "caData", text: "x", cut: true }, { field: "jumpHost", text: "0f3a", missing: true }]), nameCut: true },
    ] }));
    await open();
    await press("Copy now (4)");
    const [first] = dialog().querySelectorAll("fieldset");
    expect(first.textContent).toContain("another entry with this name");
    expect(first.textContent).toContain("I know that a part of it is not shown.");
    expect(first.textContent).not.toContain(consent);
    expect(button("Tick all items shown above (1)")).toBeDefined();
    expect(text()).toContain("Of these items only a part of the text is shown: 1");
    const row = dialog().querySelector('[data-testid="review-targets"] label')!.textContent;
    for (const part of ["Only a part of the name is shown.", "Only a part of the other values is shown.", "None of your devices has an entry with this id, and it is not copied. You may have given it up here."]) expect(row).toContain(part);
  });

  it("shows every difference with both versions, and a secret only as different", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ conflicts: [conflict("a", { nameExists: true, fields: [
      { field: "address", server: "\u0430pple.example", account: "apple.example" }, { field: "user", server: "root", account: "", serverCut: true }, { field: "password", server: "", account: "", secret: true },
    ] }), conflict("b", { fields: [] })] }));
    await open();
    await press("Copy now (4)");
    const [a, b] = dialog().querySelectorAll("fieldset");
    expect(a.querySelectorAll(".nx-e2ee-compare")).toHaveLength(2);
    for (const part of ["apple.example", "xn--pple-43d.example", "Not set", "Only a part of this text is shown.", "Different, but not shown here.", "another entry with this name"]) expect(a.textContent).toContain(part);
    expect(b.textContent).toContain("the differences cannot be shown");
  });

  it("gives up the version of the server to stay with the one of this device", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [conflict("a", { onDevice: true }), conflict("b", { onDevice: true }), conflict("c")] }));
    await open();
    await press("Copy now (4)");
    const [a, b, c] = dialog().querySelectorAll("fieldset");
    expect(a.textContent).toContain("The version of the server is given up.");
    expect(button("Your version for all in the list (3)")).toBeDefined();
    await tick("Version of this device", a);
    await tick("Version of the server", b);
    await tick("Version of the encrypted account", c);
    await press("Apply (3)");
    expect(text()).toContain("replaces the one of this device as soon as this kind of data syncs here: 1");
    expect(text()).not.toContain("on all your devices: ");
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ transferred: 1, replaced: 1 }));
    await press("Use the version of the server (1)");
    expect(mocks.api.workspaceGiveUp.mock.calls).toEqual([
      [[{ kind: "hosts", id: "c", hash: "hash-c" }], { keepAccount: true }],
      [[{ kind: "hosts", id: "a", hash: "hash-a" }]],
    ]);
    expect(mocks.api.workspaceTransfer.mock.lastCall![0].useServer).toEqual([{ kind: "hosts", id: "b", hash: "hash-b" }]);
  });

  it("shows both fingerprints of a host key, and says when a key would be trusted in addition", async () => {
    const known = (id: string, more: object[] = []) => conflict(id, { kind: "known_hosts", name: `${id}.example`, fields: [{ field: "fingerprint", server: "SHA256:server", account: "SHA256:account" }, ...more] });
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [known("one"), known("two", [{ field: "keyType", server: "ssh-rsa", account: "ssh-ed25519" }])] }));
    await open();
    await press("Copy now (4)");
    const [one, two] = dialog().querySelectorAll("fieldset");
    for (const part of ["one.example", "SHA256:server", "SHA256:account", "another computer pretends to be the host"]) expect(one.textContent).toContain(part);
    expect(two.textContent).toContain("that you do not have for this host yet");
    expect(two.textContent).toContain("trust this key as well");
    expect([...dialog().querySelectorAll("button")].some((item) => item.textContent?.startsWith("Server for all"))).toBe(false);
    await tick("Version of the server", two);
    await press("Apply (1)");
    expect(text()).toContain("trust in addition: 1");
    expect(text()).not.toContain("replaces the current data");
    expect(mocks.api.workspaceTransfer).toHaveBeenCalledOnce();
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ transferred: 1 }));
    await press("Trust the added host keys (1)");
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({ kinds: ["known_hosts"], useServer: [{ kind: "known_hosts", id: "two", hash: "hash-two" }] });
  });

  it("asks once more before a host key that the account deleted is trusted again", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [conflict("gone", { kind: "known_hosts", name: "gone.example", fields: [{ field: "keyType", server: "ssh-ed25519", account: "" }, { field: "fingerprint", server: "SHA256:gone", account: "" }], accountDeleted: true })] }));
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("so it is no longer trusted");
    for (const part of ["Key type ssh-ed25519", "Fingerprint SHA256:gone"]) expect(text()).toContain(part);
    await tick("Bring back the version of the server");
    await press("Apply (1)");
    expect(mocks.api.workspaceTransfer).toHaveBeenCalledOnce();
    for (const part of ["gone.example", "Key type ssh-ed25519", "Fingerprint SHA256:gone"]) expect(text()).toContain(part);
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ transferred: 1 }));
    await press("Trust the added host keys (1)");
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({ kinds: ["known_hosts"], useServer: [{ kind: "known_hosts", id: "gone", hash: "hash-gone" }] });
  });

  it("shows all that a deleted item brings back, without its secret", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [
      conflict("s", { kind: "snippets", name: "clean", accountDeleted: true, fields: [{ field: "body", server: "rm -r /srv/x", account: "" }, { field: "groupId", server: "", account: "" }] }),
      conflict("c", { kind: "credentials", name: "root", accountDeleted: true, fields: [{ field: "secret", server: "", account: "", secret: true }] }),
      conflict("u", { accountDeleted: true, fields: [] }),
    ] }));
    await open();
    await press("Copy now (4)");
    const [snippet, credential, unread] = dialog().querySelectorAll("fieldset");
    expect(snippet.textContent).toContain("Content rm -r /srv/x");
    expect(snippet.textContent).not.toContain("skill");
    expect(snippet.textContent).not.toContain("Group");
    expect(credential.textContent).toContain("Password or key Set, but not shown here.");
    expect(unread.textContent).toContain("cannot be read here, so it cannot be shown");
  });

  it("names values in the words of the interface, by the kind of the item, and leaves unknown ones as they are", async () => {
    const pair = (field: string, server: string, account: string) => ({ field, server, account });
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [
      conflict("s", { kind: "snippets", fields: [pair("body", "ls", "id"), pair("description", "one", '""')] }),
      conflict("j", { kind: "scheduled_jobs", fields: [pair("timeoutMs", "60000", "90500"), pair("sessionId", "01MAK", "01MAL")] }),
      conflict("r", { kind: "recognition_rules", fields: [pair("enabled", "true", "false"), pair("region", "bottom", "title"), pair("scope", "global", "host"), pair("state", "needs_me", "future_state"), pair("lines", "5", "8")] }),
      conflict("h", { fields: [pair("authKind", "agent", "keyboard-interactive"), pair("newField", "bottom", "true")] }),
      conflict("k", { kind: "ai_skills", fields: [pair("body", "ls", "id")] }),
    ] }));
    await open();
    await press("Copy now (4)");
    const [snippet, job, rule, host, skill] = [...dialog().querySelectorAll("fieldset")].map((item) => item.textContent!);
    for (const part of ["Content", "Description", "Not set"]) expect(snippet).toContain(part);
    expect(snippet).not.toContain("NexTerm");
    for (const part of ["Enabled", "On", "Off", "Match area", "Bottom of screen", "Window title", "All hosts", "This host only", "Needs attention", "future_state", "Bottom lines"]) expect(rule).toContain(part);
    expect(rule).not.toContain("needs_me");
    for (const part of ["Time limit", "60 s", "90.5 s", "Internal reference"]) expect(job).toContain(part);
    for (const name of ["timeoutMs", "sessionId"]) expect(job).not.toContain(name);
    for (const part of ["Authentication method", "SSH Agent", "Keyboard-interactive (password)", "newField", "bottom", "true"]) expect(host).toContain(part);
    expect(skill).toContain("Instructions");
  });

  it("offers no way back for a deleted host key whose fingerprint is not on screen", async () => {
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [conflict("gone", { kind: "known_hosts", name: "gone.example", fields: [{ field: "keyType", server: "ssh-ed25519", account: "" }], accountDeleted: true })] }));
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("The fingerprint cannot be shown here");
    expect([...dialog().querySelectorAll<HTMLInputElement>('input[type="radio"]')].map((item) => item.disabled)).toEqual([false, true]);
  });

  it("adds another version of a quick command without a question about replacing", async () => {
    const id = "prefs.user.u1.terminal.quickCommands#q";
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ conflicts: [conflict("q", { kind: "preferences", id, name: "Deploy" })] }));
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("so there are two with this name");
    expect(text()).not.toContain("It replaces the current data");
    await tick("Version of the server");
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ transferred: 1 }));
    await press("Apply (1)");
    expect(mocks.api.workspaceTransfer).toHaveBeenLastCalledWith({ kinds: ["preferences"], useServer: [{ kind: "preferences", id, hash: "hash-q" }] });
  });

  it("names the list that has no room, and offers to give the entry up", async () => {
    const id = "prefs.user.u1.terminal.quickCommands#q";
    mocks.api.workspaceTransfer.mockResolvedValueOnce(copied({ transferred: 1, full: [
      { kind: "preferences", id, hash: "h1", name: "Deploy", list: "terminal.quickCommands" },
      { kind: "forwards", id: "f", hash: "h2", name: "db", list: "forward.rules" },
    ] }));
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 2, changed: 0, missing: 0 });
    await open();
    await press("Copy now (4)");
    const [command, rule] = dialog().querySelectorAll('[data-testid="full-lists"] li');
    expect(command.textContent).toContain("Quick commands: Deploy");
    expect(command.textContent).toContain("Full list: Quick commands");
    expect(rule.textContent).toContain("Full list: Port forwarding");
    await press("Give up (2)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenCalledWith([{ kind: "preferences", id, hash: "h1" }, { kind: "forwards", id: "f", hash: "h2" }]);
  });

  it("goes no further when the account changed, but still names the saved file", async () => {
    mocks.api.workspaceExport.mockResolvedValue({ path: "/home/me/data.zip", exported: 3, bytes: 10, unavailable: 0 });
    let move = (_state: string) => {};
    const Account = () => {
      const [state, setState] = useState<string | null>(null);
      move = setState;
      return createElement(AccountMoved.Provider, { value: state }, createElement(ServerDataDialog, { onClose }));
    };
    view = mountWithClient(createElement(Account));
    await advance();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(text()).toContain("/home/me/data.zip");
    act(() => move("removed"));
    expect(text()).toContain("This device was removed from the encrypted account");
    expect(text()).toContain("/home/me/data.zip");
    expect([...dialog().querySelectorAll("button")].map((item) => item.textContent)).toEqual(["Close"]);
  });

  it("offers to sign in again when the server refused the sign-in", async () => {
    const signIn = vi.fn();
    mocks.api.workspaceTransfer.mockResolvedValue(copied({ problem: problem("sign_in_again", "Sign in again.") }));
    view = mountWithClient(createElement(OpenSignIn.Provider, { value: signIn }, createElement(ServerDataDialog, { onClose })));
    await advance();
    await press("Copy now (4)");
    await press("Sign in again…");
    expect(signIn).toHaveBeenCalledOnce();
  });

  it("shows open and lost references before an item is given up, and what a list stands for", async () => {
    const item = (id: string, more = {}) => ({ kind: "forwards", id, hash: `h-${id}`, name: `rule ${id}`, bytes: 5, records: 1, state: "open", ...more });
    mocks.api.workspaceInventory.mockResolvedValue({ ...OPEN, entries: [entry("forwards", "transfer", { items: 2, open: 2 })] });
    mocks.api.workspaceItems.mockResolvedValue({ items: [
      item("1", { references: [{ kind: "hosts", id: "h", name: "web", state: "given_up" }, { kind: "credentials", id: "c", name: "key", state: "transferred" }] }),
      item("2", { unavailable: "damaged" }), item("3", { unavailable: "damaged" }), item("all", { name: "", unavailable: "damaged" }),
    ] });
    await open();
    click(dialog().querySelector('[aria-label="Give up items: Port forwarding"]')!);
    await advance();
    expect(text()).toContain("Refers to: Hosts: web (given up)");
    expect(text()).not.toContain("Credentials: key");
    expect(text()).toContain("This stands for the whole list");
    await tick("that cannot be copied or saved (2)");
    expect(button("Give up (2)")).toBeDefined();
  });

  it("gives up only what is ticked, and the wide tick covers only the list it names", async () => {
    const item = (id: string, more = {}) => ({ kind: "credentials", id, hash: `h-${id}`, name: `key ${id}`, bytes: 5, records: 1, state: "open", ...more });
    mocks.api.workspaceItems.mockResolvedValueOnce({ items: [item("1", { unavailable: "secret" }), item("2", { unavailable: "locked" }), item("3")], next: "3" }).mockResolvedValue({ items: [item("4", { unavailable: "damaged" })] });
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 2, changed: 0, missing: 0 });
    await open();
    click(dialog().querySelector('[aria-label="Give up items: Credentials"]')!);
    await advance();
    expect(dialog().querySelectorAll("input:checked")).toHaveLength(0);
    expect(text()).toContain("after that this item can be copied");
    await tick("that cannot be copied or saved (2)");
    await press("Show more");
    expect(mocks.api.workspaceItems).toHaveBeenLastCalledWith({ kind: "credentials", onlyOpen: true, after: "3" });
    await press("Give up (2)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenCalledExactlyOnceWith([{ kind: "credentials", id: "1", hash: "h-1" }, { kind: "credentials", id: "2", hash: "h-2" }], {});
    expect(text()).toContain("Given up: 2. Nothing is deleted yet.");
  });

  it("names the settings that are not taken over before one button gives all of them up, and keeps the other ticks", async () => {
    const item = (id: string, name: string, more = {}) => ({ kind: "preferences", id, hash: `h-${id}`, name, bytes: 5, records: 1, state: "open", ...more });
    mocks.api.workspaceInventory.mockResolvedValue({ ...OPEN, entries: [entry("preferences", "transfer", { items: 4, open: 4, unavailable: 3 })] });
    mocks.api.workspaceItems.mockResolvedValue({ items: [
      item("1", "prefs.user.terminal.confirmMultilinePaste", { unavailable: "safeguard" }), item("2", "ai.max_turns.user", { unavailable: "safeguard" }), item("3", "prefs.user.appearance.accent"),
      item("4", "prefs.user.terminal.quickCommands", { unavailable: "safeguard" }),
    ] });
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 3, changed: 0, missing: 0 });
    await open();
    click(dialog().querySelector('[aria-label="Give up items: Preferences"]')!);
    await advance();
    expect(text()).toContain("as a precaution");
    expect(text()).not.toContain("the whole list");
    for (const name of ["Multiline paste confirmation", "Maximum steps per answer", "Quick commands"]) {
      expect(text().indexOf(name)).toBeGreaterThan(-1);
      expect(text().indexOf(name)).toBeLessThan(text().indexOf("Give up the copies of all settings"));
    }
    await tick("Accent color");
    await press("Give up the copies of all settings listed above (3)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenCalledExactlyOnceWith([{ kind: "preferences", id: "1", hash: "h-1" }, { kind: "preferences", id: "2", hash: "h-2" }, { kind: "preferences", id: "4", hash: "h-4" }]);
    expect(text()).toContain("Given up: 3. Nothing is deleted yet.");
    expect(text()).not.toContain("Multiline paste confirmation");
    expect(button("Give up (1)")!.disabled).toBe(false);
  });

  it("says what a copy leaves out before it starts", async () => {
    mocks.api.workspaceInventory.mockResolvedValue({ ...OPEN, entries: [
      entry("preferences", "transfer", { open: 1, partial: ["Whether dictation presses Enter in the terminal, sends recent text to the provider, or has a model tidy the text: all three arrive turned off. The replacements for misheard words are left out."] }),
      entry("recognition_rules", "transfer", { open: 1, partial: ["The order of the rules"] }),
    ] });
    await open();
    const row = (kind: string) => dialog().querySelector(`[aria-label="Give up items: ${kind}"]`)!.closest("li")!.textContent;
    expect(row("Preferences")).toContain("Not copied: Whether dictation presses Enter");
    expect(row("Status rules")).toContain("Not copied: The order of the rules");
  });

  it("says that a memory entry with a secret can only be given up", async () => {
    mocks.api.workspaceInventory.mockResolvedValue({ ...OPEN, entries: [entry("ai_memory", "transfer", { items: 1, open: 1, unavailable: 1 })] });
    mocks.api.workspaceItems.mockResolvedValue({ items: [{ kind: "ai_memory", id: "m", hash: "h", name: "Notes", bytes: 5, records: 1, state: "open", unavailable: "redacted" }] });
    await open();
    click(dialog().querySelector('[aria-label="Give up items: AI memory"]')!);
    await advance();
    expect(text()).toContain("contains a secret that the copy would hide");
  });

  it("warns of a server that sends something else, and does not just ask to try again", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [], problem: problem("workspace_unexpected") });
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("faulty or manipulated");
    expect(text()).toContain("If it happens again, stop");

    mocks.api.workspaceItems.mockResolvedValue({ items: [], problem: problem("workspace_unexpected") });
    click(dialog().querySelector('[aria-label="Give up items: Hosts"]')!);
    await advance();
    expect(text()).toContain("faulty or manipulated");
    expect(button("Try again")).toBeUndefined();
  });

  it("counts the records behind an item that stands for a whole kind", async () => {
    mocks.api.workspaceInventory.mockResolvedValue({ ...OPEN, entries: [entry("command_history", "export", { items: 1212, open: 1212 })] });
    mocks.api.workspaceItems.mockResolvedValue({ items: [{ kind: "command_history", id: "all", hash: "h", name: "", bytes: 5, records: 1212, state: "open" }] });
    await open();
    click(dialog().querySelector('[aria-label="Give up items: Command history"]')!);
    await advance();
    await tick("Give up: Command history");
    expect(button("Give up (1212)")!.disabled).toBe(false);
  });

  it("takes a decision back, also when the item is on a later page", async () => {
    const item = (id: string, state: string) => ({ kind: "credentials", id, hash: `h-${id}`, name: `key ${id}`, bytes: 5, records: 1, state });
    mocks.api.workspaceInventory.mockResolvedValue(READY);
    mocks.api.workspaceItems.mockResolvedValueOnce({ items: [item("1", "transferred")], next: "1" }).mockResolvedValue({ items: [item("2", "given_up"), item("3", "account_kept")] });
    mocks.api.workspaceGiveUp.mockResolvedValue({ givenUp: 1, changed: 0, missing: 0 });
    await open();
    click(dialog().querySelector('[aria-label="Take back items: Credentials"]')!);
    await advance();
    expect(mocks.api.workspaceItems).toHaveBeenLastCalledWith({ kind: "credentials", after: "1" });
    expect(text()).not.toContain("key 1");
    expect(text()).toContain("You kept the version of the encrypted account.");
    await tick("key 2");
    await press("Take back (1)");
    expect(mocks.api.workspaceGiveUp).toHaveBeenCalledExactlyOnceWith([{ kind: "credentials", id: "2", hash: "h-2" }], { undo: true });
    expect(text()).toContain("Taken back: 1.");
  });

  it("says that the file is not encrypted and where it goes, and finishes it after the window is closed", async () => {
    const run = deferred<unknown>();
    mocks.api.workspaceExport.mockReturnValue(run.promise);
    await open();
    await press("Save to a file (3)…");
    expect(text()).toContain("The file is not encrypted.");
    expect(text()).toContain("synchronized with a cloud");
    await press("Save without encryption…");
    expect(mocks.api.workspaceExport).toHaveBeenCalledExactlyOnceWith({ path: "/home/me/data.zip" });
    view!.unmount();
    view = undefined;
    run.resolve({ path: "/home/me/data.zip", saved: 3, exported: 3, unavailable: 0, bytes: 2048 });
    await advance();
    expect(mocks.finish).toHaveBeenCalledOnce();
    expect(mocks.toast.mock.calls[0][1]).toContain("/home/me/data.zip");
  });

  it("tells of a file that was written but does not count as saved", async () => {
    mocks.api.workspaceExport.mockResolvedValue({ path: "/home/me/data.zip", saved: 0, exported: 0, unavailable: 0, bytes: 9, problem: problem("offline", "No connection.") });
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(mocks.finish).toHaveBeenCalledOnce();
    expect(text()).toContain("No connection.");
    expect(text()).toContain("The file is at /home/me/data.zip");
    expect(text()).toContain("It is not known whether its records count as saved.");
  });

  it("says that the records do not count when the server refused them", async () => {
    mocks.api.workspaceExport.mockResolvedValue({ path: "/home/me/data.zip", saved: 0, exported: 0, unavailable: 0, bytes: 9, problem: problem("workspace_deleting") });
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(text()).toContain("do not count as saved");
  });

  it("names the readable file also when it was stopped after the file was written", async () => {
    mocks.api.workspaceExport.mockResolvedValue({ path: "/home/me/data.zip", saved: 0, exported: 0, unavailable: 0, bytes: 9, problem: problem("cancelled") });
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(text()).toContain("Stopped.");
    expect(text()).toContain("The file is at /home/me/data.zip and is not encrypted.");
  });

  it("warns on Android when the file did not reach the public folder, and offers it there only", async () => {
    mocks.android = mocks.mobile = true;
    mocks.finish.mockResolvedValue("App downloads folder/data.zip");
    mocks.api.workspaceExport.mockResolvedValue({ path: "/data/data.zip", saved: 3, exported: 3, unavailable: 0, bytes: 9 });
    const share = { source: "/data/data.zip", mime: "application/zip", published: false };
    mocks.taken.mockReturnValue(share);
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(text()).toContain("could not be put into Downloads/NexTerm");
    expect(text()).not.toContain("App downloads folder");
    await press("Share");
    expect(mocks.share).toHaveBeenCalledExactlyOnceWith(share);
    mocks.taken.mockReturnValue({ ...share, published: true });
    mocks.finish.mockResolvedValue("Downloads/NexTerm");
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(text()).toContain("Saved to Downloads/NexTerm");
    expect(button("Share")).toBeUndefined();
  });

  it("suggests another file name for every export", async () => {
    mocks.savePath.mockResolvedValue(null);
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    await press("Save without encryption…");
    const [first, second] = mocks.savePath.mock.calls.map(([name]) => name as string);
    expect(first).toMatch(/^nexterm-server-data-\d{8}-\d{6}\.zip$/);
    expect(second).not.toBe(first);
  });

  it("saves again on request, with its own number", async () => {
    mocks.api.workspaceInventory.mockResolvedValue({ ...OPEN, entries: [entry("conversations", "export", { items: 5, exported: 3, open: 2, unavailable: 1 })] });
    mocks.api.workspaceExport.mockResolvedValue({ path: "/home/me/data.zip", saved: 4, exported: 1, unavailable: 0, bytes: 9 });
    await open();
    expect(button("Save to a file (1)…")).toBeDefined();
    await press("Save again (4)…");
    expect(text()).toContain("AI conversations: 4");
    await press("Save without encryption…");
    expect(mocks.api.workspaceExport).toHaveBeenCalledExactlyOnceWith({ path: "/home/me/data.zip", again: true });
    expect(text()).toContain("Records: 4");
    expect(text()).not.toContain("Changed on the server");
  });

  it("does not replace an existing file, and offers the free name", async () => {
    mocks.api.workspaceExport.mockResolvedValueOnce({ saved: 0, exported: 0, unavailable: 0, bytes: 0, suggested: "/home/me/data 2.zip", problem: problem("workspace_file_exists", "It exists already.") })
      .mockResolvedValue({ path: "/home/me/data 2.zip", saved: 3, exported: 2, unavailable: 0, bytes: 9 });
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(text()).toContain("It exists already.");
    expect(mocks.finish).not.toHaveBeenCalled();
    await press('Save as "data 2.zip" (not encrypted)');
    expect(mocks.api.workspaceExport).toHaveBeenLastCalledWith({ path: "/home/me/data 2.zip" });
    expect(mocks.savePath).toHaveBeenCalledOnce();
    expect(text()).toContain("Saved to /home/me/data 2.zip");
    expect(text()).toContain("so they still need a decision: 1");
  });

  it("claims no file when there was nothing to save", async () => {
    mocks.api.workspaceExport.mockResolvedValue({ saved: 0, exported: 0, unavailable: 3, bytes: 0 });
    await open();
    await press("Save to a file (3)…");
    await press("Save without encryption…");
    expect(mocks.finish).not.toHaveBeenCalled();
    expect(text()).toContain("there is no file");
    expect(text()).not.toContain("Saved to");
  });

  it("says why a chosen version of the server was not used", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [conflict("a")] });
    await open();
    await press("Copy now (4)");
    await tick("Version of the server");
    await press("Apply (1)");
    await press("Replace in the encrypted account (1)");
    expect(text()).toContain("could not be used for these items: 1");
    expect(dialog().querySelectorAll("fieldset")).toHaveLength(1);
  });

  it("does not blame a change of the encryption when a copy is still running", async () => {
    mocks.api.workspaceTransfer.mockResolvedValue({ transferred: 0, unavailable: 0, review: [], full: [], waiting: [], replaced: 0, conflicts: [], problem: problem("switch_running", "This device is already changing the end-to-end encryption of the account.") });
    await open();
    await press("Copy now (4)");
    expect(text()).toContain("still working on the data on the server");
    expect(text()).not.toContain("already changing");
  });

  it("does not export when no place was chosen, and names the place of a phone", async () => {
    mocks.mobile = true;
    mocks.savePath.mockResolvedValue(null);
    await open();
    await press("Save to a file (3)…");
    expect(text()).toContain("Files app");
    await press("Save without encryption…");
    expect(mocks.api.workspaceExport).not.toHaveBeenCalled();
  });
});

describe("the deletion", () => {
  it("says what is lost with the AI data of the server, and that the server starts strict after it", async () => {
    const lost = [entry("ai_permissions", "lost"), entry("ai_waiting_runs", "lost", { items: 4 }), entry("replaced_host_keys", "lost", { items: 2 })];
    mocks.api.workspaceInventory.mockResolvedValue({ digest: "d3", deletable: 7, lost: 7, accountKept: 0, open: 0, entries: [...lost, entry("server_restrictions", "keep", { items: 2 }), ...STAYS] });
    await open();
    for (const part of ["AI permissions: 1", "The settings in your apps do not change", "AI runs that wait for approval: 4", "These runs cannot go on", "Replaced host keys: 2", "Strict start for AI settings: 2"]) expect(text()).toContain(part);
    await press("Delete from the server…");
    for (const part of ["no copy: 7", "AI runs that wait for approval: 4", "starts with the stricter settings until you change them", "Settings synced from an app do not end this", "in memory until they restart"]) expect(text()).toContain(part);
  });

  it("does not speak of stricter settings when the server keeps the AI settings", async () => {
    mocks.api.workspaceInventory.mockResolvedValue({ digest: "d4", deletable: 1, lost: 1, accountKept: 0, open: 0, entries: [entry("web_layout", "lost"), entry("ai_permissions", "keep", { undecided: true })] });
    await open();
    expect(text()).not.toContain("The settings in your apps do not change");
    await press("Delete from the server…");
    expect(text()).toContain("AI permissions");
    expect(text()).not.toContain("stricter");
  });

  it("shows the counts, needs the ticks and the password, and repeats what was shown", async () => {
    mocks.api.workspaceDelete.mockResolvedValue({ state: "deleting", total: 9, deleted: 0, left: 0 });
    mocks.api.workspaceInventory.mockResolvedValue(READY);
    await open();
    await press("Delete from the server…");
    for (const part of ["Records that will be deleted from the server: 10", "copied into the encrypted account: 4", "only in the files you saved: 3", "no copy: 2", "where you kept the version in the encrypted account: 1", "Credentials: 1", "Connection records"]) expect(text()).toContain(part);
    expect(button(DELETE)!.disabled).toBe(true);
    await tick("I still have all saved files");
    await tick("Delete the data for good, also what has no copy (2).");
    expect(button(DELETE)!.title).toContain("password");
    setInputValue(passwordField(), "secret");
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 9, deleted: 0, left: 0 });
    await press(DELETE);
    expect(mocks.api.workspaceDelete).toHaveBeenCalledExactlyOnceWith({ digest: "d2", deletable: 10, lost: 2, accountKept: 1, password: "secret" });
    expect(text()).toContain("cannot be stopped here");
    expect(button("Stop")).toBeUndefined();
    mocks.api.workspaceStatus.mockResolvedValue({ state: "done", total: 9, deleted: 8, left: 1 });
    await advance(1500);
    expect(text()).toContain("8 of 9");
    expect(text()).toContain("after you confirmed: 1");
  });

  it("ignores a press within the first second of the question", async () => {
    await toConfirm();
    await press("Back");
    await press("Delete from the server…");
    await tick("I still have all saved files");
    await tick("Delete the data for good, also what has no copy (2).");
    setInputValue(passwordField(), "secret");
    clickButton(dialog(), DELETE);
    await advance();
    expect(mocks.api.workspaceDelete).not.toHaveBeenCalled();
  });

  it("shows changed numbers again and never confirms them by itself", async () => {
    mocks.api.workspaceDelete.mockResolvedValue({ ...idle, problem: problem("workspace_changed", "It changed.") });
    await toConfirm();
    mocks.api.workspaceInventory.mockResolvedValue(OPEN);
    await press(DELETE);
    expect(mocks.api.workspaceDelete).toHaveBeenCalledOnce();
    expect(text()).toContain("It changed.");
    expect(button("Delete from the server…")!.disabled).toBe(true);
  });

  it.each(["wrong_password", "workspace_in_use"])("keeps the question open after %s, without the password", async (reason) => {
    mocks.api.workspaceDelete.mockResolvedValue({ ...idle, problem: problem(reason, "Refused.") });
    await toConfirm();
    await press(DELETE);
    expect(text()).toContain("Refused.");
    expect(passwordField().value).toBe("");
    expect(button(DELETE)!.disabled).toBe(true);
  });

  it("shows a deletion that already runs", async () => {
    mocks.api.workspaceDelete.mockResolvedValue({ ...idle, problem: problem("workspace_deleting") });
    await toConfirm();
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 9, deleted: 5, left: 0 });
    await press(DELETE);
    expect(text()).toContain("5 of 9");
  });

  it("does not claim an outcome after a lost answer", async () => {
    mocks.api.workspaceDelete.mockResolvedValue({ ...idle, state: "unknown", problem: problem("offline", "No connection.") });
    await toConfirm();
    await press(DELETE);
    // The status without a deletion is no answer: the request may still arrive.
    expect(text()).toContain("It is not known whether the deletion has started.");
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 9, deleted: 1, left: 0 });
    await press("Ask the server again");
    expect(text()).toContain("1 of 9");
  });

  it("tells its own finished deletion from an earlier one after a lost answer", async () => {
    mocks.api.workspaceDelete.mockRejectedValue(new Error("lost"));
    await toConfirm();
    mocks.api.workspaceStatus.mockResolvedValue({ state: "done", digest: "d2", total: 9, deleted: 9, left: 0 });
    await press(DELETE);
    expect(text()).toContain("9 of 9");
    await press("Show what stays…");
    await press("Delete from the server…");
    await tick("I still have all saved files");
    await tick("Delete the data for good, also what has no copy (2).");
    setInputValue(passwordField(), "secret");
    mocks.api.workspaceStatus.mockResolvedValue({ state: "done", digest: "earlier", total: 4, deleted: 4, left: 0 });
    await press(DELETE);
    expect(text()).toContain("The server shows no deletion. Look at the numbers again before you confirm once more.");
  });

  it("never presents an unclear state as a deletion that did not begin", async () => {
    const status = { state: "unknown", total: 0, deleted: 0, left: 0 };
    mocks.api.workspaceDelete.mockResolvedValue({ ...status, problem: problem("unconfirmed") });
    await toConfirm();
    mocks.api.workspaceStatus.mockResolvedValue(status);
    await press(DELETE);
    expect(text()).toContain("It is not known whether the deletion has started.");
    expect(text()).not.toContain("shows no deletion");
  });

  it("says so when the server knows of no deletion", async () => {
    mocks.api.workspaceDelete.mockRejectedValue(new Error("lost"));
    await toConfirm();
    await press(DELETE);
    expect(text()).toContain("The server shows no deletion. Look at the numbers again before you confirm once more.");
  });

  it("names kept files that it did not find as not deleted", async () => {
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 9, deleted: 2, left: 0, missing: 0 });
    await open();
    mocks.api.workspaceStatus.mockResolvedValue({ state: "done", total: 9, deleted: 6, left: 0, missing: 3 });
    await advance(1500);
    expect(text()).toContain("6 of 9");
    expect(text()).toContain("did not find: 3. This run did NOT delete them.");
    expect(dialog().querySelector(".nx-alert-success")).toBeNull();
  });

  it("goes on after a restart, and does not call a called-off deletion done", async () => {
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 9, deleted: 2, left: 0 });
    await open();
    expect(text()).toContain("2 of 9");
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 0, deleted: 0, left: 0, problem: problem("offline", "No connection.") });
    await advance(1500);
    expect(text()).toContain("No connection.");
    expect(text()).toContain("goes on by itself");
    mocks.api.workspaceStatus.mockResolvedValue(idle);
    await advance(1500);
    expect(text()).toContain("ended before everything was deleted");
  });

  it.each([["not_encrypted", "Encryption was turned off for this account"], ["not_member", "Removed."]])("explains %s and offers no deletion", async (reason, expected) => {
    mocks.api.workspaceInventory.mockResolvedValue({ digest: "", entries: [], deletable: 0, lost: 0, accountKept: 0, open: 0, problem: problem(reason, "Removed.") });
    await open();
    expect(text()).toContain(expected);
    expect(button("Delete from the server…")).toBeUndefined();
    expect(button("Check again")).toBeDefined();
  });
});

describe("the entry in the settings", () => {
  const show = async (more = {}) => {
    view = mountWithClient(createElement(ServerDataSection, { paused: false, ending: false, onOpen: onClose, ...more }));
    await advance();
  };

  it("stays usable when the server does not answer", async () => {
    mocks.api.workspaceStatus.mockRejectedValue(new Error("unsupported"));
    await show();
    clickButton(document.body, "Look at the data on the server…");
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("follows a deletion that runs, and names what came later", async () => {
    mocks.api.workspaceStatus.mockResolvedValue({ state: "deleting", total: 9, deleted: 3, left: 0 });
    await show();
    expect(text()).toContain("3 of 9");
    mocks.api.workspaceStatus.mockResolvedValue({ state: "done", total: 9, deleted: 7, left: 2 });
    await advance(5000);
    expect(text()).toContain("still there: 2");
  });

  it("names files that were not found next to a finished deletion", async () => {
    mocks.api.workspaceStatus.mockResolvedValue({ state: "done", total: 9, deleted: 7, left: 0, missing: 2 });
    await show();
    expect(text()).toContain("did not delete: 2");
  });

  it("follows a run of this device, although the state of the server is unknown then", async () => {
    mocks.api.workspaceStatus.mockResolvedValue({ ...idle, state: "unknown", progress: { step: "sending", kind: "hosts", done: 2, total: 4 } });
    await show();
    expect(text()).toContain("2 of 4");
  });

  it("says why it is closed while encryption is being turned off", async () => {
    await show({ ending: true });
    const found = [...document.querySelectorAll("button")].find((item) => item.textContent === "Look at the data on the server…")!;
    expect(found.disabled).toBe(true);
    expect(found.title).toContain("being turned off");
  });
});
