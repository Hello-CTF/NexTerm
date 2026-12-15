import { useId, useRef, useState } from "react";
import { vaultApi } from "../../ipc/commands";
import type { GeneratedKeyDto } from "../../ipc/types";
import { describeError } from "../../ui/errorText";
import { copyText } from "../../ui/clipboard";
import { useUi } from "../../app/store";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconCopy, IconKey } from "../../ui/icons";
import { useVaultInitGate } from "./useVaultInitGate";
import { GeneratorToggle, PasswordGenerator } from "./PasswordGenerator";
import { t } from "../../i18n";

type Algorithm = "ed25519" | "ecdsa" | "rsa";

const ALGORITHMS: { key: Algorithm; label: string; hint: () => string; sizes: number[]; defaultSize: number }[] = [
  {
    key: "ecdsa",
    label: "ECDSA",
    hint: () => t("推荐：P-384 达到 CNSA 2.0 经典算法强度；P-256 兼容旧版 OpenSSH 与多数硬件设备"),
    sizes: [256, 384, 521],
    defaultSize: 384,
  },
  {
    key: "ed25519",
    label: "Ed25519",
    hint: () => t("速度快、兼容性广，OpenSSH 6.5 及以上均支持；更旧的设备请选 RSA"),
    sizes: [],
    defaultSize: 0,
  },
  {
    key: "rsa",
    label: "RSA",
    hint: () => t("兼容旧版设备；生成较慢"),
    sizes: [3072, 4096],
    defaultSize: 4096,
  },
];

export function GenerateKeyModal({
  onClose,
  onSaved,
  initialName = "",
}: {
  onClose: () => void;
  onSaved: (id: string) => void;
  initialName?: string;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const { ensureVaultReady, vaultInitGate } = useVaultInitGate();
  const [name, setName] = useState(initialName);
  const [algorithm, setAlgorithm] = useState<Algorithm>("ecdsa");
  const [size, setSize] = useState(384);
  const [comment, setComment] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [passphraseGeneratorOpen, setPassphraseGeneratorOpen] = useState(false);
  const [generating, setGenerating] = useState(false);
  const [generated, setGenerated] = useState<GeneratedKeyDto | null>(null);

  const modalRef = useRef<HTMLDivElement>(null);
  const nameInputRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const nameId = useId();
  const passphraseId = useId();
  const commentId = useId();
  const algorithmMeta = ALGORITHMS.find((item) => item.key === algorithm)!;
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: () => nameInputRef.current,
  });

  const ready = name.trim().length > 0 && !generating;

  const generate = async () => {
    setGenerating(true);
    try {
      if (!(await ensureVaultReady(t("生成密钥前需要解锁凭据库")))) return;
      const result = await vaultApi.generateKey(name.trim(), algorithm, passphrase ? passphrase : undefined, {
        ...(size ? { bits: size } : {}),
        ...(comment.trim() ? { comment: comment.trim() } : {}),
      });
      setGenerated(result);
      onSaved(result.id);
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setGenerating(false);
    }
  };

  const copy = async (value: string, label: string) => {
    try {
      await copyText(value);
      pushToast("success", label);
    } catch (e) {
      pushToast("error", t("复制失败：{value}", { value: describeError(e) }));
    }
  };

  return (
    <>
    <div className="nx-overlay" onClick={onClose}>
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-sm flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          e.stopPropagation();
          if (!layer.isTopmost()) return;
          if (e.key === "Escape" && !e.repeat && !isImeKeyEvent(e)) {
            e.preventDefault();
            onClose();
            return;
          }
          trapOverlayTab(e, modalRef.current);
        }}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">
            {t("生成密钥对")}
          </span>
        </div>
        <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
          {generated === null ? (
            <>
              <div className="nx-form-row">
                <label className="nx-label" htmlFor={nameId}>{t("名称")}</label>
                <input
                  id={nameId}
                  ref={nameInputRef}
                  className="nx-input"
                  value={name}
                  placeholder={t("例如：github-deploy")}
                  onChange={(e) => setName(e.target.value)}
                />
                <span className="nx-hint mt-1.5 block">
                  {t("私钥加密存入凭据库，不会写入任何明文文件。")}
                </span>
              </div>

              <div className="nx-form-row">
                <span className="nx-label">{t("算法")}</span>
                <div className="grid grid-cols-3 gap-1.5">
                  {ALGORITHMS.map((item) => {
                    const on = item.key === algorithm;
                    return (
                      <button
                        key={item.key}
                        type="button"
                        aria-pressed={on}
                        className={`flex items-center gap-2 rounded-md border px-2.5 py-2 text-left text-[12px] ${
                          on
                            ? "border-blue-500/50 bg-blue-500/10 text-neutral-100"
                            : "border-neutral-800/80 text-neutral-400 hover:border-neutral-700 hover:text-neutral-200"
                        }`}
                        onClick={() => {
                          setAlgorithm(item.key);
                          setSize(item.defaultSize);
                        }}
                      >
                        <span
                          className={`hidden min-[400px]:flex h-6 w-6 shrink-0 items-center justify-center rounded bg-purple-500/12 text-purple-400`}
                        >
                          <IconKey size={13} />
                        </span>
                        <span className="truncate">{item.label}</span>
                      </button>
                    );
                  })}
                </div>
                {algorithmMeta.sizes.length > 0 && (
                  <div className="nx-segment mt-2" role="group" aria-label={t("密钥长度")}>
                    {algorithmMeta.sizes.map((bits) => (
                      <button
                        key={bits}
                        type="button"
                        aria-pressed={bits === size}
                        className={`nx-segment-item ${bits === size ? "is-active" : ""}`}
                        onClick={() => setSize(bits)}
                      >
                        {algorithm === "ecdsa"
                          ? bits === 256
                            ? t("P-{bits}（兼容）", { bits })
                            : `P-${bits}`
                          : t("{bits} 位", { bits })}
                      </button>
                    ))}
                  </div>
                )}
                <span className="nx-hint mt-1.5 block">{algorithmMeta.hint()}</span>
              </div>

              <div className="nx-form-row">
                <label className="nx-label" htmlFor={commentId}>{t("公钥注释")}</label>
                <input
                  id={commentId}
                  className="nx-input"
                  value={comment}
                  maxLength={128}
                  autoComplete="off"
                  spellCheck={false}
                  onChange={(e) => setComment(e.target.value.replace(/[\r\n]/g, " "))}
                  placeholder={t("例如：you@laptop")}
                />
                <div className="nx-hint mt-1.5">
                  {t("↳ 选填。附在公钥行末尾，便于在 authorized_keys 中辨认。")}
                </div>
              </div>

              <div className="nx-form-row">
                <div className="flex items-center justify-between gap-2">
                  <label className="nx-label" htmlFor={passphraseId}>{t("私钥口令")}</label>
                  <GeneratorToggle
                    open={passphraseGeneratorOpen}
                    onToggle={() => setPassphraseGeneratorOpen((open) => !open)}
                    label={t("生成随机口令")}
                  />
                </div>
                <input
                  id={passphraseId}
                  type="password"
                  className="nx-input font-mono"
                  value={passphrase}
                  autoComplete="off"
                  onChange={(e) => setPassphrase(e.target.value)}
                  placeholder={t("没有则留空")}
                />
                {passphraseGeneratorOpen && (
                  <PasswordGenerator
                    useLabel={t("使用此口令")}
                    onUse={(generated) => {
                      setPassphrase(generated);
                      setPassphraseGeneratorOpen(false);
                    }}
                  />
                )}
                <div className="nx-hint mt-1.5">
                  {t("↳ 选填。为私钥设置口令，连接时自动使用。")}
                </div>
              </div>
            </>
          ) : (
            <div role="status">
              <div className="nx-form-row">
                <span className="nx-label">{t("SHA-256 指纹")}</span>
                <div className="flex items-start gap-2">
                  <code className="min-w-0 flex-1 break-all rounded-md border border-neutral-800/70 bg-neutral-900/60 px-2.5 py-1.5 font-mono text-[11.5px] text-neutral-300">
                    {generated.fingerprint}
                  </code>
                  <button
                    className="nx-btn nx-btn-sm shrink-0"
                    onClick={() => void copy(generated.fingerprint, t("已复制指纹"))}
                  >
                    <IconCopy size={12} />
                    {t("复制")}
                  </button>
                </div>
              </div>
              <div className="nx-form-row">
                <span className="nx-label">{t("authorized_keys 公钥行")}</span>
                <div className="flex items-start gap-2">
                  <pre className="nx-mono max-h-[140px] min-w-0 flex-1 overflow-auto whitespace-pre-wrap break-all rounded-md border border-purple-500/25 bg-neutral-900/60 px-2.5 py-1.5 text-[11.5px] leading-[1.5] text-neutral-300">
                    {generated.publicKey}
                  </pre>
                  <button
                    className="nx-btn nx-btn-sm shrink-0"
                    onClick={() => void copy(generated.publicKey, t("已复制公钥行"))}
                  >
                    <IconCopy size={12} />
                    {t("复制")}
                  </button>
                </div>
                <div className="nx-hint mt-1.5">
                  {t("↳ 把它追加到目标主机的 ~/.ssh/authorized_keys。私钥已加密入库，可在凭据详情中查看。")}
                </div>
              </div>
            </div>
          )}
        </div>
        <div className="nx-modal-footer shrink-0">
          <button className="nx-btn nx-btn-ghost" onClick={onClose}>
            {generated === null ? t("取消") : t("关闭")}
          </button>
          {generated === null && (
            <button
              className="nx-btn nx-btn-primary"
              disabled={!ready}
              onClick={() => void generate()}
            >
              {generating ? t("正在生成…") : t("生成并入库")}
            </button>
          )}
        </div>
      </div>
    </div>
    {vaultInitGate}
    </>
  );
}
