/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, flushMacrotask, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  call: vi.fn(),
  assetList: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/commands", async () => {
  const { createFakeApi } = await import("../helpers/createFakeApi");
  return createFakeApi({
    call: mocks.call,
    assetApi: { list: mocks.assetList },
    dbApi: {},
    vaultApi: {},
    sessionApi: { connect: vi.fn(), reconnect: vi.fn(), disconnect: vi.fn(), list: vi.fn().mockResolvedValue([]) },
  });
});

import { ProductionSettingsPanel } from "../../features/production/ProductionSettingsPanel";
import {
  classifyAssetProduction,
  isProductionEnvironment,
  resetProductionClassificationCache,
  useAssetProductionClassification,
  type AssetProductionClassification,
} from "../../features/production/productionSettings";
import { assetEnvironment } from "../../features/production/assetEnvironment";
import { notifyAssetDataChanged } from "../../ipc/assetEvents";
import { useUi } from "../../app/store";

const DEFAULT_DTO = {
  productionEnvironments: [] as string[],
  cronConnectOptIn: false,
  cronConnectProductionOptIn: false,
  broadcastConnectOptIn: false,
  broadcastConnectProductionOptIn: false,
  targetSetConnectOptIn: false,
  targetSetConnectProductionOptIn: false,
  aiTerminalConnectOptIn: false,
  aiTerminalConnectProductionOptIn: false,
  aiDurableWaitSeconds: 15,
};

let mounted: MountedView | undefined;

function settingsGet(input: unknown = DEFAULT_DTO) {
  let current = { ...DEFAULT_DTO, ...(input as object) };
  mocks.call.mockImplementation((cmd: string, args?: unknown) => {
    if (cmd === "production_settings_get") return Promise.resolve({ ...current });
    if (cmd === "production_settings_set") {
      current = { ...current, ...(args as object) };
      return Promise.resolve({ ...current });
    }
    return Promise.reject(new Error(`unexpected command ${cmd}`));
  });
}

// Clicks that start an async save: keep an act scope open across a macrotask
// so the save's state updates land inside act, never in a bare microtask
// checkpoint created by an early-returning flushUntil.
async function clickAndFlush(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await flushMacrotask();
  });
}

function advancedToggle(): HTMLButtonElement {
  const toggle = mounted?.container.querySelector<HTMLButtonElement>('button[data-advanced-toggle="production-advanced"]');
  if (!toggle) throw new Error("production advanced settings toggle not found");
  return toggle;
}

function connectSelect(label: string): HTMLButtonElement {
  const select = mounted?.container.querySelector<HTMLButtonElement>(`button[aria-label="${label}: auto-connect"][aria-haspopup="listbox"]`);
  if (!select) throw new Error(`connect choice not found: ${label}`);
  return select;
}

// Picks a choice inside an act scope that spans a macrotask, so the save's state updates land inside act.
async function chooseAndFlush(label: string, choice: string): Promise<void> {
  click(connectSelect(label));
  const option = [...mounted!.container.querySelectorAll<HTMLElement>('[role="listbox"] [role="option"]')].find((item) =>
    item.textContent?.includes(choice),
  );
  if (!option) throw new Error(`choice not found: ${choice}`);
  await clickAndFlush(option);
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast, accountEpoch: 0 });
  resetProductionClassificationCache();
  settingsGet();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  resetProductionClassificationCache();
});

describe("assetEnvironment", () => {
  it("reads canonical environment names from tags", () => {
    expect(assetEnvironment("production")).toBe("production");
    expect(assetEnvironment("prod")).toBe("production");
    expect(assetEnvironment("env:staging")).toBe("staging");
    expect(assetEnvironment("env:live")).toBe("live");
    expect(assetEnvironment("staging")).toBe("staging");
  });

  it("prefers production and otherwise the first candidate, like the backend", () => {
    expect(assetEnvironment("env:live, production")).toBe("production");
    expect(assetEnvironment("env:live, env:staging")).toBe("live");
    expect(assetEnvironment("web, env:dev")).toBe("development");
    expect(assetEnvironment("web, db")).toBe("");
  });

  it("splits full-width commas and trims with Go semantics", () => {
    expect(assetEnvironment("env：live，web")).toBe("");
    expect(assetEnvironment("env:live，web")).toBe("live");
    expect(assetEnvironment("\u0085env:live\u0085")).toBe("live");
  });
});

describe("isProductionEnvironment", () => {
  it("always matches the built-in names with Go fold semantics", () => {
    expect(isProductionEnvironment("production", [])).toBe(true);
    expect(isProductionEnvironment(" Production ", [])).toBe(true);
    expect(isProductionEnvironment("PROD", [])).toBe(true);
    expect(isProductionEnvironment("staging", [])).toBe(false);
    expect(isProductionEnvironment("", [])).toBe(false);
    expect(isProductionEnvironment("live", [])).toBe(false);
  });

  it("matches the configured per-owner additions", () => {
    expect(isProductionEnvironment("live", ["live"])).toBe(true);
    expect(isProductionEnvironment("LIVE", ["Live"])).toBe(true);
    expect(isProductionEnvironment("live", ["staging"])).toBe(false);
  });
});

function ClassificationProbe({ assetId }: { assetId: string }) {
  const classification: AssetProductionClassification | null = useAssetProductionClassification(assetId);
  return <span data-testid="classification-probe">{classification ? `${classification.environment}:${classification.production}` : "unclassified"}</span>;
}

function probeText(mountedView: MountedView): string {
  return mountedView.container.querySelector<HTMLElement>('[data-testid="classification-probe"]')?.textContent ?? "";
}

describe("production classification store", () => {
  it("classifies assets from tags with the configured list and resets on account switch", async () => {
    mocks.assetList.mockResolvedValue([
      { id: "a1", tags: "env:production" },
      { id: "a2", tags: "env:live" },
      { id: "a3", tags: "env:staging" },
    ]);
    settingsGet({ ...DEFAULT_DTO, productionEnvironments: ["live"] });
    mounted = mount(createElement(ClassificationProbe, { assetId: "a1" }));
    await flush();
    await flushUntil(() => mounted!.container.textContent === "production:true");

    expect(classifyAssetProduction("a1")).toEqual({ environment: "production", production: true });
    expect(classifyAssetProduction("a2")).toEqual({ environment: "live", production: true });
    expect(classifyAssetProduction("a3")).toEqual({ environment: "staging", production: false });
    expect(classifyAssetProduction("missing")).toBeNull();

    // The next owner has no production assets: the reset drops every
    // classification and the reload reflects the new owner.
    mocks.assetList.mockResolvedValue([]);
    act(() => {
      useUi.getState().advanceAccountEpoch();
    });
    expect(classifyAssetProduction("a1")).toBeNull();
    await flush();
    expect(mounted.container.textContent).toBe("unclassified");
    expect(classifyAssetProduction("a1")).toBeNull();
  });

  it("refreshes mounted consumers when asset tags change, without an account switch", async () => {
    mocks.assetList.mockResolvedValue([{ id: "a1", tags: "env:staging" }]);
    mounted = mount(createElement(ClassificationProbe, { assetId: "a1" }));
    await flush();
    await flushUntil(() => probeText(mounted!) === "staging:false");

    mocks.assetList.mockResolvedValue([{ id: "a1", tags: "env:production" }]);
    act(() => {
      notifyAssetDataChanged();
    });
    await flush();
    await flushUntil(() => probeText(mounted!) === "production:true");
    expect(classifyAssetProduction("a1")).toEqual({ environment: "production", production: true });
  });
});

describe("ProductionSettingsPanel", () => {
  it("loads the per-owner list and keeps every opt-in default off", async () => {
    settingsGet({ ...DEFAULT_DTO, productionEnvironments: ["live"] });
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    await flushUntil(() => mounted!.container.textContent?.includes("live") === true);

    expect(mocks.call).toHaveBeenCalledWith("production_settings_get");
    for (const label of ["Scheduled tasks", "Broadcast", "Target set batch run", "AI opens terminals"]) {
      expect(connectSelect(label).textContent).toContain("Do not auto-connect");
    }
    expect(mounted.container.querySelectorAll('input[type="checkbox"]')).toHaveLength(0);
  });

  it("maps the two stored flags of each feature to one choice", async () => {
    settingsGet({
      ...DEFAULT_DTO,
      cronConnectOptIn: true,
      broadcastConnectOptIn: true,
      broadcastConnectProductionOptIn: true,
      targetSetConnectProductionOptIn: true,
    });
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    await flushUntil(() => !connectSelect("Broadcast").disabled);
    expect(connectSelect("Scheduled tasks").textContent).toContain("Non-production hosts only");
    expect(connectSelect("Broadcast").textContent).toContain("Including production hosts");
    // The production flag only counts while auto-connect is on.
    expect(connectSelect("Target set batch run").textContent).toContain("Do not auto-connect");
    expect(mocks.call.mock.calls.some(([cmd]) => cmd === "production_settings_set")).toBe(false);
  });

  it("leaves a stored production flag without auto-connect untouched until the user picks another choice", async () => {
    settingsGet({ ...DEFAULT_DTO, targetSetConnectProductionOptIn: true });
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    await flushUntil(() => !connectSelect("Target set batch run").disabled);

    await chooseAndFlush("Target set batch run", "Do not auto-connect");
    expect(mocks.call.mock.calls.some(([cmd]) => cmd === "production_settings_set")).toBe(false);

    await chooseAndFlush("Target set batch run", "Non-production hosts only");
    expect(mocks.call).toHaveBeenCalledWith("production_settings_set", {
      targetSetConnectOptIn: true,
      targetSetConnectProductionOptIn: false,
    });
    await flushUntil(() => connectSelect("Target set batch run").textContent?.includes("Non-production hosts only") === true);
  });

  it("saves each choice as an explicit patch and reflects the returned settings", async () => {
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    await flushUntil(() => !connectSelect("AI opens terminals").disabled);

    await chooseAndFlush("AI opens terminals", "Including production hosts");
    expect(mocks.call).toHaveBeenLastCalledWith("production_settings_set", {
      aiTerminalConnectOptIn: true,
      aiTerminalConnectProductionOptIn: true,
    });
    await flushUntil(() => connectSelect("AI opens terminals").textContent?.includes("Including production hosts") === true);

    await chooseAndFlush("AI opens terminals", "Do not auto-connect");
    expect(mocks.call).toHaveBeenLastCalledWith("production_settings_set", { aiTerminalConnectOptIn: false });
    await flushUntil(() => connectSelect("AI opens terminals").textContent?.includes("Do not auto-connect") === true);
  });

  it("shows the stored durable wait and saves a valid value on Enter, rejecting out-of-range input", async () => {
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    const selector = 'input[aria-label="Maximum wait for the persistent terminal (seconds)"]';
    expect(mounted.container.querySelector(selector)).toBeNull();
    click(advancedToggle());
    await flushUntil(() => mounted!.container.querySelector<HTMLInputElement>(selector)?.value === "15");
    const input = mounted.container.querySelector<HTMLInputElement>(selector)!;

    setInputValue(input, "301");
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await flushMacrotask();
    });
    expect(mocks.call).not.toHaveBeenCalledWith("production_settings_set", expect.anything());
    expect(mounted.container.querySelector('[role="alert"]')?.textContent).toContain("300");

    setInputValue(input, "45");
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await flushMacrotask();
    });
    expect(mocks.call).toHaveBeenCalledWith("production_settings_set", { aiDurableWaitSeconds: 45 });
    await flushUntil(() => mounted!.container.querySelector<HTMLInputElement>(selector)?.value === "45");
    expect(mounted.container.querySelector('[role="alert"]')).toBeNull();
  });

  it("keeps the durable wait in a collapsed advanced panel that marks a non-default value", async () => {
    settingsGet({ aiDurableWaitSeconds: 40 });
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    const toggle = advancedToggle();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    // The safety choices stay visible while the panel is collapsed.
    expect(mounted.container.querySelector('input[aria-label="New production environment name"]')).not.toBeNull();
    expect(connectSelect("AI opens terminals")).toBeDefined();
    await flushUntil(() => mounted!.container.querySelector('[data-advanced-changed]') !== null);
    const indicator = mounted.container.querySelector<HTMLElement>("[data-advanced-changed]")!;
    expect(indicator.textContent).toContain("Changed settings: 1");
    expect(toggle.getAttribute("aria-describedby")).toBe(indicator.id);

    click(toggle);
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const panel = document.getElementById(toggle.getAttribute("aria-controls")!);
    expect(panel?.querySelector('[data-setting="ai-durable-wait"]')).not.toBeNull();
    expect(mounted.container.querySelector("[data-advanced-changed]")).toBeNull();
  });

  it("shows no changed mark while the durable wait is at its default", async () => {
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    await flushUntil(() => mounted!.container.querySelector('input[aria-label="New production environment name"]:not(:disabled)') !== null);
    expect(mounted.container.querySelector("[data-advanced-changed]")).toBeNull();
  });

  it("saves the whole environment list on every add and remove", async () => {
    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    await flushUntil(() => mounted!.container.querySelector('input[aria-label="New production environment name"]') !== null);

    const input = mounted.container.querySelector<HTMLInputElement>('input[aria-label="New production environment name"]');
    if (!input) throw new Error("name input not found");
    setInputValue(input, "live");
    await clickAndFlush(mounted.container.querySelector('button[aria-label="Add production environment name"]')!);
    expect(mocks.call).toHaveBeenCalledWith("production_settings_set", { productionEnvironments: ["live"] });
    setInputValue(input, "canary");
    await clickAndFlush(mounted.container.querySelector('button[aria-label="Add production environment name"]')!);
    await flushUntil(() => mounted!.container.textContent?.includes("canary") === true);
    expect(mocks.call).toHaveBeenCalledWith("production_settings_set", { productionEnvironments: ["live", "canary"] });

    await clickAndFlush(mounted.container.querySelector('button[aria-label="Remove production environment name live"]')!);
    expect(mocks.call).toHaveBeenCalledWith("production_settings_set", { productionEnvironments: ["canary"] });
  });

  it("refreshes mounted consumers after the environment list is saved, without an account switch", async () => {
    mocks.assetList.mockResolvedValue([{ id: "a1", tags: "env:staging" }]);
    mounted = mount(createElement("div", null,
      createElement(ProductionSettingsPanel),
      createElement(ClassificationProbe, { assetId: "a1" }),
    ));
    await flush();
    await flushUntil(() => probeText(mounted!) === "staging:false");

    const input = mounted.container.querySelector<HTMLInputElement>('input[aria-label="New production environment name"]');
    if (!input) throw new Error("name input not found");
    setInputValue(input, "staging");
    await clickAndFlush(mounted.container.querySelector('button[aria-label="Add production environment name"]')!);
    await flushUntil(() => mocks.call.mock.calls.some(([cmd]) => cmd === "production_settings_set"));

    // The save invalidates and reloads the classification at the current
    // epoch: the mounted probe flips without any account switch.
    await flushUntil(() => probeText(mounted!) === "staging:true");
    expect(classifyAssetProduction("a1")).toEqual({ environment: "staging", production: true });
  });

  it("drops a stale get response after an account switch and shows the new owner", async () => {
    const first = deferred<typeof DEFAULT_DTO>();
    const second = deferred<typeof DEFAULT_DTO>();
    let gets = 0;
    mocks.call.mockImplementation((cmd: string) => {
      if (cmd === "production_settings_get") {
        gets += 1;
        return gets === 1 ? first.promise : second.promise;
      }
      return Promise.reject(new Error(`unexpected command ${cmd}`));
    });

    mounted = mount(createElement(ProductionSettingsPanel));
    await flush();
    expect(mounted.container.textContent).toContain("Loading");

    act(() => {
      useUi.getState().advanceAccountEpoch();
    });
    await flushUntil(() => gets === 2);

    // The previous owner's late response must not land in the new owner's view.
    await act(async () => {
      first.resolve({ ...DEFAULT_DTO, productionEnvironments: ["owner-a"] });
      await first.promise;
    });
    await flush();
    expect(mounted.container.textContent).not.toContain("owner-a");

    await act(async () => {
      second.resolve({ ...DEFAULT_DTO, productionEnvironments: ["owner-b"] });
      await second.promise;
    });
    await flushUntil(() => mounted!.container.textContent?.includes("owner-b") === true);
    expect(mounted.container.textContent).not.toContain("owner-a");
  });
});

describe("production names shared between devices", () => {
  it("keeps a name that arrived from another device after the panel was opened", async () => {
    settingsGet({ productionEnvironments: ["live"] });
    mounted = mount(createElement(ProductionSettingsPanel));
    const remove = () => mounted!.container.querySelector('button[aria-label="Remove production environment name live"]');
    await flushUntil(() => remove() !== null);
    settingsGet({ productionEnvironments: ["live", "elsewhere"] });
    await clickAndFlush(remove()!);
    const saved = mocks.call.mock.calls.filter(([cmd]) => cmd === "production_settings_set").at(-1);
    expect(saved?.[1]).toEqual({ productionEnvironments: ["elsewhere"] });
  });

  it("shows names brought by a sync round", async () => {
    settingsGet({ productionEnvironments: [] });
    mounted = mount(createElement(ProductionSettingsPanel));
    await flushUntil(() => mounted!.container.textContent!.includes("No custom names."));
    settingsGet({ productionEnvironments: ["elsewhere"] });
    const { notifySyncedDataChanged } = await import("../../app/syncedRefresh");
    await act(async () => {
      notifySyncedDataChanged();
      await flushMacrotask();
    });
    expect(mounted.container.textContent).toContain("elsewhere");
  });
});
