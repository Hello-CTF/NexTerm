/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flushUntil, mount, type MountedView } from "./reactTestUtils";
import { buttonWithText, passwordField, submitPasswordForm } from "./passwordFormTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    getPermission: vi.fn(),
    vaultStatus: vi.fn(),
    initDpapi: vi.fn(),
    unlock: vi.fn(),
    changePassword: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    aiApi: {
      getPermission: mocks.getPermission,
      setPermission: vi.fn(),
      testProvider: vi.fn(),
    },
    vaultApi: {
      status: mocks.vaultStatus,
      initDpapi: mocks.initDpapi,
      initMaster: vi.fn(),
      unlock: mocks.unlock,
      changePassword: mocks.changePassword,
      setAutoLock: vi.fn(),
    },
    assetApi: {
      auditQuery: vi.fn().mockResolvedValue([]),
    },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: vi.fn(), promptText: vi.fn() }));
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/settings/SyncCard", () => ({ SyncCard: () => null }));
vi.mock("../../features/settings/UpdateCard", () => ({ UpdateCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { SettingsView } from "../../features/settings/SettingsView";
import { useUi } from "../../app/store";

const MASTER_VAULT = {
  initialized: true,
  mode: "master" as const,
  unlocked: true,
  autoLockMinutes: 30,
  passwordless: false,
  systemProtection: true,
};
const MASTER_VAULT_NO_SYSTEM = { ...MASTER_VAULT, systemProtection: false };
const PASSWORDLESS_SYSTEM_VAULT = {
  initialized: true,
  mode: "master" as const,
  unlocked: true,
  autoLockMinutes: 30,
  passwordless: true,
  systemProtection: true,
};

let mounted: MountedView | undefined;

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function vaultCard(): HTMLElement | null {
  for (const section of mounted?.container.querySelectorAll("section") ?? []) {
    if (section.textContent?.includes("Credential protection")) return section;
  }
  return null;
}

function protectionToggle(): HTMLInputElement | null {
  return vaultCard()?.querySelector<HTMLInputElement>('input[type="checkbox"]') ?? null;
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
  mocks.vaultStatus.mockResolvedValue(MASTER_VAULT);
  mocks.initDpapi.mockResolvedValue(undefined);
  mocks.changePassword.mockResolvedValue(undefined);
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("Desktop credential protection disable paths", () => {
  it("verifies the current password and uses DPAPI migration instead of an empty password when protection is toggled off", async () => {
    const { ask, promptText } = await import("../../ui/dialogs");
    vi.mocked(ask).mockResolvedValue(true);
    vi.mocked(promptText).mockResolvedValue("current-password");
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("On"));

    protectionToggle()!.click();
    await flushUntil(() => mocks.initDpapi.mock.calls.length > 0);

    expect(ask).toHaveBeenCalledWith(expect.stringContaining("protected by a system-level key"));
    expect(promptText).toHaveBeenCalledWith("Enter the current protection password:", "", { secret: true });
    expect(mocks.initDpapi).toHaveBeenCalledWith("current-password");
    expect(mocks.changePassword).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password protection turned off");
  });

  it("does not invoke any disable path when password entry is canceled", async () => {
    const { ask, promptText } = await import("../../ui/dialogs");
    vi.mocked(ask).mockResolvedValue(true);
    vi.mocked(promptText).mockResolvedValue(null);
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("On"));

    protectionToggle()!.click();
    await flushUntil(() => vi.mocked(promptText).mock.calls.length > 0);
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("On"));
    expect(mocks.initDpapi).not.toHaveBeenCalled();
    expect(mocks.changePassword).not.toHaveBeenCalled();
  });

  it("uses an empty password and warns about data-directory access when system passwordless protection is unavailable, such as on Linux desktop", async () => {
    mocks.vaultStatus.mockResolvedValue(MASTER_VAULT_NO_SYSTEM);
    const { ask, promptText } = await import("../../ui/dialogs");
    vi.mocked(ask).mockResolvedValue(true);
    vi.mocked(promptText).mockResolvedValue("current-password");
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("On"));

    protectionToggle()!.click();
    await flushUntil(() => mocks.changePassword.mock.calls.length > 0);

    expect(ask).toHaveBeenCalledWith(expect.stringContaining("anyone who obtains the data directory can decrypt them"));
    expect(mocks.changePassword).toHaveBeenCalledWith("current-password", "");
    expect(mocks.initDpapi).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password protection turned off");
  });

  it("uses DPAPI migration instead of an empty password when both new fields are left blank", async () => {
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("On"));

    click(buttonWithText(vaultCard()!, "Change password")!);
    await flushUntil(() => passwordField(vaultCard()!, "Current password") !== null);
    expect(vaultCard()?.textContent).toContain("If both new password fields are left empty, this will");
    await submitPasswordForm(vaultCard()!, { current: "current-password" }, "Turn off password protection");
    await flushUntil(() => mocks.initDpapi.mock.calls.length > 0);

    expect(mocks.initDpapi).toHaveBeenCalledWith("current-password");
    expect(mocks.changePassword).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password protection turned off · credentials are now protected by a system-level key");
  });
  it("keeps the form open with the error when the current password is wrong", async () => {
    mocks.unlock.mockRejectedValueOnce({ code: "bad_master_password", message: "incorrect protection password" });
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("On"));

    click(buttonWithText(vaultCard()!, "Change password")!);
    await flushUntil(() => passwordField(vaultCard()!, "Current password") !== null);
    await submitPasswordForm(vaultCard()!, { current: "wrong-password", next: "new-password-1" }, "Confirm change");
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("The protection password is incorrect; enter it again"));

    expect(mocks.unlock).toHaveBeenCalledWith("wrong-password");
    expect(mocks.changePassword).not.toHaveBeenCalled();
    expect(mocks.initDpapi).not.toHaveBeenCalled();
    expect(passwordField(vaultCard()!, "Current password")).not.toBeNull();
  });
  it("distinguishes local key storage from sync upload requirements in desktop copy", async () => {
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() =>
      (vaultCard()?.textContent ?? "").includes("On") &&
      (mounted!.container.textContent ?? "").includes("Keys are stored encrypted on this instance"),
    );
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("only when profile sync is on and the credential vault is unlocked");
    expect(text).toContain("synced (encrypted)");
    expect(text).not.toContain("not uploaded");
  });
});

describe("Desktop passwordless vault", () => {
  it("shows encryption enabled without a password, with set-password primary and disable-encryption secondary actions", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_SYSTEM_VAULT);
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("Encryption enabled · no password set"));

    const buttons = Array.from(vaultCard()?.querySelectorAll("button") ?? []).map(
      (b) => b.textContent,
    );
    expect(buttons).toContain("Set password");
    expect(buttons).toContain("Turn off encryption");
    expect(buttons).not.toContain("Change password");
    expect(protectionToggle()!.checked).toBe(false);
    expect(vaultCard()?.textContent).not.toContain("Auto-lock when idle");
  });

  it("sets a new password with an empty old password without asking for the old password", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_SYSTEM_VAULT);
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("Encryption enabled · no password set"));

    click(buttonWithText(vaultCard()!, "Set password")!);
    await flushUntil(() => passwordField(vaultCard()!, "New password") !== null);
    expect(passwordField(vaultCard()!, "Current password")).toBeNull();
    await submitPasswordForm(vaultCard()!, { next: "brand-new-password" }, "Set password");
    await flushUntil(() => mocks.changePassword.mock.calls.length > 0);

    expect(mocks.unlock).toHaveBeenCalledWith("");
    expect(mocks.changePassword).toHaveBeenCalledWith("", "brand-new-password");
    expect(mocks.initDpapi).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password protection turned on · credentials are not affected");
  });
  it("migrates to system key protection with an empty password after disable-encryption confirmation", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_SYSTEM_VAULT);
    const { ask, promptText } = await import("../../ui/dialogs");
    vi.mocked(ask).mockResolvedValue(true);
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("Encryption enabled · no password set"));

    const offButton = Array.from(vaultCard()?.querySelectorAll("button") ?? []).find(
      (b) => b.textContent === "Turn off encryption",
    )!;
    offButton.click();
    await flushUntil(() => mocks.initDpapi.mock.calls.length > 0);

    expect(ask).toHaveBeenCalledWith(expect.stringContaining("protected by a system-level key"));
    expect(mocks.initDpapi).toHaveBeenCalledWith("");
    expect(mocks.changePassword).not.toHaveBeenCalled();
    expect(promptText).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Encryption turned off · credentials are now protected by a system-level key");
  });

  it("does not call any API when disable-encryption confirmation is canceled", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_SYSTEM_VAULT);
    const { ask } = await import("../../ui/dialogs");
    vi.mocked(ask).mockResolvedValue(false);
    mounted = withClient(createElement(SettingsView));
    await flushUntil(() => (vaultCard()?.textContent ?? "").includes("Encryption enabled · no password set"));

    const offButton = Array.from(vaultCard()?.querySelectorAll("button") ?? []).find(
      (b) => b.textContent === "Turn off encryption",
    )!;
    offButton.click();
    await flushUntil(() => vi.mocked(ask).mock.calls.length > 0);

    expect(mocks.initDpapi).not.toHaveBeenCalled();
    expect(mocks.changePassword).not.toHaveBeenCalled();
  });
});
