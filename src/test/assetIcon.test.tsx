/** @vitest-environment jsdom */
import { expect, it } from "vitest";
import { act, createElement } from "react";
import { assetIcon } from "../ui/icons";
import { mount } from "./features/reactTestUtils";

function Row({ kind, icon }: { kind: string; icon?: string }) {
  const Icon = assetIcon(kind, icon);
  return <Icon />;
}

it.each([["ssh", undefined], ["ssh", "Rocket"], ["ssh", "Database"], ["unknown", undefined]])("keeps the drawing of %s/%s across renders, at the default size", (kind, icon) => {
  const view = mount(createElement(Row, { kind, icon }));
  try {
    const drawing = view.container.querySelector("svg")!;
    expect(drawing.getAttribute("width")).toBe("16");
    act(() => view.root.render(createElement(Row, { kind, icon })));
    expect(view.container.querySelector("svg")).toBe(drawing);
    act(() => view.root.render(createElement(Row, { kind: "docker" })));
    expect(view.container.querySelector("svg")).not.toBe(drawing);
  } finally {
    view.unmount();
  }
});
