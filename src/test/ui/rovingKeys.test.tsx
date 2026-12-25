/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, useState } from "react";
import { flushUntil, mount, type MountedView } from "../features/reactTestUtils";
import { tabListKeys, treeRowKeys } from "../../ui/rovingKeys";

let mounted: MountedView | undefined;
afterEach(() => { mounted?.unmount(); mounted = undefined; });

const press = (key: string, init: KeyboardEventInit = {}) => {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => { document.activeElement!.dispatchEvent(event); });
  return event;
};
const focused = () => document.activeElement?.textContent;

describe("tabListKeys", () => {
  function List({ vertical, activate, onOpen }: { vertical?: boolean; activate?: boolean; onOpen: (name: string) => void }) {
    return (
      <div role="tablist" aria-orientation={vertical ? "vertical" : undefined} onKeyDown={(event) => tabListKeys(event, { activate })}>
        {["a", "b", "c", "d"].map((name) => <button key={name} role="tab" disabled={name === "c"} onClick={() => onOpen(name)}>{name}</button>)}
        <input />
      </div>
    );
  }
  const start = (props: { vertical?: boolean; activate?: boolean }) => {
    const onOpen = vi.fn();
    mounted = mount(<List {...props} onOpen={onOpen} />);
    mounted.container.querySelector("button")!.focus();
    return onOpen;
  };

  it("opens the tab the arrows, Home and End reach and skips a disabled one", () => {
    const onOpen = start({});
    for (const key of ["ArrowRight", "ArrowRight", "ArrowRight", "ArrowLeft", "Home", "End"]) press(key);
    expect(onOpen.mock.calls.flat()).toEqual(["b", "d", "a", "d", "a", "d"]);
    expect(focused()).toBe("d");
  });

  it("moves only the focus in a vertical list that does not open tabs by itself", () => {
    const onOpen = start({ vertical: true, activate: false });
    expect(press("ArrowRight").defaultPrevented).toBe(false);
    press("ArrowDown");
    expect(focused()).toBe("b");
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("leaves keys with a modifier and keys of another control alone", () => {
    const onOpen = start({});
    expect(press("ArrowRight", { ctrlKey: true, shiftKey: true }).defaultPrevented).toBe(false);
    mounted!.container.querySelector("input")!.focus();
    expect(press("Home").defaultPrevented).toBe(false);
    expect(onOpen).not.toHaveBeenCalled();
  });
});

describe("treeRowKeys", () => {
  // Holds only the rows near the scroll position, like a virtual tree.
  function LongTree() {
    const [first, setFirst] = useState(0);
    return (
      <div role="tree" onScroll={(event) => setFirst(event.currentTarget.scrollTop > 0 ? 95 : 0)}>
        {[0, 1, 2, 3, 4].map((offset) => <div key={first + offset} role="treeitem" tabIndex={0} onKeyDown={treeRowKeys}>{first + offset}</div>)}
      </div>
    );
  }

  it("goes to the ends of a tree whose far rows are not rendered yet", async () => {
    mounted = mount(<LongTree />);
    const tree = mounted.container.querySelector<HTMLElement>('[role="tree"]')!;
    let top = 0;
    Object.defineProperty(tree, "scrollHeight", { value: 2000 });
    Object.defineProperty(tree, "scrollTop", { get: () => top, set: (value: number) => {
      if (value === top) return;
      top = value;
      setTimeout(() => act(() => { tree.dispatchEvent(new Event("scroll", { bubbles: true })); }));
    } });
    tree.querySelector<HTMLElement>("[role='treeitem']")!.focus();
    press("End");
    await flushUntil(() => focused() === "99");
    press("ArrowUp");
    expect(focused()).toBe("98");
    press("Home");
    await flushUntil(() => focused() === "0");
  });
});
