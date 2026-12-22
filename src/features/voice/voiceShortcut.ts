import { formatBinding, getKeybinding, useKeybindings } from "../../app/keybindings";

/** The configured voice input chord for display; undefined while the action is unbound. */
export function voiceShortcutLabel(binding: string | null = getKeybinding("voiceInput")): string | undefined {
  return binding === null ? undefined : formatBinding(binding);
}

export function useVoiceShortcutLabel(): string | undefined {
  return voiceShortcutLabel(useKeybindings().voiceInput);
}
