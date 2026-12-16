import { createContext } from "react";
import type { SettingsPanelId } from "./settingsIndex";

/** A request to open a collapsed settings panel; n changes on every request so a repeated one reopens it. */
export type SettingsReveal = { panel: SettingsPanelId; n: number } | null;

// The settings view provides the latest reveal request from search or a settings link; a card rendered on its own
// gets null and keeps its panels collapsed.
export const SettingsRevealContext = createContext<SettingsReveal>(null);
