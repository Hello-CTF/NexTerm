// Terminal share card (SHARE158): the real share management UI in account mode.
// All data comes from real HTTP contracts (internal/fleet/server/sharing_http.go and http.go):
// - Host shares (POST/GET /share/host-shares + /share/host-shares/{id}/revoke):
//   a registered user shares an enrolled device (a host with the device agent) with another registered user, who opens
//   terminals via the device agent within the TTL, never touching the host password or private keys. The create body takes recipient_username,
//   resolved exactly by the server (case-insensitive); the frontend needs no user directory (/admin/users is superadmin-only),
//   and plain device owners share the same create path as superadmins; all TTL options fall within the server-side 1 minute-30 day
//   bounds.
// The server filters the list by owner/superadmin; the desktop proxies the same contracts (remote_share_*) through the
// "account sync" link server session; logged out, a "log in to a server account to use this" guide card
// points to the "account sync" section, and no request is issued.

import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { type FleetDevice } from "../../ipc/fleetApi";
import {
  type HostShareView,
  type SharePermission,
} from "../../ipc/sharingApi";
import { useAuth } from "../auth/store";
import { useUi } from "../../app/store";
import { WEB } from "../../ipc/env";
import { remoteHostShareApi } from "../../ipc/remoteApi";
import {
  browserHostShareIdentityScope,
  hostShareIdentityScope,
} from "../../ipc/hostShareApi";
import { fleetClient, sharingClient } from "../fleet/clients";
import { useFleetAccount } from "../fleet/useFleetAccount";
import { HostShareTerminalApp } from "../sharing/HostShareTerminalApp";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { formatTime } from "../../ui/format";
import {
  IconGlobe,
  IconInfo,
  IconPlus,
  IconRefresh,
  IconXCircle,
} from "../../ui/icons";
import { showSettingsSection } from "./settingsNavigation";
import { ListPager, usePagedList } from "./ListPager";
import { t } from "../../i18n";

// All TTL options fall within the server-side minShareTTL(1 minute)-maxShareTTL(30 days) bounds;
// the 24h default aligns with the server defaultHostShareTTL, and ttl_ms is always sent explicitly on submit.
const SHARE_TTL_OPTIONS = [
  { label: t("1 hour"), ms: 60 * 60_000 },
  { label: t("6 hours"), ms: 6 * 60 * 60_000 },
  { label: t("24 hours"), ms: 24 * 60 * 60_000 },
  { label: t("7 days"), ms: 7 * 24 * 60 * 60_000 },
  { label: t("30 days"), ms: 30 * 24 * 60 * 60_000 },
];

function shortId(id: string): string {
  return id.length > 10 ? `${id.slice(0, 8)}…` : id;
}

// permissionBadge displays anything outside the contract as read-only (consistent with publicShareApi's parsing).
function permissionBadge(permission: SharePermission): { text: string; tone: string } {
  return permission === "read_write" ? { text: t("Read-write"), tone: "nx-badge-amber" } : { text: t("Read-only"), tone: "" };
}

function shareState(expiresAt: number, revokedAt: number | undefined, now: number): { text: string; tone: string } {
  if (revokedAt) return { text: t("Revoked"), tone: "nx-badge-red" };
  if (now >= expiresAt) return { text: t("Expired"), tone: "nx-badge-amber" };
  return { text: t("Valid"), tone: "nx-badge-green" };
}

function ShareUnsupported() {
  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconGlobe size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Share")}</span>
        <span className="nx-badge nx-badge-amber">{t("Available after signing in to a server account")}</span>
      </div>
      <p className="nx-hint">
        {t("Host sharing needs a server account. Sign in under \"Settings > Account and sync\" to share enrolled managed devices with other registered users.")}
      </p>
      <div className="mt-3">
        <button
          type="button"
          className="nx-btn nx-btn-outline nx-btn-sm"
          onClick={() => showSettingsSection("settings-account")}
        >
          {t("Go to \"Account and sync\" to sign in")}
        </button>
      </div>
    </section>
  );
}

function ShareLoginHint() {
  // Logged out, no second login button here (the only login entry is the "account" card); this section only states what it needs.
  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconGlobe size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Share")}</span>
      </div>
      <p className="nx-hint">{t("After signing in, you can share enrolled managed devices with other registered users.")}</p>
    </section>
  );
}

function ShareAuthOff() {
  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconGlobe size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Share")}</span>
        <span className="nx-badge nx-badge-amber">{t("Accounts are turned off")}</span>
      </div>
      <p className="nx-hint">
        {t("Accounts are off on this server (--auth=off), so terminal sharing is unavailable; host sharing needs an account.")}
      </p>
    </section>
  );
}

export function ShareCard() {
  const authStatus = useAuth((s) => s.status);
  const account = useFleetAccount();
  const identityLink = useQuery({
    queryKey: ["sync-link", "host-share-identity"],
    queryFn: remoteHostShareApi.identity,
    enabled: !WEB && Boolean(account.userId),
    staleTime: 30_000,
    retry: false,
  });
  const needsDesktopIdentity = !WEB && Boolean(account.userId);
  // auth=off is only detectable on WEB (desktop login itself relies on the account system; logging in implies auth=on).
  if (WEB && authStatus?.auth === "off") return <ShareAuthOff />;
  const identityMismatch = needsDesktopIdentity && identityLink.isSuccess && identityLink.data.userId !== account.userId;
  const initialIdentityFailure = needsDesktopIdentity && identityLink.isError && identityLink.data === undefined;
  if (needsDesktopIdentity && (initialIdentityFailure || identityMismatch)) {
    return (
      <section className="nx-card">
        <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <IconGlobe size={15} className="text-neutral-400" />
          <span className="nx-card-title">{t("Share")}</span>
          <span className="nx-hint">{t("Account identity information is unavailable. Please sign in again.")}</span>
        </div>
      </section>
    );
  }
  if (account.loading || (needsDesktopIdentity && identityLink.isPending)) {
    return (
      <section className="nx-card">
        <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <IconGlobe size={15} className="text-neutral-400" />
          <span className="nx-card-title">{t("Share")}</span>
          <span className="nx-hint">{t("Reading account status…")}</span>
        </div>
      </section>
    );
  }
  if (!account.userId) return WEB ? <ShareLoginHint /> : <ShareUnsupported />;
  const scopeKey = WEB
    ? browserHostShareIdentityScope(account.userId)
    : hostShareIdentityScope(identityLink.data!.serverUrl, identityLink.data!.userId, identityLink.data!.generation);
  return <ShareManagement userId={account.userId} scopeKey={scopeKey} isAdmin={account.isAdmin} />;
}

function ShareManagement({ userId, scopeKey, isAdmin }: { userId: string; scopeKey: string; isAdmin: boolean }) {
  const pushToast = useUi((s) => s.pushToast);

  const [devices, setDevices] = useState<FleetDevice[] | null>(null);
  const [shares, setShares] = useState<HostShareView[] | null>(null);
  const sharePager = usePagedList(shares ?? []);
  const [listError, setListError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [now, setNow] = useState(() => Date.now());

  const [createOpen, setCreateOpen] = useState(false);
  const [deviceId, setDeviceId] = useState("");
  const [recipientUsername, setRecipientUsername] = useState("");
  const [ttlMs, setTtlMs] = useState(SHARE_TTL_OPTIONS[2].ms);
  const [write, setWrite] = useState(false);
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);
  const [activeShare, setActiveShare] = useState<{ deviceId: string; deviceName: string; ownerUsername: string } | null>(null);

  const loadSeq = useRef(0);
  // accountEpoch bumps only on account switch (manual refresh leaves it alone), isolating in-flight create/revoke
  // then/catch/finally: late completions from an old account never write into the new account's view.
  const accountEpoch = useRef(0);

  // Account-scope isolation covers normalized server URL, user and login generation. Any scope change resets the
  // list/viewer and invalidates late responses, including a same-user switch to another server.
  const [scopedScopeKey, setScopedScopeKey] = useState(scopeKey);
  if (scopedScopeKey !== scopeKey) {
    setScopedScopeKey(scopeKey);
    loadSeq.current += 1;
    accountEpoch.current += 1;
    setDevices(null);
    setShares(null);
    setListError(null);
    setCreateOpen(false);
    setDeviceId("");
    setRecipientUsername("");
    setTtlMs(SHARE_TTL_OPTIONS[2].ms);
    setWrite(false);
    setCreateError(null);
    setCreating(false);
    setLoading(false);
    setActiveShare(null);
  }

  const load = useCallback(() => {
    const seq = ++loadSeq.current;
    setLoading(true);
    setListError(null);
    const fleet = fleetClient();
    const sharing = sharingClient();
    const tasks = [
      fleet.devices().then(
        (r) => {
          if (seq === loadSeq.current) setDevices(r.devices);
        },
        (e: unknown) => {
          if (seq === loadSeq.current) setListError(describeError(e));
        },
      ),
      sharing.hostShares().then(
        (r) => {
          if (seq === loadSeq.current) setShares(r.shares);
        },
        (e: unknown) => {
          if (seq === loadSeq.current) setListError(describeError(e));
        },
      ),
    ];
    void Promise.all(tasks).finally(() => {
      if (seq === loadSeq.current) setLoading(false);
    });
  }, []);

  useEffect(() => {
    load();
  }, [scopeKey, load]);

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(timer);
  }, []);

  const deviceName = (id: string) => devices?.find((d) => d.id === id)?.name ?? shortId(id);
  // The server requires share targets to be enrolled devices (device_agent row + terminal enabled); revoked devices cannot be shared.
  const shareableDevices = (devices ?? []).filter((d) => d.revoked_at === 0 && d.agent && d.agent.terminal_enabled);

  const submitCreate = async () => {
    const recipient = recipientUsername.trim();
    if (!deviceId || !recipient) return;
    const epoch = accountEpoch.current;
    setCreating(true);
    setCreateError(null);
    try {
      await sharingClient().createHostShare({ deviceId, recipientUsername: recipient, write, ttlMs });
      if (epoch !== accountEpoch.current) return;
      pushToast("success", t("Shared host \"{value}\" with {recipient}", { value: deviceName(deviceId), recipient }));
      setCreateOpen(false);
      setDeviceId("");
      setRecipientUsername("");
      setWrite(false);
      load();
    } catch (e) {
      if (epoch !== accountEpoch.current) return;
      setCreateError(describeError(e));
    } finally {
      if (epoch === accountEpoch.current) setCreating(false);
    }
  };

  const revokeHostShare = async (share: HostShareView) => {
    // The epoch must be captured before the confirmation opens: if the account switches while the dialog is open, the old account's row must not be revoked in the new session.
    const epoch = accountEpoch.current;
    const ok = await ask(
      t("Revoke this host share?\n\n\"{recipient_username}\" can no longer open new terminals on \"{value}\", and existing connections are cut as soon as possible.", { recipient_username: share.recipient_username, value: deviceName(share.device_id) }),
      { title: t("Revoke host share"), kind: "warning" },
    );
    if (!ok) return;
    if (epoch !== accountEpoch.current) return;
    try {
      await sharingClient().revokeHostShare(share.id);
      if (epoch !== accountEpoch.current) return;
      pushToast("success", t("Revoked host share with \"{recipient_username}\"", { recipient_username: share.recipient_username }));
      load();
    } catch (e) {
      if (epoch !== accountEpoch.current) return;
      pushToast("error", describeError(e));
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconGlobe size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Share")}</span>
        {shares !== null && <span className="nx-badge">{t("{length} host shares", { length: shares.length })}</span>}
        <div className="nx-spacer" />
        <button
          className="nx-btn nx-btn-outline nx-btn-sm"
          onClick={() => setCreateOpen((v) => !v)}
          aria-expanded={createOpen}
        >
          <IconPlus size={12} />
          {t("New host share")}
        </button>
        <button className="nx-btn nx-btn-ghost nx-btn-sm" disabled={loading} onClick={() => void load()}>
          <IconRefresh size={12} className={loading ? "animate-spin" : ""} />
          {t("Refresh")}
        </button>
      </div>

      <p className="nx-hint mb-3">
        {t("Other registered users can open new terminals on enrolled managed devices through the device agent while the share is valid. For public access, use \"Preview link\" in a terminal.")}
      </p>

      {createOpen && (
        <div className="mb-3 flex flex-col gap-2 border-b border-neutral-800/60 pb-3">
          <div className="flex flex-wrap items-center gap-2">
            <Select
              className="min-w-0 flex-1 basis-40"
              ariaLabel={t("Share host")}
              value={deviceId}
              onChange={setDeviceId}
              options={[{ value: "", label: t("Choose hosts") }, ...shareableDevices.map((d) => ({ value: d.id, label: d.name }))]}
            />
            <input
              className="nx-input min-w-0 flex-1 basis-40"
              placeholder={t("Recipient's username")}
              value={recipientUsername}
              autoComplete="off"
              onChange={(e) => setRecipientUsername(e.target.value)}
            />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Select
              className="w-[120px] shrink-0"
              ariaLabel={t("Share validity")}
              value={String(ttlMs)}
              onChange={(value) => setTtlMs(Number(value))}
              options={SHARE_TTL_OPTIONS.map((o) => ({ value: String(o.ms), label: o.label }))}
            />
            <label className="flex items-center gap-1.5 text-[12px] text-neutral-300">
              <input type="checkbox" className="h-4 w-4" checked={write} onChange={(e) => setWrite(e.target.checked)} />
              {t("Allow read and write")}
            </label>
            <span className="nx-hint text-[11px]">{t("Read-only by default. When checked, the other person can type in the terminal.")}</span>
            <div className="nx-spacer" />
            <button
              className="nx-btn nx-btn-primary"
              disabled={creating || !deviceId || !recipientUsername.trim()}
              onClick={() => void submitCreate()}
            >
              {creating ? t("Creating…") : t("Create share")}
            </button>
          </div>
          {devices !== null && shareableDevices.length === 0 && (
            <p className="nx-hint text-[11px]">{t("No managed devices available to share. Enroll a device in \"Devices\" and enable the remote terminal first.")}</p>
          )}
          {createError && (
            <div className="nx-alert nx-alert-danger flex items-start gap-2">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span className="min-w-0 flex-1 break-words">{createError}</span>
            </div>
          )}
        </div>
      )}

      {listError && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{t("Could not load share data: {listError}. Please try again.", { listError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void load()} disabled={loading}>
            <IconRefresh size={12} />
            {t("Retry")}
          </button>
        </div>
      )}

      <div className="mb-1 text-[12.5px] text-neutral-200">{t("Host sharing")}</div>
      {shares !== null && shares.length > 0 && (
        <div className="max-h-[240px] overflow-y-auto rounded border border-neutral-800/60">
          {sharePager.pageItems.map((s) => {
            const state = shareState(s.expires_at, s.revoked_at, now);
            const perm = permissionBadge(s.permission);
            const direction =
              s.owner_id === userId
                ? t("Share with {recipient_username}", { recipient_username: s.recipient_username })
                : s.recipient_id === userId
                  ? t("From {owner_username}", { owner_username: s.owner_username })
                  : t("{owner_username} shared with {recipient_username}", { owner_username: s.owner_username, recipient_username: s.recipient_username });
            const canRevoke = isAdmin || s.owner_id === userId || (devices?.some((d) => d.id === s.device_id) ?? false);
            const canOpen = s.recipient_id === userId && !s.revoked_at && now < s.expires_at;
            return (
              <div
                key={s.id}
                className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800/40 px-2.5 py-1.5 last:border-b-0"
              >
                <span className="min-w-0 flex-1 truncate text-[12.5px] text-neutral-200" title={deviceName(s.device_id)}>
                  {deviceName(s.device_id)}
                </span>
                <span className="nx-hint min-w-0 break-words text-[11px]">{direction}</span>
                <span className={`nx-badge shrink-0 ${perm.tone}`}>{perm.text}</span>
                <span className={`nx-badge shrink-0 ${state.tone}`}>{state.text}</span>
                <span className="nx-hint min-w-0 text-[11px]">{t("Valid until {value}", { value: formatTime(s.expires_at) })}</span>
                {canOpen && (
                  <button
                    className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
                    onClick={() => setActiveShare({
                      deviceId: s.device_id,
                      deviceName: deviceName(s.device_id),
                      ownerUsername: s.owner_username,
                    })}
                  >
                    {t("Open terminal")}
                  </button>
                )}
                {canRevoke && !s.revoked_at && (
                  <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void revokeHostShare(s)}>
                    {t("Revoke")}
                  </button>
                )}
              </div>
            );
          })}
          {sharePager.paged && <ListPager currentPage={sharePager.currentPage} pageCount={sharePager.pageCount} setPage={sharePager.setPage} />}
        </div>
      )}
      {shares === null && !listError && <div className="nx-hint py-1.5 text-[11.5px]">{t("Loading share data…")}</div>}
      {shares !== null && shares.length === 0 && !listError && (
        <div className="nx-hint py-1.5 text-[11.5px]">{t("No host shares yet.")}</div>
      )}

      <div className="nx-alert nx-alert-info mt-3 flex items-start gap-2">
        <IconInfo size={14} className="mt-0.5 shrink-0" />
        <div>
          {t("The list is filtered by account: regular users see only shares they granted or received; the super administrator sees all. Revocation takes effect immediately, and visitors never see host passwords or private keys.")}
        </div>
      </div>
      {activeShare && (
        <HostShareTerminalApp
          deviceId={activeShare.deviceId}
          deviceName={activeShare.deviceName}
          ownerUsername={activeShare.ownerUsername}
          onClose={() => setActiveShare(null)}
        />
      )}
    </section>
  );
}
