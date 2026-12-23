// Declarative search index for the settings view. Section metadata is keyed by
// SettingsSectionId and SETTINGS_SECTIONS is checked against that union, so a
// section without an entry here, or with an unknown id, is a type error.
// Individual settings are listed in SETTINGS_ITEMS; an item is scrolled to and
// highlighted through the element carrying data-setting="<item id>", and falls
// back to its section when that element is not rendered.

import { isMac, isWindows } from "../../app/platform";
import { isMobileShell } from "../../app/shell/shellMode";
import { terminalDefaultUsesAccount } from "../../app/preferences";
import { DESKTOP } from "../../ipc/env";
import { IconMic } from "../voice/voiceIcon";
import {
  IconActivity,
  IconAlert,
  IconArchive,
  IconBell,
  IconBot,
  IconCommand,
  IconDownload,
  IconFlag,
  IconGlobe,
  IconHistory,
  IconLayers,
  IconLock,
  IconMonitor,
  IconServer,
  IconShield,
  IconShieldCheck,
  IconSparkles,
  IconStar,
  IconTerminal,
} from "../../ui/icons";
import { t } from "../../i18n";

export type SettingsSectionId =
  | "settings-appearance"
  | "settings-terminal"
  | "settings-state-rules"
  | "settings-keyword-highlight"
  | "settings-layout-templates"
  | "settings-notifications"
  | "settings-shortcuts"
  | "settings-quick-commands"
  | "settings-update"
  | "settings-diagnostics"
  | "settings-ai-model"
  | "settings-ai-privacy"
  | "settings-ai-rules"
  | "settings-ai-run"
  | "settings-voice"
  | "settings-ai-skills"
  | "settings-memory"
  | "settings-vault"
  | "settings-app-lock"
  | "settings-known-hosts"
  | "settings-production"
  | "settings-account"
  | "settings-history"
  | "settings-bundle"
  | "settings-share";

export type SettingsGroupId = "appearance" | "terminal" | "notifications" | "shortcuts" | "ai" | "security" | "account" | "app";

export type SettingsSectionDef = { id: SettingsSectionId; label: string; icon: typeof IconMonitor; group: SettingsGroupId };

// The settings sections in navigation order. Kept here rather than in the settings view so the jump palette can
// search and link to them without loading the view.
const ALL_SETTINGS_SECTIONS = [
  { id: "settings-appearance", label: t("Appearance"), icon: IconMonitor, group: "appearance" },
  { id: "settings-terminal", label: t("Terminal"), icon: IconTerminal, group: "terminal" },
  { id: "settings-state-rules", label: t("Status rules"), icon: IconFlag, group: "terminal" },
  { id: "settings-keyword-highlight", label: t("Keyword highlighting"), icon: IconStar, group: "terminal" },
  { id: "settings-layout-templates", label: t("Layout templates"), icon: IconLayers, group: "terminal" },
  { id: "settings-notifications", label: t("Notifications"), icon: IconBell, group: "notifications" },
  { id: "settings-shortcuts", label: t("Shortcuts"), icon: IconCommand, group: "shortcuts" },
  { id: "settings-quick-commands", label: t("Quick commands"), icon: IconCommand, group: "shortcuts" },
  { id: "settings-update", label: t("Software update"), icon: IconDownload, group: "app" },
  { id: "settings-diagnostics", label: t("Diagnostics and debugging"), icon: IconActivity, group: "app" },
  { id: "settings-ai-model", label: t("Model"), icon: IconSparkles, group: "ai" },
  { id: "settings-ai-privacy", label: t("AI data masking"), icon: IconShield, group: "ai" },
  { id: "settings-ai-rules", label: t("AI block rules"), icon: IconShield, group: "ai" },
  { id: "settings-ai-run", label: t("AI runs"), icon: IconActivity, group: "ai" },
  { id: "settings-voice", label: t("Voice input"), icon: IconMic, group: "ai" },
  { id: "settings-ai-skills", label: t("Skills"), icon: IconLayers, group: "ai" },
  { id: "settings-memory", label: t("Memory"), icon: IconBot, group: "ai" },
  { id: "settings-vault", label: t("Credential protection"), icon: IconLock, group: "security" },
  { id: "settings-app-lock", label: t("Lock NexTerm"), icon: IconLock, group: "security" },
  { id: "settings-known-hosts", label: t("Known hosts"), icon: IconShieldCheck, group: "security" },
  { id: "settings-production", label: t("Production safety"), icon: IconAlert, group: "security" },
  { id: "settings-account", label: t("Account and sync"), icon: IconServer, group: "account" },
  { id: "settings-history", label: t("Terminal history"), icon: IconHistory, group: "account" },
  { id: "settings-bundle", label: t("Asset bundle"), icon: IconArchive, group: "account" },
  { id: "settings-share", label: t("Share"), icon: IconGlobe, group: "account" },
] as const satisfies readonly SettingsSectionDef[];

export const SETTINGS_SECTIONS: readonly SettingsSectionDef[] = ALL_SETTINGS_SECTIONS.filter((section) => {
  if (section.id === "settings-update") return DESKTOP;
  return true;
});

export interface SettingsSearchMeta {
  description: string;
  keywords: readonly string[];
}

export const SECTION_SEARCH: Record<SettingsSectionId, SettingsSearchMeta> = {
  "settings-appearance": {
    description: t("Interface theme and font size, terminal theme, font and contrast"),
    keywords: ["appearance", "theme", "dark", "light", "font", t("Theme"), t("Dark"), t("Light"), t("Font"), t("Font size"), t("Appearance")],
  },
  "settings-terminal": {
    description: t("New terminals, close behavior, clipboard and paste, links, port discovery, GPU acceleration"),
    keywords: ["terminal", "durable", "persistent", "osc52", "clipboard", "paste", "tray", "link", "port", t("Persistent"), t("Clipboard"), t("Paste"), t("Tray"), t("Background"), t("Links"), t("Ports")],
  },
  "settings-state-rules": {
    description: t("Correct session status (needs attention, running, idle) from screen content"),
    keywords: ["state", "rule", "needs attention", "attention", "badge", "regex", "pattern", t("Status"), t("Rules"), t("Needs attention"), t("Badge"), t("false positive"), t("Regex"), t("Marking"), "test", t("Test")],
  },
  "settings-keyword-highlight": {
    description: t("Color terminal output by keyword or regular expression"),
    keywords: ["highlight", "keyword", "color", "regex", "error", "warning", "ip", "uuid", t("highlight"), t("keyword"), t("color"), t("Regex"), t("Error"), t("Warning")],
  },
  "settings-notifications": {
    description: t("Show a system notification on this machine when a session needs attention"),
    keywords: ["notification", "notify", "bell", "inbox", t("Notifications"), t("System notifications"), t("Bell"), t("bell"), t("Inbox")],
  },
  "settings-layout-templates": {
    description: t("Save split layouts; open hosts from a template and run startup snippets"),
    keywords: ["layout", "template", "arrangement", "split", "pane", "workspace", t("Layout"), t("Template"), t("Split panes"), t("Pane"), t("Workspace"), t("Startup snippet")],
  },
  "settings-quick-commands": {
    description: t("Frequently used commands sent from the terminal key bar"),
    keywords: ["quick command", "snippet", "macro", t("Commands"), t("Frequently used commands"), t("Snippets"), t("Key bar"), t("Quick commands")],
  },
  "settings-shortcuts": {
    description: t("Custom shortcuts"),
    keywords: ["shortcut", "keybinding", "hotkey", "keyboard", "key", "split", "pane", "close pane", t("Shortcuts"), t("Keyboard"), t("Keys"), t("Hotkey"), t("Split panes"), t("Pane")],
  },
  "settings-update": {
    description: t("Check for and install app updates"),
    keywords: ["update", "upgrade", "version", "download", "about", t("Update"), t("Upgrade"), t("Version"), t("About")],
  },
  "settings-diagnostics": {
    description: t("Debug logs and capture files"),
    keywords: ["diagnostics", "debug", "log", "capture", "trace", t("Diagnostics"), t("Debug"), t("Logs"), t("Packet capture")],
  },
  "settings-ai-model": {
    description: t("AI model profiles, keys, and connectivity tests"),
    keywords: ["ai", "model", "api key", "openai", "ollama", "llm", t("Model"), t("Secret key"), t("Large language model"), t("Connectivity"), "test connection", t("Test connection")],
  },
  "settings-ai-privacy": {
    description: t("Use a local model to detect sensitive information, replace it with placeholders and restore it in replies; download or delete local models"),
    keywords: ["privacy", "guard", "astrlink", "fp32", t("Data masking"), t("privacy"), t("Sensitive"), t("restore"), t("Model download"), t("Delete model"), t("Disk usage")],
  },
  "settings-ai-rules": {
    description: t("Rules for dangerous commands that need confirmation or are rejected when the AI hits them"),
    keywords: ["rule", "danger", "block", "permission", "rm", t("Block"), t("Rules"), t("Dangerous"), t("Permissions"), t("Confirm")],
  },
  "settings-ai-run": {
    description: t("Maximum steps per AI assistant answer"),
    keywords: ["step", "steps", "limit", "iteration", "max turns", t("steps"), t("maximum steps"), t("iterations"), t("Limit"), t("Continue")],
  },
  "settings-voice": {
    description: t("Voice input for the AI input box and terminals: recognition profiles, key, language and AI cleanup"),
    keywords: ["voice", "speech", "dictation", "microphone", "asr", "whisper", "transcribe", "profile", t("Voice"), t("Dictation"), t("Microphone"), t("Recognition"), t("Clean up")],
  },
  "settings-ai-skills": {
    description: t("Manage AI skills"),
    keywords: ["skill", "skills", "prompt", t("Skills")],
  },
  "settings-memory": {
    description: t("AI long-term memory: memory references and memory tools"),
    keywords: ["memory", "remember", t("Memory"), t("Long-term memory")],
  },
  "settings-vault": {
    description: t("Protect credentials with a password and lock automatically when idle"),
    keywords: ["credential", "vault", "password", "lock", "encrypt", t("Credentials"), t("Password"), t("Encryption"), t("lock"), t("Vault"), t("Security")],
  },
  "settings-app-lock": {
    description: t("Hide the whole interface until a password is entered; idle auto-lock"),
    keywords: ["lock", "lock screen", "idle", "away", "privacy", t("lock"), t("lock screen"), t("away"), t("idle"), t("privacy")],
  },
  "settings-known-hosts": {
    description: t("Trusted SSH host fingerprints"),
    keywords: ["known hosts", "fingerprint", "ssh", "trust", "host key", t("Fingerprint"), t("Trust"), t("Host")],
  },
  "settings-production": {
    description: t("Extra protection for production hosts"),
    keywords: ["production", "prod", "safety", "protect", t("Production"), t("Protection"), t("Confirm")],
  },
  "settings-account": {
    description: t("Account, user management, multi-device sync, and local terminal exposure"),
    keywords: ["account", "sync", "server", "user", "mfa", "login", "proxy", "expose", t("Account"), t("Sync"), t("User"), t("Sign in"), t("Two-factor authentication"), t("Proxy"), t("Server"), t("Server"), t("Expose")],
  },
  "settings-history": {
    description: t("Automatic and manual cleanup of terminal history, and the space it uses"),
    keywords: ["history", "transcript", "cleanup", "retention", "purge", "star", t("History"), t("Sessions"), t("cleanup"), t("keep"), t("star"), t("cache"), t("space")],
  },
  "settings-bundle": {
    description: t("Asset bundle import and export"),
    keywords: ["bundle", "import", "export", "backup", "file", t("Assets"), t("Import"), t("Export"), t("Backup")],
  },
  "settings-share": {
    description: t("Share hosts and sessions with others"),
    keywords: ["share", "link", "invite", t("Share"), t("Links"), t("invite")],
  },
};

export interface SettingsItem {
  id: string;
  section: SettingsSectionId;
  label: string;
  description?: string;
  keywords?: readonly string[];
  /** The collapsible panel that must be open for the setting to render. */
  panel?: SettingsPanelId;
  /** Hidden from search when it returns false (the setting does not render on this platform). */
  available?: () => boolean;
}

// Every item rendered inside a collapsed "Advanced settings" panel declares that panel, so search and settings links
// open it before highlighting the item.
export type SettingsPanelId =
  | "appearance-advanced"
  | "terminal-advanced"
  | "ai-run-advanced"
  | "voice-advanced"
  | "production-advanced";

// Some settings render only in runtime states that are known after an async load (for example, while an account is
// logged in). Their components report whether they render; search lists such an item only after it reported visible.
const runtimeVisible = new Map<string, boolean>();

export function reportSettingVisible(itemId: string, visible: boolean): void {
  runtimeVisible.set(itemId, visible);
}

function reportedVisible(itemId: string): boolean {
  return runtimeVisible.get(itemId) ?? false;
}

export const SETTINGS_ITEMS: readonly SettingsItem[] = [
  { id: "ui-language", section: "settings-appearance", label: t("Interface language"), description: t("简体中文, 繁體中文, English, 日本語, and more"), keywords: ["language", "locale", "i18n", t("Language"), t("Language"), "English", t("日本語"), "한국어", "Deutsch", "Français", "Español", "Русский"] },
  { id: "ui-theme", section: "settings-appearance", label: t("Interface theme"), description: t("Follow system, light, or dark"), keywords: ["theme", "dark", "light", t("Theme"), t("Dark"), t("Light")] },
  { id: "ui-accent", section: "settings-appearance", label: t("Accent color"), keywords: ["accent", "color", t("color"), t("theme color")] },
  { id: "ui-font-size", section: "settings-appearance", label: t("Interface font size"), description: t("Interface text size, customizable"), keywords: ["font size", "scale", "zoom", t("Font"), t("Font size"), t("Zoom"), t("Scale"), t("Text size")] },
  { id: "workspace-tab-bar", section: "settings-appearance", label: t("Show workspace tab bar"), description: t("Open workspaces above the workspace area, kept on this device"), keywords: ["tab bar", "workspace", "tabs", "strip", t("Workspace"), t("Tabs")] },
  { id: "terminal-theme", section: "settings-appearance", label: t("Terminal and editor theme"), keywords: ["theme", "color scheme", t("color scheme"), t("Theme")] },
  { id: "terminal-scheme", section: "settings-appearance", label: t("Terminal color scheme"), description: t("Pick one scheme for dark and one for light terminals; import iTerm2, Windows Terminal or Ghostty schemes"), keywords: ["color scheme", "palette", "itermcolors", "windows terminal", "ghostty", "kitty", "catppuccin", "solarized", "dracula", "nord", "gruvbox", t("color scheme"), t("Import")] },
  { id: "terminal-font-size", section: "settings-appearance", label: t("Terminal font size"), keywords: ["font size", t("Font"), t("Font size")] },
  { id: "terminal-font-family", section: "settings-appearance", label: t("Terminal font"), keywords: ["font", "family", "cascadia", t("Font")] },
  { id: "terminal-contrast", section: "settings-appearance", label: t("Terminal contrast"), keywords: ["contrast", t("Contrast")], panel: "appearance-advanced" },
  { id: "default-terminal-mode", section: "settings-terminal", label: t("Default terminal mode"), description: t("Persistent terminal or temporary terminal"), keywords: ["durable", "persistent", "detach", t("Persistent"), "local", t("This computer"), t("Local terminal"), t("Local terminal mode"), t("Persistent component"), t("Persistent terminal component")] },
  { id: "close-action", section: "settings-terminal", label: t("When closing a tab with a running terminal"), keywords: ["close", "kill", "detach", t("Close"), t("Background")] },
  { id: "close-to-tray", section: "settings-terminal", label: t("Minimize to tray when closing the window"), description: t("The app keeps running in the system tray and sessions stay connected (Windows desktop only)"), keywords: ["tray", "minimize", "background", t("Tray"), t("Minimize"), t("Run in background"), t("quit")], available: () => DESKTOP && isWindows() },
  { id: "osc52", section: "settings-terminal", label: t("Allow the remote host to write to the clipboard (OSC 52)"), keywords: ["clipboard", "osc52", t("Clipboard")] },
  { id: "ctrl-v-paste", section: "settings-terminal", label: t("Ctrl+V pastes"), description: t("Windows: when off, Ctrl+V sends ^V"), keywords: ["paste", "ctrl+v", "clipboard", "vim", "^V", "quoted-insert", t("Block selection"), t("Paste"), t("Clipboard")], available: isWindows },
  { id: "terminal-confirm-multiline-paste", section: "settings-terminal", label: t("Multiline paste confirmation"), description: t("How to confirm before pasting multiple lines"), keywords: ["paste", "bracketed paste", t("Bracketed paste"), "multiline", "multi-line", "confirm", "clipboard", t("Paste"), t("Multiline"), t("Confirm"), t("Notice"), t("Clipboard")] },
  { id: "copy-on-select", section: "settings-terminal", label: t("Copy on select"), keywords: ["copy", "select", "clipboard", t("Copy"), t("Clipboard")] },
  { id: "terminal-link-activation", section: "settings-terminal", label: t("How links open"), description: t("Ctrl/Cmd+click or click to open links in the terminal"), keywords: ["link", "url", "hyperlink", "osc8", "click", "ctrl", "cmd", t("Links"), t("Hyperlinks"), t("Click")], panel: "terminal-advanced" },
  { id: "terminal-link-open-mode", section: "settings-terminal", label: t("Where links open"), description: t("Open http/https links in the system browser, inside NexTerm, or ask each time"), keywords: ["link", "url", "browser", "preview", "iframe", "open", t("Links"), t("Browser"), t("Preview"), t("Built-in"), t("Open location")], available: () => !isMobileShell() },
  { id: "terminal-trzsz", section: "settings-terminal", label: t("trzsz file transfer"), description: t("Upload or download files in the terminal when the host runs trz / tsz"), keywords: ["trzsz", "trz", "tsz", "rz", "sz", "zmodem", "upload", "download", "transfer", t("Upload"), t("Download"), t("File transfer")] },
  { id: "terminal-option-meta", section: "settings-terminal", label: t("Use Option as Meta"), description: t("Make the Option key send an ESC prefix in the terminal on macOS"), keywords: ["option", "meta", "alt", "esc", "tmux", "emacs", t("Keyboard")], available: isMac },
  { id: "terminal-port-discovery", section: "settings-terminal", label: t("Port discovery"), description: t("Detect newly listening ports on the remote side and offer one-click forwarding"), keywords: ["port", "discovery", "forward", "listen", "ss", "netstat", t("Ports"), t("Discover"), t("Forward"), t("Listener")], panel: "terminal-advanced" },
  { id: "terminal-gpu-acceleration", section: "settings-terminal", label: t("Terminal GPU acceleration"), description: t("Auto, on, or off for WebGL rendering"), keywords: ["gpu", "webgl", "render", "renderer", "acceleration", t("Hardware acceleration"), t("Rendering")], panel: "terminal-advanced" },
  { id: "terminal-scrollback", section: "settings-terminal", label: t("Scrollback history lines"), description: t("Number of scrollback lines kept on this device for each terminal"), keywords: ["scrollback", "history", "buffer", "lines", t("Scrolling"), t("Rollback"), t("History"), t("Lines")], panel: "terminal-advanced" },
  { id: "terminal-durable-history", section: "settings-terminal", label: t("Persistent terminal history limit"), description: t("Amount of output kept on the host for each new persistent terminal"), keywords: ["history", "durable", "limit", "quota", "scrollback", t("History"), t("Persistent"), t("Limit"), t("quota")], panel: "terminal-advanced", available: terminalDefaultUsesAccount },
  { id: "system-notifications", section: "settings-notifications", label: t("System notifications"), description: t("Show a system notification on this machine when a session needs attention or a long command finishes"), keywords: ["notification", "notify", "bell", "inbox", "osc9", t("Notifications"), t("System notifications"), t("Bell"), t("bell"), t("Inbox")] },
  { id: "state-rules-import", section: "settings-state-rules", label: t("Import or export status rules"), keywords: ["import", "export", "json", t("Import"), t("Export")] },
  { id: "state-rules-status", section: "settings-state-rules", label: t("Rule status per host"), description: t("Whether the persistent terminal component on each host has applied the current rules"), keywords: ["push", "helper", "host", t("Push"), t("Host"), t("Components"), t("Apply")] },
  { id: "keyword-highlight-presets", section: "settings-keyword-highlight", label: t("Built-in presets"), description: t("Highlighting for errors, warnings, success, IPv4 addresses and UUIDs"), keywords: ["preset", "error", "warning", "ip", "uuid", t("preset")] },
  { id: "keyword-highlight-preview", section: "settings-keyword-highlight", label: t("Highlight preview"), keywords: ["preview", "sample", t("Preview"), t("sample")] },
  { id: "layout-templates", section: "settings-layout-templates", label: t("Layout templates"), description: t("Save split layouts; open hosts from a template and run startup snippets"), keywords: ["layout", "template", "arrangement", "split", t("Layout"), t("Template"), t("Split panes")] },
  { id: "quick-commands", section: "settings-quick-commands", label: t("Quick commands"), description: t("Frequently used commands sent from the terminal key bar"), keywords: ["quick command", "snippet", "macro", t("Commands"), t("Frequently used commands"), t("Snippets"), t("Key bar")] },
  { id: "ai-max-turns", section: "settings-ai-run", label: t("Maximum steps per answer"), description: t("Most steps the AI assistant takes per answer, 1-999"), keywords: ["step", "steps", "limit", "max turns", t("steps"), t("maximum steps"), t("Limit")], panel: "ai-run-advanced" },
  { id: "ai-record-evidence", section: "settings-ai-run", label: t("Record run evidence"), description: t("Seal each run's tool output and final answer into an evidence record"), keywords: ["evidence", "audit", "record", "capture", t("evidence"), t("Audit"), t("record")] },
  { id: "voice-profiles", section: "settings-voice", label: t("Recognition profiles"), description: t("Voice input profiles: add, edit, delete and choose the default; they sync with the account"), keywords: ["voice", "profile", "default", "sync", t("Voice"), t("Profile"), t("Default")] },
  { id: "voice-chat-profile", section: "settings-voice", label: t("Profile for the AI input box"), description: t("The voice input profile used in the AI input box; empty uses the default profile"), keywords: ["voice", "profile", "chat", "scene", t("Voice"), t("Profile")] },
  { id: "voice-terminal-profile", section: "settings-voice", label: t("Profile for terminals"), description: t("The voice input profile used in terminals; empty uses the default profile"), keywords: ["voice", "profile", "terminal", "scene", t("Voice"), t("Profile"), t("Terminal")] },
  { id: "voice-provider", section: "settings-voice", label: t("Recognition service"), description: t("Speech recognition service: built-in browser, OpenAI-compatible, Alibaba Cloud Bailian, Volcengine, Deepgram or AssemblyAI"), keywords: ["voice", "speech", "asr", "whisper", "dashscope", "volcengine", "deepgram", "assemblyai", "groq", t("Voice"), t("Recognition"), t("Dictation")] },
  { id: "voice-language", section: "settings-voice", label: t("Recognition language"), description: t("Speech recognition language"), keywords: ["voice", "language", t("Voice"), t("Language")] },
  { id: "voice-cleanup", section: "settings-voice", label: t("AI cleanup"), description: t("Use AI to clean up recognized text: off, on demand or automatic"), keywords: ["voice", "cleanup", "polish", t("Voice"), t("Clean up"), t("Polish")] },
  { id: "voice-terminal-enter", section: "settings-voice", label: t("Press Enter after inserting"), description: t("Submit voice text immediately after it is inserted into a terminal (off by default)"), keywords: ["voice", "enter", "submit", "terminal", t("Voice"), t("Enter"), t("Terminal")] },
  { id: "voice-retry", section: "settings-voice", label: t("Attempts when an upload fails"), keywords: ["voice", "retry", "attempts", "upload", "timeout", t("Voice"), t("Retry")], panel: "voice-advanced" },
  { id: "voice-silence-threshold", section: "settings-voice", label: t("Silence threshold (dBFS)"), keywords: ["voice", "silence", "threshold", "noise", "dbfs", "volume", t("Voice"), t("Microphone")], panel: "voice-advanced" },
  { id: "voice-max-recording", section: "settings-voice", label: t("Maximum recording length (seconds)"), keywords: ["voice", "recording", "length", "limit", "duration", t("Voice"), t("Limit")], panel: "voice-advanced" },
  { id: "voice-end-silence", section: "settings-voice", label: t("Sentence pause (ms)"), keywords: ["voice", "pause", "sentence", "segmentation", "silence", "endpoint", t("Voice")], panel: "voice-advanced" },
  { id: "voice-silence-stop", section: "settings-voice", label: t("Auto-stop on silence (seconds)"), keywords: ["voice", "silence", "auto stop", "stop", "timeout", t("Voice")], panel: "voice-advanced" },
  { id: "voice-sounds", section: "settings-voice", label: t("Cue sounds"), keywords: ["voice", "sound", "cue", "beep", "audio", t("Voice")], panel: "voice-advanced" },
  { id: "memory-mode", section: "settings-memory", label: t("AI uses memory"), description: t("Reference memory, allow memory tools, or turn off"), keywords: ["memory", "inject", "tool", t("Memory"), t("Memory tools"), t("Reference")] },
  { id: "vault-password", section: "settings-vault", label: t("Protect credentials with a password"), keywords: ["password", "credential", "vault", t("Password"), t("Credentials")] },
  { id: "vault-auto-lock", section: "settings-vault", label: t("Auto-lock when idle"), keywords: ["lock", "idle", "timeout", t("lock"), t("Credentials")] },
  { id: "app-lock-idle", section: "settings-app-lock", label: t("Idle auto-lock for NexTerm"), keywords: ["lock screen", "idle", "timeout", t("lock screen"), t("lock")] },
  { id: "ai-durable-wait", section: "settings-production", label: t("Maximum wait for the persistent terminal"), keywords: ["ai", "wait", "timeout", "durable", "persistent", "terminal", t("Persistent"), t("Terminal")], panel: "production-advanced" },
  {
    id: "mcp-server",
    section: DESKTOP ? "settings-ai-run" : "settings-account",
    label: t("MCP server"),
    description: DESKTOP ? t("Let MCP clients such as Claude Code use the AI assistant's tools on this computer") : t("Let MCP clients such as Claude Code use the AI assistant's tools as your account"),
    keywords: ["mcp", "claude", "cursor", "model context protocol", "token", t("MCP server"), t("Tokens")],
    available: () => reportedVisible("mcp-server"),
  },
  {
    id: "account-encryption",
    section: "settings-account",
    label: t("Encrypted account"),
    description: t("Devices that can read the account, approving a new device, and the account key"),
    keywords: ["e2ee", "end-to-end", "encryption", "device", "approve", "account key", "fingerprint", "qr", t("Encryption"), t("Account key"), t("Fingerprint")],
    available: () => DESKTOP && reportedVisible("account-encryption"),
  },
  { id: "local-helper-exposure", section: "settings-account", label: t("Expose local terminals to server accounts"), description: t("Let browsers and phones on the same account take over this machine's terminals"), keywords: ["expose", "remote", "local terminal", t("Expose"), t("Local terminal"), t("remote")], available: () => DESKTOP && reportedVisible("local-helper-exposure") },
];

export type SettingsSearchResult =
  | { kind: "section"; key: string; sectionId: string; label: string; detail: string }
  | { kind: "item"; key: string; sectionId: string; itemId: string; label: string; detail: string; panel?: SettingsPanelId };

const normalize = (text: string) => text.toLowerCase().normalize("NFKC");

function matches(haystack: string, tokens: readonly string[]): boolean {
  return tokens.every((token) => haystack.includes(token));
}

// A query is split on whitespace and every token must appear somewhere in the
// entry's label, description or keywords. Section matches come first.
export function searchSettings(
  query: string,
  sections: readonly { id: string; label: string }[],
): SettingsSearchResult[] {
  const tokens = normalize(query).split(/\s+/).filter(Boolean);
  if (tokens.length === 0) return [];
  const labelOf = new Map(sections.map((section) => [section.id, section.label]));
  const sectionResults: SettingsSearchResult[] = [];
  for (const section of sections) {
    const meta = SECTION_SEARCH[section.id as SettingsSectionId];
    const text = normalize([section.label, meta?.description ?? "", ...(meta?.keywords ?? [])].join(" "));
    if (matches(text, tokens)) {
      sectionResults.push({
        kind: "section",
        key: section.id,
        sectionId: section.id,
        label: section.label,
        detail: meta?.description ?? "",
      });
    }
  }
  const itemResults: SettingsSearchResult[] = [];
  for (const item of SETTINGS_ITEMS) {
    const sectionLabel = labelOf.get(item.section);
    if (item.available && !item.available()) continue;
    if (!sectionLabel) continue; // The section is not available on this platform.
    const text = normalize([item.label, item.description ?? "", ...(item.keywords ?? [])].join(" "));
    if (matches(text, tokens)) {
      itemResults.push({
        kind: "item",
        key: `${item.section}:${item.id}`,
        sectionId: item.section,
        itemId: item.id,
        panel: item.panel,
        label: item.label,
        detail: sectionLabel,
      });
    }
  }
  return [...sectionResults, ...itemResults];
}
