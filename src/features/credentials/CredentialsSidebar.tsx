import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { vaultApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { openCredentialsTab, useCredentialsTabId } from "../../app/store";
import { isWidthOverlayViewport } from "../../app/shell";
import { NewCredentialModal } from "./NewCredentialModal";
import { GenerateKeyModal } from "./GenerateKeyModal";
import { KIND_META, KIND_ORDER, kindMeta } from "./meta";
import { useRefreshCredentials, useVaultUnlock } from "./useVaultUnlock";
import { useVaultInitGate } from "./useVaultInitGate";
import { LoadError } from "../../ui/LoadError";
import { IconLock, IconPlus, IconSearch } from "../../ui/icons";
import { t } from "../../i18n";

function closeOverlayDockAfterNav() {
  if (isWidthOverlayViewport()) {
    useUi.getState().setLeftOpen(false);
  }
}

export function CredentialsSidebar() {
  const leftOpen = useUi((s) => s.leftOpen);
  const leftWidth = useUi((s) => s.leftWidth);
  const refresh = useRefreshCredentials();
  const unlock = useVaultUnlock();
  const { ensureVaultInit, vaultInitGate } = useVaultInitGate();

  const [search, setSearch] = useState("");
  const [kindFilter, setKindFilter] = useState<string | null>(null);
  const [page, setPage] = useState(0);
  const pageSize = 30;
  const [creating, setCreating] = useState(false);
  // The initial name of an open key-pair generator; null while it is closed.
  const [generating, setGenerating] = useState<string | null>(null);
  const [generatedId, setGeneratedId] = useState<string | null>(null);
  const pushToast = useUi((s) => s.pushToast);

  const startCreate = () =>
    void ensureVaultInit().then((ok) => {
      if (ok) setCreating(true);
    });

  const status = useQuery({ queryKey: ["vault-status"], queryFn: () => vaultApi.status() });
  const credentials = useQuery({
    queryKey: ["credentials"],
    queryFn: () => vaultApi.listCredentials(),
    refetchOnWindowFocus: false,
  });
  const selectedId = useCredentialsTabId();

  if (!leftOpen) return null;

  const st = status.data;
  const locked = !!st?.initialized && !st.unlocked;
  const protectionOn = st?.mode === "master" && !st.passwordless;
  const all = credentials.data ?? [];

  const q = search.trim().toLowerCase();
  const counts: Record<string, number> = {};
  for (const c of all) counts[c.kind] = (counts[c.kind] ?? 0) + 1;
  const activeKind = kindFilter && counts[kindFilter] ? kindFilter : null;
  const list = all.filter((c) => {
    if (activeKind && c.kind !== activeKind) return false;
    if (!q) return true;
    return c.name.toLowerCase().includes(q) || kindMeta(c.kind).label.toLowerCase().includes(q);
  });
  const pageCount = Math.max(1, Math.ceil(list.length / pageSize));
  const currentPage = Math.min(page, pageCount - 1);
  const pageList = list.slice(currentPage * pageSize, (currentPage + 1) * pageSize);


  // A kind filter whose last credential was removed would show an empty list with no active chip.
  const unused = all.filter((c) => c.usedBy.length === 0).length;

  return (
    <div
      className="flex h-full shrink-0 flex-col border-r border-neutral-800/60 bg-neutral-950"
      style={{ width: leftWidth }}
    >
      <div className="nx-panel-head flex h-[34px] shrink-0 items-center gap-1.5 px-2.5">
        <span className="text-xs font-semibold tracking-wide text-neutral-200">{t("Credentials")}</span>
        <span className="nx-count">{all.length}</span>
        <div className="nx-spacer" />
        {protectionOn && !locked && (
          <button
            className="nx-icon-btn nx-icon-btn-sm"
            title={t("Lock the credential vault now (the protection password is required afterward to use credentials)")}
            aria-label={t("Lock credential vault")}
            onClick={() =>
              void vaultApi
                .lock()
                .then(refresh)
                .catch(() => pushToast("error", t("Cannot lock the credential vault. Try again.")))
            }
          >
            <IconLock size={14} />
          </button>
        )}
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("New credential")}
          aria-label={t("New credential")}
          onClick={startCreate}
        >
          <IconPlus size={14} />
        </button>
      </div>

      {locked && (
        <div className="mx-2 mb-2 flex shrink-0 items-center gap-1.5 rounded-md border border-amber-500/25 bg-amber-500/10 px-2 py-1.5 text-[11.5px] text-amber-300">
          <IconLock size={12} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate">{t("The credential vault is locked; unlock it to view")}</span>
          <button className="nx-btn nx-btn-xs nx-btn-outline" onClick={() => void unlock()}>
            {t("Unlock")}
          </button>
        </div>
      )}

      <div className="px-2 pb-2">
        <div className="nx-field">
          <span className="nx-field-icon">
            <IconSearch size={13} />
          </span>
          <input
            className="nx-input nx-input-sm"
            placeholder={t("Search credentials")}
            aria-label={t("Search credentials")}
            value={search}
            onChange={(e) => {
              setSearch(e.target.value);
              setPage(0);
            }}
          />
        </div>
      </div>

      {all.length > 0 && (
        <div className="flex shrink-0 flex-wrap gap-1 px-2.5 pb-2">
          <FilterChip
            active={activeKind === null}
            label={t("All")}
            count={all.length}
            onClick={() => {
              setKindFilter(null);
              setPage(0);
            }}
          />
          {KIND_ORDER.filter((k) => counts[k]).map((k) => (
            <FilterChip
              key={k}
              active={activeKind === k}
              label={KIND_META[k].label}
              count={counts[k]}
              onClick={() => {
                setKindFilter((cur) => (cur === k ? null : k));
                setPage(0);
              }}
            />
          ))}
        </div>
      )}

      <div className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden px-1.5 pb-2">
        {credentials.isLoading ? (
          <div className="nx-hint px-2 py-6 text-center" role="status">
            {t("Loading…")}
          </div>
        ) : credentials.isError && !credentials.data ? (
          <LoadError title={t("Failed to load credential list")} error={credentials.error} onRetry={() => void credentials.refetch()} />
        ) : list.length === 0 ? (
          <div className="nx-hint px-2 py-8 text-center">
            {all.length === 0 ? (
              <>
                {t("No credentials yet")}
                <br />
                {t("Passwords entered when creating an asset are saved to the credential vault automatically. You can also create credentials here directly.")}
                <br />
                <button type="button" className="nx-btn nx-btn-outline nx-btn-sm mt-3" onClick={startCreate}>
                  <IconPlus size={12} />
                  {t("New credential")}
                </button>
              </>
            ) : (
              t("No matching credentials")
            )}
          </div>
        ) : (
          pageList.map((c) => {
            const meta = kindMeta(c.kind);
            const sel = c.id === selectedId;
            return (
              <button
                key={c.id}
                className={`nx-row w-full text-left ${sel ? "is-selected" : ""}`}
                title={`${c.name} · ${meta.label}`}
                onClick={() => {
                  openCredentialsTab(c.id);
                  closeOverlayDockAfterNav();
                }}
              >
                <span
                  className={`flex h-7 w-7 shrink-0 items-center justify-center rounded-md ${meta.bg} ${meta.tone}`}
                >
                  <meta.Icon size={14} />
                </span>
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-[12.5px] text-neutral-200">{c.name}</span>
                  <span className="block truncate text-[11px] text-neutral-500">
                    {meta.label}
                    {" · "}
                    {c.usedBy.length > 0 ? (
                      t("{length} assets in use", { length: c.usedBy.length })
                    ) : (
                      <span className="text-[var(--nx-fg-warning)]">{t("Unused")}</span>
                    )}
                  </span>
                </span>
              </button>
            );
          })
        )}
      </div>

      <div className="shrink-0 border-t border-neutral-800/60 px-2.5 py-2">
        {all.length > 0 && (
          <div className="mb-2 flex items-center gap-2 text-[11px] text-neutral-500">
            {unused > 0 && (
              <span className="whitespace-nowrap text-[var(--nx-fg-warning)]">{t("{unused} not used by any asset", { unused })}</span>
            )}
            <div className="nx-spacer" />
            <span className="truncate">
              {protectionOn
                ? locked
                  ? t("Locked")
                  : t("Unlocked")
                : st?.mode === "not_init"
                  ? t("The credential vault is not set up yet")
                  : st?.mode === "master"
                    ? t("Enabled, no protection password set")
                    : t("Password protection is not enabled")}
            </span>
          </div>
        )}
        {list.length > pageSize && (
          <div className="flex items-center gap-2 text-[11px] text-neutral-500">
            <span>
              {t("Page {value} / {pageCount}", { value: currentPage + 1, pageCount })}
            </span>
            <div className="nx-spacer" />
            <button
              className="nx-btn nx-btn-ghost nx-btn-xs"
              disabled={currentPage === 0}
              onClick={() => setPage((p) => Math.max(0, p - 1))}
            >
              {t("Previous page")}
            </button>
            <button
              className="nx-btn nx-btn-ghost nx-btn-xs"
              disabled={currentPage >= pageCount - 1}
              onClick={() => setPage((p) => Math.min(pageCount - 1, p + 1))}
            >
              {t("Next page")}
            </button>
          </div>
        )}
      </div>

      {creating && (
        <NewCredentialModal
          onClose={() => setCreating(false)}
          onSaved={(id) => {
            setCreating(false);
            refresh();
            openCredentialsTab(id);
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
          onClose={() => {
            setGenerating(null);
            // Open the new key only once the dialog showing its public key is dismissed.
            if (generatedId) openCredentialsTab(generatedId);
            setGeneratedId(null);
          }}
          onSaved={(id) => {
            refresh();
            setGeneratedId(id);
          }}
        />
      )}
      {vaultInitGate}
    </div>
  );
}

function FilterChip({
  active,
  label,
  count,
  onClick,
}: {
  active: boolean;
  label: string;
  count: number;
  onClick: () => void;
}) {
  return (
    <button
      aria-pressed={active}
      className={`flex shrink-0 items-center gap-1 rounded-full px-2 py-[3px] text-[11px] ${
        active
          ? "bg-[color-mix(in_srgb,var(--color-accent)_16%,transparent)] text-blue-300"
          : "text-neutral-500 hover:bg-neutral-800/70 hover:text-neutral-300"
      }`}
      onClick={onClick}
    >
      {label}
      <span className={active ? "text-blue-300" : "text-neutral-500"}>{count}</span>
    </button>
  );
}
