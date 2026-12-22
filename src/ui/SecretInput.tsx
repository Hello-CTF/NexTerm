import { useState, type InputHTMLAttributes, type ReactNode } from "react";
import { t } from "../i18n";
import { IconEye, IconEyeOff, IconKey, IconLock } from "./icons";

// The value backends return for a stored key, which cannot be shown (profiles.MaskedAPIKey, voice.MaskedKey). Only this
// exact text is a mask: a real secret may contain or start with any other character, such as "*".
export const SECRET_MASK = "•".repeat(12);

export function isMaskedSecret(value: string | undefined): boolean {
  return (value ?? "").trim() === SECRET_MASK;
}

// replaceMaskedSecret is what an edit of a field holding a stored mask means: the typed text replaces the stored
// secret, so the mask characters never become part of the new value (backends keep a secret only for the exact mask).
export function replaceMaskedSecret(previous: string, next: string): string {
  if (!isMaskedSecret(previous) || next === previous) return next;
  return next.replaceAll("•", "");
}

export interface SecretInputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, "type" | "value" | "onChange"> {
  value: string;
  onChange: (value: string) => void;
  // icon is shown at the start of the field; a key (kind "key") or a lock (kind "password") by default, null for none.
  icon?: ReactNode | null;
  // kind picks the toggle wording: a key/token or a password.
  kind?: "key" | "password";
}

// SecretInput is the one secret field of the app, the AI model API key field: hidden by default, an eye button
// shows or hides it, and a stored secret the backend returns as a mask can be replaced but not shown.
export function SecretInput({ value, onChange, icon, kind = "key", className, disabled, ...rest }: SecretInputProps) {
  const [visible, setVisible] = useState(false);
  // No backend returns a mask for a password, so a password is always taken as typed.
  const masked = kind === "key" && isMaskedSecret(value);
  const shown = visible && !masked;
  const lead = icon === undefined ? kind === "password" ? <IconLock size={12} /> : <IconKey size={12} /> : icon;
  const title = masked
    ? t("A saved key cannot be viewed, only replaced")
    : kind === "password"
      ? shown ? t("Hide password") : t("Show password")
      : shown ? t("Hide key") : t("Show key");
  return (
    <div className="nx-field">
      {lead !== null && <span className="nx-field-icon">{lead}</span>}
      <input
        {...rest}
        data-no-dictation=""
        className={`nx-input pr-8 font-mono ${lead === null ? "pl-[9px]" : ""} ${className ?? ""}`.replace(/\s+/g, " ").trim()}
        type={shown ? "text" : "password"}
        value={value}
        disabled={disabled}
        autoComplete={rest.autoComplete ?? "off"}
        onChange={(event) => onChange(masked ? replaceMaskedSecret(value, event.target.value) : event.target.value)}
      />
      <button
        type="button"
        className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6 absolute top-1/2 right-1 -translate-y-1/2 disabled:opacity-40"
        title={title}
        aria-label={title}
        aria-pressed={shown}
        disabled={masked || disabled}
        onClick={() => setVisible((v) => !v)}
      >
        {shown ? <IconEyeOff size={12} /> : <IconEye size={12} />}
      </button>
    </div>
  );
}
