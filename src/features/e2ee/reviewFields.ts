import type { E2EEWorkspaceItemRef, E2EEWorkspaceReview } from "../../ipc/generated/types";
import { t } from "../../i18n";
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

const DATABASE_TLS: FieldText = { label: t("Encryption mode of the database connection"), effect: t("With this mode the connection may not be encrypted, or the certificate of the server is not checked. Another computer can then pretend to be the server and read what you send.") };

// The fields of workspaceReviewFields in internal/sync/e2ee_workspace_review.go.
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
  "tls.insecureSkipVerify": CERTIFICATE,
  mode: DATABASE_TLS,
  "tls.mode": DATABASE_TLS,
  legacyTLS: { label: t("Allow legacy TLS (1.0/1.1)"), effect: t("The connection may use old encryption that an attacker on the way can break.") },
  aiRead: { label: t("Let the AI read"), effect: t("The AI assistant and MCP clients can read this cluster.") },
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

/** What names one consent: other content needs another one, also under the same hash. */
export const reviewKey = (item: E2EEWorkspaceReview) => `${itemKey(item)}\u0000${item.content}`;
export const reviewOf = (item: E2EEWorkspaceItemRef, reviews: readonly E2EEWorkspaceReview[]) => reviews.find((review) => itemKey(review) === itemKey(item));
/** The contract wants the content repeated as it came. */
export const approval = ({ kind, id, hash, content }: E2EEWorkspaceReview) => ({ kind, id, hash, content });
