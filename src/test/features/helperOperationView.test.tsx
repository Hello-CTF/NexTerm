/** @vitest-environment jsdom */

import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  HelperOperationView,
  type HelperOperationViewProps,
} from "../../features/terminal/HelperOperationView";
import { click, flush, mount, type MountedView } from "./reactTestUtils";

const clipboard = vi.hoisted(() => ({ copyText: vi.fn() }));
vi.mock("../../ui/clipboard", () => clipboard);

function buttonByLabel(container: ParentNode, label: string): HTMLButtonElement {
  const button = container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
  if (!button) throw new Error(`Button not found: ${label}`);
  return button;
}

function liveText(container: ParentNode): string[] {
  return [...container.querySelectorAll('[aria-live="polite"]')].map((node) => node.textContent ?? "");
}

const LOCAL_SHA = "a".repeat(64);
const RUNNING_SHA = "b".repeat(64);
const OFFLINE_SHA = "c".repeat(64);

let mounted: MountedView | undefined;

beforeEach(() => {
  document.body.replaceChildren();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  document.body.replaceChildren();
});

function renderView(props: Partial<HelperOperationViewProps> = {}): MountedView {
  mounted = mount(<HelperOperationView stage="discover" {...props} />);
  return mounted;
}

function buttonByText(container: ParentNode, text: string): HTMLButtonElement {
  const button = [...container.querySelectorAll("button")].find(
    (candidate) => candidate.textContent?.trim() === text,
  );
  if (!button) throw new Error(`Button not found: ${text}`);
  return button;
}

function definition(container: ParentNode, term: string): string {
  const element = [...container.querySelectorAll("dt")].find(
    (candidate) => candidate.textContent?.trim() === term,
  );
  if (!element) throw new Error(`Definition term not found: ${term}`);
  const value = element.nextElementSibling;
  return (value?.querySelector("[data-value]") ?? value)?.textContent?.trim() ?? "";
}

function terms(container: ParentNode): string[] {
  return [...container.querySelectorAll("dt")].map((node) => node.textContent?.trim() ?? "");
}

function differs(container: ParentNode, term: string): boolean {
  const element = [...container.querySelectorAll("dt")].find(
    (candidate) => candidate.textContent?.trim() === term,
  );
  if (!element) throw new Error(`Definition term not found: ${term}`);
  return element.parentElement?.getAttribute("data-differs") === "true";
}

function statusText(container: ParentNode): string {
  return container.querySelector('[role="status"], [role="alert"]')?.textContent?.trim() ?? "";
}

const IDENTICAL = {
  known: true,
  release: "1.2.9",
  commit: "b3fe0b57c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6",
  protocol: 2,
  sha256: "f".repeat(64),
};

function sectionByLabel(container: ParentNode, label: string): HTMLElement {
  const section = [...container.querySelectorAll("section")].find(
    (candidate) => candidate.getAttribute("aria-label") === label,
  );
  if (!section) throw new Error(`Section not found: ${label}`);
  return section;
}

function keyDown(target: Element, key: string): KeyboardEvent {
  const event = new KeyboardEvent("keydown", {
    key,
    bubbles: true,
    cancelable: true,
  });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

describe("HelperOperationView", () => {
  it("exposes stage, reason, attempt and deadline through labelled status semantics", () => {
    const view = renderView({
      stage: "upload",
      reason: "SFTP 不可用，改用 exec",
      attempt: 2,
      maxAttempts: 3,
      deadline: "2026-10-22T11:10:00.000Z",
    });

    const region = view.container.querySelector("section");
    const headingId = region?.getAttribute("aria-labelledby") ?? "";
    expect(document.getElementById(headingId)?.textContent).toBe("Persistent terminal component");
    expect(view.container.querySelector('[role="status"]')).not.toBeNull();
    expect(view.container.querySelector("details")?.open).toBe(false);
    expect([...view.container.querySelectorAll("dt")].every((node) => node.closest("details"))).toBe(true);
    expect(statusText(view.container)).toBe("Upload persistent terminal component");
    expect(definition(view.container, "Reason")).toBe("SFTP 不可用，改用 exec");
    expect(definition(view.container, "Attempts")).toBe("2/3");
    expect(definition(view.container, "Deadline")).toBe("2026-10-22T11:10:00.000Z");
  });

  it("shows differing versions side by side, marking only the fields that differ", () => {
    const view = renderView({
      localVersion: {
        known: true,
        release: "v1.4.0",
        commit: "local-commit",
        protocol: 7,
        sha256: LOCAL_SHA,
      },
      runningVersion: {
        known: true,
        release: "v1.3.9",
        commit: "running-commit",
        protocol: "7",
        sha256: RUNNING_SHA,
      },
      compatibility: "compatible",
    });

    const local = sectionByLabel(view.container, "Built-in version on this computer");
    expect(definition(local, "Release version")).toBe("v1.4.0");
    expect(definition(local, "Submit")).toBe("local-commit");
    expect(definition(local, "Protocol")).toBe("7");
    expect(definition(local, "SHA-256")).toBe(LOCAL_SHA);

    const running = sectionByLabel(view.container, "Version running on the host");
    expect(definition(running, "Release version")).toBe("v1.3.9");
    expect(definition(running, "Submit")).toBe("running-commit");
    expect(definition(running, "Protocol")).toBe("7");
    expect(definition(running, "SHA-256")).toBe(RUNNING_SHA);
    for (const section of [local, running]) {
      expect(differs(section, "Release version")).toBe(true);
      expect(differs(section, "Submit")).toBe(true);
      expect(differs(section, "SHA-256")).toBe(true);
      expect(differs(section, "Protocol")).toBe(false);
    }
    expect(local.querySelectorAll("[data-differs]")).toHaveLength(3);
    expect(view.container.textContent).toContain("协议兼容，可继续使用。");
    expect(view.container.textContent).not.toContain("有可用更新");
  });

  it("compares a device agent with this app's version without flagging the digest only the agent has", () => {
    const view = renderView({
      deviceAgent: true,
      localVersion: { known: true, release: "1.4.3", commit: "app-commit", protocol: 7 },
      runningVersion: { known: true, release: "1.4.2", commit: "agent-commit", protocol: 7, sha256: RUNNING_SHA },
      compatibility: "compatible",
    });

    expect(() => sectionByLabel(view.container, "Built-in version on this computer")).toThrow();
    const local = sectionByLabel(view.container, "This NexTerm version");
    const running = sectionByLabel(view.container, "Device agent version");
    expect(definition(local, "Release version")).toBe("1.4.3");
    expect(definition(running, "Release version")).toBe("1.4.2");
    expect(differs(local, "Release version")).toBe(true);
    expect(differs(running, "SHA-256")).toBe(false);
    expect(differs(local, "Protocol")).toBe(false);
  });

  it("offers copy buttons for differing commits and digests and announces the result", async () => {
    clipboard.copyText.mockReset().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("denied"));
    const view = renderView({
      localVersion: { known: true, release: "1.3.0", commit: "local-commit", protocol: 2, sha256: LOCAL_SHA },
      runningVersion: { known: true, release: "1.2.9", commit: "running-commit", protocol: 2, sha256: RUNNING_SHA },
      compatibility: "compatible",
    });
    const local = sectionByLabel(view.container, "Built-in version on this computer");
    const running = sectionByLabel(view.container, "Version running on the host");
    expect(local.querySelectorAll("button")).toHaveLength(2);
    expect(running.querySelectorAll("button")).toHaveLength(2);

    click(buttonByLabel(local, "复制本机内置版本的提交"));
    await flush();
    expect(clipboard.copyText).toHaveBeenCalledWith("local-commit");
    expect(liveText(local)).toContain("已复制本机内置版本的提交");

    click(buttonByLabel(running, "复制主机上运行的版本的SHA-256"));
    await flush();
    expect(clipboard.copyText).toHaveBeenLastCalledWith(RUNNING_SHA);
    expect(liveText(running)).toContain("复制主机上运行的版本的SHA-256失败");
    expect(buttonByLabel(running, "复制主机上运行的版本的SHA-256").textContent).toBe("Copy failed");
  });

  it("announces a repeated copy of the same value again and clears the announcement afterwards", async () => {
    vi.useFakeTimers();
    clipboard.copyText.mockReset().mockResolvedValue(undefined);
    const view = renderView({ stage: "ready", localVersion: IDENTICAL, runningVersion: IDENTICAL, compatibility: "compatible" });
    const version = sectionByLabel(view.container, "Component version");
    const copyCommit = buttonByLabel(version, "复制提交");

    click(copyCommit);
    await flush();
    expect(liveText(version)).toContain("已复制提交");

    click(copyCommit);
    expect(liveText(version)).not.toContain("已复制提交");
    await flush();
    expect(liveText(version)).toContain("已复制提交");
    expect(clipboard.copyText).toHaveBeenCalledTimes(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(liveText(version)).not.toContain("已复制提交");
    expect(copyCommit.textContent).toBe("Copy");
    vi.useRealTimers();
  });

  it("renders identical local and running versions once, with full identifiers behind a detail", () => {
    const view = renderView({
      stage: "ready",
      localVersion: IDENTICAL,
      runningVersion: { ...IDENTICAL, release: "v1.2.9", protocol: "2", sha256: IDENTICAL.sha256.toUpperCase() },
      compatibility: "compatible",
    });

    expect(() => sectionByLabel(view.container, "Built-in version on this computer")).toThrow();
    expect(() => sectionByLabel(view.container, "Version running on the host")).toThrow();
    const version = sectionByLabel(view.container, "Component version");
    expect(version.textContent).toContain("版本 1.2.9 · 提交 b3fe0b5 · 协议 2（本地与主机一致）");
    expect(view.container.textContent?.split("1.2.9")).toHaveLength(2);
    expect(view.container.textContent).not.toContain("兼容性");
    expect(view.container.textContent).not.toContain("发布版本不同");
    const full = version.querySelector("details");
    expect(full?.open).toBe(false);
    expect(definition(version, "Submit")).toBe(IDENTICAL.commit);
    expect(definition(version, "SHA-256")).toBe(IDENTICAL.sha256);
    expect(buttonByText(version, "Copy").getAttribute("aria-label")).toBe("复制提交");
  });

  it("keeps a ready, up-to-date helper to one status line without unknown placeholders", () => {
    const view = renderView({
      stage: "ready",
      reason: null,
      attempt: 1,
      maxAttempts: 3,
      deadline: "2026-10-22T11:10:00.000Z",
      operationId: null,
      path: null,
      transport: null,
      localVersion: IDENTICAL,
      runningVersion: IDENTICAL,
      compatibility: "compatible",
      update: { status: "current" },
    });

    expect(statusText(view.container)).toBe("持久终端已就绪，组件已是最新版本");
    expect(view.container.textContent).not.toContain("Unknown");
    expect(terms(view.container)).not.toEqual(expect.arrayContaining(["Stage"]));
    for (const term of ["Reason", "Attempts", "Deadline", "Operation ID", "Path", "Transfers"]) {
      expect(terms(view.container)).not.toContain(term);
    }
    expect(view.container.querySelector("details")?.open).toBe(false);
    expect(() => sectionByLabel(view.container, "Persistent terminal component update")).toThrow();
    expect(view.container.textContent?.split("Up to date")).toHaveLength(2);
  });

  it("opens the diagnostics on failure and lists the reason, attempts and deadline", () => {
    const view = renderView({
      stage: "failed",
      reason: "启动超时",
      attempt: 3,
      maxAttempts: 3,
      deadline: "2026-10-22T11:10:00.000Z",
    });

    expect(statusText(view.container)).toBe("Persistent terminal temporarily unavailable");
    expect(view.container.querySelector("details")?.open).toBe(true);
    expect(definition(view.container, "Stage")).toBe("Persistent terminal component operation failed");
    expect(definition(view.container, "Reason")).toBe("启动超时");
    expect(definition(view.container, "Attempts")).toBe("3/3");
    expect(definition(view.container, "Deadline")).toBe("2026-10-22T11:10:00.000Z");
  });

  it("omits a first attempt while a stage is still in progress", () => {
    const view = renderView({ stage: "upload", attempt: 1, maxAttempts: 3, reason: " " });
    expect(terms(view.container)).not.toContain("Attempts");
    expect(terms(view.container)).not.toContain("Reason");
  });

  it("states unverifiable versions once instead of listing unknown fields", () => {
    const view = renderView({
      localVersion: { known: false, release: "unverified-local" },
      runningVersion: { known: false, release: "unverified-running" },
      compatibility: "unknown",
    });

    expect(view.container.textContent).toContain("本地与主机上的组件版本均无法确认");
    expect(view.container.textContent).not.toContain("unverified-local");
    expect(view.container.textContent).not.toContain("unverified-running");
    expect(view.container.textContent).not.toContain("Unknown");
    expect(view.container.textContent).toContain("无法确认兼容性，不能推断可安全继续");
  });

  it("shows only the known side when the running version cannot be verified", () => {
    const view = renderView({
      localVersion: IDENTICAL,
      runningVersion: { known: false },
      compatibility: "unknown",
    });
    const local = sectionByLabel(view.container, "Built-in version on this computer");
    expect(definition(local, "Release version")).toBe("1.2.9");
    expect(local.querySelector("[data-differs]")).toBeNull();
    expect(sectionByLabel(view.container, "Version running on the host").textContent).toContain("Cannot confirm");
    expect(terms(sectionByLabel(view.container, "Version running on the host"))).toEqual([]);
  });

  it("says an update is available when the protocol matches but the release differs", () => {
    const view = renderView({
      stage: "ready",
      localVersion: { ...IDENTICAL, release: "1.3.0" },
      runningVersion: IDENTICAL,
      compatibility: "compatible",
      update: { status: "available" },
    });
    expect(view.container.textContent).toContain("协议兼容，可继续使用；有可用更新。");
    expect(differs(sectionByLabel(view.container, "Built-in version on this computer"), "Release version")).toBe(true);
    expect(statusText(view.container)).toBe("Persistent terminal ready");
    expect(sectionByLabel(view.container, "Persistent terminal component update").textContent).toContain("有可用更新");
  });

  it("does not promise continuing on a compatible protocol when the operation failed", () => {
    const view = renderView({
      stage: "failed",
      reason: "启动超时",
      localVersion: { ...IDENTICAL, release: "1.3.0" },
      runningVersion: IDENTICAL,
      compatibility: "compatible",
    });
    expect(view.container.textContent).toContain("兼容性：协议兼容。");
    expect(view.container.textContent).not.toContain("可继续使用");
  });

  it("explains the consequence of an incompatible protocol", () => {
    const view = renderView({
      stage: "vendor_specific_stage",
      localVersion: { ...IDENTICAL, protocol: 3 },
      runningVersion: IDENTICAL,
      compatibility: "incompatible",
    });

    expect(statusText(view.container)).toBe("vendor_specific_stage");
    expect(differs(sectionByLabel(view.container, "Built-in version on this computer"), "Protocol")).toBe(true);
    expect(view.container.textContent).toContain("协议不兼容（本地 3，主机 2）");
    expect(view.container.textContent).toContain("持久终端暂不可用");
    expect(view.container.textContent).toContain("不会自动替换");
    expect(view.container.textContent).toContain("在主机上手动结束旧的持久终端组件进程（其中运行的终端会话会随之结束），然后重新连接");
    expect(view.container.textContent).not.toContain("中断其中的进程并更新");
  });

  it("tells the user to stop an incompatible helper by hand when the update state is unknown", () => {
    const view = renderView({ compatibility: "incompatible", update: { status: "unknown" } });
    const update = sectionByLabel(view.container, "Persistent terminal component update");
    expect(update.textContent).toContain("在主机上手动结束旧的持久终端组件进程");
    expect(update.textContent).not.toContain("可选择中断进程并更新");
    expect(update.querySelectorAll("button")).toHaveLength(0);
  });

  it.each(["__proto__", "constructor", "toString", "hasOwnProperty"])(
    "preserves prototype-named custom stage %s without throwing",
    (stage) => {
      let view: MountedView | undefined;
      expect(() => {
        view = renderView({ stage });
      }).not.toThrow();
      if (!view) throw new Error("Helper operation view was not mounted");
      expect(statusText(view.container)).toBe(stage);
    },
  );

  it("offers retry, warned ordinary and cancel controls without manufacturing an outcome", () => {
    const onRetryPersistent = vi.fn();
    const onContinueOrdinary = vi.fn();
    const onCancel = vi.fn();
    const view = renderView({
      stage: "failed",
      reason: "启动超时",
      onRetryPersistent,
      onContinueOrdinary,
      onCancel,
    });
    const before = view.container.textContent;

    expect(view.container.textContent).toContain("无法转到后台");
    expect(view.container.textContent).toContain("保留当前连接");
    click(buttonByText(view.container, "Retry installing the component"));
    click(buttonByText(view.container, "Keep using the temporary terminal"));
    click(buttonByText(view.container, "Cancel background operation"));

    expect(onRetryPersistent).toHaveBeenCalledTimes(1);
    expect(onContinueOrdinary).toHaveBeenCalledTimes(1);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(view.container.textContent).toBe(before);
    expect(view.container.textContent).not.toContain("远端已终止");
    expect(view.container.textContent).not.toContain("恢复成功");
  });

  it("supports focused Enter and Space activation through real keyboard events", () => {
    const onRetryPersistent = vi.fn();
    const onContinueOrdinary = vi.fn();
    const onCancel = vi.fn();
    const view = renderView({
      stage: "failed",
      onRetryPersistent,
      onContinueOrdinary,
      onCancel,
    });

    const retry = buttonByText(view.container, "Retry installing the component");
    retry.focus();
    expect(document.activeElement).toBe(retry);
    expect(keyDown(retry, "Enter").defaultPrevented).toBe(true);
    expect(onRetryPersistent).toHaveBeenCalledTimes(1);
    expect(onContinueOrdinary).not.toHaveBeenCalled();

    const ordinary = buttonByText(view.container, "Keep using the temporary terminal");
    ordinary.focus();
    expect(document.activeElement).toBe(ordinary);
    expect(keyDown(ordinary, " ").defaultPrevented).toBe(true);
    expect(onContinueOrdinary).toHaveBeenCalledTimes(1);

    const cancel = buttonByText(view.container, "Cancel background operation");
    cancel.focus();
    expect(document.activeElement).toBe(cancel);
    expect(keyDown(cancel, "Enter").defaultPrevented).toBe(true);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(view.container.textContent).not.toContain("操作成功");
  });

  it("keeps asset preferences out of the helper dialog", () => {
    const view = renderView({ stage: "failed", onContinueOrdinary: vi.fn() });
    expect(view.container.querySelector('input[type="checkbox"]')).toBeNull();
    expect(view.container.textContent).not.toContain("记住此资产");
  });

  it("describes restore failure as a new ordinary shell, never a restored or killed remote", () => {
    const onContinueOrdinary = vi.fn();
    const view = renderView({
      stage: "failed",
      restoreFailure: true,
      onContinueOrdinary,
    });
    const before = view.container.textContent;

    expect(buttonByText(view.container, "New temporary terminal")).toBeDefined();
    expect(view.container.textContent).toContain("新的临时终端");
    expect(view.container.textContent).toContain("原会话不会被恢复");
    expect(view.container.textContent).not.toContain("已恢复原会话");
    expect(view.container.textContent).not.toContain("远端已终止");

    click(buttonByText(view.container, "New temporary terminal"));
    expect(onContinueOrdinary).toHaveBeenCalledTimes(1);
    expect(view.container.textContent).toBe(before);
  });

  it("shows the full offline SHA and requires an explicit trust action", () => {
    const onConfirmOfflineTrust = vi.fn();
    const view = renderView({
      offlineTrust: {
        fileName: "nexterm-helper-linux-amd64",
        sha256: OFFLINE_SHA,
        protocol: 7,
        compatibility: "compatible",
      },
      onConfirmOfflineTrust,
    });
    const trust = sectionByLabel(view.container, "Trust offline component file");
    const before = trust.textContent;

    expect(trust.textContent).toContain(OFFLINE_SHA);
    expect(trust.textContent).toContain("核对 SHA-256 且协议兼容");
    expect(trust.textContent).toContain("发布版本不同本身不代表不兼容");
    const confirm = buttonByText(trust, "Confirm SHA-256 and trust the offline file");
    expect(confirm.disabled).toBe(false);
    click(confirm);
    expect(onConfirmOfflineTrust).toHaveBeenCalledTimes(1);
    expect(trust.textContent).toBe(before);
    expect(trust.textContent).not.toContain("信任成功");
  });

  it.each([
    { label: "missing SHA", sha256: null, compatibility: "compatible" as const },
    { label: "malformed SHA", sha256: "not-a-sha", compatibility: "compatible" as const },
    { label: "unknown compatibility", sha256: OFFLINE_SHA, compatibility: "unknown" as const },
    { label: "incompatible protocol", sha256: OFFLINE_SHA, compatibility: "incompatible" as const },
  ])("keeps offline trust disabled for $label", ({ sha256, compatibility }) => {
    const onConfirmOfflineTrust = vi.fn();
    const view = renderView({
      offlineTrust: { fileName: "raw-helper", sha256, protocol: 7, compatibility },
      onConfirmOfflineTrust,
    });
    const trust = sectionByLabel(view.container, "Trust offline component file");
    const confirm = buttonByText(trust, "Confirm SHA-256 and trust the offline file");

    expect(confirm.disabled).toBe(true);
    expect(keyDown(confirm, "Enter").defaultPrevented).toBe(false);
    expect(onConfirmOfflineTrust).not.toHaveBeenCalled();
    if (!sha256) expect(definition(trust, "SHA-256")).toBe("Unknown");
    if (compatibility === "unknown") expect(trust.textContent).toContain("兼容性未知");
    if (compatibility === "incompatible") expect(trust.textContent).toContain("协议不兼容");
  });

  it("keeps update choices explicit and does not imply process revival", () => {
    const onUpdate = vi.fn();
    const onDeferUpdate = vi.fn();
    const onInterruptAndUpdate = vi.fn();
    const view = renderView({
      update: { status: "available", detail: "检测到 2 个 PTY 和 1 个 exec" },
      onUpdate,
      onDeferUpdate,
      onInterruptAndUpdate,
    });
    const before = view.container.textContent;

    expect(view.container.textContent).toContain("检测到 2 个 PTY 和 1 个 exec");
    expect(view.container.textContent).toContain("更新会保留正在运行的终端");
    expect(view.container.textContent).toContain("如需中断进程，会再次确认");
    click(buttonByText(view.container, "Update component"));
    click(buttonByText(view.container, "Update later"));
    click(buttonByText(view.container, "Interrupt active processes and update"));
    expect(onUpdate).toHaveBeenCalledTimes(1);
    expect(onDeferUpdate).toHaveBeenCalledTimes(1);
    expect(onInterruptAndUpdate).toHaveBeenCalledTimes(1);
    expect(view.container.textContent).toBe(before);
    expect(view.container.textContent).not.toContain("原 shell 已恢复");
  });

  it("distinguishes deferred and interrupted update presentations", () => {
    const deferred = renderView({
      update: { status: "deferred", detail: "仍有活动 PTY" },
    });
    expect(deferred.container.textContent).toContain("更新已延后");
    expect(deferred.container.textContent).toContain("如需中断进程，会再次确认");
    deferred.unmount();
    mounted = undefined;

    const interrupted = renderView({ update: { status: "interrupted", updated: true } });
    expect(interrupted.container.textContent).toContain("已中断运行中的进程并完成更新");
    expect(interrupted.container.textContent).not.toContain("进程已复活");
  });
});
