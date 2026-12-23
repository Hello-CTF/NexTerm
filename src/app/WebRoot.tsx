import { lazy, useEffect, useRef, useState, type ReactNode } from "react";
import { AuthGate } from "../features/auth/AuthGate";
import { recheckAccount, useAuth } from "../features/auth/store";
import { Lazy } from "../ui/LazyBoundary";
import { isAppLocked, unlockApp } from "./appLockState";
import { clearWorkspaceCache } from "./encryptedAccountCleanup";
import { useKeyboardInset } from "./shell/keyboardInset";

const EncryptedAccountPage = lazy(() =>
  import("../features/auth/EncryptedAccountPage").then((m) => ({ default: m.EncryptedAccountPage })),
);

export interface WebRootProps {
  /** Opens the event stream and asks the backend what the workspace needs; runs once, before the workspace mounts. */
  startWorkspace: () => Promise<void>;
  workspace: ReactNode;
  reloadPage?: () => void;
}

// WebRoot is the browser page. The workspace starts only once the account state is known and allows it: the server
// closes it to an end-to-end encrypted account, whose page is the account page alone. A workspace that is already
// running when its account turns out to be encrypted is not dismantled piece by piece: the page reloads.
export function WebRoot({ startWorkspace, workspace, reloadPage = () => window.location.reload() }: WebRootProps) {
  const gate = useAuth((s) => s.gate);
  const encrypted = useAuth((s) => s.encrypted);
  const userId = useAuth((s) => s.user?.id);
  const [phase, setPhase] = useState<"idle" | "starting" | "running">("idle");
  const started = useRef(false);
  const reloading = useRef(false);
  const leaving = encrypted && phase !== "idle";

  useEffect(() => {
    if (gate !== "ready" || started.current) return;
    started.current = true;
    setPhase("starting");
    void startWorkspace().finally(() => setPhase("running"));
  }, [gate, startWorkspace]);

  useEffect(() => {
    if (encrypted && userId) clearWorkspaceCache(userId);
  }, [encrypted, userId]);

  useEffect(() => {
    if (!leaving || reloading.current) return;
    reloading.current = true;
    reloadPage();
  }, [leaving, reloadPage]);

  // A page from the back/forward cache still shows what was true when it was left.
  useEffect(() => {
    const onShow = (event: PageTransitionEvent) => {
      if (event.persisted) void recheckAccount();
    };
    window.addEventListener("pageshow", onShow);
    return () => window.removeEventListener("pageshow", onShow);
  }, []);

  // Another tab may sign out, switch accounts, or turn encryption off through a new session.
  useEffect(() => {
    if (!encrypted) return;
    const onVisible = () => {
      if (document.visibilityState === "visible") void recheckAccount();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, [encrypted]);

  // The app lock belongs to the workspace and cannot verify a password for an encrypted account. A browser locked
  // before therefore has to sign in again; signing in lifts the lock, as it does for every account.
  const locked = !leaving && phase === "idle" && isAppLocked();
  useEffect(() => {
    if (!locked || gate === "loading" || gate === "ready") return;
    if (gate !== "account") {
      unlockApp();
      return;
    }
    const { status, logout } = useAuth.getState();
    // The platform's gateway signs its owner in without a password.
    if (status?.auth === "platform") unlockApp();
    else void logout().finally(unlockApp);
  }, [gate, locked]);

  return (
    <>
      {phase === "running" && !leaving && workspace}
      {phase !== "running" && <KeyboardInset />}
      {gate === "account" && !leaving && !locked && (
        <Lazy>
          <EncryptedAccountPage />
        </Lazy>
      )}
      <AuthGate />
    </>
  );
}

// The workspace tracks the soft keyboard itself; the pages shown without it need the same.
function KeyboardInset() {
  useKeyboardInset();
  return null;
}
