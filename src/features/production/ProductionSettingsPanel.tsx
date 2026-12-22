import { useEffect, useRef, useState } from "react";
import { useUi } from "../../app/store";
import { useSyncedRefresh } from "../../app/syncedRefresh";
import { describeError } from "../../ui/errorText";
import { IconPlus, IconShield, IconXCircle } from "../../ui/icons";
import { Select } from "../../ui/Select";
import {
  productionSettingsApi,
  refreshProductionClassification,
  type ProductionSettingsDTO,
  type ProductionSettingsUpdateRequest,
} from "./productionSettings";
import { t } from "../../i18n";
import { isImeEnter } from "../../ui/imeEnter";
import { labeled } from "../../ui/listText";
import { rich } from "../../ui/richText";
import { WEB } from "../../ipc/env";
import { AdvancedSettings } from "../settings/AdvancedSettings";
import { SyncScopeBadge } from "../settings/SyncScopeBadge";

// R-01/R-07 per-owner production safety settings: the configurable production
// environment list and the surface connect opt-in pairs (cron, broadcast,
// target-set, and the AI terminal surface). Everything defaults to off/empty
// server-side; the opt-ins only gate connecting disconnected assets (owner /
// known host key / vault / production rules still apply, and unknown host keys
// are never auto-accepted). They never bypass the per-operation typed
// environment-name confirmation for production writes.

const MAX_ENVIRONMENT_NAMES = 32;
const MAX_ENVIRONMENT_LENGTH = 64;
// Mirrors aiDurableWaitMax in internal/app/production/ai_console.go.
const MAX_DURABLE_WAIT_SECONDS = 300;
// Mirrors aiDurableWaitDefault in internal/app/production/ai_console.go.
const DEFAULT_DURABLE_WAIT_SECONDS = 15;

type ProductionOptInKey =
  | "cronConnectOptIn"
  | "cronConnectProductionOptIn"
  | "broadcastConnectOptIn"
  | "broadcastConnectProductionOptIn"
  | "targetSetConnectOptIn"
  | "targetSetConnectProductionOptIn"
  | "aiTerminalConnectOptIn"
  | "aiTerminalConnectProductionOptIn";

interface ConnectRow {
  label: string;
  hint: string;
  connect: ProductionOptInKey;
  // production only takes effect while connect is on; the backend checks connect first.
  production: ProductionOptInKey;
}

const CONNECT_ROWS: ConnectRow[] = [
  { label: t("Scheduled tasks"), hint: t("Target host not connected at run time"), connect: "cronConnectOptIn", production: "cronConnectProductionOptIn" },
  { label: t("Broadcast"), hint: t("A broadcast target has disconnected"), connect: "broadcastConnectOptIn", production: "broadcastConnectProductionOptIn" },
  { label: t("Target set batch run"), hint: t("The target set contains hosts that are not connected"), connect: "targetSetConnectOptIn", production: "targetSetConnectProductionOptIn" },
  { label: t("AI opens terminals"), hint: t("The AI opens terminals on hosts that are not connected"), connect: "aiTerminalConnectOptIn", production: "aiTerminalConnectProductionOptIn" },
];

// One choice covers both stored flags. The production flag counts only while connect is on, so a stored
// {connect: false, production: true} reads as "off" and is left as stored until the user picks another choice.
type ConnectChoice = "off" | "non-production" | "all";

const CONNECT_CHOICES: { value: ConnectChoice; label: string }[] = [
  { value: "off", label: t("Do not auto-connect") },
  { value: "non-production", label: t("Non-production hosts only") },
  { value: "all", label: t("Including production hosts") },
];

function connectChoice(connect: boolean, production: boolean): ConnectChoice {
  if (!connect) return "off";
  return production ? "all" : "non-production";
}

function connectPatch(row: ConnectRow, choice: ConnectChoice): ProductionSettingsUpdateRequest {
  if (choice === "off") return { [row.connect]: false };
  return { [row.connect]: true, [row.production]: choice === "all" };
}

export function ProductionSettingsPanel() {
  const pushToast = useUi((s) => s.pushToast);
  const accountEpoch = useUi((s) => s.accountEpoch);
  const [settings, setSettings] = useState<ProductionSettingsDTO | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [nameInput, setNameInput] = useState("");
  const [pendingKey, setPendingKey] = useState<string | null>(null);
  const [waitInput, setWaitInput] = useState<string | null>(null);
  const loadGenRef = useRef(0);
  const aliveRef = useRef(true);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  useEffect(() => {
    const gen = ++loadGenRef.current;
    setSettings(null);
    setError(null);
    productionSettingsApi
      .get()
      .then((dto) => {
        if (!aliveRef.current || gen !== loadGenRef.current) return;
        if (useUi.getState().accountEpoch !== accountEpoch) return;
        setSettings(dto);
      })
      .catch((cause: unknown) => {
        if (!aliveRef.current || gen !== loadGenRef.current) return;
        if (useUi.getState().accountEpoch !== accountEpoch) return;
        setError(describeError(cause));
      });
  }, [accountEpoch]);

  useSyncedRefresh(() => {
    const gen = loadGenRef.current;
    productionSettingsApi.get().then((dto) => {
      if (aliveRef.current && gen === loadGenRef.current && useUi.getState().accountEpoch === accountEpoch) setSettings(dto);
    }).catch(() => undefined);
  });

  const save = async (patch: ProductionSettingsUpdateRequest, successMessage: string) => {
    const gen = loadGenRef.current;
    try {
      const dto = await productionSettingsApi.set(patch);
      if (!aliveRef.current || gen !== loadGenRef.current) return false;
      if (useUi.getState().accountEpoch !== accountEpoch) return false;
      setSettings(dto);
      pushToast("success", successMessage);
      return true;
    } catch (cause) {
      if (!aliveRef.current || gen !== loadGenRef.current) return false;
      if (useUi.getState().accountEpoch !== accountEpoch) return false;
      pushToast("error", t("Save failed: {value}", { value: describeError(cause) }));
      return false;
    }
  };

  const names = settings?.productionEnvironments ?? [];

  // A name may have arrived from another device since the list was read, and saving a list without it would remove it
  // everywhere: the change is applied to the current list.
  const saveNames = async (change: (current: string[]) => string[], successMessage: string) => {
    setPendingKey("productionEnvironments");
    let current: string[];
    try {
      current = (await productionSettingsApi.get()).productionEnvironments;
    } catch (cause) {
      if (aliveRef.current) {
        pushToast("error", t("Save failed: {value}", { value: describeError(cause) }));
        setPendingKey(null);
      }
      return false;
    }
    const saved = await save({ productionEnvironments: change(current) }, successMessage);
    setPendingKey(null);
    // The list feeds the workspace/terminal/AI warnings: reload the
    // classification so mounted consumers pick it up without an account switch.
    if (saved) refreshProductionClassification();
    return saved;
  };

  const addName = async () => {
    const name = nameInput.trim();
    if (name === "") return;
    if (name.length > MAX_ENVIRONMENT_LENGTH) {
      setError(t("Environment names can be at most {MAX_ENVIRONMENT_LENGTH} characters", { MAX_ENVIRONMENT_LENGTH }));
      return;
    }
    if (names.length >= MAX_ENVIRONMENT_NAMES) {
      setError(t("Up to {MAX_ENVIRONMENT_NAMES} environment names can be added", { MAX_ENVIRONMENT_NAMES }));
      return;
    }
    setError(null);
    if (names.some((existing) => existing.toLowerCase() === name.toLowerCase())) {
      setNameInput("");
      return;
    }
    if (await saveNames((current) => (current.some((existing) => existing.toLowerCase() === name.toLowerCase()) ? current : [...current, name]), t("Marked {name} as a production environment", { name }))) setNameInput("");
  };

  const removeName = (name: string) =>
    void saveNames((current) => current.filter((existing) => existing !== name), t("Removed production environment name {name}", { name }));

  const chooseConnect = async (row: ConnectRow, choice: ConnectChoice) => {
    if (!settings || connectChoice(settings[row.connect], settings[row.production]) === choice) return;
    const label = CONNECT_CHOICES.find((option) => option.value === choice)?.label ?? choice;
    setPendingKey(row.connect);
    await save(connectPatch(row, choice), labeled(row.label, label));
    setPendingKey(null);
  };

  const storedWait = settings?.aiDurableWaitSeconds;
  const waitDraft = waitInput ?? (storedWait === undefined ? "" : String(storedWait));

  const saveWait = async () => {
    if (!settings || waitInput === null) return;
    const trimmed = waitInput.trim();
    const seconds = Number(trimmed);
    if (trimmed === "" || !Number.isInteger(seconds) || seconds < 0 || seconds > MAX_DURABLE_WAIT_SECONDS) {
      setError(t("The wait must be a whole number of seconds from 0 to {max}", { max: MAX_DURABLE_WAIT_SECONDS }));
      return;
    }
    setError(null);
    if (seconds === settings.aiDurableWaitSeconds) {
      setWaitInput(null);
      return;
    }
    setPendingKey("aiDurableWaitSeconds");
    if (await save({ aiDurableWaitSeconds: seconds }, t("AI waiting for persistent terminal: {seconds} s", { seconds }))) setWaitInput(null);
    setPendingKey(null);
  };

  return (
    <section id="settings-production" className="nx-card scroll-mt-12" aria-label={t("Production safety")}>
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Production safety")}</span>
      </div>
      <p className="nx-hint mb-3">
        {rich(t("Before running an action that changes a production host, you must type the environment name manually to confirm; hosts with the {production} or {prod} tag or an environment name listed below are treated as production."), {
          production: <code>production</code>,
          prod: <code>prod</code>,
        })}
      </p>

      {error && (
        <div role="alert" className="mb-2 rounded border border-red-900/60 bg-red-950/20 px-2 py-1.5 text-[11px] text-red-300">
          {error}
        </div>
      )}

      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-[12.5px] text-neutral-200">
        {t("Custom production environment names")}
        <SyncScopeBadge scope="sync" />
      </div>
      <p className="nx-hint mb-2">
        {rich(t("For the host label {label}, add {name}; names are case-insensitive."), { label: <code>env:live</code>, name: <code>live</code> })}{" "}
        {t("Names from all your devices add up; removing one here removes it on all of them.")}
      </p>
      {settings === null && error === null ? (
        <div className="nx-hint mb-2" role="status">{t("Loading…")}</div>
      ) : (
        <>
          <div className="mb-2 flex flex-wrap items-center gap-1.5">
            {names.length === 0 && <span className="nx-hint">{t("No custom names.")}</span>}
            {names.map((name) => (
              <span key={name} className="nx-chip" title={name}>
                <span className="truncate">{name}</span>
                <button
                  type="button"
                  className="nx-chip-x"
                  aria-label={t("Remove production environment name {name}", { name })}
                  disabled={pendingKey !== null}
                  onClick={() => removeName(name)}
                >
                  <IconXCircle size={10} />
                </button>
              </span>
            ))}
          </div>
          <div className="mb-2 flex flex-wrap items-center gap-1.5">
            <input
              className="nx-input max-w-56"
              aria-label={t("New production environment name")}
              placeholder={t("For example live")}
              value={nameInput}
              maxLength={MAX_ENVIRONMENT_LENGTH}
              disabled={settings === null || pendingKey !== null}
              onChange={(event) => setNameInput(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter" && !isImeEnter(event)) {
                  event.preventDefault();
                  void addName();
                }
              }}
            />
            <button
              type="button"
              className="nx-btn nx-btn-sm"
              aria-label={t("Add production environment name")}
              disabled={settings === null || pendingKey !== null || nameInput.trim() === ""}
              onClick={() => void addName()}
            >
              <IconPlus size={12} />
              {pendingKey === "productionEnvironments" ? t("Saving…") : t("Add")}
            </button>
          </div>
        </>
      )}

      <div className="mb-1 mt-4 flex flex-wrap items-center gap-x-2 gap-y-1 text-[12.5px] text-neutral-200">
        {t("Connect unconnected hosts automatically")}
        {!WEB && <SyncScopeBadge scope="local" />}
      </div>
      <p className="nx-hint mb-2">{t("Connects only to hosts whose host keys are confirmed, and the credential vault must be unlocked first.")}</p>
      <div className="flex flex-col gap-2">
        {CONNECT_ROWS.map((row) => {
          const choice = connectChoice(settings?.[row.connect] ?? false, settings?.[row.production] ?? false);
          return (
            <div key={row.connect} className="flex flex-wrap items-center gap-x-3 gap-y-1" data-connect-opt-in={row.connect}>
              <div className="min-w-0 flex-1">
                <span className="block text-[12.5px] text-neutral-200">{row.label}</span>
                <span className="nx-hint block">{row.hint}</span>
              </div>
              <Select
                ariaLabel={t("{label}: auto-connect", { label: row.label })}
                className="w-full sm:w-44"
                value={choice}
                options={CONNECT_CHOICES}
                disabled={settings === null || pendingKey !== null}
                onChange={(value) => void chooseConnect(row, value as ConnectChoice)}
              />
            </div>
          );
        })}
      </div>

      <AdvancedSettings
        panel="production-advanced"
        className="mt-4 border-t border-neutral-800/60 pt-3"
        changed={settings ? Number(settings.aiDurableWaitSeconds !== DEFAULT_DURABLE_WAIT_SECONDS) : undefined}
      >
        <div>
          <div className="mb-1 mt-3 text-[12.5px] text-neutral-200">{t("AI new terminal")}</div>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1" data-setting="ai-durable-wait">
            <div className="min-w-0 flex-1">
              <span className="block text-[12.5px] text-neutral-200">{t("Maximum wait for the persistent terminal")}</span>
              <span className="nx-hint block">{t("After the timeout, a temporary terminal is used or an error is reported, per the setting; 0 means no waiting.")}</span>
            </div>
            <div className="flex items-center gap-1.5">
              <input
                className="nx-input w-20"
                type="number"
                inputMode="numeric"
                min={0}
                max={MAX_DURABLE_WAIT_SECONDS}
                step={1}
                aria-label={t("Maximum wait for the persistent terminal (seconds)")}
                value={waitDraft}
                disabled={settings === null || pendingKey !== null}
                onChange={(event) => setWaitInput(event.target.value)}
                onBlur={() => void saveWait()}
                onKeyDown={(event) => {
                  if (event.key === "Enter" && !isImeEnter(event)) {
                    event.preventDefault();
                    void saveWait();
                  }
                }}
              />
              <span className="nx-hint">{t("s")}</span>
            </div>
          </div>
        </div>
      </AdvancedSettings>
    </section>
  );
}
