import type { AppTab } from "../../app/store";
import { tabAwareness } from "../../app/sessionAwarenessStore";
import type { MenuItem } from "../../ui/ContextMenu";
import { IconBell, IconBellOff, IconFlag } from "../../ui/icons";
import { isSessionMuted, setSessionMuted } from "../../app/mutedSessions";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { requestStateMark, stateMarkIntents } from "./stateMarkRequests";
import { t } from "../../i18n";

const STATE_MARK_LABELS = {
  not_this: { label: t("Status is incorrect…"), hint: t("Draft a rule that corrects the status for screens like this") },
  this_is_it: { label: t("Mark as needs attention…"), hint: t("Draft a rule that marks screens like this as needing attention") },
} as const;

// stateMarkItems offers to correct the attention state a terminal tab shows. State rules run in the durable helper,
// so a tab whose state this process derives cannot use them; the items say so instead of disappearing.
export function stateMarkItems(tab: AppTab, tabId: string): MenuItem[] {
  const awareness = tabAwareness(tabId);
  const intents = stateMarkIntents(awareness?.state);
  if (!awareness || intents.length === 0) return [];
  const helper = awareness.source === "helper";
  return intents.map((intent) => ({
    kind: "item",
    label: STATE_MARK_LABELS[intent].label,
    icon: <IconFlag size={12} />,
    hint: helper ? STATE_MARK_LABELS[intent].hint : t("Status rules only apply to persistent terminals"),
    disabled: !helper,
    onSelect: () =>
      requestStateMark({ appTabId: tab.id, tabId, assetId: tab.assetId, title: tab.title, intent, current: awareness.state }),
  }));
}

// muteItem toggles whether the session's needs_me and just_finished states notify and show; the choice follows the
// account to every device.
export function muteItem(tabId: string): MenuItem {
  const muted = isSessionMuted(tabId);
  return {
    kind: "item",
    label: muted ? t("Unmute") : t("Mute this session"),
    icon: muted ? <IconBell size={12} /> : <IconBellOff size={12} />,
    hint: muted ? t("Restore notifications and alerts for this session") : t("Stop notifying for this session and hide it from the inbox and tabs, on every device"),
    onSelect: () => {
      setSessionMuted(tabId, !muted).catch((cause) =>
        useUi.getState().pushToast("error", t("Could not save the mute setting: {value}", { value: describeError(cause) })),
      );
    },
  };
}
