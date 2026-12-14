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

function stateBadge(user: AccountUser, deleting: boolean): { text: string; tone: string } {
  // A deletion in flight, or one the server has not finished, is not an ordinary disabled account.
  if (deleting || user.deleting) return { text: t("正在删除…"), tone: "nx-badge-amber" };
  if (user.state === "disabled") return { text: t("已禁用"), tone: "nx-badge-red" };
  if (user.state === "reset_required") return { text: t("待重置密码"), tone: "nx-badge-amber" };
  return { text: t("正常"), tone: "nx-badge-green" };
}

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
      setCreateError(t("密码至少 8 位"));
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
      pushToast("success", t("已创建用户「{trim}」，请将初始密码告知对方", { trim: username.trim() }));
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
      t("禁用用户「{username}」？\n\n其所有会话立即失效，且无法登录（可随后重置）。", { username: target.username }),
      { title: t("禁用用户"), kind: "warning" },
    );
    if (!ok || !stillCurrent()) return;
    try {
      if (DESKTOP) {
        await remoteAccountApi.adminSetUserState(target.id, "disabled");
      } else {
        await adminApi.disableUser(target.id);
      }
      if (!stillCurrent()) return;
      pushToast("success", t("已禁用「{username}」", { username: target.username }));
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
      t("重置用户「{username}」？\n\n将清除其数据密钥、所有会话和两步验证绑定；\n其下次登录须设置新密码，服务端密文需从仍持有数据的设备重新同步。", { username: target.username }),
      { title: t("重置用户"), kind: "warning" },
    );
    if (!ok || !stillCurrent()) return;
    try {
      if (DESKTOP) {
        await remoteAccountApi.adminSetUserState(target.id, "reset_required");
      } else {
        await adminApi.resetUser(target.id);
      }
      if (!stillCurrent()) return;
      pushToast("success", t("已重置「{username}」", { username: target.username }));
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
      t("永久删除用户「{username}」？\n\n该账号及其服务端全部数据（资产、凭据、同步密文、终端记录、AI 会话与定时任务、已登记设备和共享）将立即删除，无法恢复。\n其所有会话和设备连接会立即断开。", { username: target.username }),
      { title: t("删除用户"), kind: "warning", confirmLabel: t("永久删除") },
    );
    if (!ok || !stillCurrent()) return;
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
        pushToast("error", t("已删除「{username}」，但部分清理未完成：{warnings}", { username: target.username, warnings: warnings.join("；") }));
      } else {
        pushToast("success", t("已删除「{username}」", { username: target.username }));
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
      return [{ kind: "item", label: t("删除"), icon: <IconTrash size={13} />, danger: true, onSelect: () => void deleteUser(target) }];
    }
    const items: MenuItem[] = [];
    if (target.state === "active") items.push({ kind: "item", label: t("禁用"), onSelect: () => void disableUser(target) });
    items.push(
      { kind: "item", label: t("重置"), hint: t("清除数据密钥、所有会话和两步验证绑定，对方下次登录须设置新密码"), onSelect: () => void resetUser(target) },
      { kind: "separator" },
      { kind: "item", label: t("删除"), hint: t("永久删除该用户及其在服务端的全部数据"), icon: <IconTrash size={13} />, danger: true, onSelect: () => void deleteUser(target) },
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
      const next = await adminApi.settingsPut({ registrationOpen: registrationDraft, mfaRequired: mfaDraft });
      if (!stillCurrent()) return;
      setSettings(next);
      setRegistrationDraft(next.registration_open);
      setMfaDraft(next.mfa_required);
      pushToast("success", t("设置已保存"));
      // The registration switch in /auth/status changed; refresh the gate status cache
      void authApi.status().then((s) => {
        if (stillCurrent()) useAuth.setState({ status: s });
      }).catch(() => undefined);
    } catch (e) {
      if (stillCurrent()) {
        pushToast("error", describeError(e));
        setRegistrationDraft(settings.registration_open);
        setMfaDraft(settings.mfa_required);
      }
    } finally {
      if (stillCurrent()) setSettingsBusy(false);
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("用户管理")}</span>
        <span className="nx-badge nx-badge-blue">{t("超级管理员")}</span>
        <div className="nx-spacer" />
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void load()}>
          <IconRefresh size={12} />
          {t("刷新")}
        </button>
        <button className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => setCreateOpen((v) => !v)}>
          <IconPlus size={12} />
          {t("添加用户")}
        </button>
      </div>

      <p className="nx-hint mb-3">
        {t("用户使用初始密码登录。禁用使其所有会话立即失效；重置清除数据密钥、所有会话和两步验证绑定，下次登录须设置新密码并重新同步服务端密文；删除永久移除该用户及其服务端全部数据，无法恢复。超级管理员无法获取或解密用户数据。")}
      </p>

      {createOpen && (
        <form onSubmit={(e) => void submitCreate(e)} className="mb-3 flex flex-col gap-2 border-b border-neutral-800/60 pb-3">
          <div className="flex flex-wrap items-center gap-2">
            <input
              className="nx-input min-w-0 flex-1 basis-40"
              placeholder={t("用户名")}
              value={username}
              autoComplete="off"
              onChange={(e) => setUsername(e.target.value)}
            />
            <input
              className="nx-input min-w-0 flex-1 basis-40"
              placeholder={t("显示名（可选）")}
              value={displayName}
              autoComplete="off"
              onChange={(e) => setDisplayName(e.target.value)}
            />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <input
              className="nx-input min-w-0 flex-1 basis-40 font-mono"
              type="password"
              placeholder={t("初始密码（至少 8 位）")}
              value={password}
              autoComplete="new-password"
              onChange={(e) => setPassword(e.target.value)}
            />
            <button className="nx-btn nx-btn-primary" disabled={createBusy || !username.trim() || !password}>
              {createBusy ? t("正在创建…") : t("创建")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost" onClick={() => setCreateOpen(false)}>
              {t("取消")}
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
          <span className="min-w-0 flex-1 break-words">{t("未能读取用户列表：{listError}", { listError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void load()}>
            <IconRefresh size={12} />
            {t("重试")}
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
                    {isSelf && <span className="nx-hint ml-1.5">{t("（我）")}</span>}
                  </span>
                  {u.role === "superadmin" && <span className="nx-badge shrink-0 nx-badge-blue">{t("超级管理员")}</span>}
                  <span className={`nx-badge shrink-0 ${st.tone}`}>{st.text}</span>
                  {u.mfa_enabled ? (
                    <span className="nx-badge shrink-0 nx-badge-green">{t("两步验证已开启")}</span>
                  ) : settings?.mfa_required ? (
                    // Only a missing binding the policy demands needs attention.
                    <span className="nx-badge shrink-0 nx-badge-amber">{t("两步验证未绑定")}</span>
                  ) : null}
                  <span className="nx-hint shrink-0 text-[11px]">{t("最近登录 {value}", { value: formatTime(u.last_login_at) })}</span>
                </div>
                {!isSelf && (
                  <button
                    type="button"
                    className="nx-btn nx-btn-ghost nx-btn-sm shrink-0 pointer-coarse:h-8"
                    aria-label={t("更多操作")}
                    aria-haspopup="menu"
                    title={t("更多操作")}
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
            {t("开放注册")}
            <span className="nx-hint block">
              {registrationDraft
                ? t("知道服务端地址的人都能注册普通账号。建议仅在可信网络中临时开放。")
                : t("默认关闭。新用户只能由超级管理员添加。")}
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
            {t("要求两步验证")}
            <span className="nx-hint block">
              {mfaDraft
                ? t("未绑定 TOTP 的账号登录后只能进入绑定页，完成前无法使用其他功能（包括管理）；已绑定的账号登录须输入动态码。开启前请确认所有用户都能完成绑定。")
                : t("默认不强制。用户可在账号设置中开启 TOTP 两步验证。")}
            </span>
          </span>
        </label>
        <div>
          <button
            className="nx-btn nx-btn-outline nx-btn-sm"
            disabled={settingsBusy || !settings || (registrationDraft === settings.registration_open && mfaDraft === settings.mfa_required)}
            onClick={() => void saveSettings()}
          >
            {settingsBusy ? t("正在保存…") : t("保存")}
          </button>
        </div>
      </div>
      )}

      {DESKTOP && (
        <p className="nx-hint mt-3 border-t border-neutral-800/60 pt-3">{t("开放注册与两步验证策略在服务端 Web 界面的「服务端账号」中管理。")}</p>
      )}
    </section>
  );
}
