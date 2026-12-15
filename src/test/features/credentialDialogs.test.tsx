/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, flush, mount, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  status: vi.fn(),
  listCredentials: vi.fn(),
  revealCredential: vi.fn(),
  updateCredential: vi.fn(),
  deleteCredential: vi.fn(),
  unlock: vi.fn(),
  ask: vi.fn(),
  realAsk: null as null | ((message: string, options?: { title?: string; kind?: "info" | "warning" | "error" }) => Promise<boolean>),
  promptText: vi.fn(),
  pickKeyFile: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    vaultApi: {
      status: mocks.status,
      listCredentials: mocks.listCredentials,
      revealCredential: mocks.revealCredential,
      updateCredential: mocks.updateCredential,
      deleteCredential: mocks.deleteCredential,
      unlock: mocks.unlock,
    },
    assetApi: {},
    sessionApi: {},
    terminalApi: {},
    dbApi: {},
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  mocks.realAsk = actual.ask;
  return {
    ...actual,
    ask: mocks.ask,
    promptText: mocks.promptText,
    pickKeyFile: mocks.pickKeyFile,
  };
});

import { CredentialsPanel } from "../../features/credentials/CredentialsPanel";
import type { Credential } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { dialogLevelForKind } from "../../app/App";
import { registerDialogHandlers } from "../../ui/dialogs";
import { DialogHost } from "../../ui/DialogHost";

const CRED: Credential = {
  id: "c1",
  name: "Deployment key",
  kind: "private_key",
  createdAt: 1,
  updatedAt: 1,
  usedBy: [{ id: "a1", name: "web-1", kind: "ssh" }],
  source: "inline",
  refPath: null,
  hasPassphrase: true,
};

function mountPanel(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        "div",
        null,
        createElement(CredentialsPanel, { credId: "c1" }),
        createElement(DialogHost),
      ),
    ),
  );
}

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.status.mockResolvedValue({ initialized: true, unlocked: true, mode: "master" });
  mocks.listCredentials.mockResolvedValue([{ ...CRED }]);
  mocks.updateCredential.mockResolvedValue(undefined);
  mocks.deleteCredential.mockResolvedValue(undefined);
  useUi.setState({ pushToast: mocks.toast, appDialog: null });
  mocks.ask.mockImplementation((message: string, options?: { title?: string; kind?: "info" | "warning" | "error" }) =>
    mocks.realAsk!(message, options),
  );
  registerDialogHandlers({
    ask: (message, options) =>
      new Promise<boolean>((resolve) => {
        useUi.getState().openAppDialog({
          kind: "ask",
          message,
          title: options?.title,
          level: dialogLevelForKind(options?.kind),
          resolve,
        });
      }),
    confirm: (message) =>
      new Promise<boolean>((resolve) => {
        useUi.getState().openAppDialog({ kind: "confirm", message, level: "warning", resolve });
      }),
    message: (message) =>
      new Promise<void>((resolve) => {
        useUi
          .getState()
          .openAppDialog({ kind: "message", message, level: "info", resolve: () => resolve() });
      }),
    choose: vi.fn(),
  });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("Credential destructive confirmations (R42, real DialogHost)", () => {
  async function openModal(): Promise<HTMLElement> {
    await waitFor(() =>
      expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull(),
    );
    return mounted!.container.querySelector<HTMLElement>(".nx-modal")!;
  }

  async function closeModal(modal: HTMLElement, button: "Cancel" | "OK"): Promise<void> {
    clickButton(modal, button);
    await waitFor(() =>
      expect(mounted!.container.querySelector(".nx-modal")).toBeNull(),
    );
  }

  it("clearing the passphrase shows a warning overlay (alertdialog), and canceling aborts", async () => {
    mounted = mountPanel();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Assets that use it"));

    clickButton(mounted!.container, "Clear passphrase");
    const modal = await openModal();
    expect(modal.getAttribute("role")).toBe("alertdialog");
    expect(modal.textContent).toContain("Clear the private key passphrase saved in the credential vault");
    await closeModal(modal, "Cancel");
    expect(mocks.updateCredential).not.toHaveBeenCalled();

    clickButton(mounted!.container, "Clear passphrase");
    const modal2 = await openModal();
    await closeModal(modal2, "OK");
    await waitFor(() =>
      expect(mocks.updateCredential).toHaveBeenCalledWith("c1", { passphrase: "" }),
    );
  });

  it("deleting a credential shows a warning overlay explaining reference impact, and canceling aborts", async () => {
    mounted = mountPanel();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Assets that use it"));

    clickButton(mounted!.container, "Delete");
    const modal = await openModal();
    expect(modal.getAttribute("role")).toBe("alertdialog");
    expect(modal.textContent).toContain("1 assets are using it");
    await closeModal(modal, "Cancel");
    expect(mocks.deleteCredential).not.toHaveBeenCalled();

    clickButton(mounted!.container, "Delete");
    const modal2 = await openModal();
    await closeModal(modal2, "OK");
    await waitFor(() => expect(mocks.deleteCredential).toHaveBeenCalledWith("c1"));
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("asset references cleared"));
  });
});

describe("Unlock and empty-reference copy", () => {
  it("has no trailing colon in the unlock prompt title and shows a toast after a successful unlock", async () => {
    mocks.status.mockResolvedValue({ initialized: true, unlocked: false, mode: "master" });
    mocks.unlock.mockResolvedValue(undefined);
    mocks.promptText.mockResolvedValue("hunter2");
    mounted = mountPanel();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Credential vault locked"));

    clickButton(mounted!.container, "Unlock");
    await waitFor(() =>
      expect(mocks.promptText).toHaveBeenCalledWith("Enter the protection password to unlock the credential vault", "", {
        secret: true,
      }),
    );
    await waitFor(() => expect(mocks.unlock).toHaveBeenCalledWith("hunter2"));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Unlocked");
  });

  it("immediately reports an incorrect master password when unlocking fails", async () => {
    mocks.status.mockResolvedValue({ initialized: true, unlocked: false, mode: "master" });
    mocks.unlock.mockRejectedValue({ code: "bad_master_password", message: "Incorrect protection password" });
    mocks.promptText.mockResolvedValue("wrong");
    mounted = mountPanel();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Credential vault locked"));

    clickButton(mounted!.container, "Unlock");
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", "Unlock failed: Incorrect protection password"),
    );
  });

  it("uses seconds rather than s in the credential detail auto-hide countdown", async () => {
    mocks.revealCredential.mockResolvedValue({
      kind: "private_key",
      value: "PRIVATE KEY BODY",
      source: "inline",
      refPath: null,
      passphrase: "pp",
    });
    mounted = mountPanel();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Assets that use it"));

    clickButton(mounted!.container, "Show");
    await waitFor(() => expect(mocks.revealCredential).toHaveBeenCalledWith("c1"));
    await flush();
    expect(mounted!.container.textContent).toContain("Hides automatically in 15 s");
    expect(mounted!.container.textContent).not.toContain("in 15s");
  });

  it("states only the fact for an unreferenced credential, without redundant guidance", async () => {
    mocks.listCredentials.mockResolvedValue([{ ...CRED, usedBy: [] }]);
    mounted = mountPanel();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Assets that use it"));

    expect(mounted!.container.textContent).toContain("No assets use this credential.");
    expect(mounted!.container.textContent).not.toContain("改完值可以在这里确认");
  });
});
