import { useEffect, useState } from "react";
import { mcpApi, type McpStateDTO, type McpTokenInfo, type McpTokenScope } from "../../ipc/mcpApi";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { copyTextWithToast } from "../../ui/copyWithToast";
import { describeError } from "../../ui/errorText";
import { IconPlug } from "../../ui/icons";
import { formatDateTime, t } from "../../i18n";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { reportSettingVisible } from "./settingsIndex";

const SCOPE_LABELS: Record<McpTokenScope, string> = {
  read_only: t("Read-only"),
  operate: t("Operate (always ask)"),
  full: t("Full (follow AI permissions)"),
};

const SCOPE_HINTS: Record<McpTokenScope, string> = {
  read_only: t("Every call runs in read-only mode; nothing that changes a host or an asset is allowed."),
  operate: t("Follows the AI permission mode, but operations that need confirmation always wait for you, even in Auto run or Full access mode."),
  full: t("Follows the AI permission mode exactly as the assistant does."),
};

const TOKEN_PLACEHOLDER = "<token>";

// claudeCommand is the Claude Code command that adds this server.
export function claudeCommand(url: string, token: string): string {
  return `claude mcp add --transport http nexterm ${url} --header "Authorization: Bearer ${token}"`;
}

// clientConfig is the JSON entry most MCP clients (Claude Desktop, Cursor) accept for a Streamable HTTP server.
export function clientConfig(url: string, token: string): string {
  return JSON.stringify(
    {
      mcpServers: {
        nexterm: {
          type: "http",
          url,
          headers: { Authorization: `Bearer ${token}` },
        },
      },
    },
    null,
    2,
  );
}

type Secret = { tokenName: string; secret: string };

const DAY_MS = 24 * 60 * 60 * 1000;

// EXPIRY_CHOICES are the lifetimes a server account picks for a new token; zero never expires.
const EXPIRY_CHOICES: { days: number; label: string }[] = [
  { days: 0, label: t("Never expires") },
  { days: 30, label: t("Expires in 30 days") },
  { days: 90, label: t("Expires in 90 days") },
  { days: 365, label: t("Expires in 1 year") },
];

// serverUrl is where the browser-mode server serves MCP: its own address, behind the same TLS and reverse proxy.
function serverUrl(): string {
  return `${window.location.origin}/mcp`;
}

// McpServerCard turns on the MCP server that lets external clients use the assistant's tools, and manages the tokens
// they authenticate with. On the desktop the setting stays on this computer; on the browser-mode server the tokens
// are the signed-in account's own and the administrator turns the endpoint on. It renders nothing where MCP is not
// offered.
export function McpServerCard() {
  const pushToast = useUi((s) => s.pushToast);
  const [state, setState] = useState<McpStateDTO | null>(null);
  const [address, setAddress] = useState("127.0.0.1");
  const [port, setPort] = useState("");
  const [busy, setBusy] = useState(false);
  const [name, setName] = useState("");
  const [scope, setScope] = useState<McpTokenScope>("operate");
  const [secret, setSecret] = useState<Secret | null>(null);
  const [expiryDays, setExpiryDays] = useState(0);

  const apply = (next: McpStateDTO) => {
    setState(next);
    setAddress(next.config.address);
    setPort(String(next.config.port));
  };

  useEffect(() => {
    let cancelled = false;
    Promise.resolve()
      .then(() => mcpApi.get())
      .then((next) => {
        if (!cancelled) apply(next);
      })
      .catch(() => {
        if (!cancelled) setState(null);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const visible = !!state?.supported;
  useEffect(() => reportSettingVisible("mcp-server", visible), [visible]);
  if (!state || !state.supported) return null;

  const portValue = /^\d+$/.test(port.trim()) ? Number(port.trim()) : NaN;
  const portValid = portValue >= 1024 && portValue <= 65535;
  const dirty = address !== state.config.address || portValue !== state.config.port;
  const server = !!state.server;
  const url = server ? serverUrl() : (state.status.url ?? `http://127.0.0.1:${state.config.port}/mcp`);
  const shownToken = secret?.secret ?? TOKEN_PLACEHOLDER;

  const save = async (enabled: boolean) => {
    if (busy || !portValid) return;
    if (enabled && address === "0.0.0.0" && (!state.config.enabled || state.config.address !== "0.0.0.0")) {
      const ok = await ask(
        t(
          "Other computers that can reach this one will be able to connect to the MCP server. Every request still needs a token, but the connection is plain HTTP without encryption, so use it only on a network you trust. Continue?",
        ),
        { title: t("Listen on all network interfaces"), kind: "warning" },
      );
      if (!ok) return;
    }
    setBusy(true);
    try {
      const next = await mcpApi.set({ enabled, address, port: portValue });
      apply(next);
      if (enabled && next.status.error)
        pushToast(
          "error",
          t("The MCP server could not start: {error}", {
            error: next.status.error,
          }),
        );
    } catch (error) {
      pushToast(
        "error",
        t("Failed to save the MCP server settings: {error}", {
          error: describeError(error),
        }),
      );
    } finally {
      setBusy(false);
    }
  };

  const create = async () => {
    const trimmed = name.trim();
    if (busy || !trimmed) return;
    setBusy(true);
    try {
      const result = server && expiryDays > 0 ? await mcpApi.createToken(trimmed, scope, Date.now() + expiryDays * DAY_MS) : await mcpApi.createToken(trimmed, scope);
      apply(result.state);
      setSecret({ tokenName: result.token.name, secret: result.secret });
      setName("");
    } catch (error) {
      pushToast(
        "error",
        t("Failed to create the token: {error}", {
          error: describeError(error),
        }),
      );
    } finally {
      setBusy(false);
    }
  };

  const rotate = async (token: McpTokenInfo) => {
    if (busy) return;
    const minutes = Math.round(state.rotationGraceSeconds / 60);
    const ok = await ask(t('Create a new secret for "{name}"? The current secret keeps working for {minutes} minutes so you can update the client.', { name: token.name, minutes }), {
      title: t("Rotate token"),
    });
    if (!ok) return;
    setBusy(true);
    try {
      const result = await mcpApi.rotateToken(token.id);
      apply(result.state);
      setSecret({ tokenName: result.token.name, secret: result.secret });
    } catch (error) {
      pushToast(
        "error",
        t("Failed to rotate the token: {error}", {
          error: describeError(error),
        }),
      );
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (token: McpTokenInfo) => {
    if (busy) return;
    const ok = await ask(
      t('Revoke "{name}"? Clients using it lose access at once.', {
        name: token.name,
      }),
      { title: t("Revoke token"), kind: "warning" },
    );
    if (!ok) return;
    setBusy(true);
    try {
      apply(await mcpApi.revokeToken(token.id));
      if (secret?.tokenName === token.name) setSecret(null);
    } catch (error) {
      pushToast(
        "error",
        t("Failed to revoke the token: {error}", {
          error: describeError(error),
        }),
      );
    } finally {
      setBusy(false);
    }
  };

  const copy = (text: string) => void copyTextWithToast(text, t("Copied"));

  return (
    <section className="nx-card" data-setting="mcp-server" data-mcp-running={state.status.running ? "true" : "false"}>
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconPlug size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("MCP server")}</span>
        {!server && <SyncScopeBadge scope="local" />}
        {!server && state.config.enabled && <span className={state.status.running ? "nx-badge nx-badge-green" : "nx-badge nx-badge-amber"}>{state.status.running ? t("Running") : t("Not running")}</span>}
        {server && <span className={state.config.enabled ? "nx-badge nx-badge-green" : "nx-badge nx-badge-amber"}>{state.config.enabled ? t("Available") : t("Turned off by the administrator")}</span>}
      </div>
      <p className="nx-hint mb-3">
        {server
          ? t(
              "Lets MCP clients such as Claude Code, Claude Desktop or Cursor use the AI assistant's tools as your account on this server. The tokens are yours alone; calls follow your AI permission settings, operations that need confirmation wait for you in an open NexTerm tab, and every call is written to the audit log. Signing out does not end a token; changing your password revokes all of them, as does an administrator disabling your account or resetting its password.",
            )
          : t(
              "Lets MCP clients such as Claude Code, Claude Desktop or Cursor use the AI assistant's tools on this computer. Calls follow the AI permission settings, operations that need confirmation wait for you in NexTerm, and every call is written to the audit log.",
            )}
      </p>

      {server && state.config.enabled && (
        <div className="mb-3 flex flex-wrap items-center gap-2">
          <span className="text-[12.5px] text-neutral-200">{t("Address")}</span>
          <code className="nx-code min-w-0 break-all" data-mcp-url>
            {url}
          </code>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => copy(url)}>
            {t("Copy")}
          </button>
        </div>
      )}

      {!server && (
        <>
          <label className="flex cursor-pointer items-center gap-3">
            <span className="min-w-0 flex-1 text-[12.5px] text-neutral-200">{t("Turn on the MCP server")}</span>
            <input
              type="checkbox"
              className="h-4 w-4 shrink-0"
              aria-label={t("Turn on the MCP server")}
              checked={state.config.enabled}
              disabled={busy || !portValid}
              onChange={() => void save(!state.config.enabled)}
            />
          </label>

          <div className="mt-3 flex flex-wrap items-center gap-2">
            <span className="text-[12.5px] text-neutral-200">{t("Listen on")}</span>
            <select className="nx-input nx-input-sm" aria-label={t("Listen address")} value={address} disabled={busy} onChange={(e) => setAddress(e.target.value)}>
              <option value="127.0.0.1">{t("127.0.0.1 (this computer only)")}</option>
              <option value="0.0.0.0">{t("0.0.0.0 (all network interfaces)")}</option>
            </select>
            <span className="text-[12.5px] text-neutral-200">{t("Port")}</span>
            <input
              type="number"
              className="nx-input nx-input-sm w-[96px]"
              aria-label={t("Port")}
              min={1024}
              max={65535}
              value={port}
              disabled={busy}
              aria-invalid={!portValid ? true : undefined}
              onChange={(e) => setPort(e.target.value)}
            />
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy || !dirty || !portValid} onClick={() => void save(state.config.enabled)}>
              {t("Save")}
            </button>
          </div>
          {address === "0.0.0.0" && (
            <p role="alert" className="nx-alert mt-2" data-mcp-all-interfaces>
              {t("Other computers on the network can reach the server. Requests still need a token, but plain HTTP is not encrypted; use this only on a trusted network.")}
            </p>
          )}
          {state.config.enabled && state.status.error && (
            <p role="alert" className="nx-alert nx-alert-danger mt-2">
              {t("The MCP server could not start: {error}", {
                error: state.status.error,
              })}
            </p>
          )}
          {state.status.running && (
            <div className="mt-3 flex flex-wrap items-center gap-2">
              <span className="text-[12.5px] text-neutral-200">{t("Address")}</span>
              <code className="nx-code min-w-0 break-all" data-mcp-url>
                {url}
              </code>
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => copy(url)}>
                {t("Copy")}
              </button>
              {state.status.address === "0.0.0.0" && <span className="nx-hint">{t("From another computer, use this computer's network address instead of 127.0.0.1.")}</span>}
            </div>
          )}
        </>
      )}

      <div className={server ? "border-t border-neutral-800/60 pt-3" : "mt-4 border-t border-neutral-800/60 pt-3"}>
        <div className="mb-2 text-[12.5px] text-neutral-200">{t("Tokens")}</div>
        {state.tokens.length === 0 && <p className="nx-hint mb-2">{t("No tokens yet. Clients need a token to connect.")}</p>}
        <ul className="mb-3 flex flex-col gap-2">
          {state.tokens.map((token) => (
            <li key={token.id} className="flex flex-wrap items-center gap-2" data-mcp-token={token.name}>
              <span className="min-w-0 text-[12.5px] text-neutral-200">{token.name}</span>
              <span className="nx-badge">{SCOPE_LABELS[token.scope as McpTokenScope] ?? token.scope}</span>
              <span className="nx-hint min-w-0 flex-1">
                {token.lastUsedAt
                  ? t("Last used {time}", {
                      time: formatDateTime(token.lastUsedAt),
                    })
                  : t("Never used")}
                {token.previousUntil ? ` · ${t("Previous secret works until {time}", { time: formatDateTime(token.previousUntil) })}` : ""}
                {token.expiresAt ? ` · ${token.expiresAt <= Date.now() ? t("Expired") : t("Expires {time}", { time: formatDateTime(token.expiresAt) })}` : ""}
              </span>
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy} onClick={() => void rotate(token)}>
                {t("Rotate")}
              </button>
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy} onClick={() => void revoke(token)}>
                {t("Revoke")}
              </button>
            </li>
          ))}
        </ul>
        <div className="flex flex-wrap items-center gap-2">
          <input
            className="nx-input nx-input-sm w-[180px]"
            aria-label={t("Token name")}
            placeholder={t("Token name, such as Claude Code")}
            value={name}
            maxLength={64}
            disabled={busy}
            onChange={(e) => setName(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                void create();
              }
            }}
          />
          <select className="nx-input nx-input-sm" aria-label={t("Token scope")} value={scope} disabled={busy} onChange={(e) => setScope(e.target.value as McpTokenScope)}>
            {(Object.keys(SCOPE_LABELS) as McpTokenScope[]).map((value) => (
              <option key={value} value={value}>
                {SCOPE_LABELS[value]}
              </option>
            ))}
          </select>
          {server && (
            <select className="nx-input nx-input-sm" aria-label={t("Token expiry")} value={expiryDays} disabled={busy} onChange={(e) => setExpiryDays(Number(e.target.value))}>
              {EXPIRY_CHOICES.map((choice) => (
                <option key={choice.days} value={choice.days}>
                  {choice.label}
                </option>
              ))}
            </select>
          )}
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy || !name.trim()} onClick={() => void create()}>
            {t("Create token")}
          </button>
        </div>
        <p className="nx-hint mt-1">{SCOPE_HINTS[scope]}</p>
      </div>

      {secret && (
        <div className="nx-alert nx-alert-info mt-3 flex flex-col gap-2" data-mcp-secret>
          <div className="text-[12.5px]">
            {t('New secret for "{name}". It is shown only once; copy it now.', {
              name: secret.tokenName,
            })}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <code className="nx-code min-w-0 flex-1 break-all">{secret.secret}</code>
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => copy(secret.secret)}>
              {t("Copy token")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setSecret(null)}>
              {t("Done")}
            </button>
          </div>
        </div>
      )}

      <div className="mt-3 flex flex-col gap-2 border-t border-neutral-800/60 pt-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 text-[12.5px] text-neutral-200">{t("Claude Code")}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => copy(claudeCommand(url, shownToken))}>
            {t("Copy command")}
          </button>
        </div>
        <pre className="nx-code whitespace-pre-wrap break-all" data-mcp-command>
          {claudeCommand(url, shownToken)}
        </pre>
        <div className="flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 text-[12.5px] text-neutral-200">{t("Other clients (JSON)")}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => copy(clientConfig(url, shownToken))}>
            {t("Copy configuration")}
          </button>
        </div>
        <pre className="nx-code whitespace-pre-wrap break-all">{clientConfig(url, shownToken)}</pre>
        {!secret && <p className="nx-hint">{t("Replace <token> with a token secret; a secret is shown only when it is created or rotated.")}</p>}
      </div>
    </section>
  );
}
