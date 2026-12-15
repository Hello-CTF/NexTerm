/** @vitest-environment jsdom */

import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ ask: vi.fn() }));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { useUi, type AppTab, type Workspace } from "../../app/store";
import {
  getTerminalPrefs,
  registerAccountPreferenceStore,
  setTerminalConfirmMultilinePaste,
  type AccountPreferenceStore,
} from "../../app/preferences";
import { MultilinePasteDialogHost } from "../../features/terminal/MultilinePasteDialog";
import { resetMultilinePastePromptForTest } from "../../features/terminal/multilinePastePrompt";
import { confirmMultilinePaste } from "../../features/terminal/terminalPaste";
import { click, flush, mount, type MountedView } from "./reactTestUtils";

const KEY = "terminal.confirmMultilinePaste";
let host: MountedView | undefined;

function terminal(id: string): AppTab {
  return { id, kind: "terminal", title: id, sessionId: "s", tabId: `kernel-${id}`, closable: true };
}

function seedTabs(ids: string[]): void {
  const workspace: Workspace = {
    id: "ws",
    kind: "session",
    title: "workspace",
    sessionId: "s",
    panes: [{ id: "p", tabs: ids.map(terminal), activeTabId: ids[0] ?? null }],
    activePaneId: "p",
    closable: true,
  };
  useUi.setState({ workspaces: [workspace], activeWorkspaceId: "ws" });
}

function memoryStore(overrides: Record<string, unknown> = {}) {
  const puts: Record<string, unknown>[] = [];
  const store: AccountPreferenceStore & { puts: Record<string, unknown>[] } = {
    puts,
    getView: async () => ({ defaults: {}, overrides: { ...overrides } }),
    putOverrides: async (set) => {
      puts.push(set);
    },
    deleteOverrides: async () => undefined,
  };
  return store;
}

function dialog(): HTMLElement | null {
  return document.querySelector('[role="alertdialog"]');
}

function button(text: string): HTMLButtonElement {
  const found = [...(dialog()?.querySelectorAll("button") ?? [])].find((node) => node.textContent?.trim() === text);
  if (!found) throw new Error(`button ${text} not found`);
  return found;
}

function checkbox(label: string): HTMLInputElement {
  const found = [...(dialog()?.querySelectorAll("label") ?? [])].find((node) => node.textContent?.includes(label));
  const input = found?.querySelector("input");
  if (!input) throw new Error(`checkbox ${label} not found`);
  return input;
}

function key(target: Element, keyName: string, repeat = false): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key: keyName, repeat, bubbles: true, cancelable: true });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

function keyUp(target: Element, keyName: string): void {
  act(() => {
    target.dispatchEvent(new KeyboardEvent("keyup", { key: keyName, bubbles: true, cancelable: true }));
  });
}

// paste starts a paste and waits until the dialog shows it, or until the paste settled without one.
async function paste(text: string, tabId?: string, bracketed = false): Promise<{ result: Promise<boolean>; prompted: boolean }> {
  let settled = false;
  let result: Promise<boolean> = Promise.resolve(false);
  act(() => {
    result = confirmMultilinePaste(text, tabId, bracketed).finally(() => {
      settled = true;
    });
  });
  await flush();
  return { result, prompted: !settled && dialog() !== null };
}

beforeEach(() => {
  document.body.replaceChildren();
  mocks.ask.mockReset();
  registerAccountPreferenceStore(null);
  setTerminalConfirmMultilinePaste("unbracketed");
  localStorage.clear();
  resetMultilinePastePromptForTest();
  seedTabs(["t1", "t2"]);
  host = mount(<MultilinePasteDialogHost />);
});

afterEach(() => {
  host?.unmount();
  host = undefined;
  resetMultilinePastePromptForTest();
  registerAccountPreferenceStore(null);
});

describe("multi-line paste prompt", () => {
  it("by default asks only when the terminal has not turned on bracketed paste", async () => {
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("unbracketed");
    const bracketed = await paste("a\nb", "t1", true);
    expect(bracketed.prompted).toBe(false);
    await expect(bracketed.result).resolves.toBe(true);

    const plain = await paste("a\nb", "t1", false);
    expect(plain.prompted).toBe(true);
    click(button("Cancel"));
    await expect(plain.result).resolves.toBe(false);
  });

  it("asks for every multi-line paste under always and never under never", async () => {
    setTerminalConfirmMultilinePaste("always");
    const always = await paste("a\nb", "t1", true);
    expect(always.prompted).toBe(true);
    click(button("Cancel"));
    await expect(always.result).resolves.toBe(false);

    setTerminalConfirmMultilinePaste("never");
    const never = await paste("a\nb", "t1", false);
    expect(never.prompted).toBe(false);
    await expect(never.result).resolves.toBe(true);
  });

  it.each([
    ["always", "always"],
    ["never", "never"],
    [true, "unbracketed"],
    [undefined, "unbracketed"],
  ] as const)("reads a stored value %s as %s", async (stored, mode) => {
    registerAccountPreferenceStore(memoryStore(stored === undefined ? {} : { [KEY]: stored }));
    await flush();
    expect(getTerminalPrefs().confirmMultilinePaste).toBe(mode);
    registerAccountPreferenceStore(null);
    localStorage.setItem("nexterm.terminalClose.v1", JSON.stringify(stored === undefined ? {} : { confirmMultilinePaste: stored }));
    registerAccountPreferenceStore(null);
    expect(getTerminalPrefs().confirmMultilinePaste).toBe(mode);
  });

  it("never prompts for a single line", async () => {
    const { result, prompted } = await paste("ls -la\n", "t1");
    expect(prompted).toBe(false);
    await expect(result).resolves.toBe(true);
    expect(mocks.ask).not.toHaveBeenCalled();
  });

  it("previews the first lines with the warning", async () => {
    const { result, prompted } = await paste(["l1", "l2", "l3", "l4", "l5", "l6", "l7"].join("\n"), "t1");
    expect(prompted).toBe(true);
    const text = dialog()?.textContent ?? "";
    expect(text).toContain("You are about to paste 7 lines of text into the terminal");
    expect(text).toContain("Multiline content may contain several commands, and some programs run them line by line immediately. Check the source and content.");
    const preview = dialog()?.querySelector('[aria-label="Pasted content preview"]')?.textContent ?? "";
    expect(preview).toContain("l5");
    expect(preview).not.toContain("l6");
    expect(preview).toContain("... (7 lines in total)");
    expect(mocks.ask).not.toHaveBeenCalled();
    click(button("Paste"));
    await expect(result).resolves.toBe(true);
    expect(dialog()).toBeNull();
  });

  it("puts the initial focus on cancel", async () => {
    const { result } = await paste("a\nb", "t1");
    expect(document.activeElement).toBe(button("Cancel"));
    click(button("Cancel"));
    await expect(result).resolves.toBe(false);
  });

  it("pastes nothing on an auto-repeated Enter on the focused button", async () => {
    const { result } = await paste("a\nb", "t1");
    keyUp(document.body, "Control");
    for (const target of [button("Cancel"), button("Paste")]) {
      target.focus();
      expect(key(target, "Enter", true).defaultPrevented).toBe(true);
    }
    expect(dialog()).not.toBeNull();
    click(button("Cancel"));
    await expect(result).resolves.toBe(false);
  });

  it("ignores an Enter on paste until a key has been released in the dialog", async () => {
    const { result } = await paste("a\nb", "t1");
    const pasteButton = button("Paste");
    pasteButton.focus();
    expect(key(pasteButton, "Enter").defaultPrevented).toBe(true);
    expect(dialog()).not.toBeNull();

    keyUp(pasteButton, "Enter");
    key(pasteButton, "Enter");
    await expect(result).resolves.toBe(true);
    expect(dialog()).toBeNull();
  });

  it("pastes on Enter and cancels on Escape", async () => {
    const first = await paste("a\nb", "t1");
    keyUp(document.body, "Control");
    key(checkbox("Do not ask again for this terminal"), "Enter");
    await expect(first.result).resolves.toBe(true);

    const second = await paste("a\nb", "t1");
    expect(second.prompted).toBe(true);
    key(document.activeElement ?? document.body, "Escape");
    await expect(second.result).resolves.toBe(false);
    expect(dialog()).toBeNull();
  });

  it("does not paste from the cancel button on Enter", async () => {
    const { result } = await paste("a\nb", "t1");
    const cancel = button("Cancel");
    cancel.focus();
    key(cancel, "Enter");
    click(cancel);
    await expect(result).resolves.toBe(false);
  });

  it("skips only the chosen tab, keeps the choice across a remount, and forgets it when the tab closes", async () => {
    const first = await paste("a\nb", "t1");
    act(() => {
      checkbox("Do not ask again for this terminal").click();
    });
    click(button("Paste"));
    await expect(first.result).resolves.toBe(true);

    const again = await paste("c\nd", "t1");
    expect(again.prompted).toBe(false);
    await expect(again.result).resolves.toBe(true);

    const other = await paste("c\nd", "t2");
    expect(other.prompted).toBe(true);
    click(button("Cancel"));
    await expect(other.result).resolves.toBe(false);

    host?.unmount();
    host = mount(<MultilinePasteDialogHost />);
    const afterRemount = await paste("e\nf", "t1");
    expect(afterRemount.prompted).toBe(false);
    await expect(afterRemount.result).resolves.toBe(true);

    seedTabs(["t2"]);
    seedTabs(["t1", "t2"]);
    const reopened = await paste("g\nh", "t1");
    expect(reopened.prompted).toBe(true);
    click(button("Cancel"));
    await expect(reopened.result).resolves.toBe(false);
  });

  it("ignores the options when the paste is cancelled", async () => {
    const first = await paste("a\nb", "t1");
    act(() => {
      checkbox("Do not ask again for this terminal").click();
      checkbox("Never ask again").click();
    });
    click(button("Cancel"));
    await expect(first.result).resolves.toBe(false);
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("unbracketed");
    expect((await paste("a\nb", "t1")).prompted).toBe(true);
  });

  it("offers the tab option only for a workspace tab", async () => {
    const { result } = await paste("a\nb");
    expect(dialog()?.textContent).not.toContain("Do not ask again for this terminal");
    expect(dialog()?.textContent).toContain("Never ask again");
    click(button("Cancel"));
    await expect(result).resolves.toBe(false);
  });

  it("turns the prompt off everywhere through the synced account preference", async () => {
    const store = memoryStore();
    registerAccountPreferenceStore(store);
    await flush();

    const first = await paste("a\nb", "t1");
    act(() => {
      checkbox("Never ask again").click();
    });
    click(button("Paste"));
    await expect(first.result).resolves.toBe(true);
    expect(store.puts).toContainEqual({ [KEY]: "never" });
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");

    const other = await paste("a\nb", "t2");
    expect(other.prompted).toBe(false);
    await expect(other.result).resolves.toBe(true);

    setTerminalConfirmMultilinePaste("always");
    expect(store.puts).toContainEqual({ [KEY]: "always" });
    const back = await paste("a\nb", "t2");
    expect(back.prompted).toBe(true);
    click(button("Cancel"));
    await expect(back.result).resolves.toBe(false);
  });

  it("keeps one account's choice away from another account in the same browser", async () => {
    const alice = memoryStore();
    registerAccountPreferenceStore(alice);
    await flush();
    const first = await paste("a\nb", "t1");
    act(() => {
      checkbox("Never ask again").click();
    });
    click(button("Paste"));
    await expect(first.result).resolves.toBe(true);
    expect(alice.puts).toContainEqual({ [KEY]: "never" });
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");
    expect(localStorage.getItem("nexterm.terminalClose.v1") ?? "").not.toContain("confirmMultilinePaste");

    const bob = memoryStore();
    registerAccountPreferenceStore(bob);
    await flush();
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("unbracketed");
    const bobPaste = await paste("a\nb", "t2");
    expect(bobPaste.prompted).toBe(true);
    click(button("Cancel"));
    await expect(bobPaste.result).resolves.toBe(false);
    expect(bob.puts).toEqual([]);
  });

  it("lets the server default decide over a value saved on this device without an account", async () => {
    setTerminalConfirmMultilinePaste("never");
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");
    const store: AccountPreferenceStore = {
      getView: async () => ({ defaults: { [KEY]: "always" }, overrides: {} }),
      putOverrides: async () => undefined,
      deleteOverrides: async () => undefined,
    };
    registerAccountPreferenceStore(store);
    await flush();
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("always");

    registerAccountPreferenceStore(null);
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");
  });

  it("keeps the choice on the device when the desktop has no sync account, including across a re-registration", async () => {
    const put = vi.fn().mockResolvedValue(undefined);
    const deviceOnly: AccountPreferenceStore = {
      getView: async () => ({ defaults: {}, overrides: {}, deviceOnly: true }),
      putOverrides: put,
      deleteOverrides: async () => undefined,
    };
    registerAccountPreferenceStore(deviceOnly);
    await flush();
    setTerminalConfirmMultilinePaste("never");
    await flush();
    expect(put).not.toHaveBeenCalled();
    expect(localStorage.getItem("nexterm.terminalClose.v1")).toContain('"confirmMultilinePaste":"never"');
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");

    // Waking re-registers the store; while its view loads, the device value still applies.
    let resolveView: (() => void) | undefined;
    registerAccountPreferenceStore({
      ...deviceOnly,
      getView: () => new Promise((resolve) => {
        resolveView = () => resolve({ defaults: {}, overrides: {}, deviceOnly: true });
      }),
    });
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");
    const quiet = await paste("a\nb", "t1");
    expect(quiet.prompted).toBe(false);
    await expect(quiet.result).resolves.toBe(true);

    // A choice made before the view loads lands on the device once it turns out to have no account.
    setTerminalConfirmMultilinePaste("always");
    resolveView?.();
    await flush();
    expect(put).not.toHaveBeenCalled();
    expect(localStorage.getItem("nexterm.terminalClose.v1")).toContain('"confirmMultilinePaste":"always"');
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("always");
  });

  it("holds a choice made while the account view loads until it can go to the account", async () => {
    const put = vi.fn().mockResolvedValue(undefined);
    let resolveView: (() => void) | undefined;
    registerAccountPreferenceStore({
      getView: () => new Promise((resolve) => {
        resolveView = () => resolve({ defaults: {}, overrides: {} });
      }),
      putOverrides: put,
      deleteOverrides: async () => undefined,
    });
    setTerminalConfirmMultilinePaste("never");
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");
    expect(put).not.toHaveBeenCalled();

    resolveView?.();
    await flush();
    expect(put).toHaveBeenCalledWith({ [KEY]: "never" });
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("never");
    expect(localStorage.getItem("nexterm.terminalClose.v1") ?? "").not.toContain("confirmMultilinePaste");
  });

  it("honours the preference synced from another device", async () => {
    registerAccountPreferenceStore(memoryStore({ [KEY]: "never" }));
    await vi.waitFor(() => expect(getTerminalPrefs().confirmMultilinePaste).toBe("never"));
    const { result, prompted } = await paste("a\nb", "t1");
    expect(prompted).toBe(false);
    await expect(result).resolves.toBe(true);
  });

  it("cancels an open prompt when its target tab closes, leaving other prompts open", async () => {
    const forT1 = await paste("a\nb", "t1");
    const forT2 = await paste("c\nd", "t2");
    act(() => {
      seedTabs(["t2"]);
    });
    await expect(forT1.result).resolves.toBe(false);
    expect(dialog()?.textContent).toContain("You are about to paste 2 lines of text into the terminal");
    keyUp(document.body, "Control");
    click(button("Paste"));
    await expect(forT2.result).resolves.toBe(true);
  });

  it("forgets every per-tab skip when the account changes", async () => {
    const first = await paste("a\nb", "t1");
    act(() => {
      checkbox("Do not ask again for this terminal").click();
    });
    click(button("Paste"));
    await expect(first.result).resolves.toBe(true);
    expect((await paste("a\nb", "t1")).prompted).toBe(false);

    act(() => {
      useUi.setState((state) => ({ accountEpoch: state.accountEpoch + 1 }));
    });
    const after = await paste("a\nb", "t1");
    expect(after.prompted).toBe(true);
    click(button("Cancel"));
    await expect(after.result).resolves.toBe(false);
  });

  it("cancels an open prompt when the account changes", async () => {
    const { result } = await paste("a\nb", "t1");
    act(() => {
      useUi.setState((state) => ({ accountEpoch: state.accountEpoch + 1 }));
    });
    await expect(result).resolves.toBe(false);
    expect(dialog()).toBeNull();
  });
});
