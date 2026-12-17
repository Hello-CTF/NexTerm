/** @vitest-environment jsdom */
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { applyLocale } from "../../i18n";
import { persistenceHint, persistenceHintMessage } from "../../features/terminal/persistenceHint";
import { HelperOperationView } from "../../features/terminal/HelperOperationView";
import { applyEnglish } from "../english";

const REASON = "The persistent terminal component (pid 7, state /tmp/s) is running but cannot be reached";

describe("backend text outside errors is translated at its display site", () => {
  beforeEach(() => {
    (globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => applyEnglish());

  it("translates the message inside a persistence hint clause", () => {
    applyLocale("zh-CN", {}, { "Component is starting.": "组件正在启动。" });
    const text = persistenceHintMessage({ kind: "attention", message: "Component is starting." }, true);
    expect(text).toContain("组件正在启动");
    expect(text).not.toContain("Component is starting");
  });

  it("translates the live unavailable reason inside a temporary terminal's hint", () => {
    applyLocale("zh-CN", {}, { "Cannot deploy the component to this host.": "无法在此主机上部署组件。" });
    const hint = persistenceHint({
      eligible: true, durable: false, local: false, regularReason: "not ready",
      readiness: { state: "unavailable", reason: "Cannot deploy the component to this host." },
    } as never);
    expect(hint && "reason" in hint ? hint.reason : "").toContain("无法在此主机上部署组件");
  });

  it("translates the unreachable component reason", () => {
    applyLocale("zh-CN", {}, { [REASON]: "持久终端组件无法访问" });
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => {
      root.render(createElement(HelperOperationView, {
        onClose: () => {}, stage: "ready", unreachable: { reason: REASON, sessions: 1 },
      } as never));
    });
    expect(host.textContent).toContain("持久终端组件无法访问");
    act(() => root.unmount());
    host.remove();
  });
});
