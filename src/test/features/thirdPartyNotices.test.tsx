/** @vitest-environment jsdom */
import { createElement } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { clickButton, flush, mountWithClient, type MountedView } from "./reactTestUtils";

const mobile = vi.hoisted(() => vi.fn());
vi.mock("../../ui/dialogs", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../ui/dialogs")>()), isNativeMobileShell: mobile }));

import { ThirdPartyNotices } from "../../features/settings/ThirdPartyNotices";

let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

it("shows the licenses in a dialog on a phone", async () => {
  mobile.mockReturnValue(true);
  vi.stubGlobal("fetch", vi.fn(async () => new Response("MIT License")));
  mounted = mountWithClient(createElement(ThirdPartyNotices));
  clickButton(document.body, "Third-party licenses");
  await flush();
  expect(document.querySelector('[role="dialog"] pre')?.textContent).toBe("MIT License");
  clickButton(document.body, "Close");
  expect(document.querySelector('[role="dialog"]')).toBeNull();
});

it("opens them in a new window elsewhere", () => {
  mobile.mockReturnValue(false);
  mounted = mountWithClient(createElement(ThirdPartyNotices));
  expect(document.querySelector("a")?.target).toBe("_blank");
});
