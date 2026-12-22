import { create } from "zustand";
import { editList, liveItems, mergeLists, parseMergedList, type MergedList } from "../../app/mergedList";
import { createSyncedPreference } from "../../app/syncedPreference";
import { useUi } from "../../app/store";
import type { Asset } from "../../ipc/commands";
import { t as tr } from "../../i18n";
import { describeError } from "../../ui/errorText";

// The longest name the backend stores (internal/account/preferences_merged.go).
const MAX_NAME_LENGTH = 200;

export interface ConnectTemplate {
  id: string;
  name: string;
  kind: Exclude<Asset["kind"], "device">;
  port: number;
  username: string;
  authKind: string;
  keyOrigin: "ref" | "vault";
  keyPath: string;
  vaultCredId: string;
  jumpAssetId: string;
  proxyCommand: string;
  forwardAgent: boolean;
  agentSocket: string;
  certPath: string;
  startupCommand: string;
  encoding: string;
  envText: string;
}

export type ConnectTemplateInput = Omit<ConnectTemplate, "id">;

const KINDS = new Set(["ssh", "winrm", "local", "docker", "mysql", "postgres", "redis", "rdp", "vnc", "telnet"]);

type TemplateValue = Omit<ConnectTemplate, "id">;

// The Android file picker hands out a copy inside the app's data that is deleted after use or with the host it was
// picked for, so its path means nothing later or on another device.
const PICKED_COPY = /\/(?:cache\/wails-picker|nexterm\/picked-keys)\//;
const lastingPath = (value: unknown) => (typeof value === "string" && !PICKED_COPY.test(value) ? value : "");
const text = (value: unknown, fallback = "") => (typeof value === "string" ? value : fallback);

function parseTemplate(raw: unknown): TemplateValue | null {
  if (!raw || typeof raw !== "object") return null;
  const t = raw as Record<string, unknown>;
  if (typeof t.name !== "string" || t.name.trim() === "") return null;
  if (typeof t.kind !== "string" || !KINDS.has(t.kind)) return null;
  return {
    name: [...t.name].slice(0, MAX_NAME_LENGTH).join(""),
    kind: t.kind as TemplateValue["kind"],
    port: typeof t.port === "number" && Number.isInteger(t.port) && t.port >= 0 && t.port <= 65535 ? t.port : 22,
    username: text(t.username),
    authKind: text(t.authKind, "password"),
    keyOrigin: t.keyOrigin === "vault" ? "vault" : "ref",
    keyPath: lastingPath(t.keyPath),
    vaultCredId: text(t.vaultCredId),
    jumpAssetId: text(t.jumpAssetId),
    proxyCommand: text(t.proxyCommand),
    forwardAgent: t.forwardAgent === true,
    agentSocket: text(t.agentSocket),
    certPath: lastingPath(t.certPath),
    startupCommand: text(t.startupCommand),
    encoding: text(t.encoding, "utf-8"),
    envText: text(t.envText),
  };
}

// Templates follow the account. A path in one may exist on only some devices; connecting says so there.
const connectTemplates = createSyncedPreference<MergedList<TemplateValue>>({
  key: "explorer.connectTemplates",
  localKey: "nexterm.connectTemplates.v1",
  parse: (raw) =>
    parseMergedList(raw, parseTemplate, (entry) => {
      const id = (entry as { id?: unknown } | null)?.id;
      const value = parseTemplate(entry);
      return typeof id === "string" && id !== "" && value ? { id, value } : null;
    }),
  fallback: () => ({ items: [] }),
  reconcile: (account, saved) => mergeLists(account, saved),
});

const currentTemplates = (): ConnectTemplate[] =>
  liveItems(connectTemplates.get()).flatMap((item) => (item.value ? [{ ...item.value, id: item.id }] : []));

function save(next: MergedList<TemplateValue>): void {
  connectTemplates.set(next).catch((error: unknown) =>
    useUi.getState().pushToast("error", tr("Save failed: {value}", { value: describeError(error) })),
  );
}

interface ConnectTemplatesState {
  templates: ConnectTemplate[];
  /** Returns null when the input makes no usable template. */
  add: (input: ConnectTemplateInput) => ConnectTemplate | null;
  remove: (id: string) => void;
}

export const useConnectTemplates = create<ConnectTemplatesState>((_, get) => ({
  templates: currentTemplates(),
  add: (input) => {
    const value = parseTemplate(input);
    if (!value) return null;
    const id = `tpl-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
    save(editList(connectTemplates.get(), id, { value }));
    return { ...value, id };
  },
  remove: (id) => {
    if (get().templates.some((t) => t.id === id)) save(editList(connectTemplates.get(), id, { removed: true }));
  },
}));

connectTemplates.subscribe(() => {
  const next = currentTemplates();
  if (JSON.stringify(next) !== JSON.stringify(useConnectTemplates.getState().templates)) useConnectTemplates.setState({ templates: next });
});

// restrictTemplateForServer drops the settings a multi-user server rejects, so applying a template
// there never selects them. It reports which fields were dropped.
export function restrictTemplateForServer(t: ConnectTemplate): { template: ConnectTemplate; dropped: string[] } {
  const dropped: string[] = [];
  const next = { ...t };
  if (next.kind === "local") {
    next.kind = "ssh";
    dropped.push(tr("Local terminal type"));
  }
  if (next.authKind === "agent") {
    next.authKind = "password";
    dropped.push(tr("SSH Agent authentication"));
  }
  if (next.proxyCommand) {
    next.proxyCommand = "";
    dropped.push(tr("Proxy command"));
  }
  if (next.forwardAgent) {
    next.forwardAgent = false;
    dropped.push(tr("Agent forwarding"));
  }
  if (next.agentSocket) {
    next.agentSocket = "";
    dropped.push("Agent socket");
  }
  if (next.certPath) {
    next.certPath = "";
    dropped.push(tr("Certificate path"));
  }
  if (next.keyPath || next.keyOrigin === "ref") {
    if (next.keyPath) dropped.push(tr("Private key path"));
    next.keyPath = "";
    next.keyOrigin = "vault";
  }
  return { template: next, dropped };
}
