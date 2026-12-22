/** @vitest-environment jsdom */
// M195 acceptance: settings section navigation (small-tab jump, keyboard reachable) and a unified login entry
// (Web logged-out: the whole settings page has a single login button; account/sync/sharing no longer each place one).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, mount, setInputValue, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    getPermission: vi.fn(),
    setPermission: vi.fn(),
    vaultStatus: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    aiApi: {
      getPermission: mocks.getPermission,
      setPermission: mocks.setPermission,
    },
    vaultApi: {
      status: mocks.vaultStatus,
      initDpapi: vi.fn(),
      initMaster: vi.fn(),
      changePassword: vi.fn(),
      setAutoLock: vi.fn(),
    },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: vi.fn(), promptText: vi.fn() }));
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { SettingsView } from "../../features/settings/SettingsView";
import { showSettingsSection } from "../../features/settings/settingsNavigation";
import { useAuth } from "../../features/auth/store";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function nav(): HTMLElement {
  const el = mounted?.container.querySelector<HTMLElement>('nav[aria-label="Settings sections"]');
  if (!el) throw new Error("settings section navigator not found");
  return el;
}

function chips(): HTMLButtonElement[] {
  const strip = nav().querySelector<HTMLElement>('[data-testid="settings-nav-chips"]');
  if (!strip) throw new Error("narrow-screen chip strip not found");
  return [...strip.querySelectorAll("button")];
}

function toc(): HTMLElement {
  const el = nav().querySelector<HTMLElement>('[data-testid="settings-nav-toc"]');
  if (!el) throw new Error("wide-screen section toc not found");
  return el;
}

function tocButtons(): HTMLButtonElement[] {
  return [...toc().querySelectorAll<HTMLButtonElement>("button")].filter(
    (button) => !/^(Collapse|Expand) settings (index|contents)$|^Search settings$/.test(button.getAttribute("aria-label") ?? ""),
  );
}

function tocToggle(): HTMLButtonElement {
  const el = [...toc().querySelectorAll<HTMLButtonElement>("button")].find((button) =>
    /^(Collapse|Expand) settings (index|contents)$/.test(button.getAttribute("aria-label") ?? ""),
  );
  if (!el) throw new Error("toc collapse toggle not found");
  return el;
}

const GROUP_LABELS = ["Appearance", "Terminal", "Notifications", "Shortcuts and quick commands", "AI", "Security", "Account and data", "About"];
// A group with a single section lists no sub-entries.
const APPEARANCE_TOC = GROUP_LABELS;

function groupShown(id: string): boolean {
  return mounted!.container.querySelector<HTMLElement>(`[data-settings-group="${id}"]`)?.hidden === false;
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  Element.prototype.scrollIntoView = vi.fn();
  useUi.setState({ pushToast: mocks.toast });
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user: null,
    dek: null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
  mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
  mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "dpapi", unlocked: true, autoLockMinutes: 0 });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  useAuth.setState({ user: null, dek: null, gate: "ready", pendingRecoveryKey: null, error: null, status: null });
});

describe("Settings section navigation", () => {
  it("does not label the tool's UI ownership as global", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(mounted.container.querySelector(".nx-toolbar")?.textContent).toContain("Settings");
    expect(
      mounted.container.querySelector('.nx-toolbar span[title^="Global panel"]'),
    ).toBeNull();
  });

  it("keeps the chosen group's chip in view, whether a chip or a link chose it", async () => {
    localStorage.setItem("nexterm.settingsGroup.v1", "app");
    const scrolled = vi.mocked(Element.prototype.scrollIntoView);
    const lastChip = () => scrolled.mock.contexts.filter((el): el is HTMLElement => el instanceof HTMLElement && el.closest('[data-testid="settings-nav-chips"]') !== null).at(-1)?.textContent;
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(lastChip()).toBe("About");
    act(() => showSettingsSection("settings-ai-model"));
    await flush();
    expect(lastChip()).toBe("AI");
    click(chips()[0]!);
    expect(lastChip()).toBe("Appearance");
  });

  it("groups the sections and shows one group at a time", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(chips().map((c) => c.textContent?.trim())).toEqual(GROUP_LABELS);
    expect(tocButtons().map((c) => c.textContent?.trim())).toEqual(APPEARANCE_TOC);
    expect(groupShown("appearance")).toBe(true);
    expect(groupShown("ai")).toBe(false);
    // Hidden groups stay mounted, so every section keeps a real target.
    for (const id of [
      "settings-appearance", "settings-terminal", "settings-state-rules", "settings-notifications", "settings-shortcuts",
      "settings-quick-commands", "settings-layout-templates", "settings-ai-model", "settings-ai-rules",
      "settings-memory", "settings-vault", "settings-known-hosts", "settings-production",
      "settings-account", "settings-bundle", "settings-share",
    ]) {
      expect(document.getElementById(id), `missing section #${id}`).not.toBeNull();
    }
  });

  it("switches groups from the chips and remembers the choice", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    for (const chip of chips()) {
      expect(chip.tagName).toBe("BUTTON");
    }
    click(chips().find((c) => c.textContent?.trim() === "Security")!);
    await flush();
    expect(groupShown("security")).toBe(true);
    expect(groupShown("appearance")).toBe(false);
    expect(localStorage.getItem("nexterm.settingsGroup.v1")).toBe("security");
    expect(tocButtons().map((c) => c.textContent?.trim())).toEqual(["Appearance", "Terminal", "Notifications", "Shortcuts and quick commands", "AI", "Security", "Credential protection", "Lock NexTerm", "Known hosts", "Production safety", "Account and data", "About"]);

    mounted.unmount();
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(groupShown("security")).toBe(true);
  });

  it("opens the first group when the remembered group no longer exists", async () => {
    localStorage.setItem("nexterm.settingsGroup.v1", "general");
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(groupShown("appearance")).toBe(true);
  });

  it("keeps existing deep links working: a link to the terminal section opens the terminal group", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    act(() => showSettingsSection("settings-terminal"));
    await flush();
    expect(groupShown("terminal")).toBe(true);
    expect(tocButtons().map((c) => c.textContent?.trim())).toEqual(["Appearance", "Terminal", "Terminal", "Status rules", "Keyword highlighting", "Layout templates", "Notifications", "Shortcuts and quick commands", "AI", "Security", "Account and data", "About"]);
  });

  it("scrolls to a section of the open group from the TOC and marks it current", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    click(tocButtons().find((c) => c.textContent?.trim() === "Security")!);
    await flush();
    const target = document.getElementById("settings-vault")!;
    const vaultEntry = tocButtons().find((c) => c.textContent?.trim() === "Credential protection")!;
    click(vaultEntry);
    await flush();
    expect(target.scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "start" });
    const current = tocButtons().find((c) => c.getAttribute("aria-current") === "true");
    expect(current?.textContent?.trim()).toBe("Credential protection");
    expect(current?.className).toContain("bg-neutral-800/70");
  });

  it("shows group icons after collapsing the TOC and restores the sections after expanding", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const toggle = tocToggle();
    expect(toggle.getAttribute("aria-label")).toBe("Collapse settings index");
    click(toggle);
    await flush();
    expect(tocToggle().getAttribute("aria-label")).toBe("Expand settings index");
    expect(tocToggle().getAttribute("aria-expanded")).toBe("false");
    const icons = tocButtons();
    expect(icons.map((b) => b.getAttribute("aria-label"))).toEqual(GROUP_LABELS);
    expect(icons.find((b) => b.getAttribute("aria-current") === "true")?.getAttribute("aria-label")).toBe("Appearance");
    click(icons.find((b) => b.getAttribute("aria-label") === "AI")!);
    await flush();
    expect(groupShown("ai")).toBe(true);
    click(tocToggle());
    await flush();
    expect(tocButtons().map((c) => c.textContent?.trim())).toEqual(["Appearance", "Terminal", "Notifications", "Shortcuts and quick commands", "AI", "Model", "AI data masking", "AI block rules", "AI runs", "Voice input", "Skills", "Memory", "Security", "Account and data", "About"]);
  });

  it("persists TOC expansion state to local storage", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    click(tocToggle());
    await flush();
    expect(localStorage.getItem("nexterm.settingsNav.v1")).toBe("collapsed");
    mounted.unmount();
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(tocToggle().getAttribute("aria-expanded")).toBe("false");
    click(tocToggle());
    await flush();
    expect(localStorage.getItem("nexterm.settingsNav.v1")).toBe("open");
  });

  it("follows the current section of the open group after the content scrolls", async () => {
    localStorage.setItem("nexterm.settingsGroup.v1", "ai");
    mounted = withClient(createElement(SettingsView));
    await flush();
    const scrollContainer = mounted.container.querySelector<HTMLElement>("div.overflow-y-auto");
    expect(scrollContainer).not.toBeNull();
    const offsets: Record<string, number> = { "settings-ai-model": -120, "settings-ai-rules": 30 };
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      const top = this === scrollContainer ? 0 : this.id in offsets ? offsets[this.id] : 1000;
      return { top, bottom: top + 100, left: 0, right: 100, width: 100, height: 100, x: 0, y: top, toJSON: () => ({}) } as DOMRect;
    });
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 0;
    });
    act(() => {
      scrollContainer!.dispatchEvent(new Event("scroll"));
    });
    const current = tocButtons().find((c) => c.getAttribute("aria-current") === "true");
    expect(current?.textContent?.trim()).toBe("AI block rules");
  });

  it("keeps the jumped-to section highlighted when it shares a row with another section", async () => {
    localStorage.setItem("nexterm.settingsGroup.v1", "ai");
    mounted = withClient(createElement(SettingsView));
    await flush();
    const scrollContainer = mounted.container.querySelector<HTMLElement>("div.overflow-y-auto");
    expect(scrollContainer).not.toBeNull();
    // Wide layout: privacy and interception rules sit side by side at the same top.
    const offsets: Record<string, number> = { "settings-ai-model": -400, "settings-ai-privacy": 10, "settings-ai-rules": 10 };
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      const top = this === scrollContainer ? 0 : this.id in offsets ? offsets[this.id] : 1000;
      return { top, bottom: top + 100, left: 0, right: 100, width: 100, height: 100, x: 0, y: top, toJSON: () => ({}) } as DOMRect;
    });
    // The frame runs after the handler stored its id, so every scroll gets its own update.
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      queueMicrotask(() => cb(0));
      return 1;
    });
    const scroll = () =>
      act(async () => {
        scrollContainer!.dispatchEvent(new Event("scroll"));
      });
    const current = () => tocButtons().find((c) => c.getAttribute("aria-current") === "true")?.textContent?.trim();

    await scroll();
    expect(current()).toBe("AI data masking");

    click(tocButtons().find((b) => b.textContent?.trim() === "AI block rules")!);
    await flush();
    await scroll();
    expect(current()).toBe("AI block rules");

    // A section the jump cannot bring to the top stays highlighted until the user scrolls by hand.
    click(tocButtons().find((b) => b.textContent?.trim() === "Memory")!);
    await flush();
    await scroll();
    expect(current()).toBe("Memory");
    act(() => {
      scrollContainer!.dispatchEvent(new Event("wheel"));
    });
    await scroll();
    expect(current()).toBe("AI data masking");

    // A search result in the same group takes over the highlight from an earlier TOC jump.
    click(tocButtons().find((b) => b.textContent?.trim() === "Memory")!);
    await flush();
    setInputValue(mounted.container.querySelector<HTMLInputElement>('input[aria-label="Search settings"]')!, "Maximum steps per answer");
    await flush();
    click([...mounted.container.querySelectorAll<HTMLElement>('[role="option"]')].find((o) => o.textContent?.startsWith("Maximum steps per answer"))!);
    await flush();
    await scroll();
    expect(current()).toBe("AI runs");
  });
});

describe("AI interception rule copy", () => {
  it("describes the behavior for each mode accurately in the main text and footnote", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const text = document.getElementById("settings-ai-rules")?.textContent ?? "";
    expect(text).toContain("read-write, auto-run and full-access modes ask for confirmation");
    expect(text).toContain("read-only and unattended modes refuse it");
    expect(text).toContain("Irreversible operations (formatting disks, wiping system directories, dropping databases) are rejected outright");
    expect(text).not.toContain("rule match -> read-write/fully silent confirm first");
    expect(text).not.toContain("blocked on match");
  });
});

describe("AI interception rule drafts", () => {
  it("locates the rule section for prefilled drafts, does not save on blur, and writes only on Enter", async () => {
    useUi.setState({ aiRulePrefill: "kubectl delete" });
    mounted = withClient(createElement(SettingsView));
    await flush();

    expect(useUi.getState().aiRulePrefill).toBeNull();
    const section = document.getElementById("settings-ai-rules")!;
    await waitForRendered(() => expect(section.scrollIntoView).toHaveBeenCalled());
    const draft = section.querySelector<HTMLInputElement>('input[placeholder*="Enter to save"]')!;
    expect(draft.value).toBe("kubectl delete");

    act(() => draft.blur());
    await flush();
    expect(mocks.setPermission).not.toHaveBeenCalled();
    expect(section.querySelector('input[placeholder*="Enter to save"]')).not.toBeNull();

    setInputValue(draft, "kubectl delete pod");
    act(() => {
      draft.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(mocks.setPermission).toHaveBeenCalledWith(
      expect.objectContaining({ dangerRules: ["kubectl delete pod"] }),
    );
  });
});

describe("Unified login entry (Web logged out)", () => {
  it("has only one login button across settings and no second login entry in the share card", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const loginButtons = [...mounted!.container.querySelectorAll("button")].filter(
      (b) => b.textContent?.trim() === "Sign in",
    );
    expect(loginButtons.length).toBe(1);
    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("Not signed in. After sign-in, data syncs automatically between this machine and the server");
    expect(text).not.toContain("Sign in to enable sync");
    expect(text).not.toContain("Go to sign in");
    // The share card keeps its description but has no buttons
    const share = document.getElementById("settings-share")!;
    expect(share.textContent).toContain("After signing in, you can share enrolled managed devices with other registered users");
    expect(share.querySelectorAll("button").length).toBe(0);
    // The single login button opens the account gate
    click(loginButtons[0]);
    expect(useAuth.getState().gate).toBe("login");
  });
});
