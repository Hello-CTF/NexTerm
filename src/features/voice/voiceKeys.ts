const MODIFIER_KEYS = new Set(["Shift", "Control", "Meta", "Alt", "AltGraph", "CapsLock", "Fn", "OS"]);

export function isModifierKey(key: string): boolean {
  return MODIFIER_KEYS.has(key);
}

/** Whether a key press, other than the held key itself (its code) and modifiers, should cancel a push-to-talk hold. */
export function cancelsHold(event: Pick<KeyboardEvent, "key" | "code" | "repeat">, heldCode = "Space"): boolean {
  return !event.repeat && !isModifierKey(event.key) && event.code !== heldCode;
}
