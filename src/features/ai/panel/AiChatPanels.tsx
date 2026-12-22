import { IconShield, IconClose, IconRefresh, IconList } from "../../../ui/icons";
import { GrantPanel } from "../GrantPanel";
import { useUi } from "../../../app/store";
import { MODE_LABEL, MODE_OPTIONS, PLAN_MODE_HINT, appliedPermissionMode, fullAccessConfirmText } from "./aiSidebarShared";
import { ask } from "../../../ui/dialogs";
import type { AiPermissionMode } from "../../../ipc/commands";
import { BackgroundTasksPanel } from "./BackgroundTasksPanel";
import type { AiChatCtx } from "./aiChatCtx";
import { t } from "../../../i18n";

export function AiChatPanels({ ctx }: { ctx: AiChatCtx }) {
  const { permOpen, setPermOpen, permError, loadPermission, perm, permState, permScope, switchMode, setHostOverride, planMode, setPlanMode, aiScopeAssetId, aiScopeProduction, tasksOpen } = ctx;
  const hostOverride = permState?.source === "host";
  const confirmFullAccess = (perHost: boolean) => ask(fullAccessConfirmText(perHost), { title: t("Turn on full access"), kind: "warning" });
  const chooseMode = async (mode: AiPermissionMode) => {
    if (mode === perm?.mode) return;
    if (mode === "full_access" && !(await confirmFullAccess(hostOverride))) return;
    switchMode(mode);
  };
  const toggleHostOverride = async () => {
    if (!permState) return;
    // Following the global mode can widen this host to full access, so that path asks like choosing it does.
    if (hostOverride && permState.globalMode === "full_access" && perm?.mode !== "full_access" && !(await confirmFullAccess(true))) return;
    setHostOverride(!hostOverride);
  };
  const capped = perm ? appliedPermissionMode(perm.mode, aiScopeProduction?.production === true).capped : false;
  return (
    <>
      {permOpen && (
        <div className="nx-ai-perm-panel max-h-[70%] min-w-0 shrink-0 overflow-x-hidden overflow-y-auto border-b border-neutral-800/60 bg-neutral-900/60 p-2.5">
          <div className="mb-1.5 flex items-center gap-1.5 text-[11.5px] font-medium text-neutral-200">
            <IconShield size={12} />
            {t("AI permissions")}
            <span className="nx-spacer" />
            <button
              className="nx-icon-btn nx-icon-btn-sm"
              title={t("Close AI permissions panel")}
              aria-label={t("Close AI permissions panel")}
              onClick={() => setPermOpen(false)}
            >
              <IconClose size={11} />
            </button>
          </div>

          {permError ? (
            <div className="px-2 py-3 text-center" role="alert">
              <div className="nx-hint text-red-300">{t("Could not read permission settings: {permError}", { permError })}</div>
              <button className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5" onClick={() => void loadPermission()}>
                <IconRefresh size={11} />
                {t("Retry")}
              </button>
            </div>
          ) : !perm ? (
            <div className="nx-hint px-2 py-3 text-center text-[11px]">{t("Reading permission settings…")}</div>
          ) : (
            <>
              <div className="mb-1 flex items-center gap-1.5 text-[11px] text-neutral-300">
                {hostOverride ? t("This host's mode") : t("Global mode")}
                <span className="nx-spacer" />
                <span className="text-[10.5px] text-neutral-500" data-testid="ai-permission-source">
                  {hostOverride ? t("This host only") : t("All hosts")}
                </span>
              </div>
              <div className="mb-1 grid grid-cols-4 gap-1" role="radiogroup" aria-label={t("AI permission mode")}>
                {MODE_OPTIONS.map((m) => (
                  <button
                    key={m.value}
                    role="radio"
                    aria-checked={perm.mode === m.value}
                    title={m.hint}
                    className={`nx-btn nx-btn-xs justify-center ${perm.mode === m.value ? "nx-btn-primary" : "nx-btn-outline"}`}
                    onClick={() => void chooseMode(m.value)}
                  >
                    {m.label}
                  </button>
                ))}
              </div>
              <div className="mb-2.5 text-[10.5px] leading-relaxed text-neutral-500">
                {MODE_OPTIONS.find((m) => m.value === perm.mode)?.hint}
                {capped && (
                  <div className="mt-1 text-amber-300/90">{t("This host is in a production environment, so Full access is treated as Auto run here.")}</div>
                )}
              </div>

              {permScope && permState?.hostResolved && (
                <button
                  type="button"
                  role="switch"
                  aria-checked={hostOverride}
                  className={`nx-menu-item mb-2.5 w-full ${hostOverride ? "bg-amber-500/10" : ""}`}
                  title={
                    hostOverride
                      ? t("When off, this host uses the global mode")
                      : t("When on, this host uses its own mode, unaffected by the global mode")
                  }
                  onClick={() => void toggleHostOverride()}
                >
                  <span className="nx-menu-label">{t("Separate setting for this host")}</span>
                  <span className="nx-menu-hint">
                    {hostOverride
                      ? t("On · global mode is “{mode}”", { mode: MODE_LABEL[permState.globalMode] })
                      : t("Off · following the global mode")}
                  </span>
                </button>
              )}

              <button
                type="button"
                role="switch"
                aria-checked={planMode}
                className={`nx-menu-item mb-2.5 w-full ${planMode ? "bg-blue-500/15" : ""}`}
                title={PLAN_MODE_HINT}
                onClick={() => setPlanMode((v) => !v)}
              >
                <span className={`shrink-0 ${planMode ? "text-blue-300" : "text-neutral-500"}`}>
                  <IconList size={12} />
                </span>
                <span className="nx-menu-label">{t("Plan mode")}</span>
                <span className="nx-menu-hint">{planMode ? t("On: the AI proposes a plan first and runs it after you confirm") : t("Off")}</span>
              </button>

              <div className="mb-1 border-t border-neutral-800/60 pt-2 text-[11px] text-neutral-300">{t("Grants without confirmation")}</div>
              <div className="mb-2.5">
                <GrantPanel currentAssetId={aiScopeAssetId} />
              </div>

              <div className="flex items-center gap-1.5 border-t border-neutral-800/60 pt-2">
                <span className="text-[11px] text-neutral-300">{t("Block rules")}</span>
                <span className="nx-count">
                  {perm.dangerRules.length > 0 ? t("{length} entries", { length: perm.dangerRules.length }) : t("Not set")}
                </span>
                <span className="nx-spacer" />
                <button
                  className="nx-btn nx-btn-outline nx-btn-xs"
                  title={t("Manage block rules in Settings")}
                  onClick={() =>
                    useUi
                      .getState()
                      .addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true })
                  }
                >
                  {t("Go to settings")}
                </button>
              </div>
              <div className="mt-1.5 text-[10px] leading-relaxed text-neutral-500">
                {t("Forbidden operations are always refused; no mode or grant skips that. Except in Full access, high-risk and undeterminable operations never run automatically; production and cross-host operations are treated as Auto-run at most; scheduled tasks never use Full access.")}
              </div>
            </>
          )}
        </div>
      )}

      {tasksOpen && <BackgroundTasksPanel key={ctx.conversationId ?? "none"} ctx={ctx} />}
    </>
  );
}
