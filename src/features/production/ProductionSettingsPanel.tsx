import { useEffect, useRef, useState } from "react";
import { useUi } from "../../app/store";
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
  { label: t("定时任务"), hint: t("运行时目标主机未连接"), connect: "cronConnectOptIn", production: "cronConnectProductionOptIn" },
  { label: t("广播"), hint: t("广播目标的连接已断开"), connect: "broadcastConnectOptIn", production: "broadcastConnectProductionOptIn" },
  { label: t("目标集批量执行"), hint: t("目标集中有未连接的主机"), connect: "targetSetConnectOptIn", production: "targetSetConnectProductionOptIn" },
  { label: t("AI 打开终端"), hint: t("AI 要在未连接的主机上打开终端"), connect: "aiTerminalConnectOptIn", production: "aiTerminalConnectProductionOptIn" },
];

// One choice covers both stored flags. The production flag counts only while connect is on, so a stored
// {connect: false, production: true} reads as "off" and is left as stored until the user picks another choice.
type ConnectChoice = "off" | "non-production" | "all";

const CONNECT_CHOICES: { value: ConnectChoice; label: string }[] = [
  { value: "off", label: t("不自动连接") },
  { value: "non-production", label: t("仅非生产主机") },
  { value: "all", label: t("包括生产主机") },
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
      pushToast("error", t("保存失败：{value}", { value: describeError(cause) }));
      return false;
    }
  };

  const names = settings?.productionEnvironments ?? [];

  const saveNames = async (next: string[], successMessage: string) => {
    setPendingKey("productionEnvironments");
    const saved = await save({ productionEnvironments: next }, successMessage);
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
      setError(t("环境名最长 {MAX_ENVIRONMENT_LENGTH} 个字符", { MAX_ENVIRONMENT_LENGTH }));
      return;
    }
    if (names.length >= MAX_ENVIRONMENT_NAMES) {
      setError(t("最多添加 {MAX_ENVIRONMENT_NAMES} 个环境名", { MAX_ENVIRONMENT_NAMES }));
      return;
    }
    setError(null);
    if (names.some((existing) => existing.toLowerCase() === name.toLowerCase())) {
      setNameInput("");
      return;
    }
    if (await saveNames([...names, name], t("已将 {name} 设为生产环境", { name }))) setNameInput("");
  };

  const removeName = (name: string) =>
    void saveNames(names.filter((existing) => existing !== name), t("已移除生产环境名 {name}", { name }));

  const chooseConnect = async (row: ConnectRow, choice: ConnectChoice) => {
    if (!settings || connectChoice(settings[row.connect], settings[row.production]) === choice) return;
    const label = CONNECT_CHOICES.find((option) => option.value === choice)?.label ?? choice;
    setPendingKey(row.connect);
    await save(connectPatch(row, choice), `${row.label}：${label}`);
    setPendingKey(null);
  };

  const storedWait = settings?.aiDurableWaitSeconds;
  const waitDraft = waitInput ?? (storedWait === undefined ? "" : String(storedWait));

  const saveWait = async () => {
    if (!settings || waitInput === null) return;
    const trimmed = waitInput.trim();
    const seconds = Number(trimmed);
    if (trimmed === "" || !Number.isInteger(seconds) || seconds < 0 || seconds > MAX_DURABLE_WAIT_SECONDS) {
      setError(t("等待时间须为 0 到 {max} 之间的整数秒", { max: MAX_DURABLE_WAIT_SECONDS }));
      return;
    }
    setError(null);
    if (seconds === settings.aiDurableWaitSeconds) {
      setWaitInput(null);
      return;
    }
    setPendingKey("aiDurableWaitSeconds");
    if (await save({ aiDurableWaitSeconds: seconds }, t("AI 等待持久终端：{seconds} 秒", { seconds }))) setWaitInput(null);
    setPendingKey(null);
  };

  return (
    <section id="settings-production" className="nx-card scroll-mt-12" aria-label={t("生产安全")}>
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("生产安全")}</span>
        <span className="nx-badge" title={t("这些设置仅对当前登录的账号生效，不影响其他账号")}>{t("仅对当前账号生效")}</span>
      </div>
      <p className="nx-hint mb-3">
        {t("对生产主机执行会改动系统的操作前，须手动输入环境名确认；带")} <code>production</code>、<code>prod</code> {t("标签或下方环境名的主机按生产处理。")}
      </p>

      {error && (
        <div role="alert" className="mb-2 rounded border border-red-900/60 bg-red-950/20 px-2 py-1.5 text-[11px] text-red-300">
          {error}
        </div>
      )}

      <div className="mb-1 text-[12.5px] text-neutral-200">{t("自定义生产环境名")}</div>
      <p className="nx-hint mb-2">
        {t("主机标签为")} <code>env:live</code> {t("时添加")} <code>live</code>{t("，不区分大小写。")}
      </p>
      {settings === null && error === null ? (
        <div className="nx-hint mb-2" role="status">{t("正在加载…")}</div>
      ) : (
        <>
          <div className="mb-2 flex flex-wrap items-center gap-1.5">
            {names.length === 0 && <span className="nx-hint">{t("暂无自定义名称。")}</span>}
            {names.map((name) => (
              <span key={name} className="nx-chip" title={name}>
                <span className="truncate">{name}</span>
                <button
                  type="button"
                  className="nx-chip-x"
                  aria-label={t("移除生产环境名 {name}", { name })}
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
              aria-label={t("新增生产环境名")}
              placeholder={t("例如 live")}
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
              aria-label={t("添加生产环境名")}
              disabled={settings === null || pendingKey !== null || nameInput.trim() === ""}
              onClick={() => void addName()}
            >
              <IconPlus size={12} />
              {pendingKey === "productionEnvironments" ? t("正在保存…") : t("添加")}
            </button>
          </div>
        </>
      )}

      <div className="mb-1 mt-4 text-[12.5px] text-neutral-200">{t("自动连接未连接的主机")}</div>
      <p className="nx-hint mb-2">{t("只连接已确认主机密钥的主机，且需先解锁凭据库。")}</p>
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
                ariaLabel={t("{label}：自动连接", { label: row.label })}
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

      <div className="mb-1 mt-4 text-[12.5px] text-neutral-200">{t("AI 新建终端")}</div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1" data-setting="ai-durable-wait">
        <div className="min-w-0 flex-1">
          <span className="block text-[12.5px] text-neutral-200">{t("等待持久终端的最长时间")}</span>
          <span className="nx-hint block">{t("超时后按设置改用临时终端或报错；0 表示不等待。")}</span>
        </div>
        <div className="flex items-center gap-1.5">
          <input
            className="nx-input w-20"
            type="number"
            inputMode="numeric"
            min={0}
            max={MAX_DURABLE_WAIT_SECONDS}
            step={1}
            aria-label={t("等待持久终端的最长时间（秒）")}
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
          <span className="nx-hint">{t("秒")}</span>
        </div>
      </div>
    </section>
  );
}
