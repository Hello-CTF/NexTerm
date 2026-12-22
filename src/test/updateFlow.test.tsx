/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { clickButton, deferred, flush, flushUntil, mount, type MountedView } from "./features/reactTestUtils";
import type { UpdateResultDto, UpdateStatusDto } from "../ipc/types";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    check: vi.fn(),
    install: vi.fn(),
    restart: vi.fn(),
    state: vi.fn(),
    progressHandlers: [] as Array<(payload: unknown) => void>,
  };
});

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    appUpdateApi: { check: mocks.check, install: mocks.install, restart: mocks.restart, state: mocks.state },
  };
});

vi.mock("../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/events")>();
  return {
    ...actual,
    listenEvent: (event: string, handler: (payload: unknown) => void) => {
      if (event === actual.EVENTS.updateProgress) {
        mocks.progressHandlers.push(handler);
        return Promise.resolve(() => {
          const index = mocks.progressHandlers.indexOf(handler);
          if (index >= 0) mocks.progressHandlers.splice(index, 1);
        });
      }
      return Promise.resolve(() => {});
    },
  };
});

import { UpdateCard } from "../features/settings/UpdateCard";
import { UpdateBanner } from "../app/UpdateBanner";
import { acquireProgressListener, updateVerdict, useUpdateStore } from "../app/useUpdate";
import { useUi } from "../app/store";
import { applyLocale } from "../i18n";
import { applyEnglish } from "./english";

function makeStatus(patch: Partial<UpdateStatusDto> = {}): UpdateStatusDto {
  return {
    available: true,
    currentVersion: "0.2.2",
    version: "0.3.0",
    notes: "",
    prerelease: false,
    assetName: "nexterm-desktop_linux_amd64_0.3.0.deb",
    assetSize: 8 << 20,
    canInstall: true,
    unavailableReason: "",
    ...patch,
  };
}

// Some tests replace the restart action; every test starts with the real one.
const realRestart = useUpdateStore.getState().restart;

function resetUpdateStore(): void {
  useUpdateStore.setState({
    restart: realRestart,
    status: null,
    checking: false,
    checkError: null,
    install: { active: false, phase: null, transferred: 0, total: 0, error: null, taskId: null },
    readyVersion: null,
    restarting: false,
    restartError: null,
    restartFailure: null,
    readyApplied: false,
    skippedVersion: null,
    dismissedVersion: null,
    restartDeferred: false,
    remindedVersion: null,
  });
}

function emitProgress(payload: unknown): void {
  for (const handler of [...mocks.progressHandlers]) handler(payload);
}

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  mocks.state.mockResolvedValue({ phase: "idle", version: "", taskId: "", transferred: 0, total: 0, error: "", readyVersion: "" });
  document.body.replaceChildren();
  window.localStorage.clear();
  resetUpdateStore();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("updateVerdict three states and separation of available/canInstall", () => {
  it("up to date: available=false and no unavailable reason", () => {
    expect(
      updateVerdict({
        status: makeStatus({ available: false, version: "", assetName: "", assetSize: 0 }),
        checking: false,
        checkError: null,
      }),
    ).toBe("uptodate");
  });

  it("update available but not installable: available=true and canInstall=false", () => {
    expect(
      updateVerdict({ status: makeStatus({ canInstall: false }), checking: false, checkError: null }),
    ).toBe("unavailable");
  });

  it("check failed: transport error thrown", () => {
    expect(
      updateVerdict({ status: null, checking: false, checkError: "network unreachable" }),
    ).toBe("check-failed");
  });

  it("check failed: backend degradation reported in unavailableReason", () => {
    expect(
      updateVerdict({
        status: makeStatus({
          available: false,
          version: "",
          assetName: "",
          assetSize: 0,
          unavailableReason: "Failed to check for updates: connection timed out",
        }),
        checking: false,
        checkError: null,
      }),
    ).toBe("check-failed");
  });

  it("external channel: platforms that update elsewhere are not a failed check", () => {
    expect(
      updateVerdict({
        status: makeStatus({ available: false, version: "", assetName: "", assetSize: 0, canInstall: false, channel: "app-store" }),
        checking: false,
        checkError: null,
      }),
    ).toBe("external");
  });

  it("idle and checking states", () => {
    expect(updateVerdict({ status: null, checking: false, checkError: null })).toBe("idle");
    expect(updateVerdict({ status: null, checking: true, checkError: null })).toBe("checking");
  });
});

describe("UpdateCard check flow", () => {
  it("shows current and new versions, with an install button when installation is available on desktop", async () => {
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateCard));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Current version v0.2.2");
    expect(text).toContain("New version v0.3.0 available");
    expect(text).toContain("Update available");
    expect(text).not.toContain("cannot be installed");
    expect(
      [...mounted.container.querySelectorAll("button")].some(
        (b) => b.textContent?.trim() === "Download update",
      ),
    ).toBe(true);
  });

  it("update available but not installable: explains the reason and hides the install button", async () => {
    useUpdateStore.setState({
      status: makeStatus({ canInstall: false, unavailableReason: "No installer for this platform" }),
    });
    mounted = mount(createElement(UpdateCard));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Update available · cannot be installed");
    expect(text).toContain("No installer for this platform");
    expect(
      [...mounted.container.querySelectorAll("button")].some(
        (b) => b.textContent?.trim() === "Download update",
      ),
    ).toBe(false);
  });

  it("offers the APK on Android as an available update without an install button", () => {
    const downloadUrl = "https://github.com/Hello-CTF/NexTerm/releases/download/v2.0.1/nexterm-desktop_android_arm64_2.0.1.apk";
    useUpdateStore.setState({
      status: makeStatus({
        version: "2.0.1", canInstall: false, assetName: "nexterm-desktop_android_arm64_2.0.1.apk", downloadUrl,
        unavailableReason: "Android does not install updates inside the app. Download the APK and open it to update.",
      }),
    });
    mounted = mount(createElement(UpdateCard));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("New version v2.0.1 available");
    expect(text).toContain("Download the APK and open it to update.");
    expect(text).not.toContain("cannot be installed");
    const links = [...mounted.container.querySelectorAll<HTMLAnchorElement>(`a[href="${downloadUrl}"]`)];
    expect(links.map((link) => link.textContent?.trim())).toEqual(["Download APK"]);
    expect([...mounted.container.querySelectorAll("button")].map((b) => b.textContent?.trim())).not.toContain("Download update");
  });

  it("shows check failure reasons and succeeds when immediate check is retried", async () => {
    mocks.check.mockRejectedValueOnce(new Error("network unreachable"));
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Check now");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Check failed"));
    expect(mounted.container.textContent).toContain("network unreachable");

    mocks.check.mockResolvedValue(makeStatus({ available: false, version: "", assetName: "", assetSize: 0 }));
    clickButton(mounted.container, "Check now");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Up to date"));
    expect(mocks.check).toHaveBeenCalledTimes(2);
  });

  it.each([
    ["app-store", "TestFlight"],
    ["release", "Releases"],
  ])("explains the %s update channel instead of reporting a failure", async (channel, hint) => {
    mocks.check.mockResolvedValue(
      makeStatus({ available: false, version: "", assetName: "", assetSize: 0, canInstall: false, channel }),
    );
    mounted = mount(createElement(UpdateCard));
    await act(async () => {
      await useUpdateStore.getState().check();
    });
    await flushUntil(() => (mounted?.container.textContent ?? "").includes(hint));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("In-app updates are not supported");
    expect(text).not.toContain("Check failed");
    expect([...mounted.container.querySelectorAll("button")].some((b) => b.textContent?.includes("Check now"))).toBe(false);
  });

  it("disables the button and shows checking state while a check is in flight", async () => {
    const pending = deferred<UpdateStatusDto>();
    mocks.check.mockReturnValue(pending.promise);
    mounted = mount(createElement(UpdateCard));
    const button = clickButton(mounted.container, "Check now");
    await flush();
    expect(button.disabled).toBe(true);
    expect(mounted.container.textContent).toContain("Checking");
    pending.resolve(makeStatus());
    await flushUntil(() => !button.disabled);
  });
});

describe("UpdateCard installation flow", () => {
  it("renders download percentage from total and uses indeterminate progress when total is missing", async () => {
    const pending = deferred<UpdateResultDto>();
    mocks.install.mockReturnValue(pending.promise);
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Download update");
    expect(mocks.install).toHaveBeenCalledWith("0.3.0");

    act(() => {
      emitProgress({ taskId: "t1", phase: "download", transferred: 1 << 20, total: 8 << 20, done: false });
    });
    await flushUntil(
      () =>
        mounted?.container
          .querySelector('[role="progressbar"]')
          ?.getAttribute("aria-valuenow") === "13",
    );
    expect(mounted.container.textContent).toContain("Downloading");

    act(() => {
      emitProgress({ taskId: "t1", phase: "install", transferred: 0, total: 0, done: false });
    });
    await flushUntil(
      () =>
        mounted?.container.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow") ===
        null,
    );
    expect(mounted.container.textContent).toContain("Installing");
    expect(mounted.container.textContent).toContain("Please wait");
    expect(mounted.container.textContent).not.toContain("amount unknown");

    pending.resolve({ ready: true, installed: false, restarted: false, version: "0.3.0", unavailableReason: "" });
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("v0.3.0 has been downloaded"));
  });

  it("shows installation failure reasons and calls install again on retry", async () => {
    mocks.install.mockRejectedValueOnce(new Error("disk full"));
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Download update");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Install failed"));
    expect(mounted.container.textContent).toContain("disk full");

    mocks.install.mockResolvedValueOnce({
      ready: true,
      installed: false,
      restarted: false,
      version: "0.3.0",
      unavailableReason: "",
    });
    clickButton(mounted.container, "Retry");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("v0.3.0 has been downloaded"));
    expect(mocks.install).toHaveBeenCalledTimes(2);
  });

  it("does not repeat a failure in a toast while the update card shows it", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    const fail = (error: string) => act(() => useUpdateStore.setState((state) => ({ install: { ...state.install, error } })));
    mounted = mount(createElement("div", null, createElement("div", { id: "settings-update" }, createElement(UpdateCard)), createElement(UpdateBanner, { onOpenSettings: vi.fn() })));
    const card = document.getElementById("settings-update")!;
    card.getBoundingClientRect = () => ({ left: 0, right: 300, top: 100, bottom: 500, width: 300, height: 400, x: 0, y: 100, toJSON: () => ({}) });
    fail("no space left on device");
    expect(card.textContent).toContain("no space left on device");
    expect(toast).not.toHaveBeenCalled();
    // Out of sight (another settings group, or scrolled away), the toast reports it.
    card.getBoundingClientRect = () => ({ left: 0, right: 0, top: 0, bottom: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}) });
    fail("network unreachable");
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("reports a failed install once, from the install result rather than the progress event", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    const pending = deferred<UpdateResultDto>();
    mocks.install.mockReturnValue(pending.promise);
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement("div", null, createElement(UpdateCard), createElement(UpdateBanner, { onOpenSettings: vi.fn() })));
    clickButton(mounted.container, "Download update");
    act(() => {
      emitProgress({ taskId: "t1", phase: "verify", transferred: 8, total: 8, done: false });
    });
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Verifying"));
    act(() => {
      emitProgress({ taskId: "t1", phase: "verify", transferred: 8, total: 8, done: true, error: "raw checksum mismatch" });
    });
    await flush();
    expect(toast).not.toHaveBeenCalled();
    pending.reject(new Error("SHA-256 verification failed"));
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Install failed"));
    expect(mounted.container.textContent).toContain("SHA-256 verification failed");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(toast).toHaveBeenCalledWith("error", "Update installation failed: SHA-256 verification failed");
  });

  it("refreshes the status before a retry so a newer release replaces the failed one", async () => {
    mocks.install.mockRejectedValueOnce(new Error("pending version 0.3.0 does not match the latest version 0.3.1"));
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Download update");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Install failed"));

    mocks.check.mockResolvedValue(makeStatus({ version: "0.3.1" }));
    mocks.install.mockResolvedValueOnce({ ready: true, installed: false, restarted: false, version: "0.3.1", unavailableReason: "" });
    clickButton(mounted.container, "Retry");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("v0.3.1 has been downloaded"));
    expect(mocks.check).toHaveBeenCalledTimes(1);
    expect(mocks.install).toHaveBeenLastCalledWith("0.3.1");
  });

  it("keeps the install waiting for a restart and explains what a restart ends", async () => {
    mocks.install.mockResolvedValue({ ready: true, installed: false, restarted: false, version: "0.3.0", unavailableReason: "" });
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateCard));
    expect(mounted.container.textContent).toContain("doesn't restart on its own");
    clickButton(mounted.container, "Download update");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("v0.3.0 has been downloaded"));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("temporary terminals end");
    expect(text).toContain("persistent terminals keep running");
    expect(text).not.toContain("resume");
    expect(mocks.restart).not.toHaveBeenCalled();
  });

  it("prompts for restart after installation and shows restart failure reasons", async () => {
    mocks.restart.mockResolvedValue({ restarted: false, version: "", unavailableReason: "Unable to determine current executable path" });
    mocks.state.mockResolvedValue({ phase: "ready", version: "0.3.0", taskId: "", transferred: 0, total: 0, error: "", readyVersion: "0.3.0" });
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement(UpdateCard));
    expect(mounted.container.textContent).toContain("installed on restart");
    clickButton(mounted.container, "Restart and install now");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Unable to determine current executable path"));
    expect(mocks.restart).toHaveBeenCalledTimes(1);
  });
});

describe("UpdateBanner desktop banner", () => {
  it("shows version and entry point for available updates; closing hides it for this launch without skipping", async () => {
    useUpdateStore.setState({ status: makeStatus() });
    const onOpenSettings = vi.fn();
    mounted = mount(createElement(UpdateBanner, { onOpenSettings }));
    const banner = mounted.container.querySelector('[aria-label="Software update"]');
    expect(banner?.textContent).toContain("v0.3.0");
    expect(banner?.textContent).toContain("Current v0.2.2");

    clickButton(mounted.container, "View update");
    expect(onOpenSettings).toHaveBeenCalledTimes(1);

    act(() => {
      mounted?.container.querySelector<HTMLButtonElement>(`[aria-label="Don't remind me again until next launch"]`)?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });
    await flush();
    expect(mounted.container.querySelector('[aria-label="Software update"]')).toBeNull();
    expect(window.localStorage.getItem("nexterm.update.v1")).toBeNull();
    expect(useUpdateStore.getState().skippedVersion).toBeNull();

    act(() => {
      useUpdateStore.setState({ status: makeStatus({ version: "0.3.1" }) });
    });
    await flush();
    expect(mounted.container.querySelector('[aria-label="Software update"]')?.textContent).toContain("v0.3.1");
  });

  it("offers a later restart that hides the restart banner", async () => {
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    expect(mounted.container.textContent).toContain("installs on restart");
    clickButton(mounted.container, "Later");
    await flush();
    expect(mounted.container.querySelector('[aria-label="Software update"]')).toBeNull();
    expect(mocks.restart).not.toHaveBeenCalled();
  });

  it("hides the banner for skipped versions", async () => {
    useUpdateStore.setState({ status: makeStatus(), skippedVersion: "0.3.0" });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    expect(mounted.container.querySelector('[aria-label="Software update"]')).toBeNull();
  });

  it("shows progress during installation and uses indeterminate progress when total is missing", async () => {
    useUpdateStore.setState({
      status: makeStatus(),
      install: {
        active: true,
        phase: "download",
        transferred: 4 << 20,
        total: 8 << 20,
        error: null,
        taskId: "t1",
      },
    });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    expect(mounted.container.textContent).toContain("Downloading");
    expect(mounted.container.textContent).toContain("v0.3.0");
    expect(
      mounted.container.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow"),
    ).toBe("50");
    expect(mounted.container.textContent).toContain("50%");

    act(() => {
      useUpdateStore.setState({
        install: {
          active: true,
          phase: "install",
          transferred: 0,
          total: 0,
          error: null,
          taskId: "t1",
        },
      });
    });
    await flush();
    expect(mounted.container.textContent).toContain("Installing");
    expect(mounted.container.textContent).toContain("Please wait");
    expect(mounted.container.textContent).not.toContain("amount unknown");
    expect(
      mounted.container.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow"),
    ).toBeNull();
  });

  it("shows an error toast when installation fails", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    act(() => {
      useUpdateStore.setState({
        install: {
          active: false,
          phase: null,
          transferred: 0,
          total: 0,
          error: "disk full",
          taskId: null,
        },
      });
    });
    await flush();
    expect(toast).toHaveBeenCalledWith("error", "Update installation failed: disk full");
  });

  it("hides the banner when there is no update and shows the restart view after installation", async () => {
    useUpdateStore.setState({ status: makeStatus({ available: false, version: "" }) });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    expect(mounted.container.querySelector('[aria-label="Software update"]')).toBeNull();

    const restart = vi.fn();
    act(() => {
      useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0", restart });
    });
    await flush();
    const banner = mounted.container.querySelector('[aria-label="Software update"]');
    expect(banner).not.toBeNull();
    expect(banner!.textContent).toContain("v0.3.0 downloaded");
    expect(banner!.textContent).toContain("installs on restart");
    clickButton(mounted.container, "Restart and install now");
    expect(restart).toHaveBeenCalled();
  });
});

describe("UpdateCard release details", () => {
  it("shows release notes collapsed, the release page link and an explicit skip", async () => {
    useUpdateStore.setState({
      status: makeStatus({ notes: "## Fixes\n- faster", releaseUrl: "https://github.com/Hello-CTF/NexTerm/releases/tag/v0.3.0" }),
    });
    mounted = mount(createElement(UpdateCard));
    const details = mounted.container.querySelector<HTMLDetailsElement>('[data-testid="update-notes"]');
    expect(details?.open).toBe(false);
    expect(details?.textContent).toContain("faster");
    const link = [...mounted.container.querySelectorAll("a")].find((a) => a.textContent === "GitHub release page");
    expect(link?.getAttribute("href")).toBe("https://github.com/Hello-CTF/NexTerm/releases/tag/v0.3.0");

    clickButton(mounted.container, "Skip this version");
    await flush();
    expect(window.localStorage.getItem("nexterm.update.v1")).toBe("0.3.0");
    expect(mounted.container.textContent).toContain("This version was skipped");
    clickButton(mounted.container, "Resume reminders");
    await flush();
    expect(window.localStorage.getItem("nexterm.update.v1")).toBeNull();
  });

  it("links the package when the app cannot install it and notes a release still uploading", async () => {
    useUpdateStore.setState({
      status: makeStatus({
        canInstall: false,
        unavailableReason: "The installation directory /usr/bin is not writable, so the app cannot update itself. Download the new .deb package and install it with the system package manager",
        downloadUrl: "https://example.invalid/nexterm-desktop_linux_amd64_0.3.0.deb",
        pendingVersion: "0.4.0",
      }),
    });
    mounted = mount(createElement(UpdateCard));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("/usr/bin is not writable");
    expect(text).toContain("v0.4.0 has been released");
    const link = [...mounted.container.querySelectorAll("a")].find((a) => a.textContent === "Download installer");
    expect(link?.getAttribute("href")).toBe("https://example.invalid/nexterm-desktop_linux_amd64_0.3.0.deb");
    expect(
      [...mounted.container.querySelectorAll("button")].some((b) => b.textContent?.trim() === "Download update"),
    ).toBe(false);
  });

  it("translates backend reasons like errors", async () => {
    applyLocale("zh-CN", {}, { "No installer for this platform": "当前平台没有安装包" });
    try {
      useUpdateStore.setState({ status: makeStatus({ canInstall: false, unavailableReason: "No installer for this platform" }) });
      mounted = mount(createElement(UpdateCard));
      expect(mounted.container.textContent).toContain("当前平台没有安装包");
    } finally {
      applyEnglish();
    }
  });
});

describe("install only at restart", () => {
  it("installs nothing when the download completes and applies the package on Restart and install now", async () => {
    mocks.install.mockResolvedValue({ ready: true, installed: false, restarted: false, version: "0.3.0", unavailableReason: "" });
    mocks.restart.mockResolvedValue({ ready: false, installed: true, restarted: true, version: "0.3.0", unavailableReason: "" });
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Download update");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("v0.3.0 has been downloaded and will be installed on restart"));
    expect(mocks.restart).not.toHaveBeenCalled();
    clickButton(mounted.container, "Restart and install now");
    await flushUntil(() => mocks.restart.mock.calls.length === 1);
  });

  it("drops the restart offer when the restart refuses a changed package", async () => {
    mocks.restart.mockResolvedValue({ installed: false, restarted: false, version: "", unavailableReason: "The downloaded update package failed verification and was discarded; download it again: x" });
    mocks.state.mockResolvedValue({ phase: "failed", version: "0.3.0", taskId: "", transferred: 0, total: 0, error: "The downloaded update package failed verification", readyVersion: "" });
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Restart and install now");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("failed verification"));
    await flushUntil(() => useUpdateStore.getState().readyVersion === null);
    expect([...mounted.container.querySelectorAll("button")].some((b) => b.textContent?.trim() === "Download update")).toBe(true);
  });

  it("says nothing was installed when applying the package fails, and reports it once", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    const pending = deferred<UpdateResultDto>();
    mocks.restart.mockReturnValue(pending.promise);
    mocks.state
      .mockResolvedValueOnce({ phase: "install", version: "0.3.0", taskId: "a1", transferred: 0, total: 0, error: "", readyVersion: "0.3.0" })
      .mockResolvedValue({ phase: "failed", version: "0.3.0", taskId: "a1", transferred: 0, total: 0, error: "disk full", readyVersion: "0.3.0" });
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement("div", null, createElement(UpdateCard), createElement(UpdateBanner, { onOpenSettings: vi.fn() })));
    const release = acquireProgressListener();
    await flushUntil(() => mocks.progressHandlers.length > 0);
    clickButton(mounted.container.querySelector("section")!, "Restart and install now");
    act(() => {
      emitProgress({ taskId: "a1", phase: "install", transferred: 0, total: 0, done: false });
    });
    await flushUntil(() => useUpdateStore.getState().install.active);
    act(() => {
      emitProgress({ taskId: "a1", phase: "install", transferred: 0, total: 0, done: true, error: "disk full" });
    });
    pending.resolve({ failure: "apply", installed: false, restarted: false, version: "", unavailableReason: "disk full" });
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Update not installed: disk full"));
    await flush();
    expect(mounted.container.textContent).not.toContain("Restart failed");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(toast).toHaveBeenCalledWith("error", "Update not installed: disk full");
    release();
  });

  it("offers only a relaunch once the restart installed the update but could not reopen the app", async () => {
    mocks.restart.mockResolvedValue({ failure: "relaunch", installed: true, restarted: false, version: "0.3.0", unavailableReason: "Restart failed: spawn" });
    mocks.state.mockResolvedValue({ phase: "installed", version: "0.3.0", taskId: "", transferred: 0, total: 0, error: "", readyVersion: "" });
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Restart and install now");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("v0.3.0 is installed. Restart the app to apply it."));
    expect(mounted.container.textContent).toContain("Quit and reopen the app manually");
    expect(mounted.container.textContent).not.toContain("will be installed on restart");
    expect([...mounted.container.querySelectorAll("button")].some((b) => b.textContent?.trim() === "Restart now")).toBe(true);
  });

  it("toasts why a restart from the banner discarded the package, even though the offer disappears", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    mocks.restart.mockResolvedValue({ failure: "apply", installed: false, restarted: false, version: "", unavailableReason: "The downloaded update package failed verification and was discarded; download it again: x" });
    mocks.state.mockResolvedValue({ phase: "failed", version: "0.3.0", taskId: "", transferred: 0, total: 0, error: "x", readyVersion: "" });
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    clickButton(mounted.container, "Restart and install now");
    await flushUntil(() => useUpdateStore.getState().readyVersion === null);
    await flushUntil(() => toast.mock.calls.length === 1);
    expect(toast).toHaveBeenCalledWith("error", "Update not installed: The downloaded update package failed verification and was discarded; download it again: x");
    expect(mounted.container.textContent).toContain("New version available");
  });

  it("does not tell the user to quit when a restart was refused without installing anything", async () => {
    mocks.restart.mockResolvedValue({ installed: false, restarted: false, version: "", unavailableReason: "An update is being installed; wait for it to finish before restarting" });
    mocks.state.mockResolvedValue({ phase: "ready", version: "0.3.0", taskId: "", transferred: 0, total: 0, error: "", readyVersion: "0.3.0" });
    useUpdateStore.setState({ status: makeStatus(), readyVersion: "0.3.0" });
    mounted = mount(createElement(UpdateCard));
    clickButton(mounted.container, "Restart and install now");
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("Update not installed: An update is being installed"));
    expect(mounted.container.textContent).not.toContain("Quit and reopen");
  });

  it("disables the restart while a download runs", async () => {
    useUpdateStore.setState({
      status: makeStatus({ version: "0.3.1" }),
      readyVersion: "0.3.0",
      install: { active: true, phase: "download", transferred: 1, total: 8, error: null, taskId: "t1" },
    });
    mounted = mount(createElement(UpdateCard));
    const button = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Restart and install now");
    expect(button?.disabled).toBe(true);
  });

  it("names an old release without this platform's package neutrally", async () => {
    useUpdateStore.setState({ status: makeStatus({ incompleteVersion: "0.4.0" }) });
    mounted = mount(createElement(UpdateCard));
    expect(mounted.container.textContent).toContain("v0.4.0 has no installer for this platform");
    expect(mounted.container.textContent).not.toContain("still uploading");
  });

  it("picks up an install it does not know about from the first progress event", async () => {
    mocks.state.mockResolvedValueOnce({ phase: "download", version: "0.3.0", taskId: "t5", transferred: 4, total: 8, error: "", readyVersion: "" });
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    // A listener exists while another holder keeps it, as when an event arrives after a reload.
    const release = acquireProgressListener();
    await flushUntil(() => mocks.progressHandlers.length > 0);
    act(() => {
      emitProgress({ taskId: "t5", phase: "download", transferred: 4, total: 8, done: false });
    });
    await flushUntil(() => useUpdateStore.getState().install.active);
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("50%"));
    release();
  });
});

describe("install state recovery after a reload", () => {
  it("resumes a running install and settles it from the backend state", async () => {
    mocks.state.mockResolvedValueOnce({
      phase: "download", version: "0.3.0", taskId: "t9", transferred: 2, total: 8, error: "", readyVersion: "",
    });
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    await act(async () => {
      await useUpdateStore.getState().syncInstallState();
    });
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("25%"));
    await flushUntil(() => mocks.progressHandlers.length > 0);

    mocks.state.mockResolvedValueOnce({
      phase: "ready", version: "0.3.0", taskId: "t9", transferred: 0, total: 0, error: "", readyVersion: "0.3.0",
    });
    act(() => {
      emitProgress({ taskId: "t9", phase: "install", transferred: 0, total: 0, done: true });
    });
    await flushUntil(() => (mounted?.container.textContent ?? "").includes("installs on restart"));
    expect(useUpdateStore.getState().readyVersion).toBe("0.3.0");
    expect(useUpdateStore.getState().install.active).toBe(false);
    expect(mocks.progressHandlers.length).toBe(0);
  });

  it("reports a recovered install that fails, but not an old failure on the next reload", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    const failed = { phase: "failed", version: "0.3.0", taskId: "t9", transferred: 0, total: 0, error: "disk full", readyVersion: "" };
    mocks.state.mockResolvedValueOnce(failed);
    useUpdateStore.setState({ status: makeStatus() });
    mounted = mount(createElement(UpdateBanner, { onOpenSettings: vi.fn() }));
    await act(async () => {
      await useUpdateStore.getState().syncInstallState();
    });
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(useUpdateStore.getState().install.error).toBeNull();

    mocks.state.mockResolvedValueOnce({ ...failed, phase: "download", error: "", transferred: 1, total: 8 });
    await act(async () => {
      await useUpdateStore.getState().syncInstallState();
    });
    mocks.state.mockResolvedValueOnce(failed);
    act(() => {
      emitProgress({ taskId: "t9", phase: "download", transferred: 1, total: 8, done: true, error: "disk full" });
    });
    await flushUntil(() => toast.mock.calls.length === 1);
    expect(toast).toHaveBeenCalledWith("error", "Update installation failed: disk full");
  });
});
