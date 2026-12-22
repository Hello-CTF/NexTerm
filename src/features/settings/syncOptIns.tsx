import type { SyncKindOptIn } from "../../ipc/types";
import { SummaryDialog } from "./SummaryDialog";
import { WEB } from "../../ipc/env";
import { t } from "../../i18n";
import { joinNames, labeled } from "../../ui/listText";

export const SYNC_CONSOLE_TITLE = t("Account sync");
export const SYNC_AUTO_BADGE = t("Auto sync");
export const SYNC_INTERVAL_LABEL = t("Every 60 seconds");
export const SYNC_MERGE_GUIDE = t("Data syncs automatically between this device and the server.");

type SyncOptInGroup = "base" | "ai" | "automation";

const SYNC_OPT_IN_GROUPS: { id: SyncOptInGroup; title: string }[] = [
  { id: "base", title: t("Basic") },
  { id: "ai", title: "AI" },
  { id: "automation", title: t("Automation") },
];

interface SyncOptInItem {
  id: string;
  // Every key the item writes; an item with several keys reads as partly on when the stored values differ.
  keys: readonly (keyof SyncKindOptIn)[];
  group: SyncOptInGroup;
  summary: string;
  label: string;
  hint: string;
}

export const SYNC_OPT_IN_ITEMS: SyncOptInItem[] = [
  {
    id: "knownHost",
    keys: ["knownHost"],
    group: "base",
    summary: t("Known hosts"),
    label: t("Sync known hosts (host trust)"),
    hint: t("Syncing stops once turned off; copies already on the server are kept."),
  },
  {
    id: "aiProfile",
    keys: ["aiProfile"],
    group: "ai",
    summary: t("AI model profiles"),
    label: t("Sync AI model profiles"),
    hint: t("Profiles containing API keys sync only while the credential vault is unlocked."),
  },
  {
    id: "aiPermission",
    keys: ["aiPermission", "aiGrant"],
    group: "ai",
    summary: t("AI permissions"),
    label: t("AI permissions, authorizations, and block rules"),
    hint: t("Permission mode, device and path authorizations, and dangerous command rules. Temporary in-session authorizations are not synced."),
  },
  {
    id: "preferences",
    keys: ["preferences"],
    group: "base",
    summary: t("Appearance and shortcuts"),
    label: t("Sync appearance and shortcuts"),
    hint: t("Interface appearance, terminal preferences, shortcuts, connection templates, hidden hosts, port forwarding rules and custom production environment names."),
  },
  {
    id: "stateRules",
    keys: ["stateRules"],
    group: "base",
    summary: t("Status rules"),
    label: t("Sync session status rules"),
    hint: t("Rule order depends on the order in which each device receives them."),
  },
  {
    id: "skills",
    keys: ["skills"],
    group: "ai",
    summary: t("AI skills"),
    label: t("Sync custom AI skills and changes to built-in skills"),
    hint: t("Built-in skills ship with the app."),
  },
  {
    id: "memory",
    keys: ["memory"],
    group: "ai",
    summary: t("AI memory"),
    label: t("Sync AI memory"),
    hint: t("Encrypted sync; suspected keys are masked again before leaving this machine and before being written."),
  },
  {
    id: "voice",
    keys: ["voice"],
    group: "base",
    summary: t("Voice input"),
    label: t("Sync voice input profiles and preferences"),
    hint: t("Profiles containing API keys sync only while the credential vault is unlocked. Recording levels, sounds and the profile chosen for each scene stay on each device."),
  },
  {
    id: "cron",
    keys: ["cron"],
    group: "automation",
    summary: t("Scheduled tasks"),
    label: t("Sync AI scheduled jobs"),
    hint: t("The job runs only on the device it is bound to; on other devices you can run it locally instead or delete it."),
  },
];

// The switches are stored where the data is: on each device, or on the server for the browser.
const SYNC_OPT_IN_SCOPE = WEB
  ? t("These switches apply to your account in the browser; each app has its own.")
  : t("These switches apply to this device only.");

export type SyncIgnoredCounts = Partial<Record<keyof SyncKindOptIn, number>>;

// SyncIgnoredNotice names the content the account holds that is skipped here because its switch is off.
export function SyncIgnoredNotice({
  ignored,
  value,
  busy,
  onChange,
}: {
  ignored: SyncIgnoredCounts | undefined;
  value: SyncKindOptIn;
  busy: boolean;
  onChange: (patch: Partial<SyncKindOptIn>) => void;
}) {
  const items = SYNC_OPT_IN_ITEMS.flatMap((item) => {
    const keys = item.keys.filter((key) => !value[key]);
    const count = keys.reduce((sum, key) => sum + (ignored?.[key] ?? 0), 0);
    return count > 0 ? [{ item, keys, count }] : [];
  });
  if (items.length === 0) return null;
  return (
    <div className="mb-3" role="status">
      <div className="text-[12px] text-neutral-400">
        {WEB ? t("Your account holds content that is not synced here") : t("Your account holds content that this device does not sync")}
      </div>
      <ul className="mt-1 flex flex-col gap-1">
        {items.map(({ item, keys, count }) => (
          <li key={item.id} className="flex items-center gap-2 text-[12px] text-neutral-300">
            <span className="min-w-0 flex-1">{labeled(item.summary, String(count))}</span>
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm"
              aria-label={t("Turn on sync: {summary}", { summary: item.summary })}
              disabled={busy}
              onClick={() => onChange(Object.fromEntries(keys.map((key) => [key, true])) as Partial<SyncKindOptIn>)}
            >
              {t("Turn on")}
            </button>
          </li>
        ))}
      </ul>
    </div>
  );
}

type SyncOptInState = "on" | "off" | "partial";

export function syncOptInState(item: SyncOptInItem, optIn: SyncKindOptIn): SyncOptInState {
  const on = item.keys.filter((key) => optIn[key]).length;
  if (on === item.keys.length) return "on";
  return on === 0 ? "off" : "partial";
}

export function syncOptInSummary(optIn: SyncKindOptIn): string {
  const notOn = SYNC_OPT_IN_ITEMS.filter((item) => syncOptInState(item, optIn) !== "on");
  const on = SYNC_OPT_IN_ITEMS.length - notOn.length;
  const base = t("{on} / {length} on", { on, length: SYNC_OPT_IN_ITEMS.length });
  if (notOn.length === 0) return base;
  const names = notOn.map((item) => (syncOptInState(item, optIn) === "partial" ? t("{summary} (partial)", { summary: item.summary }) : item.summary));
  return t("{base}; not enabled: {join}", { base, join: joinNames(names) });
}

export function SyncOptInSection({
  value,
  busy,
  onChange,
}: {
  value: SyncKindOptIn;
  busy: boolean;
  onChange: (patch: Partial<SyncKindOptIn>) => void;
}) {
  return (
    <div className="mb-3">
      <SummaryDialog
        summary={<>{t("Synced content: {value}", { value: syncOptInSummary(value) })}</>}
        buttonLabel={t("Manage sync items")}
        title={t("Manage sync items")}
        description={`${t("Choose what takes part in account sync. Turning an item off does not delete copies already on the server.")} ${SYNC_OPT_IN_SCOPE}`}
      >
        {SYNC_OPT_IN_GROUPS.map((group) => (
          <fieldset key={group.id} className="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
            <legend className="mb-1 p-0 text-[11.5px] font-medium text-neutral-500">{group.title}</legend>
            {SYNC_OPT_IN_ITEMS.filter((item) => item.group === group.id).map((item) => {
              const state = syncOptInState(item, value);
              return (
              <label key={item.id} className="flex items-start gap-2">
                <input
                  type="checkbox"
                  className="mt-0.5 h-4 w-4 shrink-0"
                  checked={state === "on"}
                  ref={(input) => {
                    if (input) input.indeterminate = state === "partial";
                  }}
                  disabled={busy}
                  onChange={(e) => onChange(Object.fromEntries(item.keys.map((key) => [key, e.target.checked])) as Partial<SyncKindOptIn>)}
                />
                <span className="text-[12px] text-neutral-300">
                  {item.label}
                  <span className="nx-hint block">{item.hint}</span>
                </span>
              </label>
              );
            })}
          </fieldset>
        ))}
      </SummaryDialog>
    </div>
  );
}
