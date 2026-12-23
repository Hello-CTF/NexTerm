import { startFrontendProbeIfCapturing } from "./features/diagnostics/frontendProbe";
import React, { lazy } from "react";
import ReactDOM from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import App from "./app/App";
import { WebRoot } from "./app/WebRoot";
import { registerPreviewIntegrations } from "./features/browser/registerPreviewIntegrations";
import "./styles.css";
import { listenEvent, EVENTS, EventVersionGate, type AINotificationEvent, type AppErrorEvent, type ConnectProgressEvent, type HelperProgressEvent, type SessionStatusEvent, type TerminalExitEvent } from "./ipc/events";
import { onEventsResync } from "./ipc/webTransport";
import { mountApi, syncApi, systemApi } from "./ipc/commands";
import { DESKTOP, WEB } from "./ipc/env";
import { setInputFailureHandler } from "./ipc/inputFailure";
import { describeError } from "./ui/errorText";
import { listenWailsEvent, startPage } from "./ipc/wails";
import { installDeepLinks } from "./app/deepLinkInbox";
import { applySessionStatusEvent, noteHelperProgress, probeForegroundSessions, useUi } from "./app/store";
import { installForegroundResume } from "./app/foregroundResume";
import { onRemoteChange } from "./app/layout";
import { applyBackendPlatform, setLocalWindowsBuild } from "./app/platform";
import { isMobileShell } from "./app/shell";
import { installFoldPosture } from "./app/foldPosture";
import { resetScreenProtect } from "./app/screenProtect";
import { installDisabledReasonTap } from "./app/disabledReason";
import { installLongPressContextMenu } from "./app/longPress";
import { installAndroidBack, isAndroidUserAgent } from "./app/androidBack";
import { installMobileFiles } from "./features/files/mobileRecovery";
import { applyHardwareKeyboard, applySystemInsets, NATIVE_HARDWARE_KEYBOARD_EVENT, NATIVE_INSETS_EVENT, NATIVE_SAFE_AREA_EVENT } from "./app/shell/chromeInsets";
import { installInputCapitalization } from "./app/inputCapitalization";
import { setMountUnavailableReason } from "./app/capabilities";
import { forceResolvedTheme } from "./app/theme";
import { startUnlessFramed } from "./app/frameGuard";
import { Lazy } from "./ui/LazyBoundary";
import { notifyAi } from "./features/inbox/inboxNotifications";
import { t } from "./i18n";
import { bindTransferQueryClient } from "./features/files/transferStore";

// Public share pages carry their own terminal/preview stack; keep it out of the main app's entry chunk.
const PublicPreviewApp = lazy(() => import("./features/sharing/PublicPreviewApp").then((m) => ({ default: m.PublicPreviewApp })));
const PublicReplayApp = lazy(() => import("./features/sharing/PublicReplayApp").then((m) => ({ default: m.PublicReplayApp })));

const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: 1, refetchOnWindowFocus: false } },
});

bindTransferQueryClient(queryClient);
resetScreenProtect();

const eventVersions = new EventVersionGate();

function publicPreviewTokenFromPath(pathname: string): string | null {
  const match = /^\/share\/preview\/([^/]+)\/?$/.exec(pathname);
  if (!match) return null;
  try {
    const token = decodeURIComponent(match[1]);
    return token.length > 0 ? token : null;
  } catch {
    return null;
  }
}

// publicReplayTokenFromPath matches a shared terminal history replay; its key is in the fragment, read by the page.
function publicReplayTokenFromPath(pathname: string): string | null {
  const match = /^\/share\/replay\/([^/]+)\/?$/.exec(pathname);
  if (!match) return null;
  try {
    const token = decodeURIComponent(match[1]);
    return token.length > 0 ? token : null;
  } catch {
    return null;
  }
}

function mount(node: React.ReactNode): void {
  installInputCapitalization();
  ReactDOM.createRoot(document.getElementById("root") as HTMLElement).render(
    <React.StrictMode>{node}</React.StrictMode>,
  );
  void startFrontendProbeIfCapturing();
}

function wireDesktopShell(): void {
  void listenEvent<SessionStatusEvent>(EVENTS.sessionStatus, (p) => {
    if (!eventVersions.accept(p.sessionId, p.version)) return;
    applySessionStatusEvent(p);
  });

  void listenEvent<ConnectProgressEvent>(EVENTS.connectProgress, (p) => {
    useUi.getState().setConnectProgress(p.assetId, p);
  });

  void listenEvent<HelperProgressEvent>(EVENTS.helperProgress, (p) => {
    noteHelperProgress(p);
    useUi.getState().setHelperProgress(p);
  });

  void listenEvent<TerminalExitEvent>(EVENTS.terminalExit, (p) => {
    if (!eventVersions.accept(p.tabId, p.version)) return;
    // The store keeps the tab: a durable terminal's exit without a status may be a dropped stream while the
    // process still runs on the host, so the tab (and its reattach actions) stays until the user closes it.
    const { pushToast } = useUi.getState();
    if (p.exitCode !== null && p.exitCode !== 0) {
      pushToast("info", t("Terminal process exited (exit {exitCode})", { exitCode: p.exitCode }));
    }
  });

  void listenEvent<AppErrorEvent>(EVENTS.appError, (p) => {
    useUi.getState().pushToast("error", p.message);
  });

  void listenEvent<AINotificationEvent>(EVENTS.aiNotification, (p) => {
    useUi.getState().pushToast("info", t("AI notification: {text}", { text: p.text }));
    notifyAi(p.text);
  });

  if (!WEB) installDeepLinks();

  // Returning to the foreground (tab shown, app resumed, machine woke, network back) checks the visible
  // sessions at once instead of waiting for the next heartbeat or reconnect backoff.
  // The desktop and mobile apps also start a sync round, since the last one may wait on a connection that died.
  installForegroundResume(() => {
    void probeForegroundSessions();
    if (!WEB) void syncApi.wake().catch(() => undefined);
  });

  // A failed keystroke is never silent. A link or tab that is gone also triggers a reconnect probe right away,
  // so the user is not left typing into a dead terminal until the next foreground event.
  setInputFailureHandler(({ error, connectionLost }) => {
    const { pushToast } = useUi.getState();
    if (connectionLost) {
      pushToast("error", t("Disconnected; reconnecting"));
      void probeForegroundSessions();
      return;
    }
    pushToast("error", t("Terminal input failed: {value}", { value: describeError(error) }));
  });

  onEventsResync(() => {
    void useUi.getState().resyncSessions();
    onRemoteChange(null);
  });

  window.addEventListener("contextmenu", (e) => {
    const el = e.target as HTMLElement | null;
    const inEditable = el?.closest("input, textarea, [contenteditable='true']");
    const inTerminal = el?.closest(".xterm");
    if (inEditable && !inTerminal) return;
    e.preventDefault();
  });
  installLongPressContextMenu();
  installDisabledReasonTap();
}

// startWorkspace connects the page to the backend's workspace. In the browser it runs only after the account state is
// known, because the server closes the workspace to an end-to-end encrypted account.
async function startWorkspace(): Promise<void> {
  wireDesktopShell();
  registerPreviewIntegrations();
  void wireMobileInsets();
  try {
    const [os, mountReason] = await Promise.all([
      systemApi.platform(),
      mountApi.capability(),
    ]);
    applyBackendPlatform(os, DESKTOP);
    setMountUnavailableReason(mountReason);
    if (os === "windows") setLocalWindowsBuild(await systemApi.windowsBuild());
  } catch {
  }
}

async function bootstrapApp(): Promise<void> {
  if (DESKTOP) void startPage();
  if (!WEB) await startWorkspace();
  mount(
    <QueryClientProvider client={queryClient}>
      {WEB ? <WebRoot startWorkspace={startWorkspace} workspace={<App />} /> : <App />}
    </QueryClientProvider>,
  );
}

async function wireMobileInsets(): Promise<void> {
  if (!isMobileShell()) return;
  installFoldPosture();
  const apply = async () => {
    try {
      applySystemInsets(await systemApi.insets());
    } catch {
      // Keep the env()/0 values when system_insets is unavailable (server/web)
    }
  };
  // The Android app also pushes the insets and hardware keyboard changes as they happen; the listeners are absent
  // elsewhere, where the events never arrive.
  if (DESKTOP && isAndroidUserAgent(navigator.userAgent)) {
    installAndroidBack(navigator.userAgent);
    installMobileFiles();
    void listenWailsEvent<unknown>(NATIVE_INSETS_EVENT, (payload) => void applySystemInsets(payload)).catch(() => {});
    void listenWailsEvent<unknown>(NATIVE_HARDWARE_KEYBOARD_EVENT, applyHardwareKeyboard).catch(() => {});
  } else if (DESKTOP) {
    void listenWailsEvent<unknown>(NATIVE_SAFE_AREA_EVENT, (payload) => void applySystemInsets(payload)).catch(() => {});
  }
  await apply();
  window.addEventListener("resize", () => void apply());
  window.addEventListener("orientationchange", () => void apply());
}

function start(): void {
  const publicPreviewToken = publicPreviewTokenFromPath(window.location.pathname);
  if (publicPreviewToken) {
    forceResolvedTheme("dark");
    mount(<Lazy><PublicPreviewApp token={publicPreviewToken} /></Lazy>);
    return;
  }
  const publicReplayToken = publicReplayTokenFromPath(window.location.pathname);
  if (publicReplayToken) {
    forceResolvedTheme("dark");
    mount(<Lazy><PublicReplayApp token={publicReplayToken} /></Lazy>);
  } else {
    void bootstrapApp();
  }
}

if (typeof window !== "undefined") startUnlessFramed(window, document.body, start, { desktop: DESKTOP });
