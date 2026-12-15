/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { click, clickButton, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  vaultStatus: vi.fn(),
  listCredentials: vi.fn(),
  assetList: vi.fn(),
  setCredential: vi.fn(),
  updateCredential: vi.fn(),
  unlock: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    vaultApi: {
      status: mocks.vaultStatus,
      listCredentials: mocks.listCredentials,
      setCredential: mocks.setCredential,
      lock: vi.fn(),
      unlock: mocks.unlock,
      revealCredential: vi.fn(),
      updateCredential: mocks.updateCredential,
      deleteCredential: vi.fn(),
    },
    assetApi: {
      list: mocks.assetList,
    },
    sessionApi: {},
    terminalApi: {},
  };
});

import { CredentialsSidebar } from "../../features/credentials/CredentialsSidebar";
import { CredentialsPanel } from "../../features/credentials/CredentialsPanel";
import { NewCredentialModal } from "../../features/credentials/NewCredentialModal";
import { useUi } from "../../app/store";

const UNUSED_CRED = {
  id: "c1",
  name: "db-prod",
  kind: "password",
  usedBy: [],
  createdAt: 1,
  updatedAt: 1,
};

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.vaultStatus.mockResolvedValue({ initialized: false, unlocked: false, mode: "off" });
  mocks.listCredentials.mockResolvedValue([]);
  mocks.assetList.mockResolvedValue([]);
  mocks.unlock.mockResolvedValue(undefined);
  useUi.setState({
    pushToast: mocks.toast,
    sessions: [],
    leftOpen: true,
    leftWidth: 260,
    appDialog: null,
  });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function text(): string {
  return mounted?.container.textContent ?? "";
}

function expectNoLowContrastAmberText(container: HTMLElement): void {
  const rendered = [...container.querySelectorAll("*")].flatMap((element) => [...element.classList]);
  expect(rendered.filter((name) => /(?:^|:)text-amber-(400|500)(?:\/|$)/.test(name))).toEqual([]);
}

describe("CredentialsSidebar states", () => {
  it("list failure shows the real error with a retry, not the empty state", async () => {
    mocks.listCredentials.mockRejectedValue(new Error("vault unavailable"));
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => text().includes("Failed to load credential list"));
    expect(text()).toContain("vault unavailable");
    expect(text()).not.toContain("No credentials yet");
  });

  it("after retry it recovers; only a truly empty vault shows the empty state", async () => {
    mocks.listCredentials.mockRejectedValueOnce(new Error("vault unavailable"));
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => text().includes("Failed to load credential list"));
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => text().includes("No credentials yet"));
  });

  it("the Unused badge uses the semantic warning foreground", async () => {
    mocks.listCredentials.mockResolvedValue([UNUSED_CRED]);
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => text().includes("Unused"));
    const badge = [...mounted!.container.querySelectorAll("span")].find(
      (s) => s.textContent === "Unused",
    );
    expect(badge?.className).toContain("var(--nx-fg-warning)");
    expectNoLowContrastAmberText(mounted!.container);
  });

  it("filter chips use the accent palette when selected and neutral hover feedback when unselected", async () => {
    mocks.listCredentials.mockResolvedValue([
      UNUSED_CRED,
      { id: "c2", name: "deploy-key", kind: "private_key", usedBy: [], createdAt: 1, updatedAt: 1 },
    ]);
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => text().includes("deploy-key"));
    const chips = [...mounted!.container.querySelectorAll("button[aria-pressed]")];
    expect(chips.length).toBe(3);
    const all = chips.find((b) => b.textContent?.includes("All"))!;
    const key = chips.find((b) => b.textContent?.includes("Private key"))!;
    expect(all.getAttribute("aria-pressed")).toBe("true");
    expect(all.className).toContain("var(--color-accent)");
    expect(all.className).not.toContain("bg-white/");
    expect(key.getAttribute("aria-pressed")).toBe("false");
    expect(key.className).toContain("hover:bg-neutral-800/70");
    expect(key.className).not.toContain("var(--color-accent)");
  });

  it("clicking a filter chip toggles aria-pressed; clicking again restores All", async () => {
    mocks.listCredentials.mockResolvedValue([
      UNUSED_CRED,
      { id: "c2", name: "deploy-key", kind: "private_key", usedBy: [], createdAt: 1, updatedAt: 1 },
    ]);
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => text().includes("deploy-key"));
    const chip = (label: string) =>
      [...mounted!.container.querySelectorAll("button[aria-pressed]")].find((b) =>
        b.textContent?.includes(label),
      )!;
    expect(chip("All").getAttribute("aria-pressed")).toBe("true");
    click(chip("Private key"));
    await flushUntil(() => !text().includes("db-prod"));
    expect(chip("Private key").getAttribute("aria-pressed")).toBe("true");
    expect(chip("Private key").className).toContain("var(--color-accent)");
    expect(chip("All").getAttribute("aria-pressed")).toBe("false");
    click(chip("Private key"));
    await flushUntil(() => text().includes("db-prod"));
    expect(chip("Private key").getAttribute("aria-pressed")).toBe("false");
  });

  it("loading exposes role=status semantics instead of silent plain text", async () => {
    mocks.listCredentials.mockReturnValue(new Promise(() => {}));
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => !!mounted!.container.querySelector('[role="status"]'));
    expect(mounted!.container.querySelector('[role="status"]')?.textContent).toContain("Loading");
  });

  it("sidebar and panel share the same empty state", async () => {
    mocks.listCredentials.mockResolvedValue([]);
    mounted = withClient(createElement(CredentialsSidebar));
    await flushUntil(() => text().includes("No credentials yet"));
    mounted.unmount();
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => text().includes("No credentials yet"));
  });
});

describe("CredentialsPanel states", () => {
  it("list failure shows the error with a retry, not the empty state", async () => {
    mocks.listCredentials.mockRejectedValue(new Error("vault unavailable"));
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => text().includes("Could not load the credential list"));
    expect(text()).not.toContain("No credentials yet");
  });

  it("retry recovers to the empty state", async () => {
    mocks.listCredentials.mockRejectedValueOnce(new Error("vault unavailable"));
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => text().includes("Could not load the credential list"));
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => text().includes("No credentials yet"));
  });

  it("loading exposes role=status semantics", async () => {
    mocks.listCredentials.mockReturnValue(new Promise(() => {}));
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => !!mounted!.container.querySelector('[role="status"]'));
    expect(mounted!.container.querySelector('[role="status"]')?.textContent).toContain("Loading credentials");
  });
});

describe("CredentialsPanel password generator", () => {
  it("fills a new value for an existing password credential and saves it", async () => {
    mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "master", unlocked: true, passwordless: false });
    mocks.listCredentials.mockResolvedValue([UNUSED_CRED]);
    mocks.updateCredential.mockResolvedValue(undefined);
    mounted = withClient(createElement(CredentialsPanel, { credId: "c1" }));
    await flushUntil(() => text().includes("Generate random password"));
    clickButton(mounted.container, "Generate random password");
    const generated = mounted.container.querySelector('[data-testid="generated-password"]')!.textContent!;
    clickButton(mounted.container, "Use this password");
    expect(mounted.container.querySelector<HTMLInputElement>('input[aria-label="New value"]')!.value).toBe(generated);

    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.toast.mock.calls.some(([kind]) => kind === "success"));
    expect(mocks.updateCredential).toHaveBeenCalledWith("c1", { secret: generated });
    await flushUntil(() => !mounted!.container.textContent?.includes("Saving"));
  });
});

describe("CredentialsPanel vault status badges", () => {
  it("uninitialized shows Not initialized instead of password protection off", async () => {
    mocks.vaultStatus.mockResolvedValue({
      initialized: false,
      mode: "not_init",
      unlocked: false,
      autoLockMinutes: 30,
      passwordless: false,
    });
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => text().includes("Not initialized"));
    expect(text()).not.toContain("Password protection is not enabled");
    expectNoLowContrastAmberText(mounted!.container);
  });

  it("passwordless vault shows Enabled - no password; the locked state shows no banner and silently auto-unlocks", async () => {
    mocks.vaultStatus.mockResolvedValue({
      initialized: true,
      mode: "master",
      unlocked: false,
      autoLockMinutes: 30,
      passwordless: true,
    });
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => text().includes("Enabled · no password set"));
    expect(text()).not.toContain("Credential vault locked");
    expect(text()).not.toContain("Password protection is not enabled");
    await flushUntil(() => mocks.unlock.mock.calls.length > 0);
    expect(mocks.unlock).toHaveBeenCalledWith("");
  });

  it("locked master-password vault shows the Locked badge and unlock banner without auto-unlocking", async () => {
    mocks.vaultStatus.mockResolvedValue({
      initialized: true,
      mode: "master",
      unlocked: false,
      autoLockMinutes: 30,
      passwordless: false,
    });
    mounted = withClient(createElement(CredentialsPanel, { credId: undefined }));
    await flushUntil(() => text().includes("Credential vault locked"));
    expect(text()).toContain("Locked");
    expect(mocks.unlock).not.toHaveBeenCalled();
  });
});

describe("NewCredentialModal form and keyboard", () => {
  function mountModal() {
    const onClose = vi.fn();
    const onSaved = vi.fn();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(
      createElement(
        QueryClientProvider,
        { client },
        createElement(NewCredentialModal, { onClose, onSaved }),
      ),
    );
    return { onClose, onSaved };
  }

  function modalEl(): HTMLElement {
    const el = mounted!.container.querySelector<HTMLElement>(".nx-modal");
    if (!el) throw new Error("modal not found");
    return el;
  }

  it("visible labels are associated with their controls", () => {
    mountModal();
    const doc = mounted!.container;
    const nameLabel = [...doc.querySelectorAll("label")].find((l) => l.textContent?.trim() === "Name");
    expect(nameLabel).toBeTruthy();
    const nameInput = doc.querySelector<HTMLInputElement>(`input[id="${nameLabel!.htmlFor}"]`);
    expect(nameInput).not.toBeNull();

    const valueLabel = [...doc.querySelectorAll("label")].find((l) => l.textContent?.trim() === "Value");
    expect(valueLabel).toBeTruthy();
    const valueInput = doc.querySelector<HTMLInputElement>(`input[id="${valueLabel!.htmlFor}"]`);
    expect(valueInput).not.toBeNull();
    expect(valueInput!.type).toBe("password");
    expect(valueInput!.autocomplete).toBe("off");
    expectNoLowContrastAmberText(doc);
  });

  it("focus lands on the name input on open", () => {
    mountModal();
    const doc = mounted!.container;
    const nameLabel = [...doc.querySelectorAll("label")].find((l) => l.textContent?.trim() === "Name");
    const nameInput = doc.querySelector<HTMLInputElement>(`input[id="${nameLabel!.htmlFor}"]`);
    expect(document.activeElement).toBe(nameInput);
  });

  it("Escape closes the modal", () => {
    const { onClose } = mountModal();
    act(() => {
      modalEl().dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
    });
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("Tab cycles within the modal (focus trap)", () => {
    mountModal();
    const focusables = [
      ...modalEl().querySelectorAll<HTMLElement>("button:not([disabled]), input:not([disabled])"),
    ].filter((el) => el.tabIndex >= 0);
    const last = focusables[focusables.length - 1];
    const first = focusables[0];
    act(() => last.focus());
    expect(document.activeElement).toBe(last);
    act(() => {
      modalEl().dispatchEvent(
        new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }),
      );
    });
    expect(document.activeElement).toBe(first);
  });

  it("fills the value from the random password generator", () => {
    mountModal();
    const doc = mounted!.container;
    clickButton(doc, "Generate random password");
    const output = doc.querySelector('[data-testid="generated-password"]')!;
    const first = output.textContent!;
    expect(first).toHaveLength(20);
    expect(doc.querySelector('[data-testid="password-strength"]')?.textContent).toMatch(/\d+ bits of entropy/);

    const lengthInput = doc.querySelector<HTMLInputElement>('input[type="number"]')!;
    setInputValue(lengthInput, "32");
    act(() => {
      lengthInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    const longer = doc.querySelector('[data-testid="generated-password"]')!.textContent!;
    expect(longer).toHaveLength(32);

    clickButton(doc, "Use this password");
    const valueLabel = [...doc.querySelectorAll("label")].find((l) => l.textContent?.trim() === "Value")!;
    expect(doc.querySelector<HTMLInputElement>(`input[id="${valueLabel.htmlFor}"]`)!.value).toBe(longer);
    expect(doc.querySelector('[data-testid="generated-password"]')).toBeNull();
  });

  it("keeps at least one character class selected", () => {
    mountModal();
    const doc = mounted!.container;
    clickButton(doc, "Generate random password");
    for (const label of ["A-Z", "a-z", "0-9", "!#$%"]) clickButton(doc, label);
    const pressed = [...doc.querySelectorAll<HTMLButtonElement>('[aria-label="Character types"] button')].filter(
      (b) => b.getAttribute("aria-pressed") === "true",
    );
    expect(pressed.map((b) => b.textContent)).toEqual(["!#$%"]);
    expect(doc.querySelector('[data-testid="generated-password"]')!.textContent).toMatch(/^[^A-Za-z0-9]+$/);
  });

  it("offers key-pair generation from the private key type, carrying the typed name", () => {
    const onGenerateKey = vi.fn();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(
      createElement(
        QueryClientProvider,
        { client },
        createElement(NewCredentialModal, { onClose: vi.fn(), onSaved: vi.fn(), onGenerateKey }),
      ),
    );
    const doc = mounted.container;
    expect(text()).not.toContain("Generate new key pair");
    clickButton(doc, "Private key");
    const nameLabel = [...doc.querySelectorAll("label")].find((l) => l.textContent?.trim() === "Name")!;
    setInputValue(doc.querySelector<HTMLInputElement>(`input[id="${nameLabel.htmlFor}"]`)!, " deploy ");
    clickButton(doc, "Generate new key pair");
    expect(onGenerateKey).toHaveBeenCalledWith("deploy");
  });

  it("role=dialog + aria-modal + labelled-by title", () => {
    mountModal();
    const modal = modalEl();
    expect(modal.getAttribute("role")).toBe("dialog");
    expect(modal.getAttribute("aria-modal")).toBe("true");
    const labelledBy = modal.getAttribute("aria-labelledby");
    expect(labelledBy).toBeTruthy();
    expect(modal.querySelector(`[id="${labelledBy}"]`)?.textContent).toContain("New credential");
  });
});
