import { useEffect, useRef, useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { vaultApi, type Credential, type CredentialSource, type RevealedCredential } from "../../ipc/commands";
import { ask } from "../../ui/dialogs";
import { connectAsset, openCredentialsSidebar, useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { copyText } from "../../ui/clipboard";
import { NewCredentialModal } from "./NewCredentialModal";
import { GenerateKeyModal } from "./GenerateKeyModal";
import { GeneratorToggle, PasswordGenerator } from "./PasswordGenerator";
import { kindMeta, formatTime } from "./meta";
import { resolveCredentialCopy, type CredentialCopyField } from "./credentialCopy";
import { useRefreshCredentials, useVaultUnlock } from "./useVaultUnlock";
import { useVaultInitGate } from "./useVaultInitGate";
import {
  assetIcon,
  IconCopy,
  IconEye,
  IconEyeOff,
  IconFile,
  IconKey,
  IconLock,
  IconPlus,
  IconRefresh,
  IconXCircle,
} from "../../ui/icons";
import { t } from "../../i18n";
import { joinNames } from "../../ui/listText";
import { rich } from "../../ui/richText";

const REVEAL_SECONDS = 15;

export function CredentialsPanel({ credId }: { credId?: string }) {
  const refresh = useRefreshCredentials();
  const unlock = useVaultUnlock();
  const { ensureVaultInit, vaultInitGate } = useVaultInitGate();
  const [creating, setCreating] = useState(false);
  // The initial name of an open key-pair generator; null while it is closed.
  const [generating, setGenerating] = useState<string | null>(null);

  const startCreate = () =>
    void ensureVaultInit().then((ok) => {
      if (ok) setCreating(true);
    });

  const status = useQuery({ queryKey: ["vault-status"], queryFn: () => vaultApi.status() });
  const credentials = useQuery({ queryKey: ["credentials"], queryFn: () => vaultApi.listCredentials() });

  const st = status.data;
  const locked = !!st?.initialized && !st.unlocked;
  const protectionOn = st?.mode === "master" && !st.passwordless;
  const passwordlessLocked =
    !!st?.initialized && !st.unlocked && st?.mode === "master" && !!st?.passwordless;
  const list = credentials.data ?? [];
  const selected = list.find((c) => c.id === credId) ?? null;

  const qc = useQueryClient();
  // A passwordless vault has no lock concept: unlock silently right away, no lock banner.
  useEffect(() => {
    if (!passwordlessLocked) return;
    vaultApi
      .unlock("")
      .then(() => {
        void qc.invalidateQueries({ queryKey: ["vault-status"] });
        void qc.invalidateQueries({ queryKey: ["credentials"] });
      })
      .catch(() => undefined);
  }, [passwordlessLocked, qc]);

  return (
    <div className="flex h-full flex-col bg-neutral-900">
      <div className="flex min-h-[38px] shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b border-neutral-800/60 px-3 py-1">
        <IconKey size={14} className="shrink-0 text-neutral-400" />
        <span className="shrink-0 whitespace-nowrap text-[13px] font-semibold text-neutral-100">{t("Credentials")}</span>
        {st &&
          (protectionOn ? (
            locked ? (
              <span className="nx-badge nx-badge-amber">
                <IconLock size={11} /> {t("Locked")}
              </span>
            ) : (
              <span className="nx-badge nx-badge-green">{t("Unlocked")}</span>
            )
          ) : st.mode === "not_init" ? (
            <span className="nx-badge nx-badge-amber">{t("Not initialized")}</span>
          ) : st.mode === "master" ? (
            <span className="nx-badge nx-badge-amber">{t("Enabled · no password set")}</span>
          ) : (
            <span className="nx-badge">{t("Password protection is not enabled")}</span>
          ))}
        <div className="nx-spacer" />
        <button
          className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
          onClick={() =>
            void ensureVaultInit().then((ok) => {
              if (ok) setGenerating("");
            })
          }
        >
          <IconKey size={12} />
          {t("Generate key")}
        </button>
        <button className="nx-btn nx-btn-primary nx-btn-sm shrink-0" onClick={startCreate}>
          <IconPlus size={12} />
          {t("New credential")}
        </button>
      </div>

      {locked && protectionOn && (
        <div className="flex shrink-0 items-center gap-2 border-b border-amber-500/20 bg-amber-500/10 px-3 py-1.5 text-[12px] text-amber-300">
          <IconLock size={13} />
          <span>{t("Credential vault locked · Unlock to view and use")}</span>
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-sm" onClick={() => void unlock()}>
            {t("Unlock")}
          </button>
        </div>
      )}

      {credentials.isLoading ? (
        <div className="nx-empty" role="status">
          {t("Loading credentials…")}
        </div>
      ) : credentials.isError && !credentials.data ? (
        <div className="nx-empty">
          <div className="nx-empty-icon">
            <IconXCircle size={18} />
          </div>
          <div className="text-[12.5px] text-red-300">
            {t("Could not load the credential list: {value}", { value: describeError(credentials.error) })}
          </div>
          <button
            className="nx-btn nx-btn-ghost nx-btn-sm"
            onClick={() => void credentials.refetch()}
          >
            <IconRefresh size={12} />
            {t("Retry")}
          </button>
        </div>
      ) : selected ? (
        <CredentialDetail
          key={selected.id}
          cred={selected}
          locked={locked}
          onChanged={refresh}
          onDeleted={refresh}
        />
      ) : (
        <EmptyDetail hasAny={list.length > 0} onNew={startCreate} />
      )}

      {creating && (
        <NewCredentialModal
          onClose={() => setCreating(false)}
          onSaved={() => {
            setCreating(false);
            refresh();
          }}
          onGenerateKey={(initialName) => {
            setCreating(false);
            setGenerating(initialName);
          }}
        />
      )}
      {generating !== null && (
        <GenerateKeyModal
          initialName={generating}
          onClose={() => setGenerating(null)}
          onSaved={() => refresh()}
        />
      )}
      {vaultInitGate}
    </div>
  );
}

function CredentialDetail({
  cred,
  locked,
  onChanged,
  onDeleted,
}: {
  cred: Credential;
  locked: boolean;
  onChanged: () => void;
  onDeleted: (id: string) => void;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const meta = kindMeta(cred.kind);
  const isKey = cred.kind === "private_key";
  const isRef = isKey && cred.source === "file";

  const [name, setName] = useState(cred.name);
  const [newSecret, setNewSecret] = useState("");
  const [newPassphrase, setNewPassphrase] = useState("");
  const [generatorOpen, setGeneratorOpen] = useState(false);
  const [revealed, setRevealed] = useState<RevealedCredential | null>(null);
  const [left, setLeft] = useState(0);
  const [saving, setSaving] = useState(false);
  const [revealing, setRevealing] = useState(false);
  const timerRef = useRef<number | null>(null);
  const revealingRef = useRef(false);
  const mountedRef = useRef(true);

  const clearRevealTimer = () => {
    if (timerRef.current !== null) window.clearInterval(timerRef.current);
    timerRef.current = null;
  };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      clearRevealTimer();
    };
  }, []);

  const maskNow = () => {
    clearRevealTimer();
    setRevealed(null);
    setLeft(0);
  };

  const reveal = async () => {
    if (revealed !== null) {
      maskNow();
      return;
    }
    // A reveal may wait on an unlock prompt; a second click must not start a second countdown.
    if (revealingRef.current) return;
    revealingRef.current = true;
    setRevealing(true);
    try {
      const res = await vaultApi.revealCredential(cred.id);
      if (!mountedRef.current) return;
      clearRevealTimer();
      const deadline = Date.now() + REVEAL_SECONDS * 1000;
      setRevealed(res);
      setLeft(REVEAL_SECONDS);
      timerRef.current = window.setInterval(() => {
        const remaining = Math.ceil((deadline - Date.now()) / 1000);
        if (remaining <= 0) maskNow();
        else setLeft(remaining);
      }, 1000);
    } catch (e) {
      if (mountedRef.current) pushToast("error", describeError(e));
    } finally {
      revealingRef.current = false;
      if (mountedRef.current) setRevealing(false);
    }
  };

  const copy = async (field: CredentialCopyField, label: string) => {
    try {
      const value = await resolveCredentialCopy(cred, field, revealed, () =>
        vaultApi.revealCredential(cred.id),
      );
      await copyText(value);
      pushToast("success", label);
    } catch (e) {
      pushToast("error", t("Copy failed: {value}", { value: describeError(e) }));
    }
  };

  const dirty = name.trim() !== cred.name || newSecret.length > 0 || newPassphrase.length > 0;

  const save = async () => {
    setSaving(true);
    try {
      const patch: {
        name?: string;
        secret?: string;
        source?: CredentialSource;
        passphrase?: string;
      } = {};
      if (name.trim() && name.trim() !== cred.name) patch.name = name.trim();
      if (newSecret) {
        patch.secret = newSecret;
        if (isKey) patch.source = isRef ? "file" : "inline";
      }
      if (newPassphrase) patch.passphrase = newPassphrase;
      if (Object.keys(patch).length === 0) return;

      await vaultApi.updateCredential(cred.id, patch);
      pushToast(
        "success",
        patch.secret && cred.usedBy.length > 0
          ? t("Saved · the {length} assets that use it ({join}) take effect on the next connection", { length: cred.usedBy.length, join: joinNames(cred.usedBy
              .map((u) => u.name)) })
          : t("Saved"),
      );
      setNewSecret("");
      setNewPassphrase("");
      maskNow();
      onChanged();
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setSaving(false);
    }
  };

  const clearPassphrase = async () => {
    const ok = await ask(t("Clear the private key passphrase saved in the credential vault?\nAfter clearing, if the private key itself is encrypted, it cannot be decrypted automatically when connecting."), {
      kind: "warning",
    });
    if (!ok) return;
    try {
      await vaultApi.updateCredential(cred.id, { passphrase: "" });
      pushToast("success", t("Passphrase cleared"));
      maskNow();
      onChanged();
    } catch (e) {
      pushToast("error", describeError(e));
    }
  };

  const del = async () => {
    const ok = await ask(
      cred.usedBy.length > 0
        ? t("{length} assets are using it: {join}\nAfter deletion their references will be cleared and the assets kept. Delete?", { length: cred.usedBy.length, join: joinNames(cred.usedBy
            .map((u) => u.name)) })
        : t("Not referenced, so deleting has no effect. Delete \"{name}\"?", { name: cred.name }),
      { kind: "warning" },
    );
    if (!ok) return;
    try {
      await vaultApi.deleteCredential(cred.id);
      pushToast(
        "success",
        cred.usedBy.length > 0 ? t("Deleted · {length} asset references cleared", { length: cred.usedBy.length }) : t("Deleted"),
      );
      onDeleted(cred.id);
    } catch (e) {
      pushToast("error", describeError(e));
    }
  };

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto max-w-[640px] px-3 py-4 sm:px-6 sm:py-6">
        <div className="mb-6 flex items-start gap-3.5">
          <span
            className={`flex h-11 w-11 shrink-0 items-center justify-center rounded-xl ${meta.bg} ${meta.tone}`}
          >
            <meta.Icon size={20} />
          </span>
          <div className="min-w-0 flex-1">
            <input
              className="w-full border-b border-transparent bg-transparent pb-0.5 text-[15px] font-semibold tracking-tight text-neutral-100 outline-none hover:border-neutral-700 focus:border-blue-500/60 disabled:cursor-not-allowed"
              value={locked ? cred.name : name}
              disabled={locked}
              spellCheck={false}
              aria-label={t("Credential name")}
              onChange={(e) => setName(e.target.value)}
              title={locked ? t("Unlock to rename") : t("Click to rename")}
            />
            <div className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-[11.5px] text-neutral-500">
              <span className="nx-badge">{meta.label}</span>
              {isKey && !locked && cred.source && (
                <span className="nx-badge">
                  {cred.source === "file" ? t("Reference local file") : t("Saved to credential vault")}
                </span>
              )}
              {isKey && !locked && cred.hasPassphrase && <span className="nx-badge">{t("Has passphrase")}</span>}
              {cred.usedBy.length > 0 ? (
                <span>
                  {rich(t("Used by {assets} assets", { count: cred.usedBy.length }), {
                    assets: <span className="text-neutral-300">{cred.usedBy.length}</span>,
                  })}
                </span>
              ) : (
                <span className="text-[var(--nx-fg-warning)]">{t("Not referenced · safe to delete")}</span>
              )}
            </div>
          </div>
        </div>

        <Section title={isKey ? (isRef ? t("Referenced private key file") : t("Private key content")) : meta.label}>
          {locked ? (
            <div className="flex items-center gap-2.5">
              <code className="font-mono text-[13px] tracking-[0.3em] text-neutral-600">
                ••••••••••
              </code>
              <span className="nx-hint">{t("Unlock to view and edit")}</span>
            </div>
          ) : (
            <>
              <div className="flex flex-wrap items-start gap-2 sm:flex-nowrap">
                {isRef ? (
                  <code className="min-w-0 flex-1 max-sm:basis-full break-all rounded-md border border-neutral-800/70 bg-neutral-900/60 px-2.5 py-1.5 font-mono text-[12px] text-neutral-300">
                    {cred.refPath || t("(path is empty)")}
                  </code>
                ) : revealed === null ? (
                  <code className="min-w-0 flex-1 max-sm:basis-full truncate rounded-md border border-neutral-800/70 bg-neutral-900/60 px-2.5 py-1.5 font-mono text-[12.5px] tracking-[0.2em] text-neutral-500">
                    ••••••••••
                  </code>
                ) : (
                  <pre className="nx-mono max-h-[180px] min-w-0 flex-1 max-sm:basis-full overflow-auto whitespace-pre-wrap break-all rounded-md border border-purple-500/25 bg-neutral-900/60 px-2.5 py-1.5 text-[11.5px] leading-[1.5] text-neutral-300">
                    {revealed.value}
                  </pre>
                )}
                {!isRef && (
                  <button className="nx-btn nx-btn-sm shrink-0" disabled={revealing} onClick={() => void reveal()}>
                    {revealed !== null ? <IconEyeOff size={12} /> : <IconEye size={12} />}
                    {revealed !== null ? t("Hide") : t("Show")}
                  </button>
                )}
                <button
                  className="nx-btn nx-btn-sm shrink-0"
                  onClick={() => void copy("value", t("Copied"))}
                >
                  <IconCopy size={12} />
                  {t("Copy")}
                </button>
              </div>
              {revealed !== null && !isRef && (
                <div className="mt-2 flex items-center gap-1.5 text-[11px] text-[var(--nx-fg-warning)]">
                  <IconEye size={11} />
                  {t("Hides automatically in {left} s", { left })}
                </div>
              )}

              <div className="mt-3 border-t border-neutral-800/60 pt-3">
                {isRef ? (
                  <>
                    <input
                      className="nx-input font-mono text-[12px]"
                      placeholder={t("New private key file path (leave empty to keep)")}
                      value={newSecret}
                      spellCheck={false}
                      onChange={(e) => setNewSecret(e.target.value)}
                    />
                    <div className="nx-hint mt-1.5">
                      {t("↳ Only the path is saved; the credential vault does not store the key content. It stops working if the file is moved, so update the path here.")}
                    </div>
                  </>
                ) : (
                  <>
                    <input
                      type="password"
                      className="nx-input font-mono"
                      placeholder={isKey ? t("New private key content (leave empty to keep)") : t("New value (leave empty to keep)")}
                      aria-label={isKey ? t("New private key content") : t("New value")}
                      value={newSecret}
                      autoComplete="off"
                      onChange={(e) => setNewSecret(e.target.value)}
                    />
                    {!isKey && (
                      <div className="mt-1.5 flex justify-end">
                        <GeneratorToggle
                          open={generatorOpen}
                          onToggle={() => setGeneratorOpen((open) => !open)}
                          label={cred.kind === "password" ? t("Generate random password") : t("Generate random key")}
                        />
                      </div>
                    )}
                    {!isKey && generatorOpen && (
                      <PasswordGenerator
                        useLabel={cred.kind === "password" ? undefined : t("Use this key")}
                        onUse={(generated) => {
                          setNewSecret(generated);
                          setGeneratorOpen(false);
                        }}
                      />
                    )}
                  </>
                )}
                {newSecret.length > 0 && cred.usedBy.length > 0 && (
                  <div className="nx-hint mt-1.5">
                    {t("After saving, the {length} assets that use it will pick up the change on their next connection; no need to edit them one by one.", { length: cred.usedBy.length })}
                  </div>
                )}
              </div>
            </>
          )}
        </Section>

        {isKey && (
          <Section title={t("Private key passphrase")}>
            {locked ? (
              <span className="nx-hint">{t("Unlock to view and edit")}</span>
            ) : (
              <>
                <div className="flex items-center gap-2">
                  <span className="min-w-0 flex-1 truncate rounded-md border border-neutral-800/70 bg-neutral-900/60 px-2.5 py-1.5 font-mono text-[12.5px] text-neutral-300">
                    {!cred.hasPassphrase
                      ? t("Not set")
                      : revealed
                        ? revealed.passphrase || t("(empty)")
                        : "••••••••"}
                  </span>
                  {cred.hasPassphrase && (
                    <>
                      <button className="nx-btn nx-btn-sm shrink-0" disabled={revealing} onClick={() => void reveal()}>
                        {revealed !== null ? <IconEyeOff size={12} /> : <IconEye size={12} />}
                        {revealed !== null ? t("Hide") : t("Show")}
                      </button>
                      <button
                        className="nx-btn nx-btn-sm shrink-0"
                        onClick={() => void copy("passphrase", t("Passphrase copied"))}
                      >
                        <IconCopy size={12} />
                        {t("Copy")}
                      </button>
                    </>
                  )}
                </div>
                <input
                  type="password"
                  className="nx-input mt-3 font-mono"
                  placeholder={t("New passphrase (leave empty to keep)")}
                  value={newPassphrase}
                  autoComplete="off"
                  onChange={(e) => setNewPassphrase(e.target.value)}
                />
                <div className="mt-1.5 flex items-center gap-2">
                  <span className="nx-hint flex-1">
                    {t("Optional. Fill in only if the private key itself has a passphrase; changing the passphrase does not require entering the private key again.")}
                  </span>
                  {cred.hasPassphrase && newPassphrase.length === 0 && (
                    <button
                      className="nx-btn nx-btn-ghost nx-btn-sm text-[var(--nx-fg-warning)]"
                      onClick={() => void clearPassphrase()}
                    >
                      {t("Clear passphrase")}
                    </button>
                  )}
                </div>
              </>
            )}
          </Section>
        )}

        <Section title={t("Assets that use it")} count={cred.usedBy.length}>
          {cred.usedBy.length > 0 ? (
            <div className="flex flex-wrap gap-1.5">
              {cred.usedBy.map((u) => {
                const Icon = assetIcon(u.kind, typeof (u as { options?: Record<string, unknown> }).options?.icon === "string" ? ((u as { options?: Record<string, unknown> }).options?.icon as string) : undefined);
                return (
                  <button
                    key={u.id}
                    className="nx-chip nx-chip-accent"
                    title={t("Click to connect to this asset")}
                    onClick={() => void connectAsset({ id: u.id, name: u.name, kind: u.kind })}
                  >
                    <Icon size={12} />
                    {u.name}
                  </button>
                );
              })}
            </div>
          ) : (
            <div className="nx-hint">
              {t("No assets use this credential.")}
            </div>
          )}
        </Section>

        <div className="mb-5 flex flex-wrap gap-x-5 gap-y-1 text-[11px] text-neutral-500">
          <span>{t("Created {value}", { value: formatTime(cred.createdAt) })}</span>
          <span>{t("Last modified {value}", { value: formatTime(cred.updatedAt) })}</span>
        </div>

        <div className="flex flex-wrap items-center gap-2 border-t border-neutral-800/60 pt-4">
          <button
            className="nx-btn nx-btn-primary"
            disabled={!dirty || saving || locked}
            onClick={() => void save()}
          >
            {saving ? t("Saving…") : t("Save")}
          </button>
          {dirty && (
            <button
              className="nx-btn nx-btn-ghost"
              onClick={() => {
                setName(cred.name);
                setNewSecret("");
                setNewPassphrase("");
              }}
            >
              {t("Discard changes")}
            </button>
          )}
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-ghost text-red-400" onClick={() => void del()}>
            {t("Delete")}
          </button>
        </div>
      </div>
    </div>
  );
}

function Section({
  title,
  count,
  children,
}: {
  title: string;
  count?: number;
  children: ReactNode;
}) {
  return (
    <div className="mb-4">
      <div className="mb-1.5 flex items-center gap-1.5 px-0.5">
        <span className="text-[11.5px] font-medium tracking-wide text-neutral-400">{title}</span>
        {count !== undefined && <span className="nx-count">{count}</span>}
      </div>
      <div className="rounded-lg border border-neutral-800/70 bg-neutral-950/40 p-3">{children}</div>
    </div>
  );
}

function EmptyDetail({ hasAny, onNew }: { hasAny: boolean; onNew: () => void }) {
  return (
    <div className="nx-empty">
      <div className="nx-empty-icon">
        <IconFile size={18} />
      </div>
      <div className="text-[12.5px] text-neutral-400">
        {hasAny ? t("Select a credential on the left") : t("No credentials yet")}
      </div>
      <div className="text-[11.5px] text-neutral-500">
        {hasAny ? t("Name · Value · Assets that reference it · Last modified") : t("Passwords entered when creating an asset are saved here automatically")}
      </div>
      <div className="mt-1 flex gap-2">
        <button className="nx-btn nx-btn-sm" onClick={openCredentialsSidebar}>
          {t("Open credential list")}
        </button>
        <button className="nx-btn nx-btn-sm nx-btn-primary" onClick={onNew}>
          <IconPlus size={12} />
          {t("New credential")}
        </button>
      </div>
    </div>
  );
}
