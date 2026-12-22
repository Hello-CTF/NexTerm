/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import {
  chooseSelectOption,
  click,
  clickButton,
  deferred,
  flush,
  mount,
  setInputValue,
  type MountedView,
} from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    settings: vi.fn(),
    index: vi.fn(),
    get: vi.fn(),
    create: vi.fn(),
    edit: vi.fn(),
    delete: vi.fn(),
    setSettings: vi.fn(),
    ask: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/memory", () => ({
  memoryApi: {
    settings: mocks.settings,
    index: mocks.index,
    get: mocks.get,
    create: mocks.create,
    edit: mocks.edit,
    delete: mocks.delete,
    setSettings: mocks.setSettings,
  },
}));
vi.mock("../../ipc/commands", () => ({
  toAppError: (e: unknown) =>
    e && typeof e === "object" && "code" in e
      ? (e as { code: string })
      : { code: "internal", message: String(e) },
  dbApi: {},
  sessionApi: {},
  terminalApi: {},
  vaultApi: {},
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { MemoryCard } from "../../features/settings/MemoryCard";
import { notifySyncedDataChanged } from "../../app/syncedRefresh";
import { useUi } from "../../app/store";
import type { MemoryTopicIndex } from "../../ipc/memory";

const SETTINGS_V3 = { injectionEnabled: false, toolsEnabled: false, version: 3 };

const ENTRY_FULL = {
  id: "m-1",
  topic: "operations",
  content: "restart at 02:00",
  version: 2,
  redacted: false,
  createdAt: 1,
  updatedAt: 2,
};

const INDEX_ONE: MemoryTopicIndex[] = [
  { topic: "operations", entries: [{ id: "m-1", version: 2, redacted: false, updatedAt: 2 }] },
];

const CONFLICT = {
  code: "bad_param",
  message: "version conflict: m-1 (expected 2, actual 5)",
  detail: { id: "m-1", expected: 2, actual: 5 },
};

function iconButton(container: ParentNode, label: string): HTMLButtonElement {
  const button = [...container.querySelectorAll("button")].find(
    (candidate) => candidate.getAttribute("aria-label") === label,
  );
  if (!button) throw new Error(`Icon button not found: ${label}`);
  return button;
}

function memorySelect(container: ParentNode): HTMLButtonElement {
  const select = container.querySelector<HTMLButtonElement>('button[aria-label="AI uses memory"][aria-haspopup="listbox"]');
  if (!select) throw new Error("memory choice not found");
  return select;
}

function inputByLabel(container: ParentNode, label: string): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
  if (!input) throw new Error(`Input not found: ${label}`);
  return input;
}

describe("MemoryCard", () => {
  let mounted: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    useUi.setState({ pushToast: mocks.toast });
    mocks.settings.mockResolvedValue(SETTINGS_V3);
    mocks.index.mockResolvedValue(INDEX_ONE);
  });
  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
  });

  it("shows loading first, then settings toggles and grouped entries", async () => {
    const slow = deferred<MemoryTopicIndex[]>();
    mocks.index.mockReturnValue(slow.promise);
    mounted = mount(createElement(MemoryCard));
    expect(mounted.container.textContent).toContain("Reading…");

    slow.resolve(INDEX_ONE);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("AI long-term memory");
    expect(text).toContain("operations");
    expect(text).toContain("m-1");
    expect(text).toContain("1 entry");
    expect(text).toContain("Memory is stored on this NexTerm instance");
    expect(mocks.settings).toHaveBeenCalledWith();
    expect(mocks.index).toHaveBeenCalledWith();
  });

  it("shows an empty hint when nothing is remembered yet", async () => {
    mocks.index.mockResolvedValue([]);
    mounted = mount(createElement(MemoryCard));
    await flush();
    expect(mounted.container.textContent).toContain("No memories yet");
  });

  it("surfaces a list failure with a working retry", async () => {
    mocks.index.mockRejectedValueOnce(new Error("disk failure")).mockResolvedValueOnce(INDEX_ONE);
    mounted = mount(createElement(MemoryCard));
    await flush();
    expect(mounted.container.textContent).toContain("disk failure");

    clickButton(mounted.container, "Retry");
    await flush();
    expect(mounted.container.textContent).toContain("m-1");
    expect(mocks.index).toHaveBeenCalledTimes(2);
  });

  it("shows each stored combination of the two switches as one choice", async () => {
    const cases = [
      [{ injectionEnabled: false, toolsEnabled: false }, "Close"],
      [{ injectionEnabled: true, toolsEnabled: false }, "Reference memory only"],
      [{ injectionEnabled: false, toolsEnabled: true }, "Allow memory tools only"],
      [{ injectionEnabled: true, toolsEnabled: true }, "Reference and allow management"],
    ] as const;
    for (const [stored, label] of cases) {
      mocks.settings.mockResolvedValue({ ...stored, version: 3 });
      mounted = mount(createElement(MemoryCard));
      await flush();
      expect(memorySelect(mounted.container).textContent).toContain(label);
      mounted.unmount();
      mounted = undefined;
    }
    expect(mocks.setSettings).not.toHaveBeenCalled();
  });

  it("writes both switches with the read version (CAS) for every choice", async () => {
    const choices = [
      ["Reference memory only", { injectionEnabled: true, toolsEnabled: false }],
      ["Allow memory tools only", { injectionEnabled: false, toolsEnabled: true }],
      ["Reference and allow management", { injectionEnabled: true, toolsEnabled: true }],
      ["Close", { injectionEnabled: false, toolsEnabled: false }],
    ] as const;
    let version = 3;
    mocks.setSettings.mockImplementation(async (_expected: number, patch: object) => ({ ...patch, version: ++version }));
    mounted = mount(createElement(MemoryCard));
    await flush();
    for (const [label, patch] of choices) {
      const expected = version;
      chooseSelectOption(mounted.container, "AI uses memory", label);
      await flush();
      expect(mocks.setSettings).toHaveBeenLastCalledWith(expected, patch);
      expect(memorySelect(mounted.container).textContent).toContain(label);
    }
    expect(mocks.setSettings).toHaveBeenCalledTimes(choices.length);
  });

  it("reloads and says so when the settings toggle hits a version conflict", async () => {
    mocks.setSettings.mockRejectedValue({
      code: "bad_param",
      message: "version conflict: memory-settings (expected 3, actual 7)",
      detail: { id: "memory-settings", expected: 3, actual: 7 },
    });
    mounted = mount(createElement(MemoryCard));
    await flush();

    chooseSelectOption(mounted.container, "AI uses memory", "Allow memory tools only");
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith(
      "error",
      expect.stringContaining("Memory settings were changed elsewhere"),
    );
    expect(mocks.settings).toHaveBeenCalledTimes(2);
  });

  it("creates an entry from the inline form with the reject policy by default", async () => {
    mocks.create.mockResolvedValue(ENTRY_FULL);
    mounted = mount(createElement(MemoryCard));
    await flush();

    clickButton(mounted.container, "New memory");
    const topic = inputByLabel(mounted.container, "Memory topic");
    const content = mounted.container.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Memory content"]',
    );
    if (!content) throw new Error("content textarea not found");
    setInputValue(topic, "operations");
    setInputValue(content, "restart at 03:00");
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.create).toHaveBeenCalledWith("operations", "restart at 03:00", "reject");
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Memory saved"));
    expect(mocks.index).toHaveBeenCalledTimes(2);
  });

  it("keeps the form and shows the plain-language rejection when a secret-like write is rejected", async () => {
    mocks.create.mockRejectedValue({
      code: "bad_param",
      message: "semantic memory contains a possible secret",
    });
    mounted = mount(createElement(MemoryCard));
    await flush();

    clickButton(mounted.container, "New memory");
    setInputValue(inputByLabel(mounted.container, "Memory topic"), "ops");
    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Memory content"]')!,
      "api_key=sk-live-123",
    );
    clickButton(mounted.container, "Save");
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("The input is not valid. Check it and try again.");
    expect(inputByLabel(mounted.container, "Memory topic").value).toBe("ops");
    expect(mocks.index).toHaveBeenCalledTimes(1);
    expect(mocks.toast).not.toHaveBeenCalledWith("success", expect.anything());
  });

  it("edits an entry: loads the body first, saves with the entry version", async () => {
    mocks.get.mockResolvedValue(ENTRY_FULL);
    mocks.edit.mockResolvedValue({ ...ENTRY_FULL, content: "restart at 03:00", version: 3 });
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Edit memory m-1"));
    await flush();
    expect(mocks.get).toHaveBeenCalledWith("m-1");
    expect(mounted.container.textContent).toContain("Edit memory");
    expect(inputByLabel(mounted.container, "Memory topic").value).toBe("operations");
    const content = mounted.container.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Memory content"]',
    )!;
    expect(content.value).toBe("restart at 02:00");

    setInputValue(content, "restart at 03:00");
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.edit).toHaveBeenCalledWith("m-1", 2, {
      topic: "operations",
      content: "restart at 03:00",
      secrets: "reject",
    });
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Memory updated"));
  });

  it("reports an edit version conflict and reloads instead of overwriting", async () => {
    mocks.get.mockResolvedValue(ENTRY_FULL);
    mocks.edit.mockRejectedValue(CONFLICT);
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Edit memory m-1"));
    await flush();
    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Memory content"]')!,
      "stale edit",
    );
    clickButton(mounted.container, "Save");
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("This memory was changed elsewhere");
    expect(text).toContain("2 → 5");
    expect(mocks.index).toHaveBeenCalledTimes(2);
    expect(mocks.edit).toHaveBeenCalledTimes(1);
    expect(mocks.toast).not.toHaveBeenCalledWith("success", expect.anything());
  });

  it("asks before deleting and does nothing when the confirmation is declined", async () => {
    mocks.ask.mockResolvedValue(false);
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Delete memory m-1"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(String(mocks.ask.mock.calls[0]?.[0] ?? "")).toContain("operations");
    expect(mocks.delete).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("m-1");
  });

  it("deletes only after confirmation, then reloads the list", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.delete.mockResolvedValue(undefined);
    mocks.index.mockResolvedValueOnce(INDEX_ONE).mockResolvedValueOnce([]);
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Delete memory m-1"));
    await flush();
    expect(mocks.delete).toHaveBeenCalledWith("m-1", 2);
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Memory deleted"));
    expect(mocks.index).toHaveBeenCalledTimes(2);
    expect(mounted.container.textContent).toContain("No memories yet");
  });

  it("keeps the entry and reports when the delete itself fails", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.delete.mockRejectedValue(new Error("read-only database"));
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Delete memory m-1"));
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Delete failed"));
    expect(mocks.index).toHaveBeenCalledTimes(1);
    expect(mounted.container.textContent).toContain("m-1");
  });

  it("expands an entry to load its body on demand, with a retry on failure", async () => {
    mocks.get.mockRejectedValueOnce(new Error("network glitch")).mockResolvedValueOnce(ENTRY_FULL);
    mounted = mount(createElement(MemoryCard));
    await flush();

    const expander = mounted.container.querySelector<HTMLButtonElement>('button[aria-expanded][title="Expand body"]');
    if (!expander) throw new Error("expander not found");
    click(expander);
    await flush();
    expect(mocks.get).toHaveBeenCalledWith("m-1");
    expect(mounted.container.textContent).toContain("Failed to read body");

    clickButton(mounted.container, "Retry");
    await flush();
    expect(mounted.container.textContent).toContain("restart at 02:00");
    expect(mocks.get).toHaveBeenCalledTimes(2);
  });

  it("keeps the edit form unsubmittable while the body loads; a late response never clobbers a newer draft", async () => {
    const slow = deferred<typeof ENTRY_FULL>();
    mocks.get.mockReturnValue(slow.promise);
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Edit memory m-1"));
    await flush();
    expect(mounted.container.textContent).toContain("Reading memory body…");
    expect(mounted.container.querySelector('textarea[aria-label="Memory content"]')).toBeNull();
    expect(mocks.create).not.toHaveBeenCalled();
    expect(mocks.edit).not.toHaveBeenCalled();

    clickButton(mounted.container, "Cancel");
    await flush();
    clickButton(mounted.container, "New memory");
    setInputValue(inputByLabel(mounted.container, "Memory topic"), "draft-topic");
    slow.resolve(ENTRY_FULL);
    await flush();
    expect(mounted.container.textContent).toContain("New memory");
    expect(inputByLabel(mounted.container, "Memory topic").value).toBe("draft-topic");
    expect(mocks.create).not.toHaveBeenCalled();
    expect(mocks.edit).not.toHaveBeenCalled();
  });

  it("closes the form and reports when the edit body fails to load", async () => {
    mocks.get.mockRejectedValue(new Error("network glitch"));
    mounted = mount(createElement(MemoryCard));
    await flush();

    click(iconButton(mounted.container, "Edit memory m-1"));
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith(
      "error",
      expect.stringContaining("Failed to read memory text"),
    );
    expect(mounted.container.querySelector('textarea[aria-label="Memory content"]')).toBeNull();
    expect(mounted.container.textContent).toContain("New memory");
  });

  it("shows the refresh failure instead of the empty state when a reload fails after an empty list", async () => {
    mocks.index.mockResolvedValueOnce([]).mockRejectedValueOnce(new Error("disk failure"));
    mounted = mount(createElement(MemoryCard));
    await flush();
    expect(mounted.container.textContent).toContain("No memories yet");

    clickButton(mounted.container, "Refresh");
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("disk failure");
    expect(text).not.toContain("No memories yet");

    clickButton(mounted.container, "Retry");
    await flush();
    expect(mounted.container.textContent).toContain("m-1");
    expect(mocks.index).toHaveBeenCalledTimes(3);
  });

  it("shows the refresh failure instead of stale entries when a reload fails", async () => {
    mocks.index.mockResolvedValueOnce(INDEX_ONE).mockRejectedValueOnce(new Error("disk failure"));
    mounted = mount(createElement(MemoryCard));
    await flush();
    expect(mounted.container.textContent).toContain("m-1");

    clickButton(mounted.container, "Refresh");
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("disk failure");
    expect(text).not.toContain("m-1");
  });

  it("drops a stale list result that lands after a newer reload", async () => {
    const stale = deferred<MemoryTopicIndex[]>();
    mocks.index.mockReturnValueOnce(stale.promise).mockResolvedValue(INDEX_ONE);
    mounted = mount(createElement(MemoryCard));

    clickButton(mounted.container, "Refresh");
    await flush();
    expect(mounted.container.textContent).toContain("m-1");

    stale.resolve([]);
    await flush();
    expect(mounted.container.textContent).toContain("m-1");
  });

  it("keeps unsaved text when a sync round reloads the list or the reload fails", async () => {
    mounted = mount(createElement(MemoryCard));
    await flush();
    mocks.get.mockResolvedValue(ENTRY_FULL);
    click(iconButton(mounted.container, "Edit memory m-1"));
    await flush();
    setInputValue(inputByLabel(mounted.container, "Memory topic"), "my draft");
    for (const next of [() => Promise.resolve([]), () => Promise.reject(new Error("offline"))]) {
      mocks.index.mockImplementationOnce(next);
      const calls = mocks.index.mock.calls.length;
      act(() => notifySyncedDataChanged());
      await flush();
      expect(mocks.index).toHaveBeenCalledTimes(calls + 1);
      expect(inputByLabel(mounted.container, "Memory topic").value).toBe("my draft");
    }
  });

  it("describes account isolation and shared desktop/Open storage without overclaiming", async () => {
    mounted = mount(createElement(MemoryCard));
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Browser account mode isolates it per account");
    expect(text).toContain("the desktop app and open deployments share one copy");
    expect(text).not.toContain("global memory when upgrading");
    expect(text).not.toContain("other owners cannot read or modify");
    expect(text).not.toContain("runs that enabled");
    expect(text).toContain("AI does not read or manage memory");
  });
});
