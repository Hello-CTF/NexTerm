import { t } from "../../i18n";
// Which parts of the asset form each kind shows, and the defaults a kind brings. The editor reads this table instead
// of repeating kind comparisons, so a new protocol is one row.

export type AssetFormKind =
  | "ssh"
  | "winrm"
  | "local"
  | "docker"
  | "docker-context"
  | "kubernetes"
  | "k8s"
  | "mysql"
  | "postgres"
  | "redis"
  | "rdp"
  | "vnc"
  | "telnet";

export type ViaTarget = "ssh" | "ssh-or-device";

export interface AssetKindFields {
  defaultPort: number;
  // The host and port inputs and the port probe.
  network: boolean;
  username: boolean;
  // The auth-method select and the key sections; protocols with only a stored password skip them.
  authMethod: boolean;
  // A password credential can be stored for the asset.
  password: boolean;
  // Connects through another asset; the value says which assets qualify.
  via: ViaTarget | null;
  // The SSH advanced section (terminal mode, jump host, env, ...).
  sshAdvanced: boolean;
  // Protocol-specific option groups.
  remote: "rdp" | "vnc" | null;
  // The optional Wake-on-LAN MAC and broadcast options.
  wake: boolean;
  // The terminal encoding select outside the SSH advanced section, for terminal kinds without that section.
  terminalEncoding: boolean;
  // The protocol sends everything, passwords included, as plain text; the form warns about it.
  plaintext: boolean;
  // The Telnet terminal options: local echo and what Enter sends.
  telnetOptions: boolean;
  // The WinRM authentication protocol and its Kerberos settings.
  winrmAuth: boolean;
  // The Kubernetes cluster section: API server TLS, namespace and the token, certificate or kubeconfig credential.
  kube: boolean;
}

const NONE: AssetKindFields = {
  defaultPort: 22,
  network: true,
  username: true,
  authMethod: true,
  password: false,
  via: null,
  sshAdvanced: false,
  remote: null,
  wake: false,
  terminalEncoding: false,
  plaintext: false,
  telnetOptions: false,
  winrmAuth: false,
  kube: false,
};

const DATABASE: AssetKindFields = { ...NONE, authMethod: false, password: true, via: "ssh" };

export const ASSET_KIND_FIELDS: Record<AssetFormKind, AssetKindFields> = {
  ssh: { ...NONE, sshAdvanced: true, wake: true },
  winrm: { ...NONE, defaultPort: 5985, wake: true, winrmAuth: true },
  local: { ...NONE, network: false, username: false, authMethod: false },
  docker: { ...NONE, sshAdvanced: true, wake: true },
  "docker-context": NONE,
  kubernetes: NONE,
  k8s: { ...NONE, defaultPort: 6443, username: false, authMethod: false, via: "ssh", kube: true },
  mysql: { ...DATABASE, defaultPort: 3306 },
  postgres: { ...DATABASE, defaultPort: 5432 },
  redis: { ...DATABASE, defaultPort: 6379 },
  rdp: { ...DATABASE, defaultPort: 3389, via: "ssh-or-device", remote: "rdp", wake: true },
  vnc: { ...DATABASE, defaultPort: 5900, username: false, via: "ssh-or-device", remote: "vnc", wake: true },
  // Login happens inside the terminal: the device prompts for its own username and password.
  telnet: { ...NONE, defaultPort: 23, username: false, authMethod: false, terminalEncoding: true, plaintext: true, telnetOptions: true },
};

export function assetKindFields(kind: string): AssetKindFields {
  return ASSET_KIND_FIELDS[kind as AssetFormKind] ?? NONE;
}

// Kinds whose connection is only a terminal: no command channel and no file service, so the file tree, host ports,
// containers, forwarding and logs have nothing to work with.
const TERMINAL_ONLY_KINDS = new Set(["telnet"]);

export function hostToolsSupported(kind: string | null | undefined): boolean {
  return !kind || !TERMINAL_ONLY_KINDS.has(kind);
}

export function isRemoteDesktopKind(kind: string): kind is "rdp" | "vnc" {
  return kind === "rdp" || kind === "vnc";
}

// Options the remote desktop form edits. The backend reads viaAssetId, promptPassword, domain, width, height and legacyTLS;
// clipboard, clipboardAutoSync, commandAsCtrl, viewOnly and h264 are read by the client.
export interface RemoteDesktopOptions {
  domain: string;
  promptPassword: boolean;
  clipboard: boolean;
  // Paste sends the local clipboard first, and a remote copy reaches the local clipboard while the tab is in front.
  clipboardAutoSync: boolean;
  // On a Mac, Command is sent as Ctrl; see defaultCommandAsCtrl.
  commandAsCtrl: boolean;
  viewOnly: boolean;
  // RDP only: also accept TLS 1.0/1.1 for hosts that offer nothing newer.
  legacyTLS: boolean;
  // RDP only: offer H.264 (AVC420) on the graphics pipeline, decoded by the browser's WebCodecs. On unless turned off;
  // a browser without H.264 in WebCodecs falls back to the other codecs by itself.
  h264: boolean;
  resolution: "follow" | "fixed";
  width: number;
  height: number;
}

export const DEFAULT_RESOLUTION = { width: 1920, height: 1080 };

// defaultCommandAsCtrl is the Command-as-Ctrl setting an asset has until it is changed: on for RDP, whose remote
// side is Windows, and off for VNC, whose remote side may be a Mac.
export function defaultCommandAsCtrl(kind: string): boolean {
  return kind === "rdp";
}

function positiveInt(value: unknown): number {
  return typeof value === "number" && Number.isInteger(value) && value > 0 ? value : 0;
}

export function readRemoteDesktopOptions(kind: string, options: Record<string, unknown> | undefined): RemoteDesktopOptions {
  const raw = options ?? {};
  const width = positiveInt(raw.width);
  const height = positiveInt(raw.height);
  const fixed = width > 0 && height > 0;
  return {
    domain: typeof raw.domain === "string" ? raw.domain : "",
    promptPassword: raw.promptPassword === true,
    clipboard: raw.clipboard !== false,
    clipboardAutoSync: raw.clipboardAutoSync !== false,
    commandAsCtrl: typeof raw.commandAsCtrl === "boolean" ? raw.commandAsCtrl : defaultCommandAsCtrl(kind),
    // A VNC session starts read-only only when asked; the default is a normal session.
    viewOnly: raw.viewOnly === true,
    legacyTLS: kind === "rdp" && raw.legacyTLS === true,
    h264: raw.h264 !== false,
    resolution: kind === "rdp" && fixed ? "fixed" : "follow",
    width: fixed ? width : DEFAULT_RESOLUTION.width,
    height: fixed ? height : DEFAULT_RESOLUTION.height,
  };
}

// writeRemoteDesktopOptions applies the form values on top of the asset's existing options and drops the keys of
// the other protocol, so editing a host never loses an option this form does not own.
export function writeRemoteDesktopOptions(
  kind: "rdp" | "vnc",
  base: Record<string, unknown>,
  values: RemoteDesktopOptions,
): Record<string, unknown> {
  const options = { ...base };
  delete options.domain;
  delete options.width;
  delete options.height;
  delete options.promptPassword;
  delete options.clipboard;
  delete options.clipboardAutoSync;
  delete options.commandAsCtrl;
  delete options.viewOnly;
  delete options.legacyTLS;
  delete options.h264;
  if (values.promptPassword) options.promptPassword = true;
  if (!values.clipboard) options.clipboard = false;
  if (!values.clipboardAutoSync) options.clipboardAutoSync = false;
  if (values.commandAsCtrl !== defaultCommandAsCtrl(kind)) options.commandAsCtrl = values.commandAsCtrl;
  if (kind === "rdp") {
    if (values.domain.trim()) options.domain = values.domain.trim();
    if (values.legacyTLS) options.legacyTLS = true;
    if (!values.h264) options.h264 = false;
    if (values.resolution === "fixed") {
      options.width = values.width;
      options.height = values.height;
    }
  } else if (values.viewOnly) {
    options.viewOnly = true;
  }
  return options;
}

export function validateResolution(width: number, height: number): string | null {
  if (!Number.isInteger(width) || !Number.isInteger(height)) return t("The resolution must be an integer");
  if (width < 640 || height < 480) return t("The resolution cannot be smaller than 640 x 480");
  if (width > 8192 || height > 8192) return t("The resolution cannot be larger than 8192 x 8192");
  return null;
}

// Options the SSH advanced section writes. They mean nothing to another protocol.
const SSH_OPTION_KEYS = [
  "jumpAssetId",
  "proxyCommand",
  "agentSocket",
  "certPath",
  "startupCommand",
  "terminalMode",
  "encoding",
  "env",
  "forwardAgent",
  "pasteUploadDir",
  "pasteTerminalDir",
  "pasteNoRandomDir",
  "backupBeforeOverwrite",
  "fileChannel",
];
const TELNET_OPTION_KEYS = ["localEcho", "sendCrlf"];
export const TELNET_LOCAL_ECHO = ["auto", "on", "off"] as const;
export type TelnetLocalEcho = (typeof TELNET_LOCAL_ECHO)[number];

export function readTelnetLocalEcho(options: Record<string, unknown> | undefined): TelnetLocalEcho {
  const value = options?.localEcho;
  return value === "on" || value === "off" ? value : "auto";
}

// writeTelnetOptions stores only the values that differ from the defaults (auto echo, CR NUL).
export function writeTelnetOptions(base: Record<string, unknown>, localEcho: TelnetLocalEcho, sendCrlf: boolean): Record<string, unknown> {
  const options = { ...base };
  if (localEcho !== "auto") options.localEcho = localEcho;
  else delete options.localEcho;
  if (sendCrlf) options.sendCrlf = true;
  else delete options.sendCrlf;
  return options;
}

// The WinRM authentication options. NTLM is the backend default and is stored as an absent key; Basic is not offered
// for new assets but an asset that already uses it keeps it.
export type WinRMAuth = "ntlm" | "kerberos" | "basic";

export interface WinRMAuthOptions {
  auth: WinRMAuth;
  // Kerberos only; empty values let the backend derive the realm from the user name, find the KDCs through DNS
  // and use HTTP/<host> as the SPN.
  kerberosRealm: string;
  kerberosKdc: string;
  kerberosSpn: string;
}

const WINRM_OPTION_KEYS = ["auth", "kerberosRealm", "kerberosKdc", "kerberosSpn"];

function optionText(value: unknown): string {
  return typeof value === "string" ? value : "";
}

export function readWinRMAuthOptions(options: Record<string, unknown> | undefined): WinRMAuthOptions {
  const raw = options ?? {};
  const auth = optionText(raw.auth).trim().toLowerCase();
  return {
    auth: auth === "kerberos" || auth === "basic" ? auth : "ntlm",
    kerberosRealm: optionText(raw.kerberosRealm),
    kerberosKdc: optionText(raw.kerberosKdc),
    kerberosSpn: optionText(raw.kerberosSpn),
  };
}

// writeWinRMAuthOptions stores the protocol when it is not the NTLM default, and the Kerberos settings only while
// Kerberos is selected.
export function writeWinRMAuthOptions(base: Record<string, unknown>, values: WinRMAuthOptions): Record<string, unknown> {
  const options = { ...base };
  for (const key of WINRM_OPTION_KEYS) delete options[key];
  if (values.auth !== "ntlm") options.auth = values.auth;
  if (values.auth === "kerberos") {
    if (values.kerberosRealm.trim()) options.kerberosRealm = values.kerberosRealm.trim();
    if (values.kerberosKdc.trim()) options.kerberosKdc = values.kerberosKdc.trim();
    if (values.kerberosSpn.trim()) options.kerberosSpn = values.kerberosSpn.trim();
  }
  return options;
}

// Options the local terminal form writes; on another kind they would describe a shell that does not run there.
const LOCAL_OPTION_KEYS = ["shell", "cwd"];
const REMOTE_DESKTOP_OPTION_KEYS = ["domain", "width", "height", "promptPassword", "clipboard", "clipboardAutoSync", "commandAsCtrl", "viewOnly", "legacyTLS", "h264"];

// optionsForKindChange drops the options the previous kind's form wrote when an asset changes kind, so a host switched
// from SSH to RDP (or back) does not keep hidden settings the new form can neither show nor clear.
// The options of a Kubernetes cluster asset (see src/features/kube/kubeAssetForm.ts).
export const KUBE_OPTION_KEYS = ["namespace", "apiPath", "caData", "tlsServerName", "insecureSkipVerify", "context", "aiRead"] as const;

export function optionsForKindChange(from: string, to: string, options: Record<string, unknown>): Record<string, unknown> {
  if (from === to) return { ...options };
  const next = { ...options };
  const fromFields = assetKindFields(from);
  const toFields = assetKindFields(to);
  if (fromFields.sshAdvanced && !toFields.sshAdvanced) for (const key of SSH_OPTION_KEYS) delete next[key];
  if (fromFields.remote && !toFields.remote) for (const key of REMOTE_DESKTOP_OPTION_KEYS) delete next[key];
  if (from === "local") for (const key of LOCAL_OPTION_KEYS) delete next[key];
  if (fromFields.telnetOptions && !toFields.telnetOptions) for (const key of TELNET_OPTION_KEYS) delete next[key];
  if (fromFields.winrmAuth && !toFields.winrmAuth) for (const key of WINRM_OPTION_KEYS) delete next[key];
  if (fromFields.kube && !toFields.kube) for (const key of KUBE_OPTION_KEYS) delete next[key];
  if (fromFields.terminalEncoding && !toFields.terminalEncoding && !toFields.sshAdvanced) delete next.encoding;
  return next;
}
