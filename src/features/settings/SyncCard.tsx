import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { assetApi, localHelperApi, syncApi, transcriptApi, type TranscriptChunk, type TranscriptSummary } from "../../ipc/commands";
import type { AccountLink, AccountLinkProxyPatch, AccountLinkProxyType, SyncCollectAsset, SyncCollectCredential, SyncCollectTombstone, SyncKindOptIn, SyncStatus } from "../../ipc/types";
import { AuthApiError, syncV2Api } from "../../ipc/authApi";
import { remoteLinkApi, syncCompareApi, type SyncCompareRow } from "../../ipc/remoteApi";
import { useAuth } from "../auth/store";
import { refreshDesktopSyncAccess, useDesktopSyncSignInAgain } from "../auth/syncStatusAccess";
import {
  base64ToBytes,
  bytesToBase64,
  CryptoError,
  objectPayloadHash,
  sealSyncObjectWire,
  tryOpenSyncObject,
  utf8Bytes,
  type SyncObjectKind,
} from "../auth/crypto";
import {
  aiGrantDevicePayload,
  aiGrantModePayload,
  aiGrantRulePayload,
  aiPermissionPayload,
  aiProfilePayload,
  collectAssetPayload,
  credentialPayload,
  groupPayload,
  lacksReferences,
  knownHostPayload,
  marshalSyncPayload,
  preferencePayload,
  snippetPayload,
  tombstonePayload,
  transcriptPayload,
} from "../auth/syncPayload";
import { useUi } from "../../app/store";
import { MERGED_PREFERENCE_KEYS } from "../../app/syncedPreferenceKeys";
import { WEB_SYNC_ERROR_EVENT, WEB_SYNC_REQUEST_EVENT, WEB_SYNC_RESULT_EVENT } from "../../app/syncEvents";
import { WEB } from "../../ipc/env";
import { listenEvent } from "../../ipc/events";
import { describeError } from "../../ui/errorText";
import { SecretInput } from "../../ui/SecretInput";
import { Select } from "../../ui/Select";
import { formatTime } from "../../ui/format";
import { ACCOUNT_CHANGED, reportAccountChanged } from "./accountChanged";
import { AuthCard } from "./AuthCard";
import { DesktopAccountSummary } from "./DesktopAccountSummary";
import { AccountCard } from "./AccountCard";
import { BrowserEncryptionNote, EncryptionCard } from "../e2ee/EncryptionCard";
import { OpenSignIn } from "../e2ee/openSignIn";
import { ForgotPassword } from "../e2ee/ForgotPassword";
import { EraseLocalDataCard } from "./EraseLocalDataCard";
import { ServerSecurityLink } from "./ServerSecurityLink";
import { withHttps } from "./serverAddress";
import { showSettingsSection } from "./settingsNavigation";
import { isImeKeyEvent } from "../../ui/imeKeyEvent";
import { SYNC_AUTO_BADGE, SYNC_CONSOLE_TITLE, SYNC_INTERVAL_LABEL, SYNC_MERGE_GUIDE, SyncIgnoredNotice, SyncOptInSection, type SyncIgnoredCounts } from "./syncOptIns";
import { joinSentences } from "../../ui/listText";
import { ForeignCronSection, confirmCronSyncOff, cronKeepsRunningNote } from "./syncForeignCron";
import { COMPARE_KIND_LABELS, CompareDetails, type UndecryptableAction } from "./syncCompareRows";
import {
  IconChevronDown,
  IconChevronRight,
  IconCopy,
  IconEye,
  IconEyeOff,
  IconInfo,
  IconLock,
  IconRefresh,
  IconServer,
  IconShield,
  IconXCircle,
} from "../../ui/icons";
import { copyText } from "../../ui/clipboard";
import { ask } from "../../ui/dialogs";
import { isPhoneApp } from "../../app/phoneApp";
import { t as tr, translateMessage } from "../../i18n";

// Account cards in dependency order: the account (login), then sync, then account security, then administration.
// On desktop the connection card is the account; AuthCard then adds only the security cards.
// visible is false while the settings group it belongs to is not on screen.
export function SyncCard({ visible = true }: { visible?: boolean }) {
  const [signInRequest, setSignInRequest] = useState(0);
  const openSignIn = useCallback(() => setSignInRequest((n) => n + 1), []);
  if (WEB) {
    return (
      <>
        <AuthCard sync={<WebSyncConsole />} />
        <BrowserEncryptionNote />
        <AccountCard />
      </>
    );
  }
  return (
    <>
      <DesktopLinkCard visible={visible} signInRequest={signInRequest} />
      <OpenSignIn.Provider value={openSignIn}><EncryptionCard /></OpenSignIn.Provider>
      <AuthCard />
      <AccountCard />
      <EraseLocalDataCard />
    </>
  );
}

// ---------- Desktop: account login and sync ----------

// LinkStep is the desktop login step state machine: when linkSet returns mfa_required / reset_required
// instead of connected, enter the corresponding onboarding step; after the forced password change completes,
// show the recovery key once (recovery) before entering the logged-in state.
type LinkStep =
  | { kind: "form" }
  | { kind: "mfa" }
  | { kind: "reset" }
  | { kind: "recovery"; recoveryKey: string };

type DesktopSyncStatus = SyncStatus & { paused?: boolean; vaultLocked?: boolean };

// On its own line, because the reason before it may already end with a full stop.
const SYNC_RETRY = tr("Retrying next cycle.");

/** The state of an encrypted account stops sync. Its card says why and what to do, so nothing else reports the consequences. */
const stoppedByEncryption = (status: SyncStatus | null) => !!status?.encryption && status.encryption !== "active";

type LinkDraft = {
  url: string;
  username: string;
  password: string;
  insecure: boolean;
  proxyType: AccountLinkProxyType;
  proxyHost: string;
  proxyPort: string;
  proxyUsername: string;
  proxyPassword: string;
};

const EMPTY_LINK_DRAFT: LinkDraft = {
  url: "", username: "", password: "", insecure: false,
  proxyType: "", proxyHost: "", proxyPort: "", proxyUsername: "", proxyPassword: "",
};

function draftFromLink(link: AccountLink): Pick<LinkDraft, "url" | "username" | "insecure" | "proxyType" | "proxyHost" | "proxyPort" | "proxyUsername"> {
  const proxy = link.proxy;
  return {
    url: link.url, username: link.username, insecure: link.insecure,
    proxyType: proxy?.type ?? "", proxyHost: proxy?.host ?? "", proxyPort: proxy?.port ? String(proxy.port) : "",
    proxyUsername: proxy?.username ?? "",
  };
}

function proxyPort(text: string): number | null {
  const port = Number(text.trim());
  return /^\d+$/.test(text.trim()) && port >= 1 && port <= 65535 ? port : null;
}

// proxyPatch turns the form into the saved proxy. A blank password keeps the saved one; SOCKS4 takes none.
function proxyPatch(draft: LinkDraft): AccountLinkProxyPatch {
  if (!draft.proxyType) return { type: "", host: "", port: 0, username: "" };
  const username = draft.proxyUsername.trim();
  return {
    type: draft.proxyType,
    host: draft.proxyHost.trim(),
    port: proxyPort(draft.proxyPort) ?? 0,
    username,
    ...(draft.proxyType !== "socks4" && username && draft.proxyPassword ? { password: draft.proxyPassword } : {}),
  };
}

interface LinkedAccount { url: string; username: string; userId?: string }
const linkedAccount = (link: AccountLink | null, status: DesktopSyncStatus | null): LinkedAccount => ({ url: link?.url ?? "", username: link?.username ?? "", userId: status?.userId });
/** A lost session has no user id. It is still the same account, and signing out of it must work. */
const sameAccount = (a: LinkedAccount, b: LinkedAccount) => a.url === b.url && a.username === b.username && (!a.userId || !b.userId || a.userId === b.userId);

function DesktopLinkCard({ visible, signInRequest }: { visible: boolean; /** Rises when the user wants to sign in again while signed in. */ signInRequest: number }) {
  const pushToast = useUi((s) => s.pushToast);
  const qc = useQueryClient();

  const [link, setLink] = useState<AccountLink | null>(null);
  const [status, setStatus] = useState<DesktopSyncStatus | null>(null);
  const [draft, setDraft] = useState<LinkDraft>(EMPTY_LINK_DRAFT);
  const draftEdited = useRef(false);
  const [step, setStep] = useState<LinkStep>({ kind: "form" });
  const [again, setAgain] = useState(false);
  const cardRef = useRef<HTMLElement>(null);
  const [busy, setBusy] = useState<null | "login" | "mfa" | "reset" | "logout">(null);
  const [loaded, setLoaded] = useState(false);
  const active = useRef(true);
  const loadSequence = useRef(0);
  const logoutPending = useRef(false);
  const currentAccount = useRef<LinkedAccount>({ url: "", username: "" });
  currentAccount.current = linkedAccount(link, status);
  const lastIdentity = useRef("");
  const [error, setError] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [mfaCode, setMfaCode] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [keyRevealed, setKeyRevealed] = useState(false);
  const [keyCopied, setKeyCopied] = useState(false);
  const [keyConfirmed, setKeyConfirmed] = useState(false);
  const [keyCopyError, setKeyCopyError] = useState<string | null>(null);
  const advancedPanelId = useId();
  const [advancedOpen, setAdvancedOpen] = useState(false);
  // A saved non-default advanced setting keeps the section open, so it is not applied out of sight.
  const savedAdvanced = !!link?.insecure || !!link?.proxy?.type;
  useEffect(() => {
    if (savedAdvanced) setAdvancedOpen(true);
  }, [savedAdvanced]);

  const updateDraft = (patch: Partial<LinkDraft>) => {
    draftEdited.current = true;
    setDraft((d) => ({ ...d, ...patch }));
  };

  const visibleRef = useRef(visible);
  const staleRef = useRef(false);

  const load = useCallback(() => {
    staleRef.current = false;
    const sequence = ++loadSequence.current;
    setLoadError(null);
    return Promise.all([syncApi.linkGet(), syncApi.status()])
      .then(([l, s]) => {
        if (sequence !== loadSequence.current) return s;
        setLink(l);
        setStatus(s);
        setLoaded(true);
        // On first load, backfill the saved link; the passwords stay blank; unsaved edits are not overwritten
        setDraft((d) => (draftEdited.current ? d : { ...d, ...draftFromLink(l) }));
        const identity = JSON.stringify([l.url, s.loggedIn, s.userId, s.username]);
        if (lastIdentity.current !== identity) {
          lastIdentity.current = identity;
          void qc.invalidateQueries({ queryKey: ["sync-link"] });
        }
        return s;
      })
      .catch((e: unknown) => {
        if (sequence === loadSequence.current) setLoadError(describeError(e));
        return null;
      });
  }, [qc]);

  useEffect(() => {
    visibleRef.current = visible;
    if (visible && staleRef.current) {
      staleRef.current = false;
      void load();
    }
  }, [visible, load]);

  useEffect(() => {
    active.current = true;
    void load();
    // When background auto-sync establishes the session or records a probe failure, it broadcasts via sync://status and the card auto-refreshes.
    let disposed = false;
    const offs: (() => void)[] = [];
    // A background round that loses the session reports only its end.
    for (const topic of ["sync://status", "sync://round-complete"]) {
      void listenEvent(topic, () => {
        if (disposed) return;
        if (!visibleRef.current) {
          staleRef.current = true;
          return;
        }
        void load();
      }).then((off) => {
        if (disposed) off();
        else offs.push(off);
      });
    }
    return () => {
      disposed = true;
      active.current = false;
      loadSequence.current += 1;
      offs.forEach((off) => off());
    };
  }, [load]);

  // A request of another view can meet the refusal of the saved password between two rounds, and no event follows then.
  const refusedMeanwhile = useDesktopSyncSignInAgain();
  useEffect(() => {
    if (refusedMeanwhile) void load();
  }, [refusedMeanwhile, load]);

  // The old session goes on syncing until the new one takes its place, so nothing is signed out here.
  const repeating = again && !!status?.loggedIn;
  // Nothing signs in by itself any more, so the reason stands still and the form waits for the user.
  const refused = !!status?.signInAgain && !status.loggedIn;
  // A link that was never verified has not synced yet: its first sign-in failed.
  const syncedBefore = !!status?.verifiedAt;
  /** What the form was opened for, which decides what a finished sign-in means. */
  const purpose = useRef<"start" | "resume" | "repeat">("start");
  const formOpen = refused || !!status?.loggedIn ? again : true;
  const showForm = useCallback(() => {
    cardRef.current?.scrollIntoView?.({ block: "center" });
    cardRef.current?.querySelector<HTMLElement>("#sync-pass, #sync-mfa-code")?.focus({ preventScroll: true });
  }, []);
  useEffect(() => {
    if (signInRequest === 0) return;
    purpose.current = "repeat";
    setError(null);
    setAgain(true);
    const frame = requestAnimationFrame(showForm);
    return () => cancelAnimationFrame(frame);
  }, [signInRequest, showForm]);

  const finishLogin = async () => {
    const finished = purpose.current;
    purpose.current = "start";
    setAgain(false);
    setStep({ kind: "form" });
    setLoaded(false);
    void qc.invalidateQueries({ queryKey: ["sync-link"] });
    refreshDesktopSyncAccess();
    await load();
    pushToast("success", finished === "resume" ? tr("Signed in again. This device syncs again.") : finished === "repeat" ? tr("Signed in again. You can repeat the step now.") : tr("Sign-in details saved. Automatic sync is on."));
  };

  const login = async () => {
    setBusy("login");
    setError(null);
    const url = withHttps(draft.url);
    if (url !== draft.url) setDraft((d) => ({ ...d, url }));
    try {
      const r = await remoteLinkApi.linkSet(repeating ? { ...(draft.password ? { password: draft.password } : {}) } : {
        url,
        username: draft.username.trim(),
        ...(draft.password ? { password: draft.password } : {}),
        insecure: draft.insecure,
        proxy: proxyPatch(draft),
      });
      setDraft((d) => ({ ...d, password: "", proxyPassword: "" }));
      if (r.connect === "mfa_required") {
        setMfaCode("");
        setStep({ kind: "mfa" });
        return;
      }
      if (r.connect === "reset_required") {
        setNewPassword("");
        setConfirmPassword("");
        setStep({ kind: "reset" });
        return;
      }
      // The form always sends a complete link, which is saved and then tried. So any other answer is a failed sign-in.
      if (r.connect !== "connected") {
        void qc.invalidateQueries({ queryKey: ["sync-link"] });
        refreshDesktopSyncAccess();
        // A refused password turns a first sign-in into a stopped one, whose form is closed unless it was opened.
        setAgain(true);
        const next = await load();
        // Any other failure is tried again by itself, and a form left open would then cover the signed-in account.
        if (next && !next.loggedIn && !next.signInAgain) setAgain(false);
        setError(translateMessage(r.lastError) || tr("Sign-in did not work. Try again in a moment."));
        return;
      }
      await finishLogin();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(null);
    }
  };

  const submitMfa = async () => {
    const code = mfaCode.trim();
    if (!code) return;
    setBusy("mfa");
    setError(null);
    try {
      await remoteLinkApi.mfa(code);
      setMfaCode("");
      await finishLogin();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(null);
    }
  };

  const submitReset = async () => {
    if (newPassword.length < 8) {
      setError(tr("The new password must be at least 8 characters"));
      return;
    }
    if (newPassword !== confirmPassword) {
      setError(tr("The two passwords do not match"));
      return;
    }
    setBusy("reset");
    setError(null);
    try {
      const r = await remoteLinkApi.resetPassword(newPassword);
      setNewPassword("");
      setConfirmPassword("");
      if (r.recoveryKey) {
        setKeyRevealed(false);
        setKeyCopied(false);
        setKeyConfirmed(false);
        setKeyCopyError(null);
        setStep({ kind: "recovery", recoveryKey: r.recoveryKey });
        return;
      }
      await finishLogin();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(null);
    }
  };

  const backToForm = () => {
    setError(null);
    setStep({ kind: "form" });
  };

  const copyRecoveryKey = async (recoveryKey: string) => {
    setKeyCopied(false);
    setKeyCopyError(null);
    try {
      if (!navigator.clipboard) throw new Error("Clipboard API unavailable");
      await copyText(recoveryKey);
      setKeyCopied(true);
      setKeyConfirmed(true);
    } catch {
      setKeyRevealed(true);
      setKeyConfirmed(true);
      setKeyCopyError(tr("Copy failed. Copy the recovery key manually."));
    }
  };

  const logout = async () => {
    if (logoutPending.current || busy !== null || (!status?.loggedIn && !refused)) return;
    const account = currentAccount.current;
    logoutPending.current = true;
    setError(null);
    const changed = async () => {
      if (!active.current) return reportAccountChanged();
      await load();
      setError(ACCOUNT_CHANGED);
    };
    try {
      let exposing = false;
      try {
        exposing = (await localHelperApi.getExposure()).enabled;
      } catch {
        // Exposure is unsupported or unreadable here; the plain confirmation applies.
      }
      const exposureNote = exposing ? tr("Exposing this machine's terminals stops while you are signed out.") : "";
      if (!(await ask(tr("Sign out? This device will stop signing in and syncing automatically. Data on this device and on the server is kept. {exposureNote}", { exposureNote: joinSentences([exposureNote, await cronKeepsRunningNote()].filter(Boolean)) }), {
        title: tr("Sign out"), kind: "warning",
      }))) return;
      if (!active.current || !sameAccount(currentAccount.current, account)) return await changed();
      setBusy("logout");
      const [latestLink, latestStatus] = await Promise.all([syncApi.linkGet(), syncApi.status()]);
      if (!active.current || !sameAccount(linkedAccount(latestLink, latestStatus), account)) return await changed();
      loadSequence.current += 1;
      const cleared = await remoteLinkApi.linkSet({ username: "", password: "" });
      if (!active.current) return;
      purpose.current = "start";
      setAgain(false);
      setLink(cleared);
      setStatus(null);
      setLoaded(false);
      draftEdited.current = false;
      setDraft((d) => ({ ...d, username: "", password: "", proxyPassword: "" }));
      void qc.invalidateQueries({ queryKey: ["sync-link"] });
      refreshDesktopSyncAccess();
      await load();
      pushToast("success", tr("Signed out"));
    } catch (e) {
      if (active.current) setError(describeError(e));
    } finally {
      logoutPending.current = false;
      if (active.current) setBusy(null);
    }
  };

  const syncPaused = !!status?.paused || !!status?.vaultLocked;
  const connected = !!status?.loggedIn && !status.lastError && !syncPaused;
  const proxyReady = !draft.proxyType || (!!draft.proxyHost.trim() && proxyPort(draft.proxyPort) !== null);
  const proxyPortInvalid = !!draft.proxyType && !!draft.proxyPort.trim() && proxyPort(draft.proxyPort) === null;
  const savedProxyPassword = !!link?.proxy?.hasPassword && link.proxy.type === draft.proxyType;
  const loginReady = busy === null && (repeating || (!!draft.url.trim() && !!draft.username.trim() && proxyReady)) && (!!draft.password || (!!link?.hasPassword && !refused));

  return (
    <>
    <section ref={cardRef} className="nx-card" data-testid="server-account-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconServer size={15} className="text-neutral-400" />
        <span className="nx-card-title">{tr("Server account")}</span>
        {status?.loggedIn ? (
          <span className={`nx-badge ${connected ? "nx-badge-green" : "nx-badge-amber"}`}>{tr("Signed in")} {status.username}</span>
        ) : !loaded ? (
          <span className="nx-badge">{tr("Reading account…")}</span>
        ) : (
          <span className={`nx-badge ${refused ? "nx-badge-amber" : ""}`}>{refused && syncedBefore ? tr("Sign in again") : tr("Not signed in")}</span>
        )}
      </div>

      {!status?.loggedIn && !refused && (
        <p className="nx-hint mb-3.5">{tr("After sign-in, data syncs automatically between this machine and the server. Local use works without signing in.")}</p>
      )}

      {loadError && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{tr("Could not read the sync settings: {loadError}", { loadError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void load()}>
            <IconRefresh size={12} />
            {tr("Retry")}
          </button>
        </div>
      )}

      {!loaded && !loadError && <p role="status" className="nx-hint">{tr("Checking sign-in status…")}</p>}

      {refused && step.kind === "form" && (
        <div className="nx-alert mb-3 flex flex-col items-start gap-2" role="status" data-testid="sign-in-again">
          <p>{tr("The server does not accept the password of \"{name}\". This device does not sync until you sign in.", { name: link?.username ?? "" })}</p>
          {syncedBefore && <p>{tr("Its data and any changes it has not sent yet are kept.")}</p>}
          {!formOpen && (
            <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => {
              purpose.current = syncedBefore ? "resume" : "start";
              setError(null);
              setAgain(true);
              requestAnimationFrame(showForm);
            }}>
              {syncedBefore ? tr("Sign in again…") : tr("Sign in…")}
            </button>
          )}
          {!formOpen && (
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => void logout()}>
              {busy === "logout" ? tr("Signing out…") : tr("Sign out")}
            </button>
          )}
        </div>
      )}

      {step.kind === "form" && status?.loggedIn && !repeating && (
        <>
          <DesktopAccountSummary />
          <div className="mt-2 flex flex-wrap items-center gap-2">
            <span className="nx-hint min-w-0 flex-1 break-all">{link?.url}</span>
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy !== null} onClick={() => void logout()}>
              {busy === "logout" ? tr("Signing out…") : tr("Sign out")}
            </button>
          </div>
          <p className="nx-hint mt-2">{tr("Sign out to switch accounts. Two-factor authentication is managed in the server's web interface.")}</p>
          <ServerSecurityLink />
        </>
      )}

      {step.kind === "form" && loaded && formOpen && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (loginReady) void login();
          }}
        >
          <div className="flex flex-col gap-2">
            {repeating ? (
              <>
                <p className="nx-hint">{tr("Sign in again to this account. This device keeps its data, its keys and its unsent changes.")}</p>
                <p className="nx-hint break-all">{link?.url}</p>
              </>
            ) : (
              <>
                <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                  <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-url">
                    {tr("Server")}
                  </label>
                  <input
                    id="sync-url"
                    className="nx-input min-w-0 flex-1 font-mono"
                    placeholder="nexterm.example.com"
                    value={draft.url}
                    autoComplete="url"
                    onChange={(e) => updateDraft({ url: e.target.value })}
                    onBlur={() => {
                      const url = withHttps(draft.url);
                      if (url !== draft.url) updateDraft({ url });
                    }}
                  />
                </div>
                <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                  <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-user">
                    {tr("Account")}
                  </label>
                  <input
                    id="sync-user"
                    className="nx-input min-w-0 flex-1"
                    placeholder={tr("Username")}
                    value={draft.username}
                    autoComplete="username"
                    onChange={(e) => updateDraft({ username: e.target.value })}
                  />
                </div>
              </>
            )}
            <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
              <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-pass">
                {tr("Password")}
              </label>
              <div className="min-w-0 flex-1">
                <SecretInput
                  id="sync-pass"
                  kind="password"
                  placeholder={link?.hasPassword && !refused ? tr("Leave empty to keep the saved password") : tr("Account password")}
                  value={draft.password}
                  autoComplete="current-password"
                  onChange={(password) => updateDraft({ password })}
                />
              </div>
            </div>
            {!repeating && <div className="mt-1 border-t border-neutral-800/60 pt-2">
              <button
                type="button"
                className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
                aria-expanded={advancedOpen}
                aria-controls={advancedPanelId}
                onClick={() => setAdvancedOpen((v) => !v)}
              >
                {advancedOpen ? (
                  <IconChevronDown size={12} className="shrink-0" />
                ) : (
                  <IconChevronRight size={12} className="shrink-0" />
                )}
                {tr("Advanced options")}
              </button>
              {advancedOpen && (
                <div id={advancedPanelId} className="mt-2 flex flex-col gap-2">
                  <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                    <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-proxy-type">
                      {tr("Proxy")}
                    </label>
                    <Select
                      id="sync-proxy-type"
                      ariaLabel={tr("Proxy type")}
                      className="min-w-0 flex-1"
                      value={draft.proxyType}
                      options={[
                        { value: "", label: tr("None") },
                        { value: "http", label: "HTTP" },
                        { value: "socks4", label: "SOCKS4" },
                        { value: "socks5", label: "SOCKS5" },
                      ]}
                      onChange={(value) => updateDraft({ proxyType: value as AccountLinkProxyType })}
                    />
                  </div>
                  {!draft.proxyType && (
                    <p className="nx-hint sm:pl-[84px]">{isPhoneApp()
                      ? tr("The proxy in the phone's network settings is not used for this connection. Enter it here if your network needs one.")
                      : tr("When none is set, the system proxy environment variables such as HTTPS_PROXY apply.")}</p>
                  )}
                  {draft.proxyType && (
                    <>
                      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                        <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-proxy-host">
                          {tr("Proxy host")}
                        </label>
                        <div className="flex min-w-0 flex-1 items-center gap-2">
                          <input
                            id="sync-proxy-host"
                            className="nx-input min-w-0 flex-1 font-mono"
                            placeholder="127.0.0.1"
                            value={draft.proxyHost}
                            autoComplete="off"
                            onChange={(e) => updateDraft({ proxyHost: e.target.value })}
                          />
                          <input
                            id="sync-proxy-port"
                            className="nx-input w-[84px] shrink-0 font-mono"
                            inputMode="numeric"
                            aria-label={tr("Proxy port")}
                            aria-invalid={proxyPortInvalid || undefined}
                            placeholder={draft.proxyType === "http" ? "8080" : "1080"}
                            value={draft.proxyPort}
                            autoComplete="off"
                            onChange={(e) => updateDraft({ proxyPort: e.target.value })}
                          />
                        </div>
                      </div>
                      {proxyPortInvalid && <p className="nx-hint text-amber-300 sm:pl-[84px]">{tr("Proxy port must be between 1 and 65535")}</p>}
                      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                        <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-proxy-user">
                          {tr("Proxy username")}
                        </label>
                        <input
                          id="sync-proxy-user"
                          className="nx-input min-w-0 flex-1"
                          placeholder={draft.proxyType === "socks4" ? tr("User ID (optional)") : tr("Username (optional)")}
                          value={draft.proxyUsername}
                          autoComplete="off"
                          onChange={(e) => updateDraft({ proxyUsername: e.target.value })}
                        />
                      </div>
                      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                        <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-proxy-pass">
                          {tr("Proxy password")}
                        </label>
                        <div className="min-w-0 flex-1">
                          <SecretInput
                            id="sync-proxy-pass"
                            kind="password"
                            disabled={draft.proxyType === "socks4" || !draft.proxyUsername.trim()}
                            placeholder={
                              draft.proxyType === "socks4"
                                ? tr("SOCKS4 does not support passwords")
                                : !draft.proxyUsername.trim()
                                  ? tr("Enter a proxy username first")
                                  : savedProxyPassword
                                    ? tr("Leave empty to keep the saved password")
                                    : tr("Optional")
                            }
                            value={draft.proxyType === "socks4" ? "" : draft.proxyPassword}
                            autoComplete="new-password"
                            onChange={(proxyPassword) => updateDraft({ proxyPassword })}
                          />
                        </div>
                      </div>
                    </>
                  )}
                  <label className="flex items-start gap-2">
                    <input
                      type="checkbox"
                      className="mt-0.5 h-4 w-4 shrink-0"
                      checked={draft.insecure}
                      onChange={(e) => updateDraft({ insecure: e.target.checked })}
                    />
                    <span className="text-[12px] text-neutral-300">
                      {tr("Skip certificate verification")}
                      <span className="nx-hint block">{tr("Server identity is no longer verified, so a man-in-the-middle could impersonate it. Use only on internal networks or self-hosted services with self-signed certificates.")}</span>
                    </span>
                  </label>
                </div>
              )}
            </div>}
          </div>

          <div className="mt-3 flex flex-wrap items-center gap-2">
            <button type="submit" className="nx-btn nx-btn-primary nx-btn-sm" disabled={!loginReady}>
              {busy === "login" ? <IconRefresh size={12} className="animate-spin" /> : <IconLock size={12} />}
              {busy === "login" ? tr("Signing in…") : tr("Sign in")}
            </button>
            {(repeating || refused) && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => { purpose.current = "start"; setAgain(false); setError(null); }}>{tr("Cancel")}</button>}
            {status?.lastError && !syncPaused && !error && !refused && !stoppedByEncryption(status) && <span className="nx-hint text-amber-300">{tr("Last failure: {lastError}", { lastError: translateMessage(status.lastError) })}</span>}
          </div>
        </form>
      )}
      {/* Outside the form, whose submit handler would also get the events of the window. */}
      <ForgotPassword
        show={step.kind === "form" && loaded && !status?.loggedIn}
        url={draft.url}
        username={draft.username}
        connection={{ insecure: draft.insecure, proxy: proxyPatch(draft) }}
        disabled={busy !== null}
      />

      {step.kind === "mfa" && (
        <div className="flex flex-col gap-2">
          <p className="nx-hint">
            {tr("This account has TOTP two-factor authentication on. Enter the 6-digit code from your authenticator app, or an unused recovery code.")}
          </p>
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
            <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-mfa-code">
              {tr("Verification code")}
            </label>
            <input
              id="sync-mfa-code"
              className="nx-input min-w-0 flex-1 font-mono"
              placeholder={tr("6-digit code or recovery code")}
              value={mfaCode}
              autoComplete="one-time-code"
              autoFocus
              onChange={(e) => setMfaCode(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && mfaCode.trim() && busy === null && !isImeKeyEvent(e)) void submitMfa();
              }}
            />
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <button
              className="nx-btn nx-btn-primary nx-btn-sm"
              disabled={busy !== null || !mfaCode.trim()}
              onClick={() => void submitMfa()}
            >
              {busy === "mfa" ? <IconRefresh size={12} className="animate-spin" /> : <IconShield size={12} />}
              {busy === "mfa" ? tr("Verifying…") : tr("Verify and sign in")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={backToForm}>
              {tr("Back")}
            </button>
          </div>
        </div>
      )}

      {step.kind === "reset" && (
        <div className="flex flex-col gap-2">
          <p className="nx-hint">
            {tr("The super administrator reset this account; set a new password first. The encryption key, all sign-ins and two-factor binding are cleared. Setting one generates a new encryption key and recovery key, and encrypted data must be re-synced from a device that still has it.")}
          </p>
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
            <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-new-pass">
              {tr("New password")}
            </label>
            <div className="min-w-0 flex-1">
              <SecretInput
                id="sync-new-pass"
                kind="password"
                placeholder={tr("At least 8 characters")}
                value={newPassword}
                autoComplete="new-password"
                autoFocus
                onChange={setNewPassword}
              />
            </div>
          </div>
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
            <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="sync-new-pass2">
              {tr("Confirm password")}
            </label>
            <div className="min-w-0 flex-1">
              <SecretInput
                id="sync-new-pass2"
                kind="password"
                placeholder={tr("Enter again")}
                value={confirmPassword}
                autoComplete="new-password"
                onChange={setConfirmPassword}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && newPassword && confirmPassword && busy === null && !isImeKeyEvent(e)) void submitReset();
                }}
              />
            </div>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <button
              className="nx-btn nx-btn-primary nx-btn-sm"
              disabled={busy !== null || !newPassword || !confirmPassword}
              onClick={() => void submitReset()}
            >
              {busy === "reset" ? <IconRefresh size={12} className="animate-spin" /> : <IconLock size={12} />}
              {busy === "reset" ? tr("Setting up…") : tr("Set new password")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={backToForm}>
              {tr("Back")}
            </button>
          </div>
        </div>
      )}

      {step.kind === "recovery" && (
        <div className="flex flex-col gap-2">
          <div className="flex items-center gap-2">
            <IconShield size={15} className="text-amber-300" />
            <span className="text-[13px] font-semibold text-neutral-100">{tr("Recovery key (shown only once)")}</span>
          </div>
          <p className="nx-hint">
            {tr("The recovery key is the only way to recover the account yourself. The server keeps only its check value, and it cannot be viewed again after closing. Copy it into a password manager or offline media.")}
          </p>
          <div className="nx-alert nx-alert-danger flex flex-col gap-2">
            <code className="nx-code break-all font-mono text-[13px]">
              {keyRevealed ? step.recoveryKey : "•".repeat(step.recoveryKey.length)}
            </code>
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                className="nx-icon-btn nx-icon-btn-sm pointer-coarse:min-h-6 pointer-coarse:min-w-6"
                title={keyRevealed ? tr("Hide key") : tr("Show key")}
                aria-label={keyRevealed ? tr("Hide key") : tr("Show key")}
                aria-pressed={keyRevealed}
                onClick={() => setKeyRevealed((v) => !v)}
              >
                {keyRevealed ? <IconEyeOff size={12} /> : <IconEye size={12} />}
              </button>
              <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void copyRecoveryKey(step.recoveryKey)}>
                <IconCopy size={12} />
                {keyCopied ? tr("Copied") : tr("Copy")}
              </button>
            </div>
          </div>
          {keyCopyError && (
            <div className="nx-alert nx-alert-danger flex items-start gap-2" role="alert">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span>{keyCopyError}</span>
            </div>
          )}
          <div className="nx-alert nx-alert-info flex items-start gap-2">
            <IconInfo size={14} className="mt-0.5 shrink-0" />
            <div>{tr("The recovery key is used only to reset the account if you forget your password; day-to-day decryption uses the password. Keep both secret.")}</div>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2">
            <button className="nx-btn nx-btn-primary nx-btn-sm" disabled={!keyConfirmed} onClick={() => void finishLogin()}>
              {tr("Saved, continue")}
            </button>
            {!keyConfirmed && <span className="nx-hint text-[11px]">{tr("Copy or save the recovery key first")}</span>}
          </div>
        </div>
      )}

      {error && (
        <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{error}</span>
        </div>
      )}

    </section>
    {status?.loggedIn && <DesktopSyncConsole visible={visible} />}
    </>
  );
}

// ---------- Desktop: account sync ----------

// DesktopSyncConsole is shown after desktop login (link established): sync content switches (kindOptInGet/Set),
// sync status (last successful sync/latest error), manual trigger (sync_wake wakes the background sync loop),
// and per-row comparison details (sync_compare: the Go side decrypts cloud objects with the engine session DEK, same judgment as the web).
function DesktopSyncConsole({ visible }: { visible: boolean }) {
  const pushToast = useUi((s) => s.pushToast);
  const [status, setStatus] = useState<DesktopSyncStatus | null>(null);
  const [kindOptIn, setKindOptIn] = useState<SyncKindOptIn | null>(null);
  const [optInBusy, setOptInBusy] = useState(false);
  const [syncBusy, setSyncBusy] = useState(false);
  const [syncResult, setSyncResult] = useState<{ ok: boolean; text: string } | null>(null);
  const roundWaitRef = useRef<(() => void) | null>(null);
  const aliveRef = useRef(true);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      roundWaitRef.current?.();
    };
  }, []);
  const [error, setError] = useState<string | null>(null);
  const [compareRows, setCompareRows] = useState<SyncCompareRow[] | null>(null);
  const [compareRemote, setCompareRemote] = useState<number | null>(null);
  const [compareWarnings, setCompareWarnings] = useState<string[]>([]);
  const [compareBusy, setCompareBusy] = useState(false);
  const [compareError, setCompareError] = useState<string | null>(null);
  const [compareContext, setCompareContext] = useState<{ userId: string; compareToken: string } | null>(null);
  const [repairBusy, setRepairBusy] = useState(false);
  const [repairError, setRepairError] = useState<string | null>(null);
  const repairBusyRef = useRef(false);
  const compareSeqRef = useRef(0);

  // A comparison pulls and decrypts everything, so it runs only while it can be seen; until then it is stale.
  const visibleRef = useRef(visible);
  const compareStaleRef = useRef(true);
  const statusStaleRef = useRef(false);
  const stopped = stoppedByEncryption(status);

  const load = useCallback(() => {
    statusStaleRef.current = false;
    return Promise.all([
      syncApi.status().then((s) => setStatus(s)),
      syncApi.kindOptInGet().then((o) => setKindOptIn(o)),
    ]).catch((e: unknown) => setError(describeError(e)));
  }, []);

  const loadCompare = useCallback(() => {
    const seq = ++compareSeqRef.current;
    compareStaleRef.current = false;
    setCompareBusy(true);
    setCompareError(null);
    setCompareContext(null);
    return syncCompareApi
      .compare()
      .then((result) => {
        if (seq !== compareSeqRef.current) return;
        setCompareRows(result.rows.map((row) => ({
          ...row,
          hasLocalRepairCopy: Boolean(row.localPayloadHash && row.kind),
        })));
        setCompareRemote(result.remote);
        setCompareWarnings(result.warnings ?? []);
        setCompareContext({ userId: result.userId, compareToken: result.compareToken });
      })
      .catch((e: unknown) => {
        if (seq === compareSeqRef.current) setCompareError(describeError(e));
      })
      .finally(() => {
        if (seq === compareSeqRef.current) setCompareBusy(false);
      });
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    visibleRef.current = visible;
    if (visible) {
      if (statusStaleRef.current) {
        statusStaleRef.current = false;
        void load();
      }
      if (compareStaleRef.current) void loadCompare();
    }
  }, [visible, load, loadCompare]);

  // What was compared before or while sync stood still says nothing about the account as it is now.
  useEffect(() => {
    if (!stopped) return;
    return () => {
      compareStaleRef.current = true;
      setSyncResult(null);
      if (aliveRef.current && visibleRef.current) void loadCompare();
    };
  }, [stopped, loadCompare]);

  // An approval or a decision changes the state without a round of sync.
  useEffect(() => {
    let disposed = false;
    let unlisten: (() => void) | undefined;
    void listenEvent("sync://status", () => {
      if (disposed) return;
      if (!visibleRef.current) {
        statusStaleRef.current = true;
        return;
      }
      syncApi.status().then((next) => !disposed && setStatus(next), () => undefined); // The next round reads it again.
    }).then((off) => {
      if (disposed) off();
      else unlisten = off;
    });
    return () => {
      disposed = true;
      unlisten?.();
    };
  }, []);

  useEffect(() => {
    let disposed = false;
    let unlisten: (() => void) | undefined;
    void listenEvent("sync://round-complete", () => {
      if (disposed) return;
      compareStaleRef.current = true;
      if (visibleRef.current) {
        void load();
        void loadCompare();
      } else {
        statusStaleRef.current = true;
      }
      roundWaitRef.current?.();
    }).then((off) => {
      if (disposed) off();
      else unlisten = off;
    });
    return () => {
      disposed = true;
      unlisten?.();
    };
  }, [load, loadCompare]);

  const updateKindOptIn = async (patch: Partial<SyncKindOptIn>) => {
    setOptInBusy(true);
    setError(null);
    try {
      if (patch.cron === false && !(await confirmCronSyncOff())) return;
      setKindOptIn(await syncApi.kindOptInSet(patch));
    } catch (e) {
      setError(describeError(e));
    } finally {
      setOptInBusy(false);
    }
  };

  // Syncing is in progress until the background round reports completion; a
  // timeout keeps the button from staying busy if the event never arrives.
  const syncNow = async () => {
    if (syncBusy) return;
    setSyncBusy(true);
    setSyncResult(null);
    setError(null);
    const before = status;
    const startedAt = Date.now();
    try {
      await syncApi.wake(true);
      let timer: number | undefined;
      const finished = await new Promise<boolean>((resolve) => {
        roundWaitRef.current = () => resolve(true);
        timer = window.setTimeout(() => resolve(false), 60_000);
      });
      window.clearTimeout(timer);
      roundWaitRef.current = null;
      if (!aliveRef.current) return;
      const fresh = await syncApi.status();
      if (!aliveRef.current) return;
      setStatus(fresh);
      const attemptedAt = Date.parse(fresh.lastAttemptAt ?? "");
      const failed = fresh.lastError !== "" && !(Number.isFinite(attemptedAt) && attemptedAt < startedAt - 5000);
      let result: { ok: boolean; text: string };
      if (!finished) {
        result = { ok: false, text: tr("Sync is taking a while and continues in the background. Check the result later.") };
      } else if (failed) {
        result = { ok: false, text: tr("Sync failed: {lastError}", { lastError: translateMessage(fresh.lastError) }) };
      } else if (before && fresh.seq === before.seq && fresh.head === before.head) {
        result = { ok: true, text: tr("Up to date; there are no changes to sync.") };
      } else {
        result = { ok: true, text: tr("Synced. Changes from all devices have been merged.") };
      }
      setSyncResult(result);
      pushToast(result.ok ? "success" : "error", result.text);
    } catch (e) {
      roundWaitRef.current = null;
      if (aliveRef.current) {
        setError(tr("Sync failed: {value}", { value: describeError(e) }));
      }
    } finally {
      if (aliveRef.current) setSyncBusy(false);
    }
  };

  const repairUndecryptable = async (id: string, action: UndecryptableAction) => {
    if (repairBusyRef.current || compareBusy) return;
    if (action === "retry") {
      await loadCompare();
      return;
    }
    const row = compareRows?.find((candidate) => candidate.id === id && candidate.state === "remote-undecryptable");
    const context = compareContext;
    if (!row || !context || !row.remoteSeq || !row.remoteBlobHash) {
      setRepairError(tr("The comparison result has changed. Refresh and try again"));
      return;
    }
    const hasLocal = Boolean(row.localPayloadHash && row.kind);
    if ((action === "restore-local") !== hasLocal) {
      setRepairError(tr("The state of the local copy has changed. Refresh the comparison."));
      return;
    }
    repairBusyRef.current = true;
    setRepairBusy(true);
    setRepairError(null);
    const seq = compareSeqRef.current;
    try {
      const { ask } = await import("../../ui/dialogs");
      const confirmed = action === "restore-local"
        ? await ask(tr("Overwrite the undecryptable data on the server with the local \"{name}\"? This replaces the existing ciphertext on the server.", { name: row.name }), {
          title: tr("Repair server data with this device's copy"), kind: "warning",
        })
        : await ask(tr("No usable local data {id} in this comparison. Clear this undecryptable server copy of unknown type?", { id }), {
          title: tr("Clear the server copy that cannot be decrypted"), kind: "warning",
        });
      if (!confirmed) return;
      if (seq !== compareSeqRef.current) throw new Error(tr("The comparison result has changed. Refresh and try again"));
      const response = await syncCompareApi.repairUndecryptable({
        id, action, ...context,
        remoteSeq: row.remoteSeq,
        remoteBlobHash: row.remoteBlobHash,
        ...(hasLocal ? { localKind: row.kind, localPayloadHash: row.localPayloadHash } : {}),
      });
      if (!response.repaired) throw new Error(tr("The server did not confirm the action. Refresh the comparison."));
      pushToast("success", action === "restore-local" ? tr("Server data repaired with this device's copy") : tr("Server copy cleared"));
      await loadCompare();
      await load();
    } catch (cause) {
      setRepairError(describeError(cause));
    } finally {
      repairBusyRef.current = false;
      setRepairBusy(false);
    }
  };

  if (stopped) {
    return (
      <section className="nx-card" data-testid="sync-stopped">
        <div className="mb-1 flex flex-wrap items-center gap-2">
          <IconServer size={15} className="text-neutral-400" />
          <span className="nx-card-title">{SYNC_CONSOLE_TITLE}</span>
          <span className="nx-badge nx-badge-amber">{tr("Paused")}</span>
        </div>
        {kindOptIn && <SyncOptInSection value={kindOptIn} busy={optInBusy} onChange={(patch) => void updateKindOptIn(patch)} />}
        {error && (
          <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 flex-1 break-words">{error}</span>
          </div>
        )}
      </section>
    );
  }

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconServer size={15} className="text-neutral-400" />
        <span className="nx-card-title">{SYNC_CONSOLE_TITLE}</span>
        {status?.paused || status?.vaultLocked ? (
          <span className="nx-badge nx-badge-amber">{tr("Paused")}</span>
        ) : (
          <span className="nx-badge nx-badge-green">{SYNC_AUTO_BADGE}</span>
        )}
        {compareRemote !== null && <span className="nx-hint">{tr("{compareRemote} items on the server", { compareRemote })}</span>}
        <span className="nx-hint">{SYNC_INTERVAL_LABEL}</span>
        <div className="nx-spacer" />
        <button
          className="nx-btn nx-btn-outline nx-btn-sm"
          disabled={compareBusy}
          onClick={() => void loadCompare()}
        >
          <IconRefresh size={12} className={compareBusy ? "animate-spin" : ""} />
          {tr("Refresh comparison")}
        </button>
        <button
          className="nx-btn nx-btn-outline nx-btn-sm"
          disabled={syncBusy}
          aria-busy={syncBusy}
          onClick={() => void syncNow()}
        >
          <IconRefresh size={12} className={syncBusy ? "animate-spin" : ""} />
          {syncBusy ? tr("Syncing…") : tr("Sync now")}
        </button>
      </div>
      {(status?.vaultLocked || status?.paused) && (
        <div className="nx-alert nx-alert-info mb-2 flex flex-wrap items-center gap-2 text-amber-300" role="status">
          <span className="min-w-0 flex-1">
            {status.vaultLocked ? tr("The credential vault is locked, so sync is paused; it resumes after unlocking.") : tr("The credential vault is not set up, so sync is paused; it resumes once credential protection is set up.")}
          </span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => showSettingsSection("settings-vault")}>
            {tr("Go to Credential protection")}
          </button>
        </div>
      )}
      {syncBusy && (
        <div className="nx-hint mb-2" role="status">{tr("Syncing… Results will appear when it finishes.")}</div>
      )}
      {!syncBusy && syncResult && (
        <div className={`nx-alert mb-2 ${syncResult.ok ? "nx-alert-success" : "nx-alert-danger"}`} role="status">
          {syncResult.text}
        </div>
      )}

      <p className="nx-hint mb-3">
        {joinSentences([SYNC_MERGE_GUIDE, ...(status?.lastSuccessAt && Date.parse(status.lastSuccessAt) > 0 ? [tr("Last sync: {value}.", { value: formatTime(Date.parse(status.lastSuccessAt)) })] : [])])}
      </p>

      {kindOptIn && <SyncOptInSection value={kindOptIn} busy={optInBusy} onChange={(patch) => void updateKindOptIn(patch)} />}
      {kindOptIn && <SyncIgnoredNotice ignored={status?.ignored} value={kindOptIn} busy={optInBusy} onChange={(patch) => void updateKindOptIn(patch)} />}
      {kindOptIn?.cron && <ForeignCronSection />}

      {status?.lastError && !status.paused && !status.vaultLocked && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{tr("Last sync failed: {lastError}", { lastError: translateMessage(status.lastError) })}<span className="block">{SYNC_RETRY}</span></span>
        </div>
      )}

      {/* The badge in the status bar has these texts only as a tooltip, which touch cannot read. */}
      {!status?.paused && !status?.vaultLocked && (status?.warnings?.length ?? 0) > 0 && (
        <div className="nx-alert nx-alert-info mb-3 flex items-start gap-2" role="status" data-testid="sync-warnings">
          <IconInfo size={13} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1 text-amber-300">
            {status?.warnings?.map((warning, index) => (
              <div key={index} className="break-words">
                {translateMessage(warning)}
              </div>
            ))}
          </div>
        </div>
      )}

      {error && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{error}</span>
        </div>
      )}

      {compareError && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{tr("Failed to read for comparison: {compareError}", { compareError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void loadCompare()}>
            <IconRefresh size={12} />
            {tr("Retry")}
          </button>
        </div>
      )}

      {repairError && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{tr("Operation failed: {repairError}", { repairError })}</span>
        </div>
      )}

      {compareWarnings.length > 0 && (
        <div className="nx-alert nx-alert-info mb-3 flex items-start gap-2">
          <IconInfo size={13} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1 text-amber-300">
            {compareWarnings.map((warning, index) => (
              <div key={index} className="break-words">
                {translateMessage(warning)}
              </div>
            ))}
          </div>
        </div>
      )}

      <CompareDetails rows={compareRows} error={compareError !== null}
        onUndecryptableAction={compareContext ? (id, action) => void repairUndecryptable(id, action) : undefined}
        actionsBusy={repairBusy || compareBusy} />

      <div className="nx-alert nx-alert-info mt-3 flex items-start gap-2">
        <IconInfo size={14} className="mt-0.5 shrink-0" />
        <div>
          {tr("Terminal recordings are not synced by default; turn them on individually in \"Terminal history\". Turning off a content type keeps existing server copies; turning off sync for a single recording deletes its server copy and keeps the local one. Conflicts follow last-modified time, so keep device clocks accurate.")}
        </div>
      </div>
    </section>
  );
}

// ---------- Web: account sync ----------

interface LocalEntity {
  id: string;
  kind: SyncObjectKind;
  name: string;
  updatedAt: number;
  deletedAt: number | null;
  payload: unknown;
  payloadHash: string;
  payloadText?: string;
}

interface RemoteObject {
  id: string;
  kind: SyncObjectKind;
  name: string;
  updatedAt: number;
  deletedAt: number | null;
  seq: number;
  payloadHash: string;
  blobHash: string;
  plaintext: string;
}

interface RemoteState {
  objects: RemoteObject[];
  undecryptableIds: string[];
  undecryptableEntries: UndecryptableEntry[];
  ignored: SyncIgnoredCounts;
  head: string;
  maxSeq: number;
}

interface UndecryptableEntry {
  id: string;
  seq: number;
  blobHash: string;
}

const TRANSCRIPT_MAX_CONTENT_BYTES = 64 << 20;

// readTranscriptAll reads all content paginated by done/nextSeq; read failures throw explicitly and are never swallowed into an empty array.
async function readTranscriptAll(id: string): Promise<TranscriptChunk[]> {
  const chunks: TranscriptChunk[] = [];
  let afterSeq = 0;
  for (let page = 0; page < 10000; page++) {
    const read = await transcriptApi.read(id, afterSeq);
    chunks.push(...read.chunks);
    if (read.done) return chunks;
    if (read.nextSeq <= afterSeq) {
      throw new Error(tr("Reading session record {id} could not continue; try again", { id }));
    }
    afterSeq = read.nextSeq;
  }
  throw new Error(tr("Session record {id} exceeds the read limit", { id }));
}

interface TranscriptCacheEntry {
  fingerprint: string;
  entity?: LocalEntity;
  pending?: Promise<LocalEntity>;
}

const transcriptCaches = new WeakMap<Uint8Array, Map<string, TranscriptCacheEntry>>();

function transcriptFingerprint(t: TranscriptSummary): string {
  return JSON.stringify([
    t.id, t.sessionId, t.assetId, t.assetName, t.assetKind, t.startedAt, t.endedAt,
    t.bytes, t.chunks, t.truncated, t.contentOmitted === true,
  ]);
}

async function cachedTranscriptEntity(dek: Uint8Array, t: TranscriptSummary): Promise<LocalEntity> {
  let cache = transcriptCaches.get(dek);
  if (!cache) {
    cache = new Map<string, TranscriptCacheEntry>();
    transcriptCaches.set(dek, cache);
  }
  const fingerprint = transcriptFingerprint(t);
  const existing = cache.get(t.id);
  if (existing?.fingerprint === fingerprint) {
    if (existing.entity) return existing.entity;
    if (existing.pending) return existing.pending;
  }

  const pending: Promise<LocalEntity> = (async () => {
    let content: TranscriptChunk[] | null = null;
    // contentOmitted is used only with the real over-limit semantics (>64MiB is metadata-only); under the limit, everything must be paged in - multi-page content must not be marked complete.
    if (!t.contentOmitted && t.bytes > TRANSCRIPT_MAX_CONTENT_BYTES) {
      content = null;
    } else if (!t.contentOmitted) {
      content = await readTranscriptAll(t.id);
    }
    const payload = transcriptPayload(t, content);
    const payloadText = marshalSyncPayload(payload);
    return {
      id: t.id,
      kind: "transcript",
      name: tr("Session records of {assetName}", { assetName: t.assetName }),
      updatedAt: t.endedAt ?? t.startedAt,
      deletedAt: null,
      payload,
      payloadText,
      payloadHash: await objectPayloadHash(utf8Bytes(payloadText)),
    };
  })();
  cache.set(t.id, { fingerprint, pending });
  try {
    const entity = await pending;
    if (cache.get(t.id)?.pending === pending) cache.set(t.id, { fingerprint, entity });
    return entity;
  } catch (error) {
    if (cache.get(t.id)?.pending === pending) cache.delete(t.id);
    throw error;
  }
}

async function loadOptedInTranscripts(dek: Uint8Array): Promise<LocalEntity[]> {
  const hosts = await transcriptApi.hosts();
  const out: LocalEntity[] = [];
  for (const host of hosts) {
    const summaries = await transcriptApi.list(host.assetId);
    for (const t of summaries) {
      if (!t.syncOptIn || t.active || t.endedAt === null) continue;
      out.push(await cachedTranscriptEntity(dek, t));
    }
  }
  return out;
}

async function localTranscriptExists(id: string): Promise<boolean> {
  const hosts = await transcriptApi.hosts();
  for (const host of hosts) {
    if ((await transcriptApi.list(host.assetId)).some((transcript) => transcript.id === id)) return true;
  }
  return false;
}

interface LocalCollection {
  entities: LocalEntity[];
  warnings: string[];
}

const COLLECT_PAGE_LIMIT = 512;

async function collectAssetsAll(): Promise<SyncCollectAsset[]> {
  const out: SyncCollectAsset[] = [];
  let afterId: string | undefined;
  for (let page = 0; page < 10000; page++) {
    const result = await syncApi.collectAssets(true, afterId, COLLECT_PAGE_LIMIT);
    out.push(...result.assets);
    if (!result.hasMore) return out;
    if (!result.nextAfterId) throw new Error(tr("The assets were not fully read. Try again."));
    afterId = result.nextAfterId;
  }
  throw new Error(tr("The number of assets exceeds the read limit"));
}

async function collectTombstonesAll(): Promise<SyncCollectTombstone[]> {
  const out: SyncCollectTombstone[] = [];
  let afterId: string | undefined;
  for (let page = 0; page < 10000; page++) {
    const result = await syncApi.collectTombstones(afterId, COLLECT_PAGE_LIMIT);
    out.push(...result.tombstones);
    if (!result.hasMore) return out;
    if (!result.nextAfterId) throw new Error(tr("Deletion markers were not read completely; try again"));
    afterId = result.nextAfterId;
  }
  throw new Error(tr("The number of deletion markers exceeds the read limit"));
}

async function collectCredentialsAll(): Promise<SyncCollectCredential[]> {
  const out: SyncCollectCredential[] = [];
  let afterId: string | undefined;
  for (let page = 0; page < 10000; page++) {
    const result = await syncApi.collectCredentials(true, afterId, COLLECT_PAGE_LIMIT);
    out.push(...result.credentials);
    if (!result.hasMore) return out;
    if (!result.nextAfterId) throw new Error(tr("Credentials were not read completely; try again"));
    afterId = result.nextAfterId;
  }
  throw new Error(tr("The number of credentials exceeds the read limit"));
}

async function collectKnownHostsAll(): Promise<import("../../ipc/types").SyncCollectKnownHost[]> {
  const out: import("../../ipc/types").SyncCollectKnownHost[] = [];
  let afterId: string | undefined;
  for (let page = 0; page < 10000; page++) {
    const result = await syncApi.collectKnownHosts(afterId, COLLECT_PAGE_LIMIT);
    out.push(...result.knownHosts);
    if (!result.hasMore) return out;
    if (!result.nextAfterId) throw new Error(tr("Known hosts were not read completely. Try again"));
    afterId = result.nextAfterId;
  }
  throw new Error(tr("The number of known hosts exceeds the read limit"));
}

async function collectAIProfilesAll(): Promise<import("../../ipc/types").SyncCollectAIProfile[]> {
  const out: import("../../ipc/types").SyncCollectAIProfile[] = [];
  let afterId: string | undefined;
  for (let page = 0; page < 10000; page++) {
    const result = await syncApi.collectAIProfiles(true, afterId, COLLECT_PAGE_LIMIT);
    out.push(...result.profiles);
    if (!result.hasMore) return out;
    if (!result.nextAfterId) throw new Error(tr("The AI model profiles were not read completely. Try again."));
    afterId = result.nextAfterId;
  }
  throw new Error(tr("The number of AI model profiles exceeds the read limit"));
}

function credentialStateLabel(state: string): string {
  switch (state) {
    case "locked":
      return tr("Credential vault not unlocked");
    case "unavailable":
      return tr("Credential vault unavailable");
    case "error":
      return tr("Decryption failed");
    case "withheld":
      return tr("Plaintext not requested");
    default:
      return state;
  }
}

async function localEntity(
  id: string,
  kind: SyncObjectKind,
  name: string,
  updatedAt: number,
  deletedAt: number | null,
  payload: unknown,
): Promise<LocalEntity> {
  const payloadText = marshalSyncPayload(payload);
  return { id, kind, name, updatedAt, deletedAt, payload, payloadText, payloadHash: await objectPayloadHash(utf8Bytes(payloadText)) };
}

// loadLocalEntities collects the full local copy via the M141 collect RPC: soft-deleted assets, both tombstone kinds and credentials all enter the comparison,
// in the same order and keys as internal/sync collectLocalObjects (same ID: later write wins; newer live objects beat old tombstones; surviving transcripts go last).
// Credentials whose plaintext cannot be read (locked/unavailable/error) are explicitly recorded in warnings, never silently dropped.
// Optional sync kinds are collected per the account user's switches (default on): only enabled ones enter comparison and push;
// a profile apiKey withheld (locked/unavailable/error) likewise only records a warning; keyless profiles (apiKeySet=false) are unaffected by vault lock.
// OPT_IN_BY_KIND names the switch gating each optional kind and the tombstones targeting it.
const OPT_IN_BY_KIND: Partial<Record<string, keyof SyncKindOptIn>> = {
  known_host: "knownHost",
  ai_profile: "aiProfile",
  ai_permission: "aiPermission",
  ai_grant: "aiGrant",
  preference: "preferences",
  state_rule: "stateRules",
  skill: "skills",
  memory: "memory",
  cron: "cron",
  voice_profile: "voice",
  voice_preferences: "voice",
};

// GENERIC_COLLECT_KINDS are collected through sync_collect_kind_objects: the server returns each object's
// canonical payload, which is sealed as is so hashes and revisions match the desktop engine.
// SECRET_COLLECT_KINDS carry a key, which the server reveals only on request and with the vault unlocked.
const SECRET_COLLECT_KINDS = new Set<SyncObjectKind>(["voice_profile"]);
const GENERIC_COLLECT_KINDS: SyncObjectKind[] = ["state_rule", "skill", "memory", "cron", "snippet_steps", "voice_profile", "voice_preferences"];

function allKindOptIn(): SyncKindOptIn {
  const optIn = {} as SyncKindOptIn;
  for (const key of Object.values(OPT_IN_BY_KIND)) optIn[key as keyof SyncKindOptIn] = true;
  return optIn;
}

function kindAllowed(kind: string | undefined, optIn: SyncKindOptIn): boolean {
  const key = kind ? OPT_IN_BY_KIND[kind] : undefined;
  return key === undefined || !!optIn[key];
}

async function collectGenericEntities(optIn: SyncKindOptIn): Promise<{ entities: LocalEntity[]; warnings: string[] }> {
  const results = await Promise.all(
    GENERIC_COLLECT_KINDS.map((kind) =>
      kindAllowed(kind, optIn) ? syncApi.collectKindObjects(kind, SECRET_COLLECT_KINDS.has(kind)) : Promise.resolve({ objects: [], warnings: [] }),
    ),
  );
  const entities: LocalEntity[] = [];
  const warnings: string[] = [];
  for (const result of results) {
    warnings.push(...result.warnings);
    for (const o of result.objects) {
      // Like AI model profiles, an object whose key was not revealed is left out rather than pushed without it.
      if (o.secretSet && o.secretState !== "revealed") {
        warnings.push(tr("Voice input profile \"{name}\" was left out of this comparison and push: {reason}", { name: o.name, reason: credentialStateLabel(o.secretState ?? "") }));
        continue;
      }
      entities.push({
        id: o.id,
        kind: o.kind as SyncObjectKind,
        name: o.name,
        updatedAt: o.updatedAt,
        deletedAt: null,
        payload: JSON.parse(o.payload) as unknown,
        payloadText: o.payload,
        payloadHash: await objectPayloadHash(utf8Bytes(o.payload)),
      });
    }
  }
  return { entities, warnings };
}

async function loadLocalEntities(optIn: SyncKindOptIn, dek: Uint8Array): Promise<LocalCollection> {
  const warnings: string[] = [];
  const [groups, snippets, transcripts, assets, tombstones, credentials, knownHosts, aiProfiles, aiPermission, aiGrants, preferences, generic] = await Promise.all([
    assetApi.groupList(),
    assetApi.snippetList(),
    loadOptedInTranscripts(dek),
    collectAssetsAll(),
    collectTombstonesAll(),
    collectCredentialsAll(),
    optIn.knownHost ? collectKnownHostsAll() : Promise.resolve([]),
    optIn.aiProfile ? collectAIProfilesAll() : Promise.resolve([]),
    optIn.aiPermission ? syncApi.collectAIPermission() : Promise.resolve({ id: "", mode: "", dangerRules: [], updatedAt: 0, found: false }),
    optIn.aiGrant ? syncApi.collectAIGrants() : Promise.resolve({ grants: [], rules: [], modes: [] }),
    optIn.preferences ? syncApi.collectPreferences() : Promise.resolve([]),
    collectGenericEntities(optIn),
  ]);
  const byId = new Map<string, LocalEntity>();
  for (const g of groups) {
    byId.set(g.id, await localEntity(g.id, "group", g.name, g.updatedAt, null, groupPayload(g)));
  }
  for (const c of credentials) {
    if (c.secretState !== "revealed" || c.secret === undefined) {
      warnings.push(tr("Credential \"{name}\" was not included in this comparison and push: {reason}", { name: c.name, reason: credentialStateLabel(c.secretState) }));
      continue;
    }
    byId.set(c.id, await localEntity(c.id, "credential", c.name, c.updatedAt, null, credentialPayload(c)));
  }
  for (const s of snippets) {
    byId.set(s.id, await localEntity(s.id, "snippet", s.name, s.updatedAt, null, snippetPayload(s)));
  }
  for (const a of assets) {
    byId.set(a.id, await localEntity(a.id, "asset", a.name, a.updatedAt, a.deletedAt ?? null, collectAssetPayload(a)));
  }
  for (const k of knownHosts) {
    byId.set(k.id, await localEntity(k.id, "known_host", `${k.host}:${k.port}`, k.addedAt, null, knownHostPayload(k)));
  }
  for (const p of aiProfiles) {
    if (p.apiKeySet && (p.apiKeyState !== "revealed" || p.apiKey === undefined)) {
      warnings.push(tr("AI model profile \"{name}\" was left out of this comparison and push: {reason}", { name: p.name, reason: credentialStateLabel(p.apiKeyState) }));
      continue;
    }
    byId.set(p.id, await localEntity(p.id, "ai_profile", p.name, p.updatedAt, null, aiProfilePayload(p)));
  }
  if (aiPermission.found) {
    byId.set(aiPermission.id, await localEntity(aiPermission.id, "ai_permission", tr("Global AI permissions"), aiPermission.updatedAt, null, aiPermissionPayload(aiPermission)));
  }
  for (const g of aiGrants.grants) {
    byId.set(g.id, await localEntity(g.id, "ai_grant", g.deviceId, g.updatedAt, null, aiGrantDevicePayload(g)));
  }
  for (const r of aiGrants.rules) {
    const name = r.path ? `${r.deviceId} ${r.action} ${r.path}` : `${r.deviceId} ${r.action}`;
    byId.set(r.id, await localEntity(r.id, "ai_grant", name, r.updatedAt, null, aiGrantRulePayload(r)));
  }
  for (const m of aiGrants.modes) {
    byId.set(m.id, await localEntity(m.id, "ai_grant", `${m.deviceId} ${m.mode}`, m.updatedAt, null, aiGrantModePayload(m)));
  }
  for (const p of preferences) {
    if (p.warning) {
      warnings.push(translateMessage(p.warning));
      continue;
    }
    byId.set(p.id, await localEntity(p.id, "preference", p.key, p.updatedAt, null, preferencePayload(p)));
  }
  warnings.push(...generic.warnings);
  for (const entity of generic.entities) {
    byId.set(entity.id, entity);
  }
  for (const t of tombstones) {
    // Tombstones of disabled kinds stay out of comparison and push: disabled sync must not delete remote objects
    if (!kindAllowed(t.targetKind, optIn)) continue;
    const live = byId.get(t.id);
    if (live && revisionOf(live.updatedAt, live.deletedAt) > t.deletedAt) continue;
    const label = COMPARE_KIND_LABELS[t.targetKind] ?? t.targetKind;
    byId.set(t.id, await localEntity(t.id, "tombstone", `${label} ${t.id}`, t.deletedAt, t.deletedAt, tombstonePayload(t)));
  }
  for (const transcript of transcripts) {
    byId.set(transcript.id, transcript);
  }
  return { entities: [...byId.values()], warnings };
}

function revisionOf(updatedAt: number, deletedAt: number | null): number {
  return deletedAt !== null && deletedAt > updatedAt ? deletedAt : updatedAt;
}

// remoteKindVisible filters remote objects by opt-in: disabled kinds are neither applied nor compared;
// remote tombstones of optional kinds are likewise governed by their targetKind switch (disabled sync must not delete remote/local objects).
function remoteKindVisible(kind: SyncObjectKind, plaintext: string, optIn: SyncKindOptIn): boolean {
  if (kind === "tombstone") return kindAllowed((JSON.parse(plaintext) as { targetKind?: string }).targetKind, optIn);
  return kindAllowed(kind, optIn);
}

interface RemoteCache {
  head: string;
  objects: Map<string, RemoteObject>;
  undecryptableIds: string[];
  undecryptableEntries: UndecryptableEntry[];
}

const remoteCaches = new WeakMap<Uint8Array, RemoteCache>();

async function decodeRemoteObject(entry: { id: string; seq: number; blob_hash: string }, blob: string, dek: Uint8Array): Promise<RemoteObject> {
  const { kind, plaintext } = await tryOpenSyncObject(dek, base64ToBytes(blob), entry.id);
  const text = new TextDecoder().decode(plaintext);
  const payloadHash = await objectPayloadHash(plaintext);
  const base = {
    id: entry.id,
    kind,
    updatedAt: 0,
    deletedAt: null,
    seq: entry.seq,
    payloadHash,
    blobHash: entry.blob_hash,
    plaintext: text,
  };
  if (kind === "tombstone") {
    const t = JSON.parse(text) as { targetKind?: string; deletedAt?: number };
    return { ...base, name: entry.id, updatedAt: t.deletedAt ?? 0, deletedAt: t.deletedAt ?? 0 };
  }
  if (kind === "transcript") {
    const t = JSON.parse(text) as { assetName?: string; endedAt?: number };
    return { ...base, name: t.assetName ? tr("Session records of {assetName}", { assetName: t.assetName }) : entry.id, updatedAt: t.endedAt ?? 0 };
  }
  if (kind === "known_host") {
    const k = JSON.parse(text) as { host?: string; port?: number; addedAt?: number };
    return { ...base, name: k.host ? `${k.host}:${k.port}` : entry.id, updatedAt: k.addedAt ?? 0 };
  }
  if (kind === "ai_grant") {
    const g = JSON.parse(text) as { deviceId?: string; action?: string; path?: string; mode?: string; updatedAt?: number };
    const name = g.deviceId
      ? g.action
        ? `${g.deviceId} ${g.action}${g.path ? ` ${g.path}` : ""}`
        : g.mode
          ? `${g.deviceId} ${g.mode}`
          : g.deviceId
      : entry.id;
    return { ...base, name, updatedAt: g.updatedAt ?? 0 };
  }
  if (kind === "cron") {
    const c = JSON.parse(text) as { name?: string; prompt?: string; updatedAt?: number };
    return { ...base, name: c.name || c.prompt || entry.id, updatedAt: c.updatedAt ?? 0 };
  }
  if (kind === "memory") {
    const m = JSON.parse(text) as { topic?: string; updatedAt?: number };
    return { ...base, name: m.topic || entry.id, updatedAt: m.updatedAt ?? 0 };
  }
  const p = JSON.parse(text) as { name?: string; updatedAt?: number; deletedAt?: number };
  return { ...base, name: p.name ?? entry.id, updatedAt: p.updatedAt ?? 0, deletedAt: p.deletedAt ?? null };
}

function ignoredCounts(objects: Iterable<RemoteObject>, optIn: SyncKindOptIn): SyncIgnoredCounts {
  const counts: SyncIgnoredCounts = {};
  for (const { kind } of objects) {
    const key = OPT_IN_BY_KIND[kind];
    if (key && !optIn[key]) counts[key] = (counts[key] ?? 0) + 1;
  }
  return counts;
}

type SyncIds = Awaited<ReturnType<typeof syncV2Api.ids>>;

async function loadRemoteObjects(dek: Uint8Array, optIn: SyncKindOptIn, idsOverride?: SyncIds): Promise<RemoteState> {
  const cache = remoteCaches.get(dek);
  const previous = cache?.objects ?? new Map<string, RemoteObject>();
  let ids = idsOverride ?? await syncV2Api.ids(cache?.head || undefined);
  // A failed object has no cached plaintext. Fetch the full index so it can be retried on refresh.
  if (ids.unchanged && cache?.undecryptableIds.length) ids = await syncV2Api.ids();
  if (ids.unchanged && cache) {
    const objects = [...cache.objects.values()].filter((object) => remoteKindVisible(object.kind, object.plaintext, optIn));
    return { objects, undecryptableIds: cache.undecryptableIds, undecryptableEntries: cache.undecryptableEntries, ignored: ignoredCounts(cache.objects.values(), optIn), head: ids.head, maxSeq: ids.max_seq };
  }

  const next = new Map<string, RemoteObject>();
  const pending: { id: string; seq: number; blob_hash: string }[] = [];
  for (const entry of ids.entries ?? []) {
    const existing = previous.get(entry.id);
    if (existing && existing.blobHash === entry.blob_hash) {
      next.set(entry.id, existing);
    } else {
      pending.push(entry);
    }
  }

  const undecryptableIds: string[] = [];
  const undecryptableEntries: UndecryptableEntry[] = [];
  for (let offset = 0; offset < pending.length; offset += 256) {
    const batch = pending.slice(offset, offset + 256);
    const page = await syncV2Api.pull(ids.max_seq, batch.map((entry) => entry.id));
    if (page.head !== ids.head) throw new Error(tr("The server data changed while it was being read. Try reading the comparison again."));
    const pulled = new Map(page.objects.map((object) => [object.id, object]));
    for (const entry of batch) {
      let wire = pulled.get(entry.id);
      if (!wire) {
        // A batch may exceed the response byte budget. A single ID is always
        // returned even when its blob is larger than that budget.
        const single = await syncV2Api.pull(ids.max_seq, [entry.id]);
        if (single.head !== ids.head) throw new Error(tr("The server data changed while it was being read. Try reading the comparison again."));
        wire = single.objects.find((object) => object.id === entry.id);
      }
      if (!wire || wire.seq !== entry.seq) {
        throw new Error(tr("Server data {id} was not returned according to the sync manifest. Try reading the comparison again.", { id: entry.id }));
      }
      try {
        const object = await decodeRemoteObject(entry, wire.blob, dek);
        next.set(entry.id, object);
      } catch (e) {
        if (!(e instanceof CryptoError && e.code === "decrypt")) throw e;
        undecryptableIds.push(entry.id);
        undecryptableEntries.push({ id: entry.id, seq: entry.seq, blobHash: entry.blob_hash });
      }
    }
  }
  remoteCaches.set(dek, { head: ids.head, objects: next, undecryptableIds, undecryptableEntries });
  const objects = [...next.values()].filter((object) => remoteKindVisible(object.kind, object.plaintext, optIn));
  return { objects, undecryptableIds, undecryptableEntries, ignored: ignoredCounts(next.values(), optIn), head: ids.head, maxSeq: ids.max_seq };
}

type RowState = "local-only" | "remote-only" | "same" | "local-newer" | "remote-newer" | "local-deleted" | "remote-deleted" | "remote-undecryptable";

interface Row {
  id: string;
  name: string;
  kind: SyncObjectKind | "";
  state: RowState;
  hasLocalRepairCopy?: boolean;
  undecryptableEntry?: UndecryptableEntry;
  local?: LocalEntity;
  remote?: RemoteObject;
}

// An unreadable cloud object needs explicit user confirmation; automatic sync must not treat it as absent.
// Other local-only objects and local winners (including revision ties broken by payload hash) can be pushed.
function computeWinners(local: LocalEntity[], remote: RemoteObject[], undecryptableIds: string[]): LocalEntity[] {
  const remoteById = new Map(remote.map((r) => [r.id, r]));
  const protectedIds = new Set(undecryptableIds);
  return local.filter((e) => {
    if (protectedIds.has(e.id)) return false;
    const r = remoteById.get(e.id);
    return r === undefined || localWins(e, r);
  });
}

// sealAll encrypts winner objects into wire form in kind dependency order (aligned with Go objectKindRank:
// AI permissions, AI grants, preferences and the other optional kinds rank before plain tombstones, transcripts still go last).
async function sealAll(dek: Uint8Array, list: LocalEntity[]): Promise<{ id: string; blob: string }[]> {
  const rank = (k: SyncObjectKind) => {
    switch (k) {
      case "group": return 0;
      case "credential": return 1;
      case "snippet": return 2;
      case "asset": return 3;
      case "known_host": return 4;
      case "ai_profile": return 5;
      case "ai_permission": return 6;
      case "ai_grant": return 7;
      case "preference": return 8;
      case "state_rule": return 9;
      case "skill": return 11;
      case "memory": return 12;
      case "cron": return 13;
      case "tombstone": return 14;
      case "transcript": return 15;
      case "snippet_steps": return 16;
      case "voice_profile": return 17;
      case "voice_preferences": return 18;
      default: return 19;
    }
  };
  const ordered = [...list].sort((a, b) => rank(a.kind) - rank(b.kind) || a.id.localeCompare(b.id));
  const objects: { id: string; blob: string }[] = [];
  for (const e of ordered) {
    const blob = await sealSyncObjectWire(dek, utf8Bytes(e.payloadText ?? marshalSyncPayload(e.payload)), e.id, e.kind);
    objects.push({ id: e.id, blob: bytesToBase64(blob) });
  }
  return objects;
}

// localWins replicates the LWW ruling of M117 merge.go: the higher revision wins; ties break by payload sha256 lexicographic order.
// With identical payloads (same hash), the local side needs no push (overwriting identical content).
function localWins(l: LocalEntity, r: RemoteObject): boolean {
  if (l.payloadHash === r.payloadHash) return false;
  if (l.kind === "transcript") return transcriptLocalWins(l, r);
  const lr = revisionOf(l.updatedAt, l.deletedAt);
  const rr = revisionOf(r.updatedAt, r.deletedAt);
  if (lr !== rr) return lr > rr;
  if (l.kind === r.kind && (l.kind === "group" || l.kind === "asset" || l.kind === "snippet")) {
    const text = l.payloadText ?? marshalSyncPayload(l.payload);
    if (lacksReferences(r.plaintext, text)) return false;
    // The backend keeps the complete copy and gives it a newer time. Pushed at the same time, it would lose to an
    // older device whose copy has the higher hash, and come back stripped.
    if (lacksReferences(text, r.plaintext)) return false;
  }
  return l.payloadHash > r.payloadHash;
}

// transcriptLocalWins rules by transcript endedAt/immutability and content-completion semantics: complete content beats the omitted version
// (when local is omitted and the cloud is complete, the remote wins and application completes it); otherwise compare by endedAt, ties broken by payload hash.
function transcriptLocalWins(l: LocalEntity, r: RemoteObject): boolean {
  const lp = l.payload as { contentOmitted?: boolean; endedAt?: number };
  const rp = JSON.parse(r.plaintext) as { contentOmitted?: boolean; endedAt?: number };
  const lFull = lp.contentOmitted !== true;
  const rFull = rp.contentOmitted !== true;
  if (lFull !== rFull) return lFull;
  const le = lp.endedAt ?? 0;
  const re = rp.endedAt ?? 0;
  if (le !== re) return le > re;
  return l.payloadHash > r.payloadHash;
}

function buildRows(local: LocalEntity[], remote: RemoteObject[], undecryptableIds: string[], undecryptableEntries: UndecryptableEntry[]): Row[] {
  const remoteById = new Map(remote.map((r) => [r.id, r]));
  const undecryptable = new Set(undecryptableIds);
  const undecryptableById = new Map(undecryptableEntries.map((entry) => [entry.id, entry]));
  const rows: Row[] = [];
  for (const l of local) {
    if (undecryptable.has(l.id)) {
      rows.push({ id: l.id, name: l.name, kind: l.kind, state: "remote-undecryptable", local: l, hasLocalRepairCopy: true, undecryptableEntry: undecryptableById.get(l.id) });
      undecryptable.delete(l.id);
      continue;
    }
    const r = remoteById.get(l.id);
    if (!r) {
      rows.push({ id: l.id, name: l.name, kind: l.kind, state: l.deletedAt !== null ? "local-deleted" : "local-only", local: l });
      continue;
    }
    remoteById.delete(l.id);
    const wins = localWins(l, r);
    let state: RowState;
    if (l.payloadHash === r.payloadHash) {
      state = "same";
    } else if (r.kind === "tombstone" || r.deletedAt !== null) {
      state = wins ? "local-newer" : "remote-deleted";
    } else if (l.deletedAt !== null) {
      state = wins ? "local-deleted" : "remote-newer";
    } else {
      state = wins ? "local-newer" : "remote-newer";
    }
    rows.push({ id: l.id, name: l.name, kind: l.kind, state, local: l, remote: r });
  }
  for (const r of remoteById.values()) {
    rows.push({ id: r.id, name: r.name, kind: r.kind, state: r.kind === "tombstone" || r.deletedAt !== null ? "remote-deleted" : "remote-only", remote: r });
  }
  for (const id of undecryptable) {
    rows.push({ id, name: id, kind: "", state: "remote-undecryptable", undecryptableEntry: undecryptableById.get(id) });
  }
  const rank = (s: RowState) => (s === "same" ? 1 : 0);
  return rows.sort((a, b) => rank(a.state) - rank(b.state) || a.name.localeCompare(b.name));
}

export { WEB_SYNC_ERROR_EVENT, WEB_SYNC_REQUEST_EVENT, WEB_SYNC_RESULT_EVENT };

interface Snapshot {
  local: LocalEntity[];
  remote: RemoteObject[];
  undecryptableIds: string[];
  undecryptableEntries: UndecryptableEntry[];
  warnings: string[];
  ignored: SyncIgnoredCounts;
  head: string;
  maxSeq: number;
}

// Re-read the current cloud object before a manual repair. A stale compare row must never
// overwrite an object that another device has since repaired or replaced.
async function currentUndecryptableObject(expected: UndecryptableEntry, dek: Uint8Array): Promise<{ head: string; blobHash: string }> {
  const ids = await syncV2Api.ids();
  const entry = ids.entries?.find((candidate) => candidate.id === expected.id);
  if (!entry) throw new Error(tr("The server data no longer exists. Try reading the comparison again."));
  if (entry.seq !== expected.seq || entry.blob_hash !== expected.blobHash) {
    throw new Error(tr("The server data changed after the comparison. Refresh the comparison."));
  }
  const pulled = await syncV2Api.pull(ids.max_seq, [expected.id]);
  const wire = pulled.objects.find((candidate) => candidate.id === expected.id);
  if (pulled.head !== ids.head || !wire || wire.seq !== entry.seq) {
    throw new Error(tr("The server data changed during the check. Try reading the comparison again."));
  }
  try {
    await decodeRemoteObject(entry, wire.blob, dek);
  } catch (error) {
    if (!(error instanceof CryptoError && error.code === "decrypt")) throw error;
    return { head: ids.head, blobHash: entry.blob_hash };
  }
  throw new Error(tr("The server data can now be read. Refresh the comparison before acting."));
}

export interface WebSyncResult extends Snapshot {
  applied: number;
  pushed: number;
  lastSuccessAt: number;
}

function snapshotFromParts(local: LocalCollection, remote: RemoteState): Snapshot {
  return {
    local: local.entities,
    remote: remote.objects,
    undecryptableIds: remote.undecryptableIds,
    undecryptableEntries: remote.undecryptableEntries,
    warnings: [...local.warnings, ...remote.undecryptableIds.map((id) =>
      local.entities.some((entity) => entity.id === id)
        ? tr("Server data {id} failed to decrypt, so automatic overwrite was skipped. In the comparison details, you can manually confirm repairing it with this device's copy that has the same ID.", { id })
        : tr("Server data {id} failed to decrypt and was skipped. No local copy with the same ID: retry reading or clear the server copy in comparison details, or re-sync from a device that holds the right data key", { id }))],
    ignored: remote.ignored,
    head: remote.head,
    maxSeq: remote.maxSeq,
  };
}

function remoteStateFromSnapshot(snapshot: Snapshot): RemoteState {
  return {
    objects: snapshot.remote,
    undecryptableIds: snapshot.undecryptableIds,
    undecryptableEntries: snapshot.undecryptableEntries,
    ignored: snapshot.ignored,
    head: snapshot.head,
    maxSeq: snapshot.maxSeq,
  };
}

async function loadSnapshot(dek: Uint8Array, optIn: SyncKindOptIn, idsOverride?: SyncIds): Promise<Snapshot> {
  const [local, remote] = await Promise.all([loadLocalEntities(optIn, dek), loadRemoteObjects(dek, optIn, idsOverride)]);
  return snapshotFromParts(local, remote);
}

// The server merges these lists on apply and raises the revision when the result is worth sending back.
function isMergedPreference(r: { kind: string; id: string }): boolean {
  return r.kind === "preference" && MERGED_PREFERENCE_KEYS.some((key) => r.id === `preference:${key}`);
}

const MERGED_LIST_PREFERENCE_KEYS = [
  "terminal.quickCommands",
  "workspace.layoutTemplates",
  "terminal.keywordHighlights",
  "appearance.terminalCustomSchemes",
];

// The server merges concurrent field and list edits on apply when it holds a merge base for the object.
function isFieldMergedObject(r: { kind: string; id: string }): boolean {
  if (r.kind === "group" || r.kind === "asset" || r.kind === "snippet" || r.kind === "snippet_steps") return true;
  if (r.kind === "preference") return MERGED_LIST_PREFERENCE_KEYS.some((key) => r.id === `preference:${key}`);
  return false;
}

function computeApplySet(local: LocalEntity[], remote: RemoteObject[]): RemoteObject[] {
  return orderApplySet(remote.filter((r) => {
    const l = local.find((entity) => entity.id === r.id);
    if (!l) return true;
    if (l.payloadHash === r.payloadHash) return false;
    return isMergedPreference(r) || isFieldMergedObject(r) || !localWins(l, r);
  }));
}

// orderApplySet puts the objects others reference ahead of them: the set is applied in batches, and a group or
// asset applied before its credential has the reference cleared, which a later push would send back to the cloud.
export function orderApplySet<T extends { kind: string }>(objects: T[]): T[] {
  const rank = (kind: string) => (kind === "credential" ? 0 : kind === "group" ? 1 : kind === "asset" ? 2 : kind === "snippet_steps" || kind === "tombstone" ? 4 : 3);
  return objects
    .map((object, index) => ({ object, index }))
    .sort((a, b) => rank(a.object.kind) - rank(b.object.kind) || a.index - b.index)
    .map(({ object }) => object);
}

async function optInMatches(optIn: SyncKindOptIn, shouldContinue: () => boolean): Promise<boolean> {
  if (!shouldContinue()) return false;
  const current = await syncApi.kindOptInGet();
  const keys = new Set([...Object.values(OPT_IN_BY_KIND)] as (keyof SyncKindOptIn)[]);
  return [...keys].every((key) => !!current[key] === !!optIn[key]) && shouldContinue();
}

export async function runWebSync(
  dek: Uint8Array,
  optIn: SyncKindOptIn,
  shouldContinue: () => boolean = () => true,
): Promise<WebSyncResult | null> {
  let localWarnings: string[] = [];
  const [initialLocal, initialRemote] = await Promise.all([
    loadLocalEntities(optIn, dek),
    loadRemoteObjects(dek, optIn),
  ]);
  localWarnings = initialLocal.warnings;
  let snapshot = snapshotFromParts(initialLocal, initialRemote);
  const operationWarnings: string[] = [];
  const reloadLocal = async () => {
    const local = await loadLocalEntities(optIn, dek);
    localWarnings = local.warnings;
    snapshot = snapshotFromParts(local, remoteStateFromSnapshot(snapshot));
  };
  const reloadRemote = async (idsOverride?: SyncIds) => {
    const remote = await loadRemoteObjects(dek, optIn, idsOverride);
    snapshot = snapshotFromParts({ entities: snapshot.local, warnings: localWarnings }, remote);
  };
  if (!(await optInMatches(optIn, shouldContinue))) return null;

  const applySet = computeApplySet(snapshot.local, snapshot.remote);
  let applied = 0;
  // Lists of a newer version that could not be merged: pushing the local list would drop what they hold.
  const unread = new Set<string>();
  const winnersNow = () => computeWinners(snapshot.local, snapshot.remote, snapshot.undecryptableIds).filter((object) => !unread.has(object.id));
  for (let i = 0; i < applySet.length; i += 256) {
    if (!(await optInMatches(optIn, shouldContinue))) return null;
    const result = await syncApi.applyObjects(
      applySet.slice(i, i + 256).map((r) => {
        const payload = JSON.parse(r.plaintext) as import("../../ipc/types").JsonValue;
        return isFieldMergedObject(r)
          ? { id: r.id, kind: r.kind, payload, blobHash: r.blobHash }
          : { id: r.id, kind: r.kind, payload };
      }),
    );
    applied += result.applied;
    for (const object of result.objects) {
      if (object.warning) operationWarnings.push(`${object.id}: ${translateMessage(object.warning)}`);
      if (object.result === "skipped" && object.warning && isMergedPreference(object)) unread.add(object.id);
    }
  }
  // Applying changes only the local replica; the cloud head and objects are unchanged.
  if (applySet.length > 0) await reloadLocal();
  if (!(await optInMatches(optIn, shouldContinue))) return null;

  let winners = winnersNow();
  let pushed = 0;
  if (winners.length > 0) {
    const fresh = await syncV2Api.ids();
    if (!(await optInMatches(optIn, shouldContinue))) return null;
    if (fresh.head !== snapshot.head) {
      await reloadRemote(fresh);
      winners = winnersNow();
    }
    if (winners.length > 0) {
      let response: Awaited<ReturnType<typeof syncV2Api.push>>;
      let remoteRefreshed = false;
      try {
        response = await syncV2Api.push(snapshot.head, await sealAll(dek, winners));
      } catch (e) {
        if (!(e instanceof AuthApiError && e.status === 409)) throw e;
        const latest = await syncV2Api.ids();
        await reloadRemote(latest);
        winners = winnersNow();
        if (winners.length === 0) return { ...snapshot, applied, pushed: 0, lastSuccessAt: Date.now() };
        if (!(await optInMatches(optIn, shouldContinue))) return null;
        response = await syncV2Api.push(snapshot.head, await sealAll(dek, winners));
      }
      if (response.applied === 0 && response.skipped === 0) {
        const latest = await syncV2Api.ids();
        await reloadRemote(latest);
        remoteRefreshed = true;
        winners = winnersNow();
        if (winners.length > 0) {
          if (!(await optInMatches(optIn, shouldContinue))) return null;
          response = await syncV2Api.push(snapshot.head, await sealAll(dek, winners));
          remoteRefreshed = false;
        }
      }
      pushed = response.applied;
      // A successful push changes only the cloud; retain the local collection and refresh remote state.
      if (!remoteRefreshed) await reloadRemote();
      const mergedPushed = winners.filter(isFieldMergedObject);
      if (pushed > 0 && mergedPushed.length > 0 && typeof syncApi.recordBases === "function") {
        const remoteById = new Map(snapshot.remote.map((r) => [r.id, r]));
        for (let i = 0; i < mergedPushed.length; i += 256) {
          await syncApi.recordBases(
            mergedPushed.slice(i, i + 256).map((e) => ({
              id: e.id,
              kind: e.kind as import("../../ipc/types").SyncApplyObjectKind,
              payload: e.payload as import("../../ipc/types").JsonValue,
              blobHash: remoteById.get(e.id)?.blobHash,
            })),
          );
        }
      }
    }
  }
  return { ...snapshot, warnings: [...new Set([...snapshot.warnings, ...operationWarnings])], applied, pushed, lastSuccessAt: Date.now() };
}

function WebSyncConsole() {
  const user = useAuth((s) => s.user);
  const dek = useAuth((s) => s.dek);

  // The whole card renders nothing when logged out: the settings page has only one login entry in AuthCard "account"; no duplicate login button in the sync card.
  if (!user) return null;
  if (!dek) return <UnlockDEKCard />;
  return <CompareConsole />;
}

function UnlockDEKCard() {
  const unlockDEK = useAuth((s) => s.unlockDEK);
  const error = useAuth((s) => s.error);
  const clearError = useAuth((s) => s.clearError);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  const submit = async () => {
    setFormError(null);
    clearError();
    setBusy(true);
    try {
      await unlockDEK(password);
      setPassword("");
    } catch (e) {
      setFormError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconLock size={15} className="text-neutral-400" />
        <span className="nx-card-title">{tr("Unlock data key")}</span>
      </div>
      <p className="nx-hint mb-3">
        {tr("Enter your account password to unlock the data key on this machine (takes a few seconds). The key never leaves this machine.")}
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <div className="min-w-0 max-w-[280px] flex-1">
          <SecretInput
            kind="password"
            placeholder={tr("Account password")}
            value={password}
            autoComplete="current-password"
            onChange={setPassword}
            onKeyDown={(e) => {
              if (e.key === "Enter" && password && !busy && !isImeKeyEvent(e)) void submit();
            }}
          />
        </div>
        <button className="nx-btn nx-btn-primary" disabled={busy || !password} onClick={() => void submit()}>
          {busy ? tr("Unlocking…") : tr("Unlock")}
        </button>
      </div>
      {formError && (
        <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span>{formError}</span>
        </div>
      )}
      {!formError && error && (
        <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span>{describeError(error)}</span>
        </div>
      )}
    </section>
  );
}

function CompareConsole() {
  const dek = useAuth((s) => s.dek)!;
  const [local, setLocal] = useState<LocalEntity[] | null>(null);
  const [remote, setRemote] = useState<RemoteObject[] | null>(null);
  const [undecryptableIds, setUndecryptableIds] = useState<string[]>([]);
  const [undecryptableEntries, setUndecryptableEntries] = useState<UndecryptableEntry[]>([]);
  const [collectWarnings, setCollectWarnings] = useState<string[]>([]);
  const [ignored, setIgnored] = useState<SyncIgnoredCounts>({});
  const [refreshBusy, setRefreshBusy] = useState(false);
  const [repairBusyId, setRepairBusyId] = useState<string | null>(null);
  const [optInBusy, setOptInBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [repairError, setRepairError] = useState<string | null>(null);
  const [kindOptIn, setKindOptIn] = useState<SyncKindOptIn | null>(null);
  const [lastSuccessAt, setLastSuccessAt] = useState<number | null>(null);
  const optInEpochRef = useRef(0);
  const loadSeqRef = useRef(0);
  const repairBusyRef = useRef(false);
  const kindOptInRef = useRef<SyncKindOptIn | null>(null);

  const load = useCallback((view: SyncKindOptIn, epoch: number) => {
    const seq = ++loadSeqRef.current;
    setRefreshBusy(true);
    setError(null);
    return loadSnapshot(dek, view)
      .then((snapshot) => {
        if (seq !== loadSeqRef.current || epoch !== optInEpochRef.current) return;
        setLocal(snapshot.local);
        setRemote(snapshot.remote);
        setUndecryptableIds(snapshot.undecryptableIds);
        setUndecryptableEntries(snapshot.undecryptableEntries);
        setCollectWarnings(snapshot.warnings);
        setIgnored(snapshot.ignored);
      })
      .catch((e: unknown) => {
        if (seq === loadSeqRef.current && epoch === optInEpochRef.current) setError(describeError(e));
      })
      .finally(() => {
        if (seq === loadSeqRef.current) setRefreshBusy(false);
      });
  }, [dek]);

  useEffect(() => {
    let cancelled = false;
    const epoch = optInEpochRef.current;
    setRefreshBusy(true);
    Promise.resolve()
      .then(() => syncApi.kindOptInGet())
      .then((view) => {
        if (cancelled || epoch !== optInEpochRef.current) return;
        kindOptInRef.current = view;
        setKindOptIn(view);
        void load(view, epoch);
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(describeError(e));
      });

    const onResult = (event: Event) => {
      const result = (event as CustomEvent<WebSyncResult>).detail;
      setLocal(result.local);
      setRemote(result.remote);
      setUndecryptableIds(result.undecryptableIds);
      setUndecryptableEntries(result.undecryptableEntries);
      setCollectWarnings(result.warnings);
      setIgnored(result.ignored);
      setLastSuccessAt(result.lastSuccessAt);
      setError(null);
      setRepairError(null);
    };
    const onError = (event: Event) => {
      setError(describeError((event as CustomEvent<unknown>).detail));
    };
    window.addEventListener(WEB_SYNC_RESULT_EVENT, onResult);
    window.addEventListener(WEB_SYNC_ERROR_EVENT, onError);
    return () => {
      cancelled = true;
      loadSeqRef.current += 1;
      window.removeEventListener(WEB_SYNC_RESULT_EVENT, onResult);
      window.removeEventListener(WEB_SYNC_ERROR_EVENT, onError);
    };
  }, [load]);

  const rows = useMemo(() => (local && remote ? buildRows(local, remote, undecryptableIds, undecryptableEntries) : null), [local, remote, undecryptableIds, undecryptableEntries]);

  const repairUndecryptable = async (id: string, action: UndecryptableAction) => {
    if (repairBusyRef.current || refreshBusy) return;
    const view = kindOptInRef.current;
    if (!view) return;
    const epoch = optInEpochRef.current;
    const userID = useAuth.getState().user?.id;
    const stillCurrent = () => epoch === optInEpochRef.current &&
      useAuth.getState().user?.id === userID && useAuth.getState().dek === dek;
    repairBusyRef.current = true;
    setRepairBusyId(id);
    setRepairError(null);
    try {
      if (action === "retry") {
        await load(view, epoch);
        return;
      }
      const row = rows?.find((candidate) => candidate.id === id && candidate.state === "remote-undecryptable");
      if (!row) throw new Error(tr("The comparison result has changed. Try reading it again"));
      if (!row.undecryptableEntry) throw new Error(tr("The comparison result is missing the server version. Refresh the comparison"));
      if (action === "restore-local") {
        if (!row.local) throw new Error(tr("This device no longer has a copy with the same ID. Try reading again."));
        const { ask } = await import("../../ui/dialogs");
        if (!(await ask(tr("Overwrite the undecryptable data on the server with the local \"{name}\"? This replaces the existing ciphertext on the server.", { name: row.name }), {
          title: tr("Repair server data with this device's copy"), kind: "warning",
        }))) return;
        if (!stillCurrent()) return reportAccountChanged();
        const localNow = await loadLocalEntities(view, dek);
        const replacement = localNow.entities.find((entity) => entity.id === id);
        if (!replacement) throw new Error(tr("The local copy with the same ID no longer exists. Try reading again."));
        if (replacement.id !== row.local.id || replacement.kind !== row.local.kind ||
          replacement.payloadHash !== row.local.payloadHash || replacement.deletedAt !== row.local.deletedAt ||
          replacement.updatedAt !== row.local.updatedAt) {
          throw new Error(tr("The local copy changed after the comparison. Refresh the comparison."));
        }
        const cloud = await currentUndecryptableObject(row.undecryptableEntry, dek);
        if (!stillCurrent()) return reportAccountChanged();
        const objects = await sealAll(dek, [replacement]);
        if (!stillCurrent()) return reportAccountChanged();
        if (!(await optInMatches(view, stillCurrent))) throw new Error(tr("The content type settings have changed; refresh the comparison"));
        const response = await syncV2Api.push(cloud.head, objects);
        if (response.applied !== 1) throw new Error(tr("The server did not confirm the repair. Try reading the comparison again."));
        remoteCaches.delete(dek);
        await load(view, epoch);
        return;
      }
      if (row.local) throw new Error(tr("This device has a copy with the same ID. Retry reading first and choose to repair from this device."));
      const { ask } = await import("../../ui/dialogs");
      if (!(await ask(tr("No usable local data {id} in this comparison. Clear this undecryptable server copy of unknown type? If another device still holds an old local copy, a later sync may upload it again.", { id }), {
        title: tr("Clear the server copy that cannot be decrypted"), kind: "warning",
      }))) return;
      if (!stillCurrent()) return reportAccountChanged();
      const localNow = await loadLocalEntities(allKindOptIn(), dek);
      if (localNow.warnings.length > 0) {
        throw new Error(tr("Local content was not read completely. Unlock the credential vault or fix the read errors, then refresh the comparison."));
      }
      if (localNow.entities.some((entity) => entity.id === id)) {
        throw new Error(tr("This device now has a copy with the same ID. Retry reading and choose to repair from this device."));
      }
      if (await localTranscriptExists(id)) {
        throw new Error(tr("This device now has a session record with the same ID. Check that record's sync settings first."));
      }
      const cloud = await currentUndecryptableObject(row.undecryptableEntry, dek);
      if (!stillCurrent()) return reportAccountChanged();
      if (!(await optInMatches(view, stillCurrent))) throw new Error(tr("The content type settings have changed; refresh the comparison"));
      const response = await syncV2Api.deleteObject(cloud.head, id, cloud.blobHash);
      if (!response.deleted) throw new Error(tr("The server did not confirm the clear. Try reading the comparison again."));
      remoteCaches.delete(dek);
      await load(view, epoch);
    } catch (cause) {
      if (stillCurrent()) {
        setRepairError(cause instanceof AuthApiError && cause.status === 409
          ? tr("The server data has changed. Read it again before trying the action.")
          : describeError(cause));
      }
    } finally {
      repairBusyRef.current = false;
      setRepairBusyId(null);
    }
  };

  const updateKindOptIn = async (patch: Partial<SyncKindOptIn>) => {
    if (patch.cron === false && !(await confirmCronSyncOff())) return;
    const epoch = ++optInEpochRef.current;
    setOptInBusy(true);
    setRefreshBusy(true);
    // The previous comparison stays on screen until the reload replaces it: emptying it here collapses the page
    // below the switches and the browser clamps the scroll position to the top. The repair actions stay disabled
    // while refreshBusy is set.
    setError(null);
    setRepairError(null);
    try {
      const next = await syncApi.kindOptInSet(patch);
      if (epoch !== optInEpochRef.current) return;
      kindOptInRef.current = next;
      setKindOptIn(next);
      await load(next, epoch);
      window.dispatchEvent(new Event(WEB_SYNC_REQUEST_EVENT));
    } catch (e) {
      if (epoch === optInEpochRef.current) {
        setError(describeError(e));
        const current = kindOptInRef.current;
        if (current) await load(current, epoch);
      }
    } finally {
      if (epoch === optInEpochRef.current) setOptInBusy(false);
    }
  };

  const winners = useMemo(() => {
    if (!local || !remote) return [];
    return computeWinners(local, remote, undecryptableIds);
  }, [local, remote, undecryptableIds]);

  const applySet = useMemo(() => {
    if (!local || !remote) return [];
    return computeApplySet(local, remote);
  }, [local, remote]);


  const pushCount = winners.length;

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconServer size={15} className="text-neutral-400" />
        <span className="nx-card-title">{SYNC_CONSOLE_TITLE}</span>
        <span className="nx-badge nx-badge-green">{SYNC_AUTO_BADGE}</span>
        <span className="nx-hint">{remote ? tr("{count} items on the server", { count: remote.length + undecryptableIds.length }) : tr("Loading the items on the server…")}</span>
        <div className="nx-spacer" />
        <span className="nx-hint">{SYNC_INTERVAL_LABEL}</span>
        <button className="nx-btn nx-btn-outline nx-btn-sm" disabled={refreshBusy || repairBusyId !== null || !kindOptIn}
          onClick={() => {
            const view = kindOptInRef.current;
            if (view) void load(view, optInEpochRef.current);
          }}>
          <IconRefresh size={12} className={refreshBusy ? "animate-spin" : ""} />
          {tr("Refresh comparison")}
        </button>
      </div>

      <p className="nx-hint mb-3">
        {joinSentences([
          SYNC_MERGE_GUIDE,
          ...(lastSuccessAt !== null ? [tr("Last sync: {value}.", { value: formatTime(lastSuccessAt) })] : []),
          refreshBusy ? tr("Reading data from this device and the server…") : tr("{length} to apply, {pushCount} to push.", { length: applySet.length, pushCount }),
        ])}
      </p>

      {kindOptIn && <SyncOptInSection value={kindOptIn} busy={optInBusy} onChange={(patch) => void updateKindOptIn(patch)} />}
      {kindOptIn && <SyncIgnoredNotice ignored={ignored} value={kindOptIn} busy={optInBusy} onChange={(patch) => void updateKindOptIn(patch)} />}
      {kindOptIn?.cron && <ForeignCronSection />}

      {error && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{tr("Sync failed: {error}", { error })}<span className="block">{SYNC_RETRY}</span></span>
        </div>
      )}

      {repairError && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{tr("Operation failed: {repairError}", { repairError })}</span>
        </div>
      )}

      {collectWarnings.length > 0 && (
        <div className="nx-alert nx-alert-info mb-3 flex items-start gap-2">
          <IconInfo size={13} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1 text-amber-300">
            {collectWarnings.map((warning, index) => (
              <div key={index} className="break-words">
                {translateMessage(warning)}
              </div>
            ))}
          </div>
        </div>
      )}

      <CompareDetails rows={rows} error={error !== null} actionsBusy={repairBusyId !== null || refreshBusy}
        onUndecryptableAction={(id, action) => void repairUndecryptable(id, action)} />

      <div className="nx-alert nx-alert-info mt-3 flex items-start gap-2">
        <IconInfo size={14} className="mt-0.5 shrink-0" />
        <div>
          {tr("Terminal recordings are not synced by default; turn them on individually in \"Terminal history\". Turning off a content type keeps existing server copies; turning off sync for a single recording deletes its server copy and keeps the local one. Conflicts follow last-modified time, so keep device clocks accurate.")}
        </div>
      </div>
    </section>
  );
}
