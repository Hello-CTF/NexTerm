// The kind of pointer the user last moved or pressed, published as html[data-nx-pointer="mouse|touch|pen"]. A mouse or
// trackpad on an Android tablet, a foldable or a Chromebook does not change the primary (hover: none) media
// features, so hover-only affordances such as the rail tooltips read this attribute instead. A touch or pen press
// replaces "mouse", so a tap never leaves a stuck :hover tooltip behind.

export type PointerKind = "mouse" | "touch" | "pen";

export function pointerKindOf(pointerType: string): PointerKind | null {
  return pointerType === "mouse" || pointerType === "touch" || pointerType === "pen" ? pointerType : null;
}

let installs = 0;
let uninstall: (() => void) | null = null;

function publish(event: PointerEvent): void {
  const kind = pointerKindOf(event.pointerType);
  if (!kind) return;
  const root = document.documentElement;
  if (root.dataset.nxPointer !== kind) root.dataset.nxPointer = kind;
}

// Touch emits no pointermove before its pointerdown, so only a mouse hovering sets the kind from movement.
function onMove(event: PointerEvent): void {
  if (event.pointerType === "mouse") publish(event);
}

// installPointerKind starts tracking; it is reference counted, and the returned function stops this caller's share.
export function installPointerKind(): () => void {
  installs += 1;
  if (installs === 1 && typeof window !== "undefined") {
    window.addEventListener("pointermove", onMove, { capture: true, passive: true });
    window.addEventListener("pointerdown", publish, { capture: true, passive: true });
    uninstall = () => {
      window.removeEventListener("pointermove", onMove, { capture: true });
      window.removeEventListener("pointerdown", publish, { capture: true });
    };
  }
  let released = false;
  return () => {
    if (released) return;
    released = true;
    installs -= 1;
    if (installs === 0) {
      uninstall?.();
      uninstall = null;
      delete document.documentElement.dataset.nxPointer;
    }
  };
}
