import { useEffect, useRef, useState } from "react";
import { modelApi, type ModelProfilesView } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { IconCheck, IconChevronUp, IconPlus, IconSettings } from "../../ui/icons";
import { t } from "../../i18n";
import { allowModelHere, needsModelChoice } from "./ChooseModel";
import { setChatModelChoice, useChatModelChoice } from "./chatModelChoice";

// ModelSelector picks the model of one AI chat tab. The default model stays as the model settings set it; a tab
// without a choice of its own follows it.
export function ModelSelector({ onManage, tabKey = "" }: { onManage: () => void; tabKey?: string }) {
  const pushToast = useUi((s) => s.pushToast);
  const profilesRevision = useUi((s) => s.modelProfilesRevision);
  const [view, setView] = useState<ModelProfilesView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [open, setOpen] = useState(false);
  const choice = useChatModelChoice(tabKey);
  const boxRef = useRef<HTMLDivElement>(null);
  const chipRef = useRef<HTMLButtonElement>(null);
  const [dropdownWidth, setDropdownWidth] = useState(248);

  const refresh = async () => {
    try {
      setView(await modelApi.overview());
      setLoadError(null);
    } catch (e) {
      setView(null);
      setLoadError(describeError(e));
    }
  };

  useEffect(() => {
    void refresh();
  }, [profilesRevision]);

  useEffect(() => {
    if (!open) return;
    // pointerdown fires as a finger lands, including one that starts a scroll; a touch emits mousedown only after
    // the tap ends and never for a scroll, so the menu would close late or stay open.
    const onDown = (e: PointerEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setOpen(false);
        chipRef.current?.focus();
      }
    };
    document.addEventListener("pointerdown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const toggle = () => {
    const next = !open;
    setOpen(next);
    if (next) {
      const rect = chipRef.current?.getBoundingClientRect();
      if (rect) {
        setDropdownWidth(Math.min(248, Math.max(0, window.innerWidth - rect.left - 8)));
      }
      void refresh();
    }
  };

  // A chosen profile that was deleted meanwhile no longer applies; the tab follows the default again.
  useEffect(() => {
    if (view && choice && !view.profiles.some((p) => p.id === choice)) setChatModelChoice(tabKey, null);
  }, [view, choice, tabKey]);

  const choose = async (id: string, name: string) => {
    setOpen(false);
    if (needsModelChoice(view)) {
      // The first choice on this device sets the default, so that every other place has a model as well.
      void modelApi.activate(id).then(
        () => {
          setChatModelChoice(tabKey, null);
          useUi.getState().bumpModelProfilesRevision();
          pushToast("info", t("Default model changed to \"{name}\"", { name }));
        },
        (cause: unknown) => pushToast("error", t("Failed to switch model: {value}", { value: describeError(cause) })),
      );
      return;
    }
    if (view?.profiles.find((profile) => profile.id === id)?.received) {
      try {
        await allowModelHere(id, view.activeId);
      } catch (cause) {
        pushToast("error", t("Failed to switch model: {value}", { value: describeError(cause) }));
        return;
      }
    }
    const isDefault = id === view?.activeId;
    setChatModelChoice(tabKey, isDefault ? null : id);
    pushToast(
      "info",
      isDefault
        ? t("This conversation now uses the default model \"{name}\"", { name })
        : t("This conversation now uses \"{name}\"; the default model is unchanged", { name }),
    );
  };

  const effectiveId = (choice && view?.profiles.some((p) => p.id === choice) ? choice : null) ?? view?.activeId ?? null;
  const active = view?.profiles.find((p) => p.id === effectiveId) ?? null;

  return (
    <div className="relative flex min-w-0 max-w-[220px]" ref={boxRef}>
      <button
        ref={chipRef}
        className="nx-chip pointer-coarse:min-h-6 max-w-full min-w-0"
        title={active?.model ? `${active.name} · ${active.model}\n${t("Model settings")}` : t("Model settings")}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={toggle}
      >
        {active ? (
          <IconCheck size={11} className="text-green-300" />
        ) : (
          <IconPlus size={11} />
        )}
        <span className="min-w-0 truncate" data-model-trigger-name>
          {active ? active.name || active.model : loadError ? t("Failed to read model profiles") : needsModelChoice(view) ? t("Choose a model") : t("Add model")}
        </span>
        <IconChevronUp size={10} className="shrink-0 opacity-60" />
      </button>

      {open && (
        <div
          className="absolute bottom-full left-0 z-[80] mb-1 max-h-[min(288px,calc(100dvh-24px))] overflow-y-auto rounded-md border border-neutral-700 bg-neutral-900 p-1 shadow-lg"
          style={{ width: dropdownWidth }}
        >
          <div className="nx-menu-title">{t("Choose model profile")}</div>
          {needsModelChoice(view) && <div className="nx-hint px-2 pb-1 text-[11px] text-amber-300">{t("A model has to be chosen on this device: the ones here came from your encrypted account. The first one you choose becomes the default here.")}</div>}
          {loadError ? (
            <div className="px-2 py-2 text-center">
              <div className="nx-hint text-red-300">{t("Could not read model profiles: {loadError}", { loadError })}</div>
              <button className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5" onClick={() => void refresh()}>
                {t("Retry")}
              </button>
            </div>
          ) : view && view.profiles.length > 0 ? (
            view.profiles.map((p) => (
              <button
                key={p.id}
                className="nx-menu-item w-full items-start"
                title={p.model ? `${p.name} · ${p.model}` : p.baseUrl}
                role="menuitemradio"
                aria-checked={effectiveId === p.id}
                data-model-option={p.id}
                onClick={() => void choose(p.id, p.name)}
              >
                <span className="nx-menu-icon mt-0.5">
                  {effectiveId === p.id ? (
                    <IconCheck size={12} className="text-green-300" />
                  ) : (
                    <span className="nx-dot" />
                  )}
                </span>
                {/* The name shows in full on the first line; the model id, often long, wraps on a muted second line. */}
                <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="flex min-w-0 items-baseline gap-1.5">
                    <span data-model-option-name className="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
                      {p.name || p.model}
                    </span>
                    {view.activeId === p.id && (
                      <span className="nx-menu-hint shrink-0 text-green-400/80">{t("Default")}</span>
                    )}
                  </span>
                  {p.received && !needsModelChoice(view) && <span className="text-[10.5px] leading-snug text-amber-300">{t("New from your encrypted account. Choosing it allows it on this device.")}</span>}
                  {(p.received || needsModelChoice(view)) && p.baseUrl && <span className="nx-hint font-mono text-[10.5px] leading-snug [overflow-wrap:anywhere]">{p.baseUrl}</span>}
                  {p.model && (
                    <span
                      data-model-option-model
                      className="font-mono text-[10.5px] leading-snug text-[var(--nx-fg-tertiary)] [overflow-wrap:anywhere]"
                    >
                      {p.model}
                    </span>
                  )}
                </span>
              </button>
            ))
          ) : (
            <div className="nx-hint px-2 py-2 text-[11px]">{t("No model profiles")}</div>
          )}
          <div className="nx-menu-sep" />
          <button
            className="nx-menu-item w-full"
            onClick={() => {
              setOpen(false);
              onManage();
            }}
          >
            <span className="nx-menu-icon">
              <IconSettings size={12} />
            </span>
            <span className="nx-menu-label">{t("Manage models…")}</span>
          </button>
        </div>
      )}
    </div>
  );
}
