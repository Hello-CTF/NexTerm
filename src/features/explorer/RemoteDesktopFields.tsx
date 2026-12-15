import { useId, useState } from "react";
import { Select } from "../../ui/Select";
import { RESOLUTION_PRESETS } from "../remote/remoteTypes";
import type { RemoteDesktopOptions } from "./assetKindFields";
import { t } from "../../i18n";

const CUSTOM = "custom";

function ToggleRow({
  label,
  hint,
  checked,
  onChange,
}: {
  label: string;
  hint: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
}) {
  return (
    <div className="nx-form-row">
      <label className="flex cursor-pointer items-start gap-3">
        <div className="min-w-0 flex-1">
          <div className="text-[12.5px] text-neutral-200">{label}</div>
          <p className="nx-hint mt-0.5">{hint}</p>
        </div>
        <input
          type="checkbox"
          className="mt-0.5 h-4 w-4 shrink-0"
          aria-label={label}
          checked={checked}
          onChange={(event) => onChange(event.target.checked)}
        />
      </label>
    </div>
  );
}

// The protocol-specific part of the asset form for RDP and VNC.
export function RemoteDesktopFields({
  protocol,
  values,
  onChange,
  resolutionError,
}: {
  protocol: "rdp" | "vnc";
  values: RemoteDesktopOptions;
  onChange: (patch: Partial<RemoteDesktopOptions>) => void;
  resolutionError: string | null;
}) {
  const widthId = useId();
  const heightId = useId();
  const errorId = useId();
  // Picking "Custom" while the size happens to equal a preset must keep the number inputs on screen.
  const preset = RESOLUTION_PRESETS.find((p) => p.width === values.width && p.height === values.height);
  // Sticky: typing a preset's numbers into the inputs must not swap them for the preset mid-edit.
  const [custom, setCustom] = useState(values.resolution === "fixed" && !preset);
  const selected = values.resolution === "follow" ? "follow" : custom || !preset ? CUSTOM : `${preset.width}x${preset.height}`;
  return (
    <>
      {protocol === "rdp" && (
        <>
          <div className="nx-form-row">
            <label className="nx-label">{t("Domain")}</label>
            <input
              className="nx-input"
              aria-label={t("Domain")}
              value={values.domain}
              onChange={(event) => onChange({ domain: event.target.value })}
              placeholder={t("Optional, such as CORP")}
            />
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{t("Resolution")}</label>
            <Select
              ariaLabel={t("Resolution")}
              value={selected}
              onChange={(value) => {
                if (value === "follow") {
                  setCustom(false);
                  onChange({ resolution: "follow" });
                } else if (value === CUSTOM) {
                  setCustom(true);
                  onChange({ resolution: "fixed" });
                } else {
                  const [w, h] = value.split("x").map(Number);
                  setCustom(false);
                  onChange({ resolution: "fixed", width: w, height: h });
                }
              }}
              options={[
                { value: "follow", label: t("Follow window") },
                ...RESOLUTION_PRESETS.map((p) => ({ value: `${p.width}x${p.height}`, label: `${p.width} x ${p.height}` })),
                { value: CUSTOM, label: t("Custom") },
              ]}
            />
            <p className="nx-hint mt-0.5">{t("Starts at this size when connecting. If the server supports it, you can also adjust it temporarily from \"Resolution\" in the toolbar during the session.")}</p>
            {selected === CUSTOM && (
              <div className="mt-1.5 flex items-center gap-2">
                <input
                  id={widthId}
                  type="number"
                  className="nx-input w-[96px]"
                  aria-label={t("Width")}
                  aria-invalid={resolutionError ? true : undefined}
                  aria-describedby={resolutionError ? errorId : undefined}
                  value={values.width}
                  onChange={(event) => {
                    setCustom(true);
                    onChange({ width: Number(event.target.value) });
                  }}
                />
                <span className="text-neutral-500">x</span>
                <input
                  id={heightId}
                  type="number"
                  className="nx-input w-[96px]"
                  aria-label={t("Height")}
                  aria-invalid={resolutionError ? true : undefined}
                  aria-describedby={resolutionError ? errorId : undefined}
                  value={values.height}
                  onChange={(event) => {
                    setCustom(true);
                    onChange({ height: Number(event.target.value) });
                  }}
                />
              </div>
            )}
            {resolutionError && (
              <p id={errorId} role="alert" className="mt-1 text-[11px] text-red-400">
                {resolutionError}
              </p>
            )}
          </div>
        </>
      )}
      <ToggleRow
        label={t("Enter the password on every connection")}
        hint={t("The password is not saved. A prompt appears when connecting, and the password is used only for this connection.")}
        checked={values.promptPassword}
        onChange={(promptPassword) => onChange({ promptPassword })}
      />
      <ToggleRow
        label={t("Enable clipboard")}
        hint={protocol === "rdp" ? t("Syncs text, images and files between this computer and the remote desktop. Files copied on the remote are saved here from the Clipboard menu in the toolbar.") : t("Lets text on the clipboard move between this computer and the remote desktop. Images and files cannot be synced; Chinese and other non-Latin characters need a server with the extended clipboard.")}
        checked={values.clipboard}
        onChange={(clipboard) => onChange({ clipboard })}
      />
      {values.clipboard && (
        <ToggleRow
          label={t("Sync clipboard automatically")}
          hint={t("When pasting in a remote desktop, the local clipboard is sent first; content copied remotely is written to the local clipboard while this tab is in the foreground. When off, you can only sync manually from the toolbar.")}
          checked={values.clipboardAutoSync}
          onChange={(clipboardAutoSync) => onChange({ clipboardAutoSync })}
        />
      )}
      <ToggleRow
        label={t("Treat Command as Ctrl on a Mac")}
        hint={t("Takes effect only when this machine is a Mac: the Command key is sent as Ctrl, for example Command+C runs Ctrl+C on the remote. Turn this off if the remote is also a Mac.")}
        checked={values.commandAsCtrl}
        onChange={(commandAsCtrl) => onChange({ commandAsCtrl })}
      />
      {protocol === "rdp" && (
        <>
          <ToggleRow
            label={t("Allow legacy TLS (1.0/1.1)")}
            hint={t("Only for old hosts that cannot be upgraded, such as unpatched Windows 7 or Server 2008 R2.")}
            checked={values.legacyTLS}
            onChange={(legacyTLS) => onChange({ legacyTLS })}
          />
          {values.legacyTLS && (
            <p role="note" className="nx-hint -mt-1 text-amber-300">
              {t("TLS 1.0/1.1 is no longer secure and can be downgraded or decrypted by an attacker in the middle; connections are recorded in the audit log. Upgrade the host and turn this option off as soon as possible.")}
            </p>
          )}
          <ToggleRow
            label={t("H.264 graphics")}
            hint={t("The browser decodes H.264 (usually hardware-accelerated): smoother and lighter on bandwidth when much of the screen changes. A browser without H.264 support falls back to the other codecs. Turn it off if the picture shows artifacts, parts of it stop updating, or colored text looks blurry.")}
            checked={values.h264}
            onChange={(h264) => onChange({ h264 })}
          />
        </>
      )}
      {protocol === "vnc" && (
        <ToggleRow
          label={t("Read-only by default")}
          hint={t("After connecting, view in read-only mode first, without sending keyboard or mouse input. You can switch at any time from the toolbar.")}
          checked={values.viewOnly}
          onChange={(viewOnly) => onChange({ viewOnly })}
        />
      )}
    </>
  );
}
