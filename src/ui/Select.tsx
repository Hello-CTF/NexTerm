import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type RefObject } from "react";
import { isTouchShell } from "../app/shell";
import { IconCheck, IconChevronDown } from "./icons";
import { t } from "../i18n";

const TYPE_AHEAD_MS = 600;

export interface SelectOption {
  value: string;
  label: string;
  description?: string;
  disabled?: boolean;
}

interface SelectProps {
  id?: string;
  ariaLabel: string;
  value: string;
  options: readonly SelectOption[];
  onChange: (value: string) => void;
  disabled?: boolean;
  className?: string;
  placeholder?: string;
  // title is the tooltip of the control, for a toolbar select whose label is only its current value.
  title?: string;
  // triggerClassName replaces the look of the trigger (default: an input), for a select that sits in a toolbar as a
  // small button. The open list is unaffected.
  triggerClassName?: string;
  // The validation state and the hint that explains it, for a select inside a form field.
  ariaInvalid?: boolean;
  ariaDescribedBy?: string;
}

// popupPlacement puts the list under the trigger, or above it when there is little room below. The list is
// position: fixed, so a toolbar, table or dialog with overflow set does not clip or scroll it. The list never grows
// past the viewport: its height is capped by the room on the chosen side and its width by the room right of it.
export function popupPlacement(
  rect: Pick<DOMRect, "left" | "top" | "bottom" | "width">,
  viewport: { width: number; height: number },
): CSSProperties {
  const margin = 8;
  const gap = 4;
  const width = Math.min(Math.max(rect.width, 180), Math.max(0, viewport.width - 2 * margin));
  const below = viewport.height - rect.bottom - gap - margin;
  const above = rect.top - gap - margin;
  const flip = below < 160 && above > below;
  const left = Math.max(margin, Math.min(rect.left, viewport.width - width - margin));
  return {
    left,
    minWidth: width,
    maxWidth: Math.max(width, viewport.width - left - margin),
    maxHeight: Math.max(0, Math.min(280, flip ? above : below)),
    ...(flip ? { bottom: viewport.height - rect.top + gap } : { top: rect.bottom + gap }),
  };
}

function placePopup(anchor: HTMLElement): CSSProperties {
  return popupPlacement(anchor.getBoundingClientRect(), { width: window.innerWidth, height: window.innerHeight });
}

function anchorVisible(anchor: HTMLElement): boolean {
  const rect = anchor.getBoundingClientRect();
  return rect.bottom > 0 && rect.right > 0 && rect.top < window.innerHeight && rect.left < window.innerWidth;
}

// usePopupPlacement places a fixed list from its anchor while it is open. The list does not follow its anchor, so a
// scroll outside the list closes it; a resize (a window resize, a rotation, a foldable folding or unfolding) places
// it again while the anchor is still on screen and closes it otherwise.
export function usePopupPlacement(
  open: boolean,
  listId: string,
  anchorRef: RefObject<HTMLElement | null>,
  close: () => void,
): CSSProperties {
  const [placement, setPlacement] = useState<CSSProperties>({});
  useLayoutEffect(() => {
    if (open && anchorRef.current) setPlacement(placePopup(anchorRef.current));
  }, [open, anchorRef]);
  useEffect(() => {
    if (!open) return;
    const onScroll = (event: Event) => {
      if (event.target instanceof Node && document.getElementById(listId)?.contains(event.target)) return;
      close();
    };
    const onResize = () => {
      const anchor = anchorRef.current;
      if (anchor && anchorVisible(anchor)) setPlacement(placePopup(anchor));
      else close();
    };
    window.addEventListener("scroll", onScroll, true);
    window.addEventListener("resize", onResize);
    return () => {
      window.removeEventListener("scroll", onScroll, true);
      window.removeEventListener("resize", onResize);
    };
  }, [open, listId, anchorRef, close]);
  return placement;
}

export function Select({ id, ariaLabel, value, options, onChange, disabled, className = "", placeholder = t("Choose"), title, triggerClassName, ariaInvalid, ariaDescribedBy }: SelectProps) {
  const listId = useId();
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const selectedIndex = options.findIndex((option) => option.value === value);
  const [active, setActive] = useState(Math.max(0, selectedIndex));
  const selected = selectedIndex >= 0 ? options[selectedIndex] : undefined;

  const typed = useRef({ text: "", at: 0 });

  const closeList = useCallback(() => setOpen(false), []);
  const placement = usePopupPlacement(open, listId, triggerRef, closeList);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: PointerEvent) => {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", onPointerDown);
    return () => document.removeEventListener("pointerdown", onPointerDown);
  }, [open]);

  useEffect(() => {
    if (!open) return;
    document.getElementById(`${listId}-${active}`)?.scrollIntoView?.({ block: "nearest" });
  }, [active, listId, open]);

  const choose = (index: number) => {
    const option = options[index];
    if (!option || option.disabled) return;
    onChange(option.value);
    setOpen(false);
    triggerRef.current?.focus();
  };
  const move = (offset: number) => {
    if (!options.length) return;
    let next = active;
    for (let count = 0; count < options.length; count += 1) {
      next = (next + offset + options.length) % options.length;
      if (!options[next]?.disabled) break;
    }
    setActive(next);
  };
  // Typed letters go to the next option that starts with them; one letter again goes on to the following option.
  const typeTo = (key: string) => {
    const now = Date.now();
    const text = (now - typed.current.at < TYPE_AHEAD_MS ? typed.current.text : "") + key.toLocaleLowerCase();
    typed.current = { text, at: now };
    const repeated = [...text].every((char) => char === text[0]);
    const prefix = repeated ? text[0]! : text;
    const from = Math.max(0, (open ? active : selectedIndex) + (repeated ? 1 : 0));
    for (let step = 0; step < options.length; step += 1) {
      const index = (from + step) % options.length;
      const option = options[index];
      if (option && !option.disabled && option.label.toLocaleLowerCase().startsWith(prefix)) {
        setActive(index);
        setOpen(true);
        return;
      }
    }
  };
  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (disabled) return;
    const typing = Date.now() - typed.current.at < TYPE_AHEAD_MS;
    if (event.key.length === 1 && (event.key !== " " || typing) && !event.ctrlKey && !event.metaKey && !event.altKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      typeTo(event.key);
      return;
    }
    if (event.key === "Escape" && open) {
      event.preventDefault();
      setOpen(false);
    } else if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (!open) {
        setActive(Math.max(0, selectedIndex));
        setOpen(true);
      } else {
        move(event.key === "ArrowDown" ? 1 : -1);
      }
    } else if ((event.key === "Enter" || event.key === " ") && open) {
      event.preventDefault();
      choose(active);
    } else if (event.key === "Home" && open) {
      event.preventDefault();
      setActive(0);
    } else if (event.key === "End" && open) {
      event.preventDefault();
      setActive(options.length - 1);
    } else if (event.key === "Tab") {
      setOpen(false);
    }
  };

  if (isTouchShell()) {
    return (
      <select id={id} className={`nx-select ${className}`} aria-label={ariaLabel} aria-invalid={ariaInvalid || undefined} aria-describedby={ariaDescribedBy} title={title} value={value} disabled={disabled}
        onChange={(event) => onChange(event.target.value)}>
        {!selected && <option value="" disabled>{placeholder}</option>}
        {options.map((option) => (
          <option key={option.value} value={option.value} disabled={option.disabled}>
            {option.label}{option.description ? ` · ${option.description}` : ""}
          </option>
        ))}
      </select>
    );
  }

  return (
    <div ref={rootRef} className={`nx-select-root ${className}`}>
      <button ref={triggerRef} id={id} type="button" role="combobox" className={triggerClassName ?? "nx-input nx-select-trigger"} title={title}
        aria-label={ariaLabel} aria-invalid={ariaInvalid || undefined} aria-describedby={ariaDescribedBy} aria-haspopup="listbox" aria-expanded={open} aria-controls={open ? listId : undefined}
        aria-activedescendant={open && options[active] ? `${listId}-${active}` : undefined}
        disabled={disabled} onClick={() => {
          if (!open) setActive(Math.max(0, selectedIndex));
          setOpen((current) => !current);
        }} onKeyDown={onKeyDown}>
        <span className={`truncate ${selected ? "" : "text-neutral-500"}`}>{selected?.label ?? placeholder}</span>
        <IconChevronDown size={12} className={`shrink-0 transition-transform ${open ? "rotate-180" : ""}`} />
      </button>
      {open && (
        <ul id={listId} role="listbox" aria-label={ariaLabel} className="nx-select-popup" style={placement}>
          {options.map((option, index) => (
            <li key={option.value} id={`${listId}-${index}`} role="option" aria-selected={option.value === value}
              aria-disabled={option.disabled || undefined}
              className={`nx-select-option ${index === active ? "is-active" : ""} ${option.disabled ? "is-disabled" : ""}`}
              onMouseEnter={() => setActive(index)} onMouseDown={(event) => event.preventDefault()}
              // The list sits inside the control's own element, which may be a <label>: without this the label
              // would activate its trigger again and reopen the list.
              onClick={(event) => { event.preventDefault(); choose(index); }}>
              <span className="nx-select-check">{option.value === value && <IconCheck size={12} />}</span>
              <span className="min-w-0 flex-1">
                <span className="block truncate">{option.label}</span>
                {option.description && <span className="nx-select-description">{option.description}</span>}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
