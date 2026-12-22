/** @vitest-environment jsdom */
// The browser client keeps no local data of its own, so it does not offer the erase, on a phone browser either.
import { expect, it, vi } from "vitest";
import { createElement } from "react";
import { mount } from "./reactTestUtils";

vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
});
vi.mock("../../ipc/env", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../ipc/env")>()), WEB: true }));

import { EraseLocalDataCard } from "../../features/settings/EraseLocalDataCard";

it("is not offered in the browser", () => {
  const view = mount(createElement(EraseLocalDataCard));
  expect(document.querySelector('[data-testid="erase-local-data"]')).toBeNull();
  view.unmount();
});
