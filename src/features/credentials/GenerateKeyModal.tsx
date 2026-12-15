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
    hint: () => t("Recommended: P-384 meets the CNSA 2.0 classical algorithm strength; P-256 is compatible with older OpenSSH and most hardware devices"),
    sizes: [256, 384, 521],
    defaultSize: 384,
  },
  {
    key: "ed25519",
    label: "Ed25519",
    hint: () => t("Fast and widely compatible; supported by OpenSSH 6.5 and later. Choose RSA for older devices."),
    sizes: [],
    defaultSize: 0,
  },
  {
    key: "rsa",
    label: "RSA",
    hint: () => t("Compatible with older devices; slower to generate"),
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
      if (!(await ensureVaultReady(t("Unlock the credential vault before generating a key")))) return;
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
      pushToast("error", t("Copy failed: {value}", { value: describeError(e) }));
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
            {t("Generate key pair")}
          </span>
        </div>
        <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
          {generated === null ? (
            <>
              <div className="nx-form-row">
                <label className="nx-label" htmlFor={nameId}>{t("Name")}</label>
                <input
                  id={nameId}
                  ref={nameInputRef}
                  className="nx-input"
                  value={name}
                  placeholder={t("For example: github-deploy")}
                  onChange={(e) => setName(e.target.value)}
                />
                <span className="nx-hint mt-1.5 block">
                  {t("The private key is stored encrypted in the credential vault and is never written to any plaintext file.")}
                </span>
              </div>

              <div className="nx-form-row">
                <span className="nx-label">{t("Algorithm")}</span>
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
                  <div className="nx-segment mt-2" role="group" aria-label={t("Key size")}>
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
                            ? t("P-{bits} (compatible)", { bits })
                            : `P-${bits}`
                          : t("{bits} bits", { bits })}
                      </button>
                    ))}
                  </div>
                )}
                <span className="nx-hint mt-1.5 block">{algorithmMeta.hint()}</span>
              </div>

              <div className="nx-form-row">
                <label className="nx-label" htmlFor={commentId}>{t("Public key comment")}</label>
                <input
                  id={commentId}
                  className="nx-input"
                  value={comment}
                  maxLength={128}
                  autoComplete="off"
                  spellCheck={false}
                  onChange={(e) => setComment(e.target.value.replace(/[\r\n]/g, " "))}
                  placeholder={t("For example: you@laptop")}
                />
                <div className="nx-hint mt-1.5">
                  {t("↳ Optional. Appended to the end of the public key line so you can recognize it in authorized_keys.")}
                </div>
              </div>

              <div className="nx-form-row">
                <div className="flex items-center justify-between gap-2">
                  <label className="nx-label" htmlFor={passphraseId}>{t("Private key passphrase")}</label>
                  <GeneratorToggle
                    open={passphraseGeneratorOpen}
                    onToggle={() => setPassphraseGeneratorOpen((open) => !open)}
                    label={t("Generate random passphrase")}
                  />
                </div>
                <input
                  id={passphraseId}
                  type="password"
                  className="nx-input font-mono"
                  value={passphrase}
                  autoComplete="off"
                  onChange={(e) => setPassphrase(e.target.value)}
                  placeholder={t("Leave empty if none")}
                />
                {passphraseGeneratorOpen && (
                  <PasswordGenerator
                    useLabel={t("Use this passphrase")}
                    onUse={(generated) => {
                      setPassphrase(generated);
                      setPassphraseGeneratorOpen(false);
                    }}
                  />
                )}
                <div className="nx-hint mt-1.5">
                  {t("↳ Optional. Set a passphrase for the private key; it is used automatically when connecting.")}
                </div>
              </div>
            </>
          ) : (
            <div role="status">
              <div className="nx-form-row">
                <span className="nx-label">{t("SHA-256 fingerprint")}</span>
                <div className="flex items-start gap-2">
                  <code className="min-w-0 flex-1 break-all rounded-md border border-neutral-800/70 bg-neutral-900/60 px-2.5 py-1.5 font-mono text-[11.5px] text-neutral-300">
                    {generated.fingerprint}
                  </code>
                  <button
                    className="nx-btn nx-btn-sm shrink-0"
                    onClick={() => void copy(generated.fingerprint, t("Fingerprint copied"))}
                  >
                    <IconCopy size={12} />
                    {t("Copy")}
                  </button>
                </div>
              </div>
              <div className="nx-form-row">
                <span className="nx-label">{t("authorized_keys public key line")}</span>
                <div className="flex items-start gap-2">
                  <pre className="nx-mono max-h-[140px] min-w-0 flex-1 overflow-auto whitespace-pre-wrap break-all rounded-md border border-purple-500/25 bg-neutral-900/60 px-2.5 py-1.5 text-[11.5px] leading-[1.5] text-neutral-300">
                    {generated.publicKey}
                  </pre>
                  <button
                    className="nx-btn nx-btn-sm shrink-0"
                    onClick={() => void copy(generated.publicKey, t("Public key line copied"))}
                  >
                    <IconCopy size={12} />
                    {t("Copy")}
                  </button>
                </div>
                <div className="nx-hint mt-1.5">
                  {t("↳ Appended to ~/.ssh/authorized_keys on the target host. The private key is encrypted and stored; you can view it in the credential details.")}
                </div>
              </div>
            </div>
          )}
        </div>
        <div className="nx-modal-footer shrink-0">
          <button className="nx-btn nx-btn-ghost" onClick={onClose}>
            {generated === null ? t("Cancel") : t("Close")}
          </button>
          {generated === null && (
            <button
              className="nx-btn nx-btn-primary"
              disabled={!ready}
              onClick={() => void generate()}
            >
              {generating ? t("Generating…") : t("Generate and add to vault")}
            </button>
          )}
        </div>
      </div>
    </div>
    {vaultInitGate}
    </>
  );
}
