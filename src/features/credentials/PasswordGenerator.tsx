import { useId, useState } from "react";
import { useUi } from "../../app/store";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { IconCheck, IconCopy, IconRefresh } from "../../ui/icons";
import { t } from "../../i18n";
import {
  AMBIGUOUS_CHARS,
  CHAR_CLASSES,
  DEFAULT_PASSWORD_OPTIONS,
  MAX_PASSWORD_LENGTH,
  MIN_PASSWORD_LENGTH,
  clampPasswordLength,
  generatePassword,
  passwordEntropyBits,
  passwordStrength,
  type CharClass,
  type PasswordOptions,
  type PasswordStrength,
} from "./passwordGenerator";

const CLASS_LABELS: Record<CharClass, string> = {
  upper: "A-Z",
  lower: "a-z",
  digits: "0-9",
  symbols: "!#$%",
};

const STRENGTH_META: Record<PasswordStrength, { label: () => string; tone: string; width: string }> = {
  weak: { label: () => t("Weak"), tone: "bg-red-500", width: "25%" },
  fair: { label: () => t("Medium"), tone: "bg-amber-500", width: "50%" },
  strong: { label: () => t("Strong"), tone: "bg-emerald-500", width: "75%" },
  very_strong: { label: () => t("Very strong"), tone: "bg-emerald-400", width: "100%" },
};

export function PasswordGenerator({
  onUse,
  useLabel,
}: {
  onUse: (password: string) => void;
  useLabel?: string;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const [options, setOptions] = useState<PasswordOptions>(DEFAULT_PASSWORD_OPTIONS);
  const [password, setPassword] = useState(() => generatePassword(DEFAULT_PASSWORD_OPTIONS));
  const [lengthDraft, setLengthDraft] = useState(String(DEFAULT_PASSWORD_OPTIONS.length));
  const lengthId = useId();
  const ambiguousId = useId();

  const apply = (next: PasswordOptions) => {
    setOptions(next);
    setPassword(generatePassword(next));
  };
  const setLength = (raw: number) => {
    const length = clampPasswordLength(raw);
    setLengthDraft(String(length));
    if (length !== options.length) apply({ ...options, length });
  };
  const toggleClass = (cls: CharClass) => {
    const on = options.classes.includes(cls);
    if (on && options.classes.length === 1) return;
    const classes = on ? options.classes.filter((c) => c !== cls) : [...options.classes, cls];
    apply({ ...options, classes });
  };

  const bits = passwordEntropyBits(options);
  const strength = STRENGTH_META[passwordStrength(bits)];

  const copy = async () => {
    try {
      await copyText(password);
      pushToast("success", t("Password copied"));
    } catch (e) {
      pushToast("error", t("Copy failed: {value}", { value: describeError(e) }));
    }
  };

  return (
    <div
      className="mt-2 rounded-md border border-neutral-800/80 bg-neutral-900/40 p-2.5"
      role="group"
      aria-label={t("Random password generator")}
    >
      <div className="flex items-start gap-1.5">
        <code
          className="min-w-0 flex-1 select-all break-all rounded border border-neutral-800/70 bg-neutral-950/60 px-2 py-1.5 font-mono text-[12px] leading-[1.45] text-neutral-200"
          data-testid="generated-password"
        >
          {password}
        </code>
        <button
          type="button"
          className="nx-btn nx-btn-sm shrink-0 px-2"
          title={t("Regenerate")}
          aria-label={t("Regenerate")}
          onClick={() => setPassword(generatePassword(options))}
        >
          <IconRefresh size={12} />
        </button>
        <button
          type="button"
          className="nx-btn nx-btn-sm shrink-0 px-2"
          title={t("Copy")}
          aria-label={t("Copy")}
          onClick={() => void copy()}
        >
          <IconCopy size={12} />
        </button>
      </div>

      <div className="mt-2 flex items-center gap-2 text-[11px] text-neutral-400">
        <div className="h-1 min-w-0 flex-1 overflow-hidden rounded bg-neutral-800" aria-hidden="true">
          <div className={`h-full ${strength.tone}`} style={{ width: strength.width }} />
        </div>
        <span className="shrink-0" data-testid="password-strength">
          {t("Strength: {label} · {bits} bits of entropy", { label: strength.label(), bits: Math.floor(bits) })}
        </span>
      </div>

      <div className="mt-2 flex items-center gap-2">
        <label className="shrink-0 text-[11.5px] text-neutral-400" htmlFor={lengthId}>
          {t("Length")}
        </label>
        <input
          type="range"
          className="min-w-0 flex-1"
          min={MIN_PASSWORD_LENGTH}
          max={MAX_PASSWORD_LENGTH}
          value={options.length}
          aria-label={t("Password length")}
          onChange={(e) => setLength(Number(e.target.value))}
        />
        <input
          id={lengthId}
          type="number"
          inputMode="numeric"
          className="nx-input w-[60px] shrink-0 px-1.5 py-1 text-center text-[12px]"
          min={MIN_PASSWORD_LENGTH}
          max={MAX_PASSWORD_LENGTH}
          value={lengthDraft}
          onChange={(e) => setLengthDraft(e.target.value)}
          onBlur={() => setLength(Number(lengthDraft))}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              setLength(Number(lengthDraft));
            }
          }}
        />
      </div>

      <div className="mt-2 grid grid-cols-4 gap-1" role="group" aria-label={t("Character types")}>
        {CHAR_CLASSES.map((cls) => {
          const on = options.classes.includes(cls);
          return (
            <button
              key={cls}
              type="button"
              aria-pressed={on}
              className={`rounded border px-1 py-1 font-mono text-[11.5px] ${
                on
                  ? "border-blue-500/50 bg-blue-500/10 text-neutral-100"
                  : "border-neutral-800/80 text-neutral-500 hover:text-neutral-300"
              }`}
              onClick={() => toggleClass(cls)}
            >
              {CLASS_LABELS[cls]}
            </button>
          );
        })}
      </div>

      <div className="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <label className="flex min-w-0 flex-1 items-center gap-1.5 text-[11.5px] text-neutral-400" htmlFor={ambiguousId}>
          <input
            id={ambiguousId}
            type="checkbox"
            className="h-3.5 w-3.5 shrink-0"
            checked={options.excludeAmbiguous}
            onChange={(e) => apply({ ...options, excludeAmbiguous: e.target.checked })}
          />
          <span className="truncate">{t("Exclude ambiguous characters ({chars})", { chars: AMBIGUOUS_CHARS })}</span>
        </label>
        <button type="button" className="nx-btn nx-btn-primary nx-btn-sm shrink-0" onClick={() => onUse(password)}>
          <IconCheck size={12} />
          {useLabel ?? t("Use this password")}
        </button>
      </div>
    </div>
  );
}

/** A label row with a toggle that opens the generator below the field it fills. */
export function GeneratorToggle({
  open,
  onToggle,
  label,
}: {
  open: boolean;
  onToggle: () => void;
  label: string;
}) {
  return (
    <button
      type="button"
      className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
      aria-expanded={open}
      onClick={onToggle}
    >
      {open ? t("Hide generator") : label}
    </button>
  );
}
