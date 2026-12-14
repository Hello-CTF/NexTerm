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
  // Picking "自定义" while the size happens to equal a preset must keep the number inputs on screen.
  const preset = RESOLUTION_PRESETS.find((p) => p.width === values.width && p.height === values.height);
  // Sticky: typing a preset's numbers into the inputs must not swap them for the preset mid-edit.
  const [custom, setCustom] = useState(values.resolution === "fixed" && !preset);
  const selected = values.resolution === "follow" ? "follow" : custom || !preset ? CUSTOM : `${preset.width}x${preset.height}`;
  return (
    <>
      {protocol === "rdp" && (
        <>
          <div className="nx-form-row">
            <label className="nx-label">{t("域")}</label>
            <input
              className="nx-input"
              aria-label={t("域")}
              value={values.domain}
              onChange={(event) => onChange({ domain: event.target.value })}
              placeholder={t("可选，如 CORP")}
            />
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{t("分辨率")}</label>
            <Select
              ariaLabel={t("分辨率")}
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
                { value: "follow", label: t("跟随窗口") },
                ...RESOLUTION_PRESETS.map((p) => ({ value: `${p.width}x${p.height}`, label: `${p.width} x ${p.height}` })),
                { value: CUSTOM, label: t("自定义") },
              ]}
            />
            <p className="nx-hint mt-0.5">{t("连接时以此大小启动；服务器支持时，会话中也可在工具栏的“分辨率”里临时调整。")}</p>
            {selected === CUSTOM && (
              <div className="mt-1.5 flex items-center gap-2">
                <input
                  id={widthId}
                  type="number"
                  className="nx-input w-[96px]"
                  aria-label={t("宽度")}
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
                  aria-label={t("高度")}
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
        label={t("每次连接时输入密码")}
        hint={t("不保存密码。连接时弹出输入框，密码只用于本次连接。")}
        checked={values.promptPassword}
        onChange={(promptPassword) => onChange({ promptPassword })}
      />
      <ToggleRow
        label={t("启用剪贴板")}
        hint={protocol === "rdp" ? t("允许在本机与远程桌面之间同步文本、图片和文件；远程复制的文件从工具栏的剪贴板菜单保存到本机。") : t("允许在本机与远程桌面之间同步文本剪贴板。图片和文件无法同步；中文等字符需要服务器支持扩展剪贴板。")}
        checked={values.clipboard}
        onChange={(clipboard) => onChange({ clipboard })}
      />
      {values.clipboard && (
        <ToggleRow
          label={t("自动同步剪贴板")}
          hint={t("在远程桌面中粘贴时先发送本机剪贴板；远程复制的内容在该标签页位于前台时写入本机剪贴板。关闭后只能从工具栏手动同步。")}
          checked={values.clipboardAutoSync}
          onChange={(clipboardAutoSync) => onChange({ clipboardAutoSync })}
        />
      )}
      <ToggleRow
        label={t("在 Mac 上将 Command 当作 Ctrl")}
        hint={t("仅在本机为 Mac 时生效：Command 键按 Ctrl 发送，例如 Command+C 在远程执行 Ctrl+C。远程也是 Mac 时请关闭。")}
        checked={values.commandAsCtrl}
        onChange={(commandAsCtrl) => onChange({ commandAsCtrl })}
      />
      {protocol === "rdp" && (
        <>
          <ToggleRow
            label={t("允许旧版 TLS（1.0/1.1）")}
            hint={t("仅用于无法升级的旧主机，例如未打补丁的 Windows 7 或 Server 2008 R2。")}
            checked={values.legacyTLS}
            onChange={(legacyTLS) => onChange({ legacyTLS })}
          />
          {values.legacyTLS && (
            <p role="note" className="nx-hint -mt-1 text-amber-300">
              {t("TLS 1.0/1.1 已不再安全，可能被中间人降级或解密，连接会记入审计日志。请尽快升级主机并关闭此选项。")}
            </p>
          )}
          <ToggleRow
            label={t("H.264 图形编码")}
            hint={t("由浏览器解码 H.264（通常有硬件加速），画面变化大时更流畅、更省带宽；浏览器不支持时自动改用其他编码。出现花屏、局部画面不更新或彩色文字发虚时请关闭。")}
            checked={values.h264}
            onChange={(h264) => onChange({ h264 })}
          />
        </>
      )}
      {protocol === "vnc" && (
        <ToggleRow
          label={t("默认只读")}
          hint={t("连接后先以只读方式查看，不发送键盘和鼠标输入；可在工具栏中随时切换。")}
          checked={values.viewOnly}
          onChange={(viewOnly) => onChange({ viewOnly })}
        />
      )}
    </>
  );
}
