/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, flush, mount, setInputValue, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  snippetList: vi.fn(),
  snippetCreate: vi.fn(),
  snippetUpdate: vi.fn(),
  snippetDelete: vi.fn(),
  write: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});
vi.mock("../../ipc/commands", () => ({
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: { write: mocks.write },
  assetApi: {
    snippetList: mocks.snippetList,
    snippetCreate: mocks.snippetCreate,
    snippetUpdate: mocks.snippetUpdate,
    snippetDelete: mocks.snippetDelete,
  },
}));

import { SnippetsPanel } from "../../features/explorer/SnippetsPanel";
import { useUi } from "../../app/store";

const MULTI = {
  id: "m1", name: "deploy app", body: "git pull\nsystemctl restart app", groupId: null, sort: 1,
  createdAt: 1, updatedAt: 1, description: "pull and restart",
  steps: [
    { id: "st-1", name: "pull", description: "fetch code", command: "git pull" },
    { id: "st-2", name: "restart", command: "systemctl restart app", confirm: true, interactive: true },
  ],
};
const SINGLE = {
  id: "s1", name: "disk usage", body: "df -h", groupId: null, sort: 2,
  createdAt: 1, updatedAt: 1, description: "", steps: [],
};

let mounted: MountedView | undefined;

function ui(): HTMLElement {
  return mounted!.container;
}

function byLabel<T extends HTMLElement>(label: string): T {
  const el = document.body.querySelector<T>(`[aria-label="${CSS.escape(label)}"]`);
  if (!el) throw new Error(`not found: ${label}`);
  return el;
}

function seedTerminal() {
  useUi.setState({
    workspaces: [{
      id: "ws-1", kind: "session", title: "W",
      panes: [{ id: "pane-1", tabs: [{ id: "tab-1", kind: "terminal", title: "T", tabId: "term-1", closable: true }], activeTabId: "tab-1" }],
      activePaneId: "pane-1", closable: true,
    }],
    activeWorkspaceId: "ws-1",
  });
}

async function openPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(SnippetsPanel, { onClose: vi.fn() })));
  await waitForRendered(() => expect(ui().textContent).toContain("disk usage"));
}

beforeEach(() => {
  vi.resetAllMocks();
  document.body.replaceChildren();
  mocks.snippetList.mockResolvedValue([structuredClone(MULTI), structuredClone(SINGLE)]);
  mocks.snippetCreate.mockResolvedValue({ id: "new" });
  mocks.snippetUpdate.mockResolvedValue(undefined);
  mocks.ask.mockResolvedValue(true);
  mocks.write.mockResolvedValue(undefined);
  useUi.setState({ workspaces: [], activeWorkspaceId: null, toasts: [], pushToast: mocks.toast });
  seedTerminal();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  document.body.replaceChildren();
});

describe("multi-step snippets in the snippets panel", () => {
  it("marks a multi-step snippet with its step count and description, and drops the standalone flow entry", async () => {
    await openPanel();
    const rows = [...ui().querySelectorAll("[data-snippet-row]")];
    expect(rows[0].textContent).toContain("2 steps");
    expect(rows[0].textContent).toContain("pull and restart");
    expect(rows[1].textContent).not.toContain("​");
    expect(ui().textContent).not.toContain("execution flow");
    expect(byLabel("Run snippet \"disk usage\" on multiple hosts")).toBeTruthy();
    expect(byLabel("Run snippet \"deploy app\" on multiple hosts")).toBeTruthy();
  });

  it("disables insert for a multi-step snippet and executes its steps in order", async () => {
    await openPanel();
    const insert = byLabel<HTMLButtonElement>("Insert snippet \"deploy app\"");
    expect(insert.disabled).toBe(true);
    expect(insert.title).toContain("Multi-step snippets can only be run");
    expect(byLabel<HTMLButtonElement>("Insert snippet \"disk usage\"").disabled).toBe(false);

    click(byLabel("Run snippet \"deploy app\""));
    await waitForRendered(() => expect(mocks.write).toHaveBeenCalledTimes(2));
    const sent = mocks.write.mock.calls.map(([, data]) => new TextDecoder().decode(data as Uint8Array));
    expect(sent).toEqual(["git pull\r", "systemctl restart app\r"]);
    // The second step is marked for confirmation.
    expect(mocks.ask).toHaveBeenCalledTimes(1);
  });

  it("sends the original steps and description back when an existing multi-step snippet is renamed", async () => {
    await openPanel();
    click(byLabel("Edit snippet \"deploy app\""));
    await flush();
    setInputValue(document.body.querySelector<HTMLInputElement>("#snippet-name")!, "deploy app v2");
    clickButton(document.body, "Save");
    await flush();
    expect(mocks.snippetUpdate).toHaveBeenCalled();
    const [id, name, body, patch] = mocks.snippetUpdate.mock.calls[0];
    expect(id).toBe("m1");
    expect(name).toBe("deploy app v2");
    expect(body).toBe("git pull\nsystemctl restart app");
    expect(patch.description).toBe("pull and restart");
    expect(patch.steps).toEqual(MULTI.steps);
  });

  it("saves a new multi-step snippet with description and per-step flags", async () => {
    await openPanel();
    clickButton(ui(), "New snippet");
    await flush();
    setInputValue(document.body.querySelector<HTMLInputElement>("#snippet-name")!, "release");
    setInputValue(document.body.querySelector<HTMLTextAreaElement>("#snippet-body")!, "make build");
    clickButton(document.body, "Switch to multi-step");
    await flush();
    setInputValue(document.body.querySelector<HTMLInputElement>("#snippet-description")!, "ship it");
    // The existing single command becomes step 1.
    expect(byLabel<HTMLTextAreaElement>("Step 1 command").value).toBe("make build");
    clickButton(document.body, "Add step");
    await flush();
    setInputValue(byLabel<HTMLInputElement>("Step 2 name"), "deploy");
    setInputValue(byLabel<HTMLTextAreaElement>("Step 2 command"), "make deploy");
    click(byLabel("Confirm before running step 2"));
    click(byLabel("Enable script interaction directives for step 2"));
    clickButton(document.body, "Save");
    await flush();
    expect(mocks.snippetCreate).toHaveBeenCalled();
    const [name, body, , , content] = mocks.snippetCreate.mock.calls[0];
    expect(name).toBe("release");
    expect(body).toBe("make build\nmake deploy");
    expect(content.description).toBe("ship it");
    expect(content.steps).toHaveLength(2);
    expect(content.steps[0]).toMatchObject({ command: "make build" });
    expect(content.steps[0].confirm).toBeFalsy();
    expect(content.steps[1]).toMatchObject({ name: "deploy", command: "make deploy", confirm: true, interactive: true });
    expect(content.steps[0].id).toBeTruthy();
    expect(content.steps[1].id).not.toBe(content.steps[0].id);
  });

  it("hides the description input in single-step mode and shows it for multi-step", async () => {
    await openPanel();
    clickButton(ui(), "New snippet");
    await flush();
    expect(document.body.querySelector("#snippet-description")).toBeNull();
    clickButton(document.body, "Switch to multi-step");
    await flush();
    expect(document.body.querySelector("#snippet-description")).not.toBeNull();
  });

  it("shows an existing single-step description read-only and sends it back unchanged", async () => {
    mocks.snippetList.mockResolvedValue([{ ...structuredClone(SINGLE), description: "free disk" }]);
    await openPanel();
    click(byLabel("Edit snippet \"disk usage\""));
    await flush();
    expect(document.body.querySelector("#snippet-description")).toBeNull();
    expect(document.body.querySelector('[data-testid="snippet-description-readonly"]')?.textContent).toBe("free disk");
    setInputValue(document.body.querySelector<HTMLInputElement>("#snippet-name")!, "disk");
    clickButton(document.body, "Save");
    await flush();
    expect(mocks.snippetUpdate.mock.calls[0][3]?.description).toBe("free disk");
  });

  it("rejects a multi-step snippet with an empty step command", async () => {
    await openPanel();
    click(byLabel("Edit snippet \"deploy app\""));
    await flush();
    setInputValue(byLabel<HTMLTextAreaElement>("Step 2 command"), "  ");
    const save = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Save")!;
    expect(save.disabled).toBe(true);
    expect(mocks.snippetUpdate).not.toHaveBeenCalled();
  });

  it("saves a single-command snippet without steps", async () => {
    await openPanel();
    click(byLabel("Edit snippet \"disk usage\""));
    await flush();
    setInputValue(document.body.querySelector<HTMLInputElement>("#snippet-name")!, "disk");
    clickButton(document.body, "Save");
    await flush();
    expect(mocks.snippetUpdate).toHaveBeenCalled();
    const patch = mocks.snippetUpdate.mock.calls[0][3] ?? {};
    expect(patch.steps ?? []).toEqual([]);
  });

  it("saves a step's wait condition and timeout, leaving steps without one unchanged", async () => {
    await openPanel();
    click(byLabel("Edit snippet \"deploy app\""));
    await flush();
    expect(byLabel<HTMLInputElement>("Step 2 wait timeout (seconds)").disabled).toBe(true);
    setInputValue(byLabel<HTMLInputElement>("Step 2 wait for output"), "[$#] $");
    click(byLabel("Step 2 wait condition is a regular expression"));
    setInputValue(byLabel<HTMLInputElement>("Step 2 wait timeout (seconds)"), "30");
    // The regex engine loads before a regex wait can be saved.
    await waitForRendered(() =>
      expect([...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Save")?.disabled).toBe(false),
    );
    clickButton(document.body, "Save");
    await flush();
    const patch = mocks.snippetUpdate.mock.calls[0][3];
    expect(patch.steps[0]).toEqual(MULTI.steps[0]);
    expect(patch.steps[1]).toEqual({ ...MULTI.steps[1], waitFor: "[$#] $", waitForRegex: true, timeoutMs: 30000 });
  });

  it("shows a stored wait condition and drops it with its options when the pattern is cleared", async () => {
    mocks.snippetList.mockResolvedValue([{
      ...structuredClone(MULTI),
      steps: [MULTI.steps[0], { ...MULTI.steps[1], waitFor: "Password:", timeoutMs: 5000 }],
    }, structuredClone(SINGLE)]);
    await openPanel();
    click(byLabel("Edit snippet \"deploy app\""));
    await flush();
    expect(byLabel<HTMLInputElement>("Step 2 wait for output").value).toBe("Password:");
    expect(byLabel<HTMLInputElement>("Step 2 wait timeout (seconds)").value).toBe("5");
    expect(byLabel<HTMLInputElement>("Step 2 wait condition is a regular expression").checked).toBe(false);
    setInputValue(byLabel<HTMLInputElement>("Step 2 wait for output"), "");
    clickButton(document.body, "Save");
    await flush();
    const step = mocks.snippetUpdate.mock.calls[0][3].steps[1];
    expect(step).toEqual(MULTI.steps[1]);
    expect(step).not.toHaveProperty("timeoutMs");
  });

  it("blocks saving an invalid wait regex or timeout and says why", async () => {
    await openPanel();
    click(byLabel("Edit snippet \"deploy app\""));
    await flush();
    const save = () => [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Save")!;
    setInputValue(byLabel<HTMLInputElement>("Step 1 wait for output"), "(");
    await flush();
    expect(save().disabled).toBe(false);
    click(byLabel("Step 1 wait condition is a regular expression"));
    await waitForRendered(() => expect(document.body.querySelector('[role="alert"]')?.textContent).toContain("Step 1 has an invalid regular expression"));
    expect(save().disabled).toBe(true);
    // A lookahead is valid JavaScript but not RE2, which the store and the matcher use.
    setInputValue(byLabel<HTMLInputElement>("Step 1 wait for output"), "(?=a)");
    await flush();
    expect(document.body.querySelector('[role="alert"]')?.textContent).toContain("Step 1 has an invalid regular expression");
    setInputValue(byLabel<HTMLInputElement>("Step 1 wait for output"), "(?i)^ok$");
    await flush();
    expect(document.body.querySelector('[role="alert"]')).toBeNull();
    expect(save().disabled).toBe(false);
    click(byLabel("Step 1 wait condition is a regular expression"));
    // The limit counts UTF-8 bytes, as the store does.
    setInputValue(byLabel<HTMLInputElement>("Step 1 wait for output"), "密".repeat(342));
    await flush();
    expect(document.body.querySelector('[role="alert"]')?.textContent).toContain("1024 bytes");
    setInputValue(byLabel<HTMLInputElement>("Step 1 wait for output"), "密".repeat(341));
    await flush();
    expect(document.body.querySelector('[role="alert"]')).toBeNull();
    setInputValue(byLabel<HTMLInputElement>("Step 1 wait timeout (seconds)"), "0");
    await flush();
    expect(save().disabled).toBe(true);
    expect(document.body.querySelector('[role="alert"]')?.textContent).toContain("Step 1 timeout");
    expect(mocks.snippetUpdate).not.toHaveBeenCalled();
  });

  it("moves and deletes steps in the editor", async () => {
    await openPanel();
    click(byLabel("Edit snippet \"deploy app\""));
    await flush();
    click(byLabel("Move step 2 up"));
    await flush();
    expect(byLabel<HTMLTextAreaElement>("Step 1 command").value).toBe("systemctl restart app");
    click(byLabel("Delete step 1"));
    await flush();
    expect(byLabel<HTMLTextAreaElement>("Step 1 command").value).toBe("git pull");
    expect(document.body.querySelector('[aria-label="Step 2 command"]')).toBeNull();
  });
});
