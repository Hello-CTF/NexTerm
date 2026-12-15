import { useCallback, useEffect, useState } from "react";
import {
  adminApi,
  type AdminMcpToken,
  type AdminSettings,
} from "../../ipc/authApi";
import { WEB } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { IconPlug, IconRefresh } from "../../ui/icons";
import { formatDateTime, t } from "../../i18n";

const SCOPE_LABELS: Record<string, string> = {
  read_only: t("Read-only"),
  operate: t("Operate (always ask)"),
  full: t("Full (follow AI permissions)"),
};

// McpAdminCard lets a super administrator of the browser-mode server turn the MCP endpoint on or off for every
// account, and see and revoke any account's tokens. Secrets are never shown; only their owners ever saw them.
export function McpAdminCard() {
  const user = useAuth((s) => s.user);
  const superadmin = WEB && user?.role === "superadmin";
  const pushToast = useUi((s) => s.pushToast);
  const [settings, setSettings] = useState<AdminSettings | null>(null);
  const [tokens, setTokens] = useState<AdminMcpToken[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    setError(null);
    try {
      const [nextSettings, listed] = await Promise.all([
        adminApi.settingsGet(),
        adminApi.mcpTokens(),
      ]);
      setSettings(nextSettings);
      setTokens(listed.tokens ?? []);
    } catch (e) {
      setError(describeError(e));
    }
  }, []);

  useEffect(() => {
    if (superadmin) void load();
  }, [superadmin, load]);

  if (!superadmin || !settings?.mcp_available) return null;

  const toggle = async () => {
    if (busy) return;
    const enabled = !settings.mcp_enabled;
    if (!enabled) {
      const ok = await ask(
        t(
          "Turn MCP off for every account? Clients lose access at once and calls in progress end; the tokens stay.",
        ),
        {
          title: t("Turn off MCP"),
          kind: "warning",
        },
      );
      if (!ok) return;
    }
    setBusy(true);
    try {
      setSettings(
        await adminApi.settingsPut({
          registrationOpen: settings.registration_open,
          mcpEnabled: enabled,
        }),
      );
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (token: AdminMcpToken) => {
    if (busy) return;
    const ok = await ask(
      t('Revoke "{name}" of {user}? Clients using it lose access at once.', {
        name: token.name,
        user: token.ownerUsername || token.ownerId,
      }),
      {
        title: t("Revoke token"),
        kind: "warning",
      },
    );
    if (!ok) return;
    setBusy(true);
    try {
      await adminApi.mcpTokenRevoke(token.id);
      setTokens((current) => current.filter((entry) => entry.id !== token.id));
    } catch (e) {
      pushToast(
        "error",
        t("Failed to revoke the token: {error}", {
          error: describeError(e),
        }),
      );
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="nx-card" data-setting="mcp-admin">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconPlug size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("MCP for all accounts")}</span>
        <span className="nx-badge nx-badge-blue">
          {t("Super administrator")}
        </span>
        <div className="nx-spacer" />
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm"
          disabled={busy}
          onClick={() => void load()}
        >
          <IconRefresh size={12} />
          {t("Refresh")}
        </button>
      </div>
      <p className="nx-hint mb-3">
        {t(
          "When MCP is on, each account can create its own tokens for MCP clients, which reach the AI tools at /mcp on this server as that account. Disabling an account, resetting its password or deleting it revokes its tokens at once, as does a password change by its owner.",
        )}
      </p>
      <label className="flex cursor-pointer items-center gap-3">
        <span className="min-w-0 flex-1 text-[12.5px] text-neutral-200">
          {t("Allow MCP clients on this server")}
        </span>
        <input
          type="checkbox"
          className="h-4 w-4 shrink-0"
          aria-label={t("Allow MCP clients on this server")}
          checked={!!settings.mcp_enabled}
          disabled={busy}
          onChange={() => void toggle()}
        />
      </label>
      {error && (
        <p role="alert" className="nx-alert nx-alert-danger mt-2">
          {error}
        </p>
      )}
      <div className="mt-3 border-t border-neutral-800/60 pt-3">
        <div className="mb-2 text-[12.5px] text-neutral-200">
          {t("Tokens of all accounts")}
        </div>
        {tokens.length === 0 && (
          <p className="nx-hint">{t("No account has a token.")}</p>
        )}
        <ul className="flex flex-col gap-2">
          {tokens.map((token) => (
            <li
              key={token.id}
              className="flex flex-wrap items-center gap-2"
              data-mcp-admin-token={token.id}
            >
              <span className="min-w-0 text-[12.5px] text-neutral-200">
                {token.ownerUsername || token.ownerId}
              </span>
              <span className="min-w-0 text-[12.5px] text-neutral-400">
                {token.name}
              </span>
              <span className="nx-badge">
                {SCOPE_LABELS[token.scope] ?? token.scope}
              </span>
              <span className="nx-hint min-w-0 flex-1">
                {token.lastUsedAt
                  ? t("Last used {time}", {
                      time: formatDateTime(token.lastUsedAt),
                    })
                  : t("Never used")}
                {token.expiresAt
                  ? ` · ${token.expiresAt <= Date.now() ? t("Expired") : t("Expires {time}", { time: formatDateTime(token.expiresAt) })}`
                  : ""}
              </span>
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={busy}
                onClick={() => void revoke(token)}
              >
                {t("Revoke")}
              </button>
            </li>
          ))}
        </ul>
      </div>
    </section>
  );
}
