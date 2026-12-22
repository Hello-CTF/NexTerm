import { useLayoutEffect, useState, type RefObject } from "react";
import { useCoarsePointer } from "../platform";

// The smallest height a rail button keeps on a touch screen.
const BUTTON_PX = 40;
// The heights besides the buttons, as styles/responsive.css sets them: the logo with its margin, a separator with its
// margins, and the gap between two entries. A compact rail drops the logo and the gaps and tightens the separators.
const LOGO_PX = 52;
const GAP_PX = 3;
const SEPARATOR_PX = 13;
const COMPACT_SEPARATOR_PX = 7;
const OVERFLOW_SEPARATOR_PX = 1;

// Entries keep their place in this order when the rail is too short for all of them; unknown keys come last.
const PRIORITY = [
  "settings", "assets", "palette", "workspaces", "home", "credentials", "assistant", "ai-console",
  "background", "docker", "host-detail", "forward", "logs", "mount",
  "history", "ai-workbench", "db", "devices", "audit",
];

export interface RailFit {
  density: "compact" | "overflow" | undefined;
  // The entries that move into the "More" menu.
  overflow: ReadonlySet<string>;
}

const ALL_FIT: RailFit = { density: undefined, overflow: new Set() };

// railFit decides how a touch rail of the given inner height shows its entries: as they are, compact, or with the
// least important ones behind a "More" button. Every entry shown keeps a 40px target and the rail never scrolls.
export function railFit(keys: readonly string[], separators: number, height: number): RailFit {
  if (!(height > 0)) return ALL_FIT;
  const buttons = keys.length * BUTTON_PX;
  // The logo and the flexible spacer are entries of the column too, so there are keys + separators + 1 gaps.
  if (LOGO_PX + buttons + separators * SEPARATOR_PX + (keys.length + separators + 1) * GAP_PX <= height) return ALL_FIT;
  if (buttons + separators * COMPACT_SEPARATOR_PX <= height) return { density: "compact", overflow: new Set() };
  const slots = Math.floor((height - separators * OVERFLOW_SEPARATOR_PX) / BUTTON_PX);
  const rank = (key: string) => {
    const index = PRIORITY.indexOf(key);
    return index < 0 ? PRIORITY.length : index;
  };
  // One slot goes to the "More" button.
  const kept = new Set([...keys].sort((a, b) => rank(a) - rank(b)).slice(0, Math.max(1, slots - 1)));
  return { density: "overflow", overflow: new Set(keys.filter((key) => !kept.has(key))) };
}

// useRailFit measures the rail on touch screens; with a mouse as the main pointer the rail shrinks its buttons in css.
export function useRailFit(ref: RefObject<HTMLElement | null>, keys: readonly string[], separators: number): RailFit {
  const coarse = useCoarsePointer();
  const [height, setHeight] = useState(0);
  useLayoutEffect(() => {
    const rail = ref.current;
    if (!coarse || !rail) {
      setHeight(0);
      return;
    }
    const measure = () => {
      // The soft keyboard shortens the rail for as long as someone types; entries do not move for that.
      if (document.documentElement.dataset.nxKeyboard === "open") return;
      const style = window.getComputedStyle(rail);
      setHeight(rail.clientHeight - (Number.parseFloat(style.paddingTop) || 0) - (Number.parseFloat(style.paddingBottom) || 0));
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(rail);
    return () => observer.disconnect();
  }, [coarse, ref]);
  return railFit(keys, separators, height);
}
