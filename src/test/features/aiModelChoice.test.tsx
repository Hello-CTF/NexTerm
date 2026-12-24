/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  overview: vi.fn(),
  presets: vi.fn(),
  activate: vi.fn(),
  remove: vi.fn(),
  duplicate: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  modelApi: { overview: mocks.overview, presets: mocks.presets, activate: mocks.activate, remove: mocks.remove, duplicate: mocks.duplicate },
  aiApi: {},
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { ChooseModel, ReceivedModel } from "../../features/ai/ChooseModel";
import { ModelSelector } from "../../features/ai/ModelSelector";
import { ModelManager } from "../../features/ai/ModelPanel";
import { chatModelChoice, setChatModelChoice } from "../../features/ai/chatModelChoice";
import { useUi } from "../../app/store";
import type { ModelProfile } from "../../ipc/commands";

const profile = (id: string, name: string) => ({ id, name, baseUrl: `https://${id}.example/v1`, apiKey: "********", model: `${id}-model` });

let views: MountedView[] = [];

function chip(view: MountedView): HTMLButtonElement {
  return view.container.querySelector<HTMLButtonElement>("button.nx-chip")!;
}

function menuItem(view: MountedView, name: string): HTMLButtonElement {
  return [...view.container.querySelectorAll<HTMLButtonElement>("button.nx-menu-item")].find((b) =>
    b.querySelector("[data-model-option-name]")?.textContent === name,
  )!;
}

beforeEach(() => {
  mocks.overview.mockResolvedValue({ profiles: [profile("a", "Work"), profile("b", "Fast")], activeId: "a" });
  mocks.presets.mockResolvedValue([]);
  mocks.ask.mockResolvedValue(true);
  useUi.setState({ pushToast: mocks.toast });
  setChatModelChoice("tab-1", null);
  setChatModelChoice("tab-2", null);
});

afterEach(() => {
  views.forEach((view) => view.unmount());
  views = [];
  vi.clearAllMocks();
});

describe("choosing a model in the AI panel", () => {
  it("makes the first choice on this device the default, and shows where the model is", async () => {
    mocks.overview.mockResolvedValue({ profiles: [profile("a", "Work"), profile("b", "Fast")], activeId: null });
    mocks.activate.mockResolvedValue(undefined);
    setChatModelChoice("tab-1", "a");
    const view = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-2" }));
    views.push(view);
    await flush();
    expect(chip(view).textContent).toContain("Choose a model");
    click(chip(view));
    await flush();
    expect(menuItem(view, "Fast").textContent).toContain("https://b.example/v1");
    click(menuItem(view, "Fast"));
    await flush();
    expect(mocks.activate).toHaveBeenCalledExactlyOnceWith("b");
    expect(chatModelChoice("tab-2")).toBeUndefined();
  });

  it("offers every model that waits for a choice, with its address", async () => {
    mocks.activate.mockResolvedValue(undefined);
    const revision = useUi.getState().modelProfilesRevision;
    const view = mount(createElement(ChooseModel, { profiles: [profile("a", "Work"), profile("b", "Fast")] as unknown as ModelProfile[] }));
    views.push(view);
    expect(view.container.textContent).toContain("A model has to be chosen on this device");
    expect(view.container.textContent).toContain("https://a.example/v1");
    click([...view.container.querySelectorAll("button")].find((item) => item.textContent?.includes("Fast"))!);
    await flush();
    expect(mocks.activate).toHaveBeenCalledExactlyOnceWith("b");
    expect(useUi.getState().modelProfilesRevision).toBe(revision + 1);
  });

  it("allows a model from the encrypted account when it is chosen for a tab, and keeps the default", async () => {
    mocks.overview.mockResolvedValue({ profiles: [profile("a", "Work"), { ...profile("b", "Fast"), received: true }], activeId: "a" });
    mocks.activate.mockResolvedValue(undefined);
    const view = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-1" }));
    views.push(view);
    await flush();
    click(chip(view));
    await flush();
    expect(menuItem(view, "Fast").textContent).toContain("Choosing it allows it on this device.");
    expect(menuItem(view, "Fast").textContent).toContain("https://b.example/v1");
    click(menuItem(view, "Fast"));
    await flush();
    expect(mocks.activate.mock.calls).toEqual([["b"], ["a"]]);
    expect(chatModelChoice("tab-1")).toBe("b");
  });

  it("does not use a model from the encrypted account when allowing it failed", async () => {
    mocks.overview.mockResolvedValue({ profiles: [profile("a", "Work"), { ...profile("b", "Fast"), received: true }], activeId: "a" });
    mocks.activate.mockRejectedValueOnce(new Error("disk full"));
    const view = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-1" }));
    views.push(view);
    await flush();
    click(chip(view));
    await flush();
    click(menuItem(view, "Fast"));
    await flush();
    expect(chatModelChoice("tab-1")).toBeUndefined();
    expect(mocks.toast.mock.calls[0]).toEqual(["error", expect.stringContaining("disk full")]);
  });

  it("offers to allow a received model where it was picked for one purpose", async () => {
    mocks.activate.mockResolvedValue(undefined);
    const picked = { ...profile("b", "Fast"), received: true } as unknown as ModelProfile;
    const view = mount(createElement(ReceivedModel, { profile: picked, activeId: "a" }));
    views.push(view);
    expect(view.container.textContent).toContain("https://b.example/v1");
    click(view.container.querySelector("button")!);
    await flush();
    expect(mocks.activate.mock.calls).toEqual([["b"], ["a"]]);
    const own = mount(createElement(ReceivedModel, { profile: { ...picked, received: false }, activeId: "a" }));
    views.push(own);
    expect(own.container.textContent).toBe("");
  });

  it("changes only that chat tab and leaves the default alone", async () => {
    const first = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-1" }));
    const second = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-2" }));
    views.push(first, second);
    await flush();
    expect(chip(first).textContent).toContain("Work");

    click(chip(first));
    await flush();
    // Each option shows its name and, on its own line, its model id; the default profile carries the default mark.
    expect(menuItem(first, "Work").querySelector("[data-model-option-model]")?.textContent).toBe("a-model");
    expect(menuItem(first, "Work").textContent).toContain("Default");
    expect(menuItem(first, "Fast").querySelector("[data-model-option-model]")?.textContent).toBe("b-model");
    expect(menuItem(first, "Fast").textContent).not.toContain("Default");
    expect(chip(first).title).toContain("Work · a-model");
    click(menuItem(first, "Fast"));
    await flush();

    expect(mocks.activate).not.toHaveBeenCalled();
    expect(chatModelChoice("tab-1")).toBe("b");
    expect(chip(first).textContent).toContain("Fast");
    expect(chip(second).textContent).toContain("Work");

    click(chip(first));
    await flush();
    click(menuItem(first, "Work"));
    await flush();
    expect(chatModelChoice("tab-1")).toBeUndefined();
  });

  it("follows the default again once the chosen profile is deleted", async () => {
    setChatModelChoice("tab-1", "b");
    mocks.overview.mockResolvedValue({ profiles: [profile("a", "Work")], activeId: "a" });
    const view = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-1" }));
    views.push(view);
    await flush();
    expect(chatModelChoice("tab-1")).toBeUndefined();
    expect(chip(view).textContent).toContain("Work");
  });
});

describe("model names in the AI panel", () => {
  it("shows every profile's own name with its model id and names the chosen profile on the chip", async () => {
    const longModel = "deepseek-reasoner-v3.2-exp-2026-11-preview-long-context";
    mocks.overview.mockResolvedValue({
      profiles: [{ ...profile("a", "公司 DeepSeek 主力"), model: longModel }, profile("b", "Fast")],
      activeId: "a",
    });
    const view = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-1" }));
    views.push(view);
    await flush();
    expect(view.container.querySelector("[data-model-trigger-name]")?.textContent).toBe("公司 DeepSeek 主力");

    click(chip(view));
    await flush();
    const options = [...view.container.querySelectorAll<HTMLElement>("[data-model-option]")];
    expect(
      options.map((o) => [
        o.querySelector("[data-model-option-name]")?.textContent,
        o.querySelector("[data-model-option-model]")?.textContent,
      ]),
    ).toEqual([
      ["公司 DeepSeek 主力", longModel],
      ["Fast", "b-model"],
    ]);
    expect(options[0].title).toBe(`公司 DeepSeek 主力 · ${longModel}`);
  });

  it("closes the menu as soon as a finger lands outside it", async () => {
    const view = mount(createElement(ModelSelector, { onManage: () => undefined, tabKey: "tab-1" }));
    views.push(view);
    await flush();
    click(chip(view));
    await flush();
    expect(chip(view).getAttribute("aria-expanded")).toBe("true");

    // A touch that starts a scroll emits pointerdown but no mousedown.
    act(() => {
      document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    });
    expect(chip(view).getAttribute("aria-expanded")).toBe("false");
  });

  it("lists the model id under each profile name in the model settings", async () => {
    const view = mount(createElement(ModelManager, {}));
    views.push(view);
    await flush();
    const rows = [...view.container.querySelectorAll<HTMLElement>("[data-profile-option]")];
    expect(
      rows.map((r) => [
        r.querySelector("[data-profile-option-name]")?.textContent,
        r.querySelector("[data-profile-option-model]")?.textContent,
      ]),
    ).toEqual([
      ["Work", "a-model"],
      ["Fast", "b-model"],
    ]);
  });
});

function profileRow(view: MountedView, id: string): HTMLElement {
  return view.container.querySelector<HTMLElement>(`[data-profile-option="${id}"]`)!;
}

function button(view: MountedView, text: string): HTMLButtonElement {
  return [...view.container.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text)!;
}

describe("model settings respond before the backend answers", () => {
  it("marks the new default at once and puts the old mark back when the switch fails", async () => {
    const view = mount(createElement(ModelManager, {}));
    views.push(view);
    await flush();
    click(profileRow(view, "b"));
    await flush();

    const pending = deferred<void>();
    mocks.activate.mockReturnValue(pending.promise);
    click(button(view, "Set as default"));
    await flush();
    expect(profileRow(view, "b").textContent).toContain("Default");
    expect(profileRow(view, "a").textContent).not.toContain("Default");
    expect(view.container.querySelector("[data-profile-status]")?.textContent).toBe("Default");

    pending.reject(new Error("offline"));
    await flush();
    expect(profileRow(view, "a").textContent).toContain("Default");
    expect(profileRow(view, "b").textContent).not.toContain("Default");
    expect(mocks.toast).toHaveBeenCalledWith("error", "Failed to switch model: offline");
  });

  it("drops a deleted profile from the list at once and restores it when the delete fails", async () => {
    const view = mount(createElement(ModelManager, {}));
    views.push(view);
    await flush();
    click(profileRow(view, "b"));
    await flush();

    const pending = deferred<void>();
    mocks.remove.mockReturnValue(pending.promise);
    click(button(view, "Delete profile"));
    await flush();
    expect(mocks.remove).toHaveBeenCalledWith("b");
    expect(profileRow(view, "b")).toBeNull();
    expect((view.container.querySelector("#" + CSS.escape(view.container.querySelector("label")!.htmlFor)) as HTMLInputElement).value).toBe("Work");

    pending.reject(new Error("offline"));
    await flush();
    expect(profileRow(view, "b")).not.toBeNull();
    expect(profileRow(view, "b").className).toContain("bg-blue-500/15");
    expect(mocks.toast).toHaveBeenCalledWith("error", "Failed to delete: offline");
  });
});

describe("copying a model profile", () => {
  it("copies the saved profile on the backend and opens the copy", async () => {
    mocks.duplicate.mockResolvedValue({ ...profile("c", "Work copy") });
    const view = mount(createElement(ModelManager, {}));
    views.push(view);
    await flush();
    const copy = [...view.container.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Copy profile")!;
    expect(copy.disabled).toBe(false);
    click(copy);
    await flush();
    expect(mocks.duplicate).toHaveBeenCalledWith("a", "Work copy");
    expect(view.container.textContent).toContain("Work copy");
    expect(mocks.toast).toHaveBeenCalledWith("info", 'Copied as "Work copy"');
  });
});
