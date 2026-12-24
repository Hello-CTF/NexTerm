import type { E2EEWorkspaceItemRef, E2EEWorkspaceReview, E2EEWorkspaceReviewField } from "../../ipc/generated/types";
import { t } from "../../i18n";
import { STATE_RULE_TARGETS } from "../session/stateRuleDraft";
import { itemKey } from "./serverData";

interface FieldText {
  label: string;
  /** What it can do, said for somebody who did not write it. */
  effect: string;
}

const CERTIFICATE: FieldText = {
  label: t("Skip TLS certificate verification (insecure)"),
  effect: t("The certificate of the server is not checked, so another computer can pretend to be this server and read what you send."),
};
const ENVIRONMENT: FieldText = {
  label: t("Environment variables"),
  effect: t("They are set for the terminal. Some variables make programs load other code or run commands."),
};

const AUTHORITY: FieldText = {
  label: t("Own certificate authority"),
  effect: t("The connection trusts the certificates of this authority. Whoever holds its key can pretend to be the server and read what you send."),
};
const CERTIFICATE_NAME: FieldText = {
  label: t("Name in the certificate"),
  effect: t("The certificate is checked for this name and not for the address, so another server with such a certificate can answer."),
};

const FILE = t("NexTerm reads this file on your computer to connect to the cluster. A token in it is sent there.");

// What acts in internal/sync/e2ee_workspace_review.go and internal/kube/kubeconfig_targets.go.
const FIELDS: Record<string, FieldText> = {
  proxyCommand: { label: "ProxyCommand", effect: t("This command runs on your computer each time you connect to the host.") },
  startupCommand: { label: t("Startup command"), effect: t("This command runs on the host, or in the container, each time a terminal opens.") },
  initialCommand: { label: t("First command"), effect: t("This command runs on the host as soon as you are connected.") },
  shell: { label: t("Shell program"), effect: t("This program starts when the terminal opens. For a local terminal it runs on your computer.") },
  shellArgs: { label: t("Shell arguments"), effect: t("They are passed to the shell when the terminal opens, and can contain commands. For a local terminal they run on your computer.") },
  cwd: { label: t("Start directory"), effect: t("The terminal opens in this folder. Programs may load settings from there.") },
  env: ENVIRONMENT,
  envText: ENVIRONMENT,
  agentSocket: { label: t("Address of the SSH agent"), effect: t("NexTerm asks the program at this address on your computer to sign in with your SSH keys.") },
  forwardAgent: { label: t("Agent forwarding"), effect: t("While you are connected, the host can sign in to other hosts with the SSH keys of your computer.") },
  autoAcceptUnknownHost: { label: t("Accept unknown host keys"), effect: t("Every host key that is new to this account is accepted without asking you, so another computer can pretend to be the host.") },
  acceptInvalidCerts: CERTIFICATE,
  insecureSkipVerify: CERTIFICATE,
  "insecure-skip-tls-verify": CERTIFICATE,
  caCert: AUTHORITY,
  caData: AUTHORITY,
  caFile: AUTHORITY,
  serverName: CERTIFICATE_NAME,
  tlsServerName: CERTIFICATE_NAME,
  "tls-server-name": CERTIFICATE_NAME,
  tls: { label: "TLS", effect: t("With this mode the connection may not be encrypted, or the certificate of the server is not checked. Another computer can then pretend to be the server and read what you send.") },
  auth: { label: t("Authentication"), effect: t("With \"basic\" the password itself is sent to the host. Without an encrypted connection others can read it.") },
  legacyTLS: { label: t("Allow legacy TLS (1.0/1.1)"), effect: t("The connection may use old encryption that an attacker on the way can break.") },
  aiRead: { label: t("Let the AI read"), effect: t("The AI assistant and MCP clients can read this cluster.") },
  exec: { label: t("Sign-in program of the cluster"), effect: t("This program runs on your computer to sign in to the cluster.") },
  "exec.env": { label: t("Environment variables of the sign-in program"), effect: t("They are set for the program that signs in to the cluster. Some variables make programs load other code or run commands.") },
  "auth-provider": { label: "auth-provider", effect: t("This older way to sign in to a cluster can start a program on your computer.") },
  "certificate-authority": { label: "certificate-authority", effect: FILE },
  tokenFile: { label: "tokenFile", effect: FILE },
  "client-certificate": { label: "client-certificate", effect: FILE },
  "client-key": { label: "client-key", effect: FILE },
  as: { label: "as", effect: t("Every request to the cluster is made in the name of this user.") },
  pattern: { label: t("Pattern"), effect: t("When this matches the output of a terminal, the rule takes effect, on every host it is for.") },
  state: { label: t("Status"), effect: t("NexTerm then shows this status for the session and notifies you accordingly.") },
  keys: { label: t("Response key"), effect: t("A button offers to type this into the terminal when the rule matches. Your click sends it.") },
  description: { label: t("Description of a skill of NexTerm"), effect: t("It replaces the text by which the AI decides when to use this skill.") },
  body: { label: t("Instructions of a skill of NexTerm"), effect: t("They replace the instructions that come with NexTerm. The AI follows them when it uses this skill.") },
  disabled: { label: t("Skill of NexTerm turned off"), effect: t("The AI no longer uses this skill.") },
};

const BY_NAME = new Map(Object.entries(FIELDS).map(([name, text]) => [name.toLowerCase(), text]));

/**
 * The name and the effect of a field, or null for one that this version does not know. The backend reads options without
 * regard to case, so an option in other letters acts just the same.
 */
export const reviewFieldText = (field: string): FieldText | null => BY_NAME.get(field.toLowerCase()) ?? null;

/** Values that only say where a connection goes and who signs in, or that belong to the entry itself. */
const LABELS: Record<string, string> = {
  type: t("Type"),
  address: t("Address"),
  port: t("Port"),
  user: t("Username"),
  credential: t("Credential"),
  jumpHost: t("Jump host"),
  proxy: t("Proxy"),
  clipboard: t("Shared clipboard"),
  name: t("Name"),
  model: t("Model"),
  fingerprint: t("Fingerprint"),
  keyType: t("Key type"),
  apiKey: t("API key"),
  password: t("Password"),
  note: t("Notes"),
  tags: t("Tags"),
  groupId: t("Group"),
  keyPath: t("Private key file"),
  value: t("Value"),
  secret: t("Password or key"),
  steps: t("Steps"),
  stepsJson: t("Steps"),
};
/** The name of a value for the user, or "" for a technical one that is shown as it is. */
export const fieldLabel = (field: string): string => reviewFieldText(field)?.label ?? (Object.hasOwn(LABELS, field) ? LABELS[field] : "");
/**
 * What the plain values of the entries are called where they are judged. A label of FIELDS says what a value does when it
 * acts, such as the instructions of a skill of NexTerm, and does not fit the same field of a snippet.
 */
const PLAIN: Record<string, string> = {
  description: t("Description"),
  body: t("Content"),
  disabled: t("Turned off"),
  enabled: t("Enabled"),
  authKind: t("Authentication method"),
  auth: t("Authentication method"),
  defaultAuthKind: t("Default authentication"),
  defaultKeyPath: t("Default private key path"),
  parentId: t("Parent group"),
  assetId: t("Host"),
  label: t("Name"),
  text: t("Text"),
  appendEnter: t("Send Enter after the text"),
  listenPort: t("Local port"),
  targetHost: t("Target host"),
  targetPort: t("Target port"),
  scope: t("Applies to"),
  lines: t("Bottom lines"),
  prompt: t("Prompt"),
  schedule: t("Scheduled time"),
  timezone: t("Time zone"),
  timeoutMs: t("Time limit"),
  sessionId: t("Internal reference"),
  deviceId: t("Device"),
  deviceName: t("Device name"),
  modelProfileId: t("Model"),
  topic: t("Topic"),
  content: t("Content"),
  language: t("Language"),
  temperature: t("Temperature"),
  contextWindow: t("Context window"),
  reasoningEffort: t("Reasoning effort"),
  terminalMode: t("Terminal mode"),
  localEcho: t("Local echo"),
  viewOnly: t("View only"),
  icon: t("Icon"),
  width: t("Width"),
  height: t("Height"),
  domain: t("Domain"),
  certPath: t("Certificate path"),
  namespace: t("Namespace"),
  context: t("Context"),
  layout: t("Layout"),
};
const SKILL: Record<string, string> = { body: t("Instructions") };
const RULE: Record<string, string> = { region: t("Match area"), state: t("When matched, treat as") };
const BY_KIND: Partial<Record<string, Record<string, string>>> = { ai_skills: SKILL, recognition_rules: RULE, voice_profiles: { region: t("Region") } };
const own = (labels: Record<string, string> | undefined, name: string) => (labels && Object.hasOwn(labels, name) ? labels[name] : "");

/** The name of a value that does nothing by itself, or of one that is compared with another version. */
export const plainLabel = (field: string, kind: string): string => own(BY_KIND[kind], field) || own(PLAIN, field) || fieldLabel(field);

const SWITCHES = new Set([
  "enabled", "disabled", "appendEnter", "forwardAgent", "autoAcceptUnknownHost", "acceptInvalidCerts", "insecureSkipVerify", "legacyTLS", "aiRead",
  "strictHostKey", "tls", "localEcho", "sendCrlf", "h264", "viewOnly", "commandAsCtrl", "clipboard", "clipboardAutoSync", "backupBeforeOverwrite",
  "pasteUploadDir", "pasteTerminalDir", "pasteNoRandomDir", "inventory", "promptPassword", "stream", "terminalEnter", "useContext",
]);
const AUTHENTICATION: Record<string, string> = {
  password: t("Password"),
  "keyboard-interactive": t("Keyboard-interactive (password)"),
  key: t("Private key"),
  agent: "SSH Agent",
  token: t("Bearer token"),
  cert: t("Client certificate"),
};
const VALUES: Record<string, Record<string, string>> = {
  authKind: AUTHENTICATION,
  defaultAuthKind: AUTHENTICATION,
  terminalMode: { durable: t("Persistent terminal"), regular: t("Temporary terminal") },
};
const RULE_VALUES: Record<string, Record<string, string>> = {
  region: { bottom: t("Bottom of screen"), title: t("Window title") },
  scope: { global: t("All hosts"), host: t("This host only") },
  state: Object.fromEntries(STATE_RULE_TARGETS.map(({ value, label }) => [value, label])),
};

/** A value in words, for the fixed ones that NexTerm itself writes, or "" for every other one, which is shown exactly. */
export function plainValue(field: string, text: string, kind: string): string {
  if (field === "timeoutMs" && /^\d{1,12}$/.test(text)) return `${Number(text) / 1000} s`;
  if (SWITCHES.has(field) && (text === "true" || text === "false")) {
    if (field === "disabled") return text === "true" ? t("Yes") : t("No");
    return text === "true" ? t("On") : t("Off");
  }
  return (kind === "recognition_rules" ? own(Object.hasOwn(RULE_VALUES, field) ? RULE_VALUES[field] : undefined, text) : "") || own(Object.hasOwn(VALUES, field) ? VALUES[field] : undefined, text);
}

/** An address together with a credential and nothing that acts. Any other level, also a new one, gets the closer look. */
export const isTarget = (item: E2EEWorkspaceReview) => item.level === "target";
/** The key of a host that neither the account nor this device knows: agreeing to it means trusting it. */
export const isHostKey = (item: E2EEWorkspaceReview) => isTarget(item) && item.kind === "known_hosts";
/** Whether a part of the item is not on screen. Nobody may agree to it without being told. */
export const isCut = (item: E2EEWorkspaceReview) => !!item.nameCut || item.fields.some((field) => field.cut);

/** What names one consent: other content needs another one, also under the same hash. */
export const reviewKey = (item: E2EEWorkspaceReview) => `${itemKey(item)}\u0000${item.content}`;
export const reviewOf = (item: E2EEWorkspaceItemRef, reviews: readonly E2EEWorkspaceReview[]) => reviews.find((review) => itemKey(review) === itemKey(item));
const reference = ({ field, text }: E2EEWorkspaceReviewField) => `${field}\u0000${text}`;
/**
 * An answer marks only what was brought by its own copy. `seen` keeps the marks of the earlier ones, so that a jump host
 * copied a moment ago is not taken for one the user already had.
 */
export function withEarlierMarks(items: readonly E2EEWorkspaceReview[], seen: Set<string>): E2EEWorkspaceReview[] {
  for (const field of items.flatMap((item) => item.fields)) if (field.inTransfer) seen.add(reference(field));
  return items.map((item) => ({ ...item, fields: item.fields.map((field) => (!field.inTransfer && seen.has(reference(field)) ? { ...field, inTransfer: true } : field)) }));
}
/** The contract wants the content repeated as it came. */
export const approval = ({ kind, id, hash, content }: E2EEWorkspaceReview) => ({ kind, id, hash, content });
