const MODIFIER_KEYS = new Set(["Shift", "Control", "Meta", "Alt", "AltGraph", "CapsLock", "Fn", "OS"]);

/** Whether a key press, other than the shortcut's own keys, should cancel a push-to-talk hold. */
export function cancelsHold(event: Pick<KeyboardEvent, "key" | "code" | "repeat">): boolean {
  if (event.repeat || MODIFIER_KEYS.has(event.key)) return false;
  return event.code !== "Space" && event.key !== " ";
}
