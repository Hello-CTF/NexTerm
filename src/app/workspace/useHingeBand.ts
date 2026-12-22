import { useLayoutEffect, useState, type RefObject } from "react";
import { useFoldPosture } from "../foldPosture";
import { hingeBand, type HingeBand } from "./foldLayout";

/** Where the hinge crosses the element, kept up to date as either moves; null while nothing separates the screen. */
export function useHingeBand(ref: RefObject<HTMLElement | null>): HingeBand | null {
  const posture = useFoldPosture();
  const [band, setBand] = useState<HingeBand | null>(null);

  useLayoutEffect(() => {
    const element = ref.current;
    if (!posture || !element) {
      setBand(null);
      return;
    }
    const measure = () => {
      const next = hingeBand(posture, element.getBoundingClientRect());
      setBand((current) => (JSON.stringify(current) === JSON.stringify(next) ? current : next));
    };
    measure();
    window.addEventListener("resize", measure);
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(element);
    return () => {
      window.removeEventListener("resize", measure);
      observer?.disconnect();
    };
  }, [posture, ref]);

  return posture ? band : null;
}
