/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, mount, setInputValue, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  remove: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    mountApi: {
      list: mocks.list,
      create: mocks.create,
      remove: mocks.remove,
    },
    systemApi: { platform: vi.fn().mockResolvedValue("windows") },
    sessionApi: {},
  };
});

import { registerDialogHandlers } from "../../ui/dialogs";
import { DialogHost } from "../../ui/DialogHost";
import { MountPanel } from "../../features/files/MountPanel";
import { useUi } from "../../app/store";
import { dialogLevelForKind } from "../../app/App";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.list.mockResolvedValue([
    { id: "m1", localPoint: "Z:", remote: "\\\\nas\\share", sessionId: "s1", managed: true, createdAt: 1 },
  ]);
  mocks.remove.mockResolvedValue(undefined);
  useUi.setState({ pushToast: mocks.toast, sessions: [], appDialog: null });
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

function mountPanelWithDialogHost(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        "div",
        null,
        createElement(MountPanel, { sessionId: "s1" }),
        createElement(DialogHost),
      ),
    ),
  );
}

describe("Mount disconnect confirmation (warning level)", () => {
  it("renders a warning alertdialog, cancel aborts", async () => {
    mounted = mountPanelWithDialogHost();
    await waitFor(() => expect(mounted!.container.textContent).toContain("nas"));

    clickButton(mounted!.container, "Unmount");
    await waitFor(() => expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull());
    const modal = mounted!.container.querySelector(".nx-modal")!;
    expect(modal.getAttribute("role")).toBe("alertdialog");
    expect(modal.querySelector(".nx-modal-body")?.textContent).toContain("Unmount Z:?");

    clickButton(modal, "Cancel");
    await waitFor(() => expect(mounted!.container.querySelector(".nx-modal")).toBeNull());
    expect(mocks.remove).not.toHaveBeenCalled();
  });

  it("confirm proceeds through the same warning dialog", async () => {
    mounted = mountPanelWithDialogHost();
    await waitFor(() => expect(mounted!.container.textContent).toContain("nas"));

    clickButton(mounted!.container, "Unmount");
    await waitFor(() => expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull());
    const modal = mounted!.container.querySelector(".nx-modal")!;
    expect(modal.getAttribute("role")).toBe("alertdialog");

    clickButton(modal, "OK");
    await waitFor(() => expect(mocks.remove).toHaveBeenCalledWith("Z:", "s1"));
  });

  it("a failed disconnect surfaces the real error with the standard prefix", async () => {
    mocks.remove.mockRejectedValueOnce(new Error("device busy"));
    mounted = mountPanelWithDialogHost();
    await waitFor(() => expect(mounted!.container.textContent).toContain("nas"));

    clickButton(mounted!.container, "Unmount");
    await waitFor(() => expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull());
    clickButton(mounted!.container.querySelector(".nx-modal")!, "OK");
    await waitFor(() => expect(mocks.remove).toHaveBeenCalledWith("Z:", "s1"));
    expect(mocks.toast).toHaveBeenCalledWith("error", "Failed to unmount Z:: device busy. Make sure no program is using the mount point, then try again.");
  });

  it("passes optional mount credentials only to create and clears them after success", async () => {
    mocks.create.mockResolvedValue({ id: "m2", localPoint: "Z:", remote: "\\\\nas\\share", sessionId: "s1", managed: true, createdAt: 2 });
    mounted = mountPanelWithDialogHost();
    await waitFor(() => expect(mounted!.container.textContent).toContain("nas"));

    setInputValue(mounted!.container.querySelector('input[aria-label="Local mount point"]')!, " Z: ");
    setInputValue(mounted!.container.querySelector('input[aria-label="Remote path"]')!, " \\\\nas\\share ");
    clickButton(mounted!.container, "Use different credentials (optional)");
    setInputValue(mounted!.container.querySelector('input[aria-label="Mount username (optional)"]')!, "alice");
    setInputValue(mounted!.container.querySelector('input[aria-label="Mount password (optional)"]')!, "mount-secret");
    clickButton(mounted!.container, "Mount");

    await waitFor(() => expect(mocks.create).toHaveBeenCalledWith({
      sessionId: "s1",
      remotePath: "\\\\nas\\share",
      localPoint: "Z:",
      username: "alice",
      password: "mount-secret",
    }));
    clickButton(mounted!.container, "Use different credentials (optional)");
    expect(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Mount password (optional)"]')?.value).toBe("");
    expect(mounted!.container.textContent).not.toContain("mount-secret");
  });
});
