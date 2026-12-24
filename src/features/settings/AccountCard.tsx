// Superadmin card: user management (create / disable / reset / delete) and the open-registration switch. Visible to superadmins only.
// The desktop identity comes from the "account sync" link session (../auth/desktopAccount.ts); user management goes through the
// remoteAccountApi proxy; the registration switch and MFA policy are not covered by the proxy, so they are honestly hidden with a browser-management note.

import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { adminApi, authApi, type AccountUser, type AdminSettings } from "../../ipc/authApi";
import { remoteAccountApi } from "../../ipc/remoteApi";
import { DESKTOP } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { useDesktopAccount, useDesktopAccountScope } from "../auth/desktopAccount";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import { describeError } from "../../ui/errorText";
import { formatTime } from "../../ui/format";
import {
  IconMore,
  IconPlus,
  IconRefresh,
  IconShield,
  IconTrash,
  IconXCircle,
} from "../../ui/icons";
import { t, translateMessage } from "../../i18n";
import { joinClauses } from "../../ui/listText";
import { SecretInput } from "../../ui/SecretInput";
import { reportAccountChanged } from "./accountChanged";

function stateBadge(user: AccountUser, deleting: boolean): { text: string; tone: string } {
  // A deletion in flight, or one the server has not finished, is not an ordinary disabled account.
  if (deleting || user.deleting) return { text: t("Deleting…"), tone: "nx-badge-amber" };
  if (user.state === "disabled") return { text: t("Disabled"), tone: "nx-badge-red" };
  if (user.state === "reset_required") return { text: t("Password reset pending"), tone: "nx-badge-amber" };
  return { text: t("Normal"), tone: "nx-badge-green" };
}

// The refused addresses are edited as one entry per line; the server validates and normalizes them.
function deniedEntries(text: string): string[] {
  return text.split(/[\s,;]+/).map((entry) => entry.trim()).filter(Boolean);
}

function deniedText(settings: AdminSettings): string {
  return (settings.forward_denied_targets ?? []).join("\n");
}

// Private networks are reachable unless the administrator turned them off, so an absent switch reads as on.
function egressPrivate(settings: AdminSettings): boolean {
  return settings.egress_private_targets !== false;
}

/** As the server decides it: an account that is still being switched on is an ordinary one, and an unknown mode is not. */
const isEncrypted = (user: AccountUser) => !!user.e2ee_mode && user.e2ee_mode !== "ordinary" && user.e2ee_mode !== "enabling";

export function AccountCard() {
  const pushToast = useUi((s) => s.pushToast);
  const sessionUser = useAuth((s) => s.user);
  // The desktop identity comes from the "account sync" link server session (useAuth holds no user on desktop).
  const desktopAccount = useDesktopAccount();
  const user = DESKTOP ? desktopAccount : sessionUser;
  const desktopScope = useDesktopAccountScope(desktopAccount);
  const identity = user?.role === "superadmin" && (!DESKTOP || desktopScope)
    ? (DESKTOP ? desktopScope : JSON.stringify(["web", user.id, user.username]))
    : null;
  const currentIdentity = useRef(identity);
  currentIdentity.current = identity;
  const identityEpoch = useRef(0);
  const loadGeneration = useRef(0);
  const [contentIdentity, setContentIdentity] = useState<string | null>(null);

  const [users, setUsers] = useState<AccountUser[] | null>(null);
  const [deletingIds, setDeletingIds] = useState<ReadonlySet<string>>(() => new Set());
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [listError, setListError] = useState<string | null>(null);
  const [settings, setSettings] = useState<AdminSettings | null>(null);
  const [registrationDraft, setRegistrationDraft] = useState(false);
  const [mfaDraft, setMfaDraft] = useState(false);
  const [e2eeDraft, setE2eeDraft] = useState(true);
  const [forwardPrivateDraft, setForwardPrivateDraft] = useState(false);
  const [forwardDeniedDraft, setForwardDeniedDraft] = useState("");
  const [serverHostDraft, setServerHostDraft] = useState(false);
  const [privateDraft, setPrivateDraft] = useState(true);
  const [unresolvedDraft, setUnresolvedDraft] = useState(false);
  const [pinDraft, setPinDraft] = useState(false);
  const [settingsBusy, setSettingsBusy] = useState(false);

  const [createOpen, setCreateOpen] = useState(false);
  const [username, setUsername] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [createBusy, setCreateBusy] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  const load = useCallback(() => {
    if (!identity || currentIdentity.current !== identity) return Promise.resolve();
    const generation = ++loadGeneration.current;
    const stillCurrent = () => currentIdentity.current === identity && loadGeneration.current === generation;
    setListError(null);
    // Desktop: the registration switch and MFA policy have no proxy channel; only the user list is fetched.
    if (DESKTOP) {
      return remoteAccountApi
        .adminUsers()
        .then((r) => { if (stillCurrent()) setUsers(r.users); })
        .catch((e: unknown) => { if (stillCurrent()) setListError(describeError(e)); });
    }
    return Promise.all([
      adminApi.users(),
      adminApi.settingsGet(),
    ]).then(([r, s]) => {
      if (stillCurrent()) {
        setUsers(r.users);
        setSettings(s);
        setRegistrationDraft(s.registration_open);
        setMfaDraft(s.mfa_required);
        setE2eeDraft(s.e2ee_allowed !== false);
        setForwardPrivateDraft(!!s.forward_private_targets);
        setForwardDeniedDraft(deniedText(s));
        setServerHostDraft(!!s.egress_server_host);
        setPrivateDraft(egressPrivate(s));
        setUnresolvedDraft(!!s.egress_unresolved_via_proxy);
        setPinDraft(!!s.egress_pin_proxy_targets);
      }
    }).catch((e: unknown) => { if (stillCurrent()) setListError(describeError(e)); });
  }, [identity]);

  useEffect(() => {
    identityEpoch.current++;
    loadGeneration.current++;
    setUsers(null);
    setDeletingIds(new Set());
    setMenu(null);
    setListError(null);
    setSettings(null);
    setRegistrationDraft(false);
    setMfaDraft(false);
    setE2eeDraft(true);
    setForwardPrivateDraft(false);
    setForwardDeniedDraft("");
    setServerHostDraft(false);
    setPrivateDraft(true);
    setSettingsBusy(false);
    setCreateOpen(false);
    setUsername("");
    setDisplayName("");
    setPassword("");
    setCreateBusy(false);
    setCreateError(null);
    setContentIdentity(identity);
    if (identity) void load();
  }, [identity, load]);

  if (!user || user.role !== "superadmin" || !identity || contentIdentity !== identity) return null;

  const submitCreate = async (e: FormEvent) => {
    e.preventDefault();
    const actionIdentity = identity;
    const actionEpoch = identityEpoch.current;
    const stillCurrent = () => currentIdentity.current === actionIdentity && identityEpoch.current === actionEpoch;
    setCreateError(null);
    if (password.length < 8) {
      setCreateError(t("Password must be at least 8 characters"));
      return;
    }
    setCreateBusy(true);
    try {
      if (DESKTOP) {
        await remoteAccountApi.adminCreateUser(username.trim(), password, displayName.trim());
      } else {
        await adminApi.createUser(username.trim(), password, displayName.trim());
      }
      if (!stillCurrent()) return;
      pushToast("success", t("Created user \"{trim}\". Tell them the initial password.", { trim: username.trim() }));
      setUsername("");
      setDisplayName("");
      setPassword("");
      setCreateOpen(false);
      await load();
    } catch (err) {
      if (stillCurrent()) setCreateError(describeError(err));
    } finally {
      if (stillCurrent()) setCreateBusy(false);
    }
  };

  const disableUser = async (target: AccountUser) => {
    const actionIdentity = identity;
    const actionEpoch = identityEpoch.current;
    const stillCurrent = () => currentIdentity.current === actionIdentity && identityEpoch.current === actionEpoch;
    const ok = await ask(
      t("Disable the user \"{username}\"?\n\nAll their sessions end immediately and they cannot sign in (you can reset them later).", { username: target.username }),
      { title: t("Disable user"), kind: "warning" },
    );
    if (!ok) return;
    if (!stillCurrent()) return reportAccountChanged();
    try {
      if (DESKTOP) {
        await remoteAccountApi.adminSetUserState(target.id, "disabled");
      } else {
        await adminApi.disableUser(target.id);
      }
      if (!stillCurrent()) return;
      pushToast("success", t("Disabled \"{username}\"", { username: target.username }));
      await load();
    } catch (e) {
      if (stillCurrent()) pushToast("error", describeError(e));
    }
  };

  const resetUser = async (target: AccountUser) => {
    const actionIdentity = identity;
    const actionEpoch = identityEpoch.current;
    const stillCurrent = () => currentIdentity.current === actionIdentity && identityEpoch.current === actionEpoch;
    const ok = await ask(
      isEncrypted(target) ? t("Reset the user \"{username}\"?\n\nAll their sessions and two-factor binding are cleared, and they must set a new password at next sign-in.\nThe account is end-to-end encrypted. Its encrypted data and approved devices are kept, and you still cannot read the data.", { username: target.username })
        : t("Reset the user \"{username}\"?\n\nTheir data key, all sessions and two-factor binding are cleared.\nThey must set a new password at next sign-in, and server ciphertext must be re-synced from a device that still holds the data.", { username: target.username }),
      { title: t("Reset user"), kind: "warning" },
    );
    if (!ok) return;
    if (!stillCurrent()) return reportAccountChanged();
    try {
      let kept = false;
      if (DESKTOP) {
        await remoteAccountApi.adminSetUserState(target.id, "reset_required");
      } else {
        kept = (await adminApi.resetUser(target.id)).encrypted_data_kept === true;
      }
      if (!stillCurrent()) return;
      pushToast("success", kept ? t("Reset \"{username}\". The encrypted data was kept.", { username: target.username }) : t("Reset \"{username}\"", { username: target.username }));
      await load();
    } catch (e) {
      if (stillCurrent()) pushToast("error", describeError(e));
    }
  };

  const deleteUser = async (target: AccountUser) => {
    const actionIdentity = identity;
    const actionEpoch = identityEpoch.current;
    const stillCurrent = () => currentIdentity.current === actionIdentity && identityEpoch.current === actionEpoch;
    const ok = await ask(
      t("Permanently delete the user \"{username}\"?\n\nThe account and all its server data (assets, credentials, sync ciphertext, terminal records, AI sessions and scheduled tasks, registered devices and shares) are deleted immediately and cannot be recovered.\nAll their sessions and device connections are dropped at once.", { username: target.username }),
      { title: t("Delete user"), kind: "warning", confirmLabel: t("Delete permanently") },
    );
    if (!ok) return;
    if (!stillCurrent()) return reportAccountChanged();
    const settle = () => setDeletingIds((ids) => {
      const next = new Set(ids);
      next.delete(target.id);
      return next;
    });
    setDeletingIds((ids) => new Set(ids).add(target.id));
    try {
      const result = DESKTOP ? await remoteAccountApi.adminDeleteUser(target.id) : await adminApi.deleteUser(target.id);
      if (!stillCurrent()) return;
      // The account is gone; drop its row now instead of waiting for the refresh.
      setUsers((list) => list?.filter((u) => u.id !== target.id) ?? list);
      settle();
      const warnings = (result.warnings ?? []).map(translateMessage);
      if (warnings.length > 0) {
        pushToast("error", t("Deleted \"{username}\", but some cleanup did not finish: {warnings}", { username: target.username, warnings: joinClauses(warnings) }));
      } else {
        pushToast("success", t("Deleted \"{username}\"", { username: target.username }));
      }
      await load();
    } catch (e) {
      if (!stillCurrent()) return;
      settle();
      pushToast("error", describeError(e));
      // A delete that failed after its first step leaves the account pending deletion; show that state.
      await load();
    }
  };

  const userActions = (target: AccountUser): MenuItem[] => {
    // A pending deletion can only be deleted again; disabling or resetting it would be refused.
    if (target.deleting) {
      return [{ kind: "item", label: t("Delete"), icon: <IconTrash size={13} />, danger: true, onSelect: () => void deleteUser(target) }];
    }
    const items: MenuItem[] = [];
    if (target.state === "active") items.push({ kind: "item", label: t("Disable"), onSelect: () => void disableUser(target) });
    items.push(
      { kind: "item", label: t("Reset"), hint: isEncrypted(target) ? t("Clears all sessions and the two-factor authentication binding. The user must set a new password at the next sign-in. The encrypted data is kept.") : t("Clears the data key, all sessions and the two-factor authentication binding. The user must set a new password at the next sign-in."), onSelect: () => void resetUser(target) },
      { kind: "separator" },
      { kind: "item", label: t("Delete"), hint: t("Permanently delete this user and all of their data on the server"), icon: <IconTrash size={13} />, danger: true, onSelect: () => void deleteUser(target) },
    );
    return items;
  };

  const saveSettings = async () => {
    if (!settings) return;
    const actionIdentity = identity;
    const actionEpoch = identityEpoch.current;
    const stillCurrent = () => currentIdentity.current === actionIdentity && identityEpoch.current === actionEpoch;
    setSettingsBusy(true);
    try {
      const next = await adminApi.settingsPut({
        registrationOpen: registrationDraft,
        mfaRequired: mfaDraft,
        ...(settings.e2ee_allowed === undefined ? {} : { e2eeAllowed: e2eeDraft }),
        forwardPrivateTargets: forwardPrivateDraft,
        forwardDeniedTargets: deniedEntries(forwardDeniedDraft),
        egressServerHost: serverHostDraft,
        egressPrivateTargets: privateDraft,
        egressUnresolvedViaProxy: unresolvedDraft,
        egressPinProxyTargets: pinDraft,
      });
      if (!stillCurrent()) return;
      setSettings(next);
      setRegistrationDraft(next.registration_open);
      setMfaDraft(next.mfa_required);
      setE2eeDraft(next.e2ee_allowed !== false);
      setForwardPrivateDraft(!!next.forward_private_targets);
      setForwardDeniedDraft(deniedText(next));
      setServerHostDraft(!!next.egress_server_host);
      setPrivateDraft(egressPrivate(next));
      setUnresolvedDraft(!!next.egress_unresolved_via_proxy);
      setPinDraft(!!next.egress_pin_proxy_targets);
      pushToast("success", t("Settings saved"));
      // The registration switch in /auth/status changed; refresh the gate status cache
      void authApi.status().then((s) => {
        if (stillCurrent()) useAuth.setState({ status: s });
      }).catch(() => undefined);
    } catch (e) {
      if (stillCurrent()) {
        pushToast("error", describeError(e));
        setRegistrationDraft(settings.registration_open);
        setMfaDraft(settings.mfa_required);
        setForwardPrivateDraft(!!settings.forward_private_targets);
        setForwardDeniedDraft(deniedText(settings));
        setServerHostDraft(!!settings.egress_server_host);
        setPrivateDraft(egressPrivate(settings));
        setUnresolvedDraft(!!settings.egress_unresolved_via_proxy);
        setPinDraft(!!settings.egress_pin_proxy_targets);
      }
    } finally {
      if (stillCurrent()) setSettingsBusy(false);
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("User management")}</span>
        <span className="nx-badge nx-badge-blue">{t("Super administrator")}</span>
        <div className="nx-spacer" />
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void load()}>
          <IconRefresh size={12} />
          {t("Refresh")}
        </button>
        <button className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => setCreateOpen((v) => !v)}>
          <IconPlus size={12} />
          {t("Add user")}
        </button>
      </div>

      <p className="nx-hint mb-3">
        {t("Users sign in with the initial password. Disabling ends all their sessions at once. Resetting clears the data key, all sessions and two-factor binding; the user must set a new password at next sign-in and re-sync server ciphertext. Deleting permanently removes the user and all their server data and cannot be undone. The super administrator cannot obtain or decrypt user data.")}
      </p>

      {createOpen && (
        <form onSubmit={(e) => void submitCreate(e)} className="mb-3 flex flex-col gap-2 border-b border-neutral-800/60 pb-3">
          <div className="flex flex-wrap items-center gap-2">
            <input
              className="nx-input min-w-0 flex-1 basis-40"
              placeholder={t("Username")}
              value={username}
              autoComplete="off"
              onChange={(e) => setUsername(e.target.value)}
            />
            <input
              className="nx-input min-w-0 flex-1 basis-40"
              placeholder={t("Display name (optional)")}
              value={displayName}
              autoComplete="off"
              onChange={(e) => setDisplayName(e.target.value)}
            />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <div className="min-w-0 flex-1 basis-40">
              <SecretInput
                kind="password"
                placeholder={t("Initial password (at least 8 characters)")}
                value={password}
                autoComplete="new-password"
                onChange={setPassword}
              />
            </div>
            <button className="nx-btn nx-btn-primary" disabled={createBusy || !username.trim() || !password}>
              {createBusy ? t("Creating…") : t("Create")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost" onClick={() => setCreateOpen(false)}>
              {t("Cancel")}
            </button>
          </div>
          {createError && (
            <div className="nx-alert nx-alert-danger flex items-start gap-2">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span>{createError}</span>
            </div>
          )}
        </form>
      )}

      {listError && (
        <div className="nx-alert nx-alert-danger flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{t("Could not read the user list: {listError}", { listError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void load()}>
            <IconRefresh size={12} />
            {t("Retry")}
          </button>
        </div>
      )}

      {users && users.length > 0 && (
        <div className="max-h-[280px] overflow-y-auto rounded border border-neutral-800/60">
          {users.map((u) => {
            const deleting = deletingIds.has(u.id);
            const st = stateBadge(u, deleting);
            const isSelf = u.id === user.id;
            return (
              <div
                key={u.id}
                className="flex items-center gap-2 border-b border-neutral-800/40 px-2.5 py-1.5 last:border-b-0"
              >
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-1">
                  <span className="min-w-0 max-w-full flex-1 basis-24 truncate text-[12.5px] text-neutral-200" title={u.username}>
                    {u.username}
                    {isSelf && <span className="nx-hint ml-1.5">{t("(you)")}</span>}
                  </span>
                  {u.role === "superadmin" && <span className="nx-badge shrink-0 nx-badge-blue">{t("Super administrator")}</span>}
                  <span className={`nx-badge shrink-0 ${st.tone}`}>{st.text}</span>
                  {isEncrypted(u) && <span className="nx-badge shrink-0 nx-badge-green">{t("End-to-end encrypted")}</span>}
                  {u.mfa_enabled ? (
                    <span className="nx-badge shrink-0 nx-badge-green">{t("Two-factor authentication is on")}</span>
                  ) : settings?.mfa_required ? (
                    // Only a missing binding the policy demands needs attention.
                    <span className="nx-badge shrink-0 nx-badge-amber">{t("Two-factor authentication is not set up")}</span>
                  ) : null}
                  <span className="nx-hint shrink-0 text-[11px]">{t("Last sign-in {value}", { value: formatTime(u.last_login_at) })}</span>
                </div>
                {!isSelf && (
                  <button
                    type="button"
                    className="nx-btn nx-btn-ghost nx-btn-sm shrink-0 pointer-coarse:h-8"
                    aria-label={t("More actions")}
                    aria-haspopup="menu"
                    title={t("More actions")}
                    disabled={deleting}
                    onClick={(e) => {
                      const rect = e.currentTarget.getBoundingClientRect();
                      setMenu({ x: rect.right, y: rect.bottom, title: u.username, items: userActions(u) });
                    }}
                  >
                    <IconMore size={13} />
                  </button>
                )}
              </div>
            );
          })}
        </div>
      )}
      <ContextMenu state={menu} onClose={() => setMenu(null)} />

      {!DESKTOP && (
      <div className="mt-3 flex flex-col gap-2.5 border-t border-neutral-800/60 pt-3">
        <label className="flex items-start gap-2">
          <input
            type="checkbox"
            className="mt-0.5 h-4 w-4 shrink-0"
            checked={registrationDraft}
            onChange={(e) => setRegistrationDraft(e.target.checked)}
          />
          <span className="text-[12.5px] text-neutral-200">
            {t("Open registration")}
            <span className="nx-hint block">
              {registrationDraft
                ? t("Anyone who knows the server address can register a regular account. Open it only temporarily, on a trusted network.")
                : t("Off by default. New users can only be added by a super administrator.")}
            </span>
          </span>
        </label>
        <label className="flex items-start gap-2">
          <input
            type="checkbox"
            className="mt-0.5 h-4 w-4 shrink-0"
            checked={mfaDraft}
            onChange={(e) => setMfaDraft(e.target.checked)}
          />
          <span className="text-[12.5px] text-neutral-200">
            {t("Require two-factor authentication")}
            <span className="nx-hint block">
              {mfaDraft
                ? t("Accounts without TOTP can only reach the setup page after sign-in and cannot use anything else, including administration, until done. Accounts with TOTP must enter the code. Make sure every user can finish setup before turning this on.")
                : t("Not enforced by default. Users can turn on TOTP two-factor authentication in account settings.")}
            </span>
          </span>
        </label>
        {settings?.e2ee_allowed !== undefined && (
          <label className="flex items-start gap-2" data-setting="e2ee-allowed">
            <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={e2eeDraft} onChange={(e) => setE2eeDraft(e.target.checked)} />
            <span className="text-[12.5px] text-neutral-200">
              {t("Allow end-to-end encryption (Preview)")}
              <span className="nx-hint block">
                {e2eeDraft
                  ? t("On by default. Users can turn it on for their own account. You then cannot read their synced data or restore it for them.")
                  : t("Nobody can turn it on. Accounts that already use it keep it and can turn it off themselves.")}
              </span>
            </span>
          </label>
        )}
        <section className="mt-1 flex flex-col gap-2.5" aria-labelledby="nx-outbound-connections" data-setting="outbound-connections">
          <div>
            <h3 id="nx-outbound-connections" className="text-[12.5px] font-medium text-neutral-100">{t("Outbound connections")}</h3>
            <p className="nx-hint">
              {t("Connections this server opens for accounts: SSH and its proxies, Telnet, WinRM, databases, remote desktops, Kubernetes, AI and speech services, reachability probes and wake packets. A host reached through a jump host or device is connected from there and is not affected. Link-local and cloud metadata addresses are always refused. A change applies to new connections and reconnects; open connections stay connected, except remote forwards, which are checked again.")}
            </p>
          </div>
          <label className="flex items-start gap-2" data-setting="egress-server-host">
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 shrink-0"
              checked={serverHostDraft}
              onChange={(e) => setServerHostDraft(e.target.checked)}
            />
            <span className="text-[12.5px] text-neutral-200">
              {t("Allow connections to the server host")}
              <span className="nx-hint block">
                {serverHostDraft
                  ? t("Accounts can connect to this server's loopback and its own addresses, for example to SSH into the server itself, and so reach every service listening on it. Turn this on only when every account may use those services.")
                  : t("Off by default. Accounts cannot connect to this server's loopback or its own addresses. Turn this on if accounts need to SSH into the server itself.")}
              </span>
            </span>
          </label>
          <label className="flex items-start gap-2" data-setting="egress-private-targets">
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 shrink-0"
              checked={privateDraft}
              onChange={(e) => setPrivateDraft(e.target.checked)}
            />
            <span className="text-[12.5px] text-neutral-200">
              {t("Allow connections to private networks")}
              <span className="nx-hint block">
                {privateDraft
                  ? t("On by default. Accounts can connect to private addresses on the server's network (RFC 1918, ULA, CGNAT).")
                  : t("Accounts can only connect from this server to public addresses. Hosts on private networks stay reachable through a jump host or device.")}
              </span>
            </span>
          </label>
          <label className="flex items-start gap-2" data-setting="egress-unresolved-via-proxy">
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 shrink-0"
              checked={unresolvedDraft}
              onChange={(e) => setUnresolvedDraft(e.target.checked)}
            />
            <span className="text-[12.5px] text-neutral-200">
              {t("Let the server's proxy resolve names this server cannot")}
              <span className="nx-hint block">
                {unresolvedDraft
                  ? t("A name this server cannot resolve goes to the HTTP proxy set in the server's environment, which resolves and connects to it without this server's checks. Turn this on only when that proxy enforces its own limits.")
                  : t("Off by default. AI, speech and Kubernetes requests to a name this server cannot resolve are refused, even when the server's environment sets an HTTP proxy.")}
              </span>
            </span>
          </label>
          <label className="flex items-start gap-2" data-setting="egress-pin-proxy-targets">
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 shrink-0"
              checked={pinDraft}
              onChange={(e) => setPinDraft(e.target.checked)}
            />
            <span className="text-[12.5px] text-neutral-200">
              {t("Send HTTPS requests through the server's proxy to the checked address")}
              <span className="nx-hint block">
                {pinDraft
                  ? t("HTTPS requests through the HTTP proxy set in the server's environment ask it to connect to the address checked here instead of the name. A proxy that allows traffic by domain name refuses them, so turn this on only when the proxy accepts IP addresses. Plain HTTP requests still go by name.")
                  : t("Off by default. Requests through the server's proxy go by name: the proxy looks the name up itself and may reach an address this server's checks would refuse.")}
              </span>
            </span>
          </label>
          <label className="flex items-start gap-2" data-setting="forward-private-targets">
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 shrink-0"
              checked={forwardPrivateDraft}
              onChange={(e) => setForwardPrivateDraft(e.target.checked)}
            />
            <span className="text-[12.5px] text-neutral-200">
              {t("Allow remote forwards to private network targets")}
              <span className="nx-hint block">
                {forwardPrivateDraft
                  ? t("A remote forward connects to its target from this server, so accounts can reach private addresses on the server's network (RFC 1918, ULA, CGNAT). Loopback, link-local, cloud metadata and the server's own addresses stay refused.")
                  : t("Off by default. Remote forwards can only connect from this server to public addresses.")}
              </span>
            </span>
          </label>
          <label className="flex flex-col gap-1" data-setting="forward-denied-targets">
            <span className="text-[12.5px] text-neutral-200">
              {t("Addresses the server may never connect to")}
              <span className="nx-hint block">
                {t("One IP address or CIDR per line, refused for every connection above and for remote forwards, whatever the switches say. List the server's own public addresses here when it sits behind 1:1 NAT.")}
              </span>
            </span>
            <textarea
              className="nx-textarea font-mono text-[12px]"
              rows={3}
              spellCheck={false}
              aria-label={t("Addresses the server may never connect to")}
              placeholder={"203.0.113.10\n198.51.100.0/24"}
              value={forwardDeniedDraft}
              onChange={(e) => setForwardDeniedDraft(e.target.value)}
            />
          </label>
        </section>
        <div>
          <button
            className="nx-btn nx-btn-outline nx-btn-sm"
            disabled={settingsBusy || !settings || (registrationDraft === settings.registration_open && mfaDraft === settings.mfa_required && e2eeDraft === (settings.e2ee_allowed !== false) && forwardPrivateDraft === !!settings.forward_private_targets && serverHostDraft === !!settings.egress_server_host && privateDraft === egressPrivate(settings) && unresolvedDraft === !!settings.egress_unresolved_via_proxy && pinDraft === !!settings.egress_pin_proxy_targets && deniedEntries(forwardDeniedDraft).join("\n") === deniedText(settings))}
            onClick={() => void saveSettings()}
          >
            {settingsBusy ? t("Saving…") : t("Save")}
          </button>
        </div>
      </div>
      )}

      {DESKTOP && (
        <p className="nx-hint mt-3 border-t border-neutral-800/60 pt-3">{t("Open registration and the two-factor policy are managed in the server web UI, under \"Server account\".")}</p>
      )}
    </section>
  );
}
