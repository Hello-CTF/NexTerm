import { useState } from "react";
import { modelApi, type ModelProfile, type ModelProfilesView } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { showSettingsSection } from "../settings/settingsNavigation";
import { t } from "../../i18n";

/**
 * There are profiles, but none is in use here. In an encrypted account a profile that arrives by sync is never used by
 * itself, because its address decides who reads the conversations (ensureActive in internal/ai/profiles/manager.go).
 */
export function needsModelChoice(view: ModelProfilesView | null | undefined): boolean {
  return !!view && view.profiles.length > 0 && view.activeId === null;
}

/** Says that a model has to be chosen on this device, and lets the user choose it. It becomes the default here. */
export function ChooseModel({ profiles }: { profiles: readonly ModelProfile[] }) {
  const [busy, setBusy] = useState(false);
  const choose = async (profile: ModelProfile) => {
    setBusy(true);
    const { pushToast, bumpModelProfilesRevision } = useUi.getState();
    try {
      await modelApi.activate(profile.id);
      bumpModelProfilesRevision();
      pushToast("info", t("Default model changed to \"{name}\"", { name: profile.name }));
    } catch (cause) {
      pushToast("error", t("Failed to switch model: {value}", { value: describeError(cause) }));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex w-full min-w-0 flex-col gap-1.5 text-left" data-testid="choose-model">
      <p className="text-xs text-amber-300">{t("A model has to be chosen on this device: the ones here came from your encrypted account. The service at its address reads what you send to the AI.")}</p>
      <ul className="flex flex-col gap-1">
        {profiles.map((profile) => (
          <li key={profile.id}>
            <button type="button" className="nx-btn nx-btn-outline h-auto w-full min-w-0 flex-col items-start gap-0 whitespace-normal py-1.5 text-left [overflow-wrap:anywhere] pointer-coarse:min-h-11" disabled={busy} onClick={() => void choose(profile)}>
              <span>{t("Use \"{name}\" on this device", { name: profile.name || profile.model })}</span>
              <span className="nx-hint font-mono text-[10.5px]">{[profile.model, profile.baseUrl].filter(Boolean).join(" · ")}</span>
            </button>
          </li>
        ))}
      </ul>
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start pointer-coarse:min-h-11" onClick={() => showSettingsSection("settings-ai-model")}>{t("Model settings")}</button>
    </div>
  );
}
