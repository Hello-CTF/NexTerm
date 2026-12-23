import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useQueryClient } from "@tanstack/react-query";
import { biometricApi, systemApi } from "../ipc/commands";
import { WEB } from "../ipc/env";
import { useAuth } from "../features/auth/store";
import { systemNotifier } from "../features/inbox/systemNotifications";
import { describeError } from "../ui/errorText";
import { IconLock, IconXCircle } from "../ui/icons";
import {
  APP_LOCK_ROOT_ID,
  LOCKED_NOTIFICATION_ID,
  resolveAppLockMethod,
  startAppLockIdleTimer,
  unlockApp,
  unlockAppWithPassword,
  useAppLocked,
  type AppLockMethod,
} from "./appLock";
import { t, translateMessage } from "../i18n";

const HIDDEN_MARK = "data-nx-app-locked";

// Back-off against guessing: after this many wrong passwords each further attempt waits twice as long as the
// previous wait (1s, 2s, 4s ... up to the cap). Server mode verifies locally, so the screen itself must slow it.
const FREE_ATTEMPTS = 3;
const BACKOFF_BASE_MS = 1000;
const BACKOFF_MAX_MS = 30_000;

function backoffDelay(failures: number): number {
  if (failures < FREE_ATTEMPTS) return 0;
  return Math.min(BACKOFF_MAX_MS, BACKOFF_BASE_MS * 2 ** (failures - FREE_ATTEMPTS));
}

// hideAppContent keeps every top-level node except the lock screen invisible (visibility: hidden in base.css) and
// inert while locked, including dialogs and menus portaled to the body later. Content is hidden, not just covered,
// so terminal canvases, previews and remote desktop frames never show through or take focus.
function hideAppContent(root: HTMLElement): () => void {
  const marked = new Map<Element, { inert: boolean; ariaHidden: string | null }>();
  const mark = (node: Element) => {
    if (node === root || marked.has(node) || node.tagName === "SCRIPT" || node.tagName === "STYLE") return;
    marked.set(node, { inert: node.hasAttribute("inert"), ariaHidden: node.getAttribute("aria-hidden") });
    node.setAttribute(HIDDEN_MARK, "");
    node.setAttribute("inert", "");
    node.setAttribute("aria-hidden", "true");
  };
  for (const child of Array.from(document.body.children)) mark(child);
  const observer = new MutationObserver((records) => {
    for (const record of records) for (const node of Array.from(record.addedNodes)) if (node instanceof Element) mark(node);
  });
  observer.observe(document.body, { childList: true });
  return () => {
    observer.disconnect();
    for (const [node, previous] of marked) {
      node.removeAttribute(HIDDEN_MARK);
      if (!previous.inert) node.removeAttribute("inert");
      if (previous.ariaHidden === null) node.removeAttribute("aria-hidden");
      else node.setAttribute("aria-hidden", previous.ariaHidden);
    }
  };
}

function lockRoot(): HTMLElement {
  let root = document.getElementById(APP_LOCK_ROOT_ID);
  if (!root) {
    root = document.createElement("div");
    root.id = APP_LOCK_ROOT_ID;
    document.body.appendChild(root);
  }
  return root;
}

/** Mounted once by the app shell: runs the idle auto-lock and shows the lock screen while NexTerm is locked. */
export function AppLockLayer() {
  const locked = useAppLocked();
  useEffect(() => startAppLockIdleTimer(), []);
  const [root, setRoot] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (!locked) return;
    const node = lockRoot();
    setRoot(node);
    const restore = hideAppContent(node);
    return () => {
      restore();
      setRoot(null);
      // The content-free "locked" notification has served its purpose once the user is back.
      systemNotifier().remove(LOCKED_NOTIFICATION_ID);
    };
  }, [locked]);
  if (!locked || !root) return null;
  return createPortal(<AppLockScreen />, root);
}

type MethodState =
  | { kind: "loading" }
  | { kind: "ready"; method: AppLockMethod }
  | { kind: "none"; reason: string }
  | { kind: "error"; message: string };

function AppLockScreen() {
  const qc = useQueryClient();
  const gate = useAuth((s) => s.gate);
  const username = useAuth((s) => s.user?.username ?? null);
  const logout = useAuth((s) => s.logout);
  const [method, setMethod] = useState<MethodState>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [biometric, setBiometric] = useState<{ label: string } | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const failures = useRef(0);
  const [waitUntil, setWaitUntil] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  const waitSeconds = waitUntil > now ? Math.ceil((waitUntil - now) / 1000) : 0;
  const waiting = waitSeconds > 0;

  useEffect(() => {
    if (waitUntil <= Date.now()) return;
    setNow(Date.now());
    const timer = setInterval(() => {
      const current = Date.now();
      setNow(current);
      if (current >= waitUntil) clearInterval(timer);
    }, 250);
    return () => clearInterval(timer);
  }, [waitUntil]);

  const noteFailure = () => {
    failures.current += 1;
    const delay = backoffDelay(failures.current);
    if (delay > 0) {
      setNow(Date.now());
      setWaitUntil(Date.now() + delay);
    }
  };

  useEffect(() => {
    // In browser server mode the account gate decides: while it is still loading nothing is known yet.
    if (WEB && gate === "loading") return;
    let alive = true;
    resolveAppLockMethod().then(
      (resolved) => {
        if (!alive) return;
        setMethod(resolved.method ? { kind: "ready", method: resolved.method } : { kind: "none", reason: resolved.reason });
      },
      (e: unknown) => {
        if (alive) setMethod({ kind: "error", message: describeError(e) });
      },
    );
    return () => {
      alive = false;
    };
  }, [gate, attempt]);

  // A browser session that ended (sign-out here or in another tab, expiry, revocation) hands over to the account
  // gate: signing in again proves the password, so the lock is lifted under the gate rather than stacked over it.
  useEffect(() => {
    // An account that became encrypted keeps the lock until WebRoot has made the user sign in again.
    if (WEB && gate !== "loading" && gate !== "ready" && gate !== "account") unlockApp();
  }, [gate]);

  useEffect(() => {
    if (method.kind !== "ready" || method.method !== "vault") return;
    let alive = true;
    void (async () => {
      try {
        const platform = await systemApi.platform();
        if (platform !== "ios" && platform !== "android") return;
        const status = await biometricApi.status();
        if (alive && status.canEvaluate && status.hasMaterial) {
          setBiometric({ label: platform === "ios" ? t("Face ID") : t("Biometrics") });
        }
      } catch {
        // Password unlock stays available.
      }
    })();
    return () => {
      alive = false;
    };
  }, [method]);

  useEffect(() => {
    if (method.kind === "ready") inputRef.current?.focus();
  }, [method]);

  const afterUnlock = () => {
    void qc.invalidateQueries({ queryKey: ["vault-status"] });
    void qc.invalidateQueries({ queryKey: ["credentials"] });
  };

  const submit = async () => {
    if (busy || waiting || method.kind !== "ready" || !password) return;
    const value = password;
    setBusy(true);
    setError(null);
    try {
      await unlockAppWithPassword(method.method, value);
      afterUnlock();
    } catch (e) {
      noteFailure();
      setError(t("Unlock failed: {value}", { value: describeError(e) }));
      setPassword("");
      inputRef.current?.focus();
    } finally {
      setBusy(false);
    }
  };

  const unlockWithBiometric = async () => {
    if (busy || waiting || !biometric) return;
    setBusy(true);
    setError(null);
    try {
      const result = await biometricApi.unlock();
      if (!result.ok || !result.password) {
        setError(result.message ? translateMessage(result.message) : t("Verification failed. Unlock with your password."));
        // A changed fingerprint or face set turns quick unlock off.
        const status = await biometricApi.status().catch(() => null);
        if (status && !status.hasMaterial) setBiometric(null);
        return;
      }
      await unlockAppWithPassword("vault", result.password);
      afterUnlock();
    } catch (e) {
      setError(t("Unlock failed: {value}", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const hint =
    method.kind === "ready" && method.method === "account"
      ? username
        ? t("Enter the password of account {username} to unlock", { username })
        : t("Enter the account password to unlock")
      : t("Enter the vault protection password to unlock");

  return (
    <div
      className="nx-auth-gate nx-app-lock fixed inset-0 z-[1000] flex items-center justify-center bg-neutral-950 p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="nx-app-lock-title"
    >
      <div className="nx-card w-full max-w-[380px]">
        <div className="mb-1 flex items-center gap-2">
          <IconLock size={15} className="text-neutral-400" />
          <span id="nx-app-lock-title" className="nx-card-title">
            {t("NexTerm is locked")}
          </span>
        </div>
        <p className="nx-hint">{t("Terminals and transfers keep running in the background; nothing is shown and no input is accepted until you unlock.")}</p>

        {method.kind === "loading" && (
          <p className="nx-hint mt-3" role="status">
            {t("Checking how to unlock…")}
          </p>
        )}

        {method.kind === "error" && (
          <div className="mt-3">
            <div className="nx-alert nx-alert-danger flex items-start gap-2" role="alert">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span className="min-w-0 flex-1 break-words">{t("Cannot determine how to unlock: {value}", { value: method.message })}</span>
            </div>
            <button type="button" className="nx-btn nx-btn-outline mt-3 w-full" onClick={() => setAttempt((n) => n + 1)}>
              {t("Retry")}
            </button>
          </div>
        )}

        {method.kind === "none" && (
          <div className="mt-3">
            <p className="nx-hint">{t("No unlock password can be verified anymore: {value}", { value: method.reason })}</p>
            <button type="button" className="nx-btn nx-btn-primary mt-3 w-full" onClick={() => unlockApp()}>
              {t("Continue")}
            </button>
          </div>
        )}

        {method.kind === "ready" && (
          <form
            className="mt-3"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <label className="block">
              <span className="mb-1 block text-[12px] text-neutral-400">{hint}</span>
              <input
                ref={inputRef}
                className="nx-input w-full"
                type="password"
                aria-label={method.method === "account" ? t("Account password") : t("Protection password")}
                autoComplete={method.method === "account" ? "current-password" : "off"}
                value={password}
                disabled={busy}
                onChange={(e) => setPassword(e.target.value)}
              />
            </label>
            {error && (
              <div className="nx-alert nx-alert-danger mt-3 flex items-start gap-2" role="alert">
                <IconXCircle size={13} className="mt-0.5 shrink-0" />
                <span className="min-w-0 flex-1 break-words">{error}</span>
              </div>
            )}
            {waiting && (
              <p className="nx-hint mt-3" role="status">
                {t("Too many attempts. Try again in {seconds} s", { seconds: waitSeconds })}
              </p>
            )}
            <button type="submit" className="nx-btn nx-btn-primary mt-4 w-full" disabled={busy || waiting || !password}>
              {busy ? t("Unlocking…") : t("Unlock")}
            </button>
            {biometric && (
              <button
                type="button"
                className="nx-btn nx-btn-outline mt-2 w-full"
                disabled={busy || waiting}
                onClick={() => void unlockWithBiometric()}
              >
                {t("Unlock with {bioLabel}", { bioLabel: biometric.label })}
              </button>
            )}
            {WEB && method.method === "account" && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm mt-3 w-full"
                disabled={busy}
                onClick={() => void logout().catch(() => undefined)}
              >
                {t("Sign out")}
              </button>
            )}
          </form>
        )}
      </div>
    </div>
  );
}
