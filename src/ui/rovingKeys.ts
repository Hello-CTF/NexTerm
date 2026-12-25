import type { KeyboardEvent } from "react";

// tabListKeys is the onKeyDown of a tab list: the arrows, Home and End move the focus over its tabs and, unless
// activate is false, open the tab they reach. Keys of a control inside a tab and keys with a modifier are left alone.
export function tabListKeys(event: KeyboardEvent<HTMLElement>, { activate = true }: { activate?: boolean } = {}): void {
  if (event.defaultPrevented || event.ctrlKey || event.shiftKey || event.altKey || event.metaKey) return;
  const list = event.currentTarget;
  const tabs = [...list.querySelectorAll<HTMLElement>('[role="tab"]:not(:disabled)')];
  const index = tabs.indexOf(event.target as HTMLElement);
  if (index < 0) return;
  const vertical = list.getAttribute("aria-orientation") === "vertical";
  let next: number;
  if (event.key === (vertical ? "ArrowDown" : "ArrowRight")) next = (index + 1) % tabs.length;
  else if (event.key === (vertical ? "ArrowUp" : "ArrowLeft")) next = (index - 1 + tabs.length) % tabs.length;
  else if (event.key === "Home") next = 0;
  else if (event.key === "End") next = tabs.length - 1;
  else return;
  event.preventDefault();
  tabs[next].focus();
  if (activate && next !== index) tabs[next].click();
}

const treeRows = (tree: Element) => [...tree.querySelectorAll<HTMLElement>("[role='treeitem']")];

// treeRowKeys is the onKeyDown of a tree row: the arrows move to the neighbours, Home and End to the ends of the tree.
export function treeRowKeys(event: KeyboardEvent<HTMLElement>): void {
  if (event.ctrlKey || event.shiftKey || event.altKey || event.metaKey) return;
  const tree = event.currentTarget.closest<HTMLElement>("[role='tree']");
  if (!tree) return;
  if (event.key === "Home" || event.key === "End") {
    event.preventDefault();
    focusTreeEnd(tree, event.key === "End");
    return;
  }
  if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
  const rows = treeRows(tree);
  const index = rows.indexOf(event.currentTarget);
  const next = event.key === "ArrowDown" ? index + 1 : index - 1;
  if (index < 0 || next < 0 || next >= rows.length) return;
  event.preventDefault();
  rows[next]?.focus();
}

// A long tree holds only the rows near the view, and the rows met on the way there still change its height, so the
// focus follows until the height stays the same.
function focusTreeEnd(tree: HTMLElement, end: boolean): void {
  let height = -1;
  let steady = 0;
  let left = 20;
  const step = () => {
    const active = document.activeElement;
    if (!tree.isConnected || (active && active !== document.body && !tree.contains(active))) return;
    steady = tree.scrollHeight === height ? steady + 1 : 0;
    height = tree.scrollHeight;
    tree.scrollTop = end ? height : 0;
    const rows = treeRows(tree);
    rows[end ? rows.length - 1 : 0]?.focus({ preventScroll: true });
    if (steady < 2 && --left > 0) requestAnimationFrame(step);
  };
  step();
}
