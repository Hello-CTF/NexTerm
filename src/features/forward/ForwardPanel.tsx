import { useEffect, useId, useRef, useState, type FocusEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ask } from "../../ui/dialogs";
import { isImeKeyEvent } from "../../ui/DialogHost";
import { forwardApi, type ForwardSpec } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { useUi, useSessionList } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { describeForwardError } from "./forwardErrors";
import { ForwardRules } from "./ForwardRules";
import { useCompactWidth } from "../../lib/useCompactWidth";
import { ForwardSettingsSection } from "./ForwardSettingsSection";
import {
  IconDownload,
  IconGlobe,
  IconNetwork,
  IconPlug,
  IconRefresh,
  IconTrash,
} from "../../ui/icons";
import { t as tr, translateMessage } from "../../i18n";
import { rich } from "../../ui/richText";
import { joinStats } from "../../ui/listText";
import { isKubeForward, kubeForwardCommand, kubeForwardEndpoint, kubeForwardTarget } from "../kube/kubeForward";
import { getKubeChallenge, kubeConfirmation } from "../kube/kubeModel";
import type { KubeProductionChallenge } from "../production/productionChallenge";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";

type Kind = "local" | "socks" | "remote";

const DEFAULT_PORT: Record<Kind, string> = { local: "13306", socks: "1080", remote: "18080" };

const FIELD_IDLE_VALIDATION_MS = 500;

function validateRequired(label: string, value: string): string | null {
  if (!value.trim()) return tr("{label} cannot be empty", { label });
  return null;
}

function isValidPort(value: string): boolean {
  const port = Number(value.trim());
  return Number.isInteger(port) && port >= 1 && port <= 65535;
}

function validatePort(label: string, value: string): string | null {
  if (isValidPort(value)) return null;
  return tr("{label} must be an integer between 1 and 65535", { label });
}

function isLoopbackHost(host: string): boolean {
  const normalized = host.trim().toLowerCase();
  return (
    normalized === "localhost" || normalized.startsWith("127.") || normalized === "::1" || normalized === "0:0:0:0:0:0:0:1"
  );
}

function useForwardPanelVisible(sessionId?: string): boolean {
  return useUi((s) => {
    const exists = s.workspaces.some((w) =>
      w.panes.some((p) => p.tabs.some((t) => t.kind === "forward" && t.sessionId === sessionId)),
    );
    if (!exists) return true;
    const workspace =
      s.workspaces.find((w) => w.id === s.activeWorkspaceId) ?? s.workspaces[s.workspaces.length - 1];
    if (!workspace) return true;
    return workspace.panes.some((p) => {
      const active = p.tabs.find((t) => t.id === p.activeTabId) ?? p.tabs[p.tabs.length - 1];
      return active?.kind === "forward" && active.sessionId === sessionId;
    });
  });
}

export function ForwardPanel({ sessionId }: { sessionId?: string }) {
  return <ForwardPanelInner sessionId={sessionId} />;
}

function ForwardPanelInner({ sessionId }: { sessionId?: string }) {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const sessions = useSessionList();
  const visible = useForwardPanelVisible(sessionId);
  const [kubeChallenge, setKubeChallenge] = useState<{ challenge: KubeProductionChallenge; forward: ForwardSpec } | null>(null);
  const localSession = sessions.find((s) => s.id === sessionId)?.kind === "local";
  const remoteTarget = WEB ? tr("The host running NexTerm") : tr("Local");
  // The same places as they read inside a sentence.
  const localMachineInSentence = WEB ? tr("the host running NexTerm") : tr("this computer");
  const remoteServiceInSentence = WEB ? tr("services on the host running NexTerm") : tr("the local service");
  const [kind, setKind] = useState<Kind>("local");
  const [listenPort, setListenPort] = useState(DEFAULT_PORT.local);
  const [bindHost, setBindHost] = useState("127.0.0.1");
  const [targetHost, setTargetHost] = useState("127.0.0.1");
  const [targetPort, setTargetPort] = useState("3306");
  const [busy, setBusy] = useState(false);
  const [busyForwardId, setBusyForwardId] = useState<string | null>(null);
  const [showAll, setShowAll] = useState(false);
  const [paneRef, compact] = useCompactWidth(760);
  const [formOpen, setFormOpen] = useState(false);
  const [expandedCards, setExpandedCards] = useState<ReadonlySet<string>>(() => new Set());
  const toggleCard = (id: string) =>
    setExpandedCards((prev) => {
      const next = new Set(prev);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  const listenPortId = useId();
  const bindHostId = useId();

  const env = useQuery({
    queryKey: ["forwardEnv"],
    queryFn: () => forwardApi.env(),
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  const listenHost = env.data?.listenHost ?? "";
  const exposed = listenHost ? !isLoopbackHost(listenHost) : false;

  const forwards = useQuery({
    queryKey: ["forwards"],
    queryFn: () => forwardApi.list(),
    enabled: visible,
    refetchInterval: visible ? 5000 : false,
  });

  const refresh = () => void qc.invalidateQueries({ queryKey: ["forwards"] });

  const listenPortLabel = kind === "remote" ? tr("Remote port") : exposed ? tr("Listening port") : tr("Local port");
  const listenPortErrorId = useId();
  const bindHostErrorId = useId();
  const targetHostErrorId = useId();
  const targetPortErrorId = useId();
  const listenPortRef = useRef<HTMLInputElement>(null);
  const bindHostRef = useRef<HTMLInputElement>(null);
  const targetHostRef = useRef<HTMLInputElement>(null);
  const targetPortRef = useRef<HTMLInputElement>(null);
  const [listenPortInvalid, setListenPortInvalid] = useState(false);
  const [bindHostError, setBindHostError] = useState<string | null>(null);
  const [targetHostError, setTargetHostError] = useState<string | null>(null);
  const [targetPortError, setTargetPortError] = useState<string | null>(null);
  const listenPortTimer = useRef<number | null>(null);
  const bindHostTimer = useRef<number | null>(null);
  const targetHostTimer = useRef<number | null>(null);
  const targetPortTimer = useRef<number | null>(null);
  const listenPortValueRef = useRef(listenPort);
  listenPortValueRef.current = listenPort;
  const bindHostValueRef = useRef(bindHost);
  bindHostValueRef.current = bindHost;
  const targetHostValueRef = useRef(targetHost);
  targetHostValueRef.current = targetHost;
  const targetPortValueRef = useRef(targetPort);
  targetPortValueRef.current = targetPort;

  useEffect(
    () => () => {
      if (listenPortTimer.current !== null) window.clearTimeout(listenPortTimer.current);
      if (bindHostTimer.current !== null) window.clearTimeout(bindHostTimer.current);
      if (targetHostTimer.current !== null) window.clearTimeout(targetHostTimer.current);
      if (targetPortTimer.current !== null) window.clearTimeout(targetPortTimer.current);
    },
    [],
  );

  const onListenPortChange = (value: string) => {
    setListenPort(value);
    if (listenPortTimer.current !== null) window.clearTimeout(listenPortTimer.current);
    listenPortTimer.current = window.setTimeout(() => {
      listenPortTimer.current = null;
      setListenPortInvalid(!isValidPort(value));
    }, FIELD_IDLE_VALIDATION_MS);
  };
  const onListenPortBlur = () => {
    if (listenPortTimer.current !== null) {
      window.clearTimeout(listenPortTimer.current);
      listenPortTimer.current = null;
    }
    setListenPortInvalid(!isValidPort(listenPortValueRef.current));
  };
  const onBindHostChange = (value: string) => {
    setBindHost(value);
    if (bindHostTimer.current !== null) window.clearTimeout(bindHostTimer.current);
    bindHostTimer.current = window.setTimeout(() => {
      bindHostTimer.current = null;
      setBindHostError(validateRequired(tr("Remote listen address"), value));
    }, FIELD_IDLE_VALIDATION_MS);
  };
  const onBindHostBlur = () => {
    if (bindHostTimer.current !== null) {
      window.clearTimeout(bindHostTimer.current);
      bindHostTimer.current = null;
    }
    setBindHostError(validateRequired(tr("Remote listen address"), bindHostValueRef.current));
  };
  const onTargetHostChange = (value: string) => {
    setTargetHost(value);
    if (targetHostTimer.current !== null) window.clearTimeout(targetHostTimer.current);
    targetHostTimer.current = window.setTimeout(() => {
      targetHostTimer.current = null;
      setTargetHostError(validateRequired(tr("Target host"), value));
    }, FIELD_IDLE_VALIDATION_MS);
  };
  const onTargetHostBlur = () => {
    if (targetHostTimer.current !== null) {
      window.clearTimeout(targetHostTimer.current);
      targetHostTimer.current = null;
    }
    setTargetHostError(validateRequired(tr("Target host"), targetHostValueRef.current));
  };
  const onTargetPortChange = (value: string) => {
    setTargetPort(value);
    if (targetPortTimer.current !== null) window.clearTimeout(targetPortTimer.current);
    targetPortTimer.current = window.setTimeout(() => {
      targetPortTimer.current = null;
      setTargetPortError(validatePort(tr("Target port"), value));
    }, FIELD_IDLE_VALIDATION_MS);
  };
  const onTargetPortBlur = () => {
    if (targetPortTimer.current !== null) {
      window.clearTimeout(targetPortTimer.current);
      targetPortTimer.current = null;
    }
    setTargetPortError(validatePort(tr("Target port"), targetPortValueRef.current));
  };

  const switchKind = (k: Kind) => {
    if (listenPortTimer.current !== null) {
      window.clearTimeout(listenPortTimer.current);
      listenPortTimer.current = null;
    }
    setKind(k);
    setListenPort(DEFAULT_PORT[k]);
    setListenPortInvalid(false);
    setBindHostError(null);
    setTargetHostError(null);
    setTargetPortError(null);
  };

  const create = async () => {
    if (!sessionId) {
      pushToast("info", tr("Connect a host first. Port forwarding is set up through the host's SSH connection."));
      return;
    }
    if (localSession) {
      pushToast(
        "info",
        tr("This is a \"This device\" session; this computer is the target host, so no forwarding is needed. To reach other hosts on the internal network, connect an SSH asset first"),
      );
      return;
    }
    if (!env.data) {
      pushToast("info", env.isError ? tr("The forwarding environment check failed. Try again.") : tr("Checking forwarding environment. Please wait."));
      return;
    }
    const portInvalid = !isValidPort(listenPort);
    const bindHostErr = kind === "remote" ? validateRequired(tr("Remote listen address"), bindHost) : null;
    const hostErr = kind === "socks" ? null : validateRequired(tr("Target host"), targetHost);
    const tPortErr = kind === "socks" ? null : validatePort(tr("Target port"), targetPort);
    setListenPortInvalid(portInvalid);
    setBindHostError(bindHostErr);
    setTargetHostError(hostErr);
    setTargetPortError(tPortErr);
    if (portInvalid || bindHostErr || hostErr || tPortErr) {
      if (portInvalid) listenPortRef.current?.focus();
      else if (bindHostErr) bindHostRef.current?.focus();
      else if (hostErr) targetHostRef.current?.focus();
      else targetPortRef.current?.focus();
      return;
    }
    const port = Number(listenPort.trim());

    setBusy(true);
    try {
      if (kind === "socks") {
        await forwardApi.createSocks(sessionId, port);
        pushToast("success", tr("SOCKS5 proxy ready -> {listenHost}:{port}", { listenHost, port }));
      } else if (kind === "remote") {
        await forwardApi.createRemote(sessionId, bindHost.trim(), port, targetHost.trim(), Number(targetPort.trim()));
        pushToast(
          "success",
          tr("Remote forward ready → remote {trim}:{port} → {remoteTarget} {trim2}:{trim3}", { trim: bindHost.trim(), port, remoteTarget, trim2: targetHost.trim(), trim3: targetPort.trim() }),
        );
      } else {
        await forwardApi.create(
          sessionId,
          port,
          targetHost.trim(),
          Number(targetPort.trim()),
        );
        pushToast(
          "success",
          exposed
            ? tr("Forward ready → {listenHost}:{port} (reachable externally)", { listenHost, port })
            : tr("Forward ready → {listenHost}:{port} (only reachable from {localMachine})", { listenHost, port, localMachine: localMachineInSentence }),
        );
      }
      refresh();
    } catch (e) {
      if ((kind === "socks" || kind === "remote") && (e as { code?: string } | null)?.code === "needs_confirm") {
        const confirmedHost = (e as { detail: { listenHost: string } }).detail.listenHost;
        const remote = kind === "remote";
        const ok = await ask(
          remote
            ? tr("Remote listening on {confirmedHost}:{port} will be open to the remote network.\n\nAnyone who can reach this port can access {remoteService} {trim}:{trim2}. Make sure the target service requires authentication.", { confirmedHost, port, remoteService: remoteServiceInSentence, trim: targetHost.trim(), trim2: targetPort.trim() })
            : tr("Listening on {confirmedHost}:{port} will create an open SOCKS5 proxy without authentication.\n\nAnyone who can reach this port can access the remote network through the current SSH session.", { confirmedHost, port }),
          { title: remote ? tr("Confirm remote forwarding risk") : tr("Confirm open proxy risk"), kind: "warning" },
        );
        if (ok) {
          try {
            if (remote) {
              await forwardApi.createRemote(sessionId, bindHost.trim(), port, targetHost.trim(), Number(targetPort.trim()), true);
              pushToast("success", tr("Remote forward ready → remote {confirmedHost}:{port} → {remoteTarget} {trim}:{trim2}", { confirmedHost, port, remoteTarget, trim: targetHost.trim(), trim2: targetPort.trim() }));
            } else {
              await forwardApi.createSocks(sessionId, port, true);
              pushToast("success", tr("SOCKS5 proxy ready -> {confirmedHost}:{port}", { confirmedHost, port }));
            }
            refresh();
          } catch (retryError) {
            pushToast("error", tr("Cannot create forward: {value}", { value: describeForwardError(retryError, port) }));
          }
        }
        return;
      }
      pushToast("error", tr("Cannot create forward: {value}", { value: describeForwardError(e, port) }));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (forward: ForwardSpec, label: string) => {
    if ((forward.status ?? "active") === "active" && !(await ask(tr("Stop forward {label}?\n\nEstablished connections will be disconnected.", { label }), { kind: "warning" }))) return;
    setBusyForwardId(forward.id);
    try {
      await forwardApi.remove(forward.id);
      refresh();
      pushToast("success", (forward.status ?? "active") === "active" ? tr("Stopped") : tr("Forwarding record removed"));
    } catch (e) {
      refresh();
      pushToast("error", tr("Failed to stop: {value}", { value: describeError(e) }));
    } finally {
      setBusyForwardId(null);
    }
  };

  const retry = async (forward: ForwardSpec, confirmation?: unknown) => {
    // A Kubernetes forward has no session: a restart resolves its pod or service again, and a production cluster
    // asks for the typed confirmation first.
    if (isKubeForward(forward)) {
      setBusyForwardId(forward.id);
      try {
        await forwardApi.retry(forward.id, undefined, confirmation);
        pushToast("success", tr("Forward restored"));
      } catch (e) {
        const challenge = getKubeChallenge(e);
        if (challenge && forward.kube) {
          setKubeChallenge({ challenge, forward });
        } else {
          pushToast("error", tr("Retry failed: {value}", { value: describeError(e) }));
        }
      } finally {
        refresh();
        setBusyForwardId(null);
      }
      return;
    }
    const exactSession = sessions.find((s) => s.id === forward.sessionId && s.status === "connected");
    const candidates = sessions.filter((s) =>
      s.status === "connected" && Boolean(forward.hostId) && s.assetId === forward.hostId,
    );
    const current = candidates.find((s) => s.id === sessionId);
    const selected = exactSession ?? current ?? (candidates.length === 1 ? candidates[0] : undefined);
    if (!selected) {
      pushToast("info", candidates.length > 1
        ? tr("This asset has multiple connections; open its host workspace and try again")
        : tr("The host it belongs to is not connected. Reconnect the SSH asset first"));
      return;
    }
    setBusyForwardId(forward.id);
    try {
      await forwardApi.retry(forward.id, selected.id);
      refresh();
      pushToast("success", tr("Forward restored"));
    } catch (e) {
      refresh();
      pushToast("error", tr("Retry failed: {value}", { value: describeError(e) }));
    } finally {
      setBusyForwardId(null);
    }
  };

  const sessionName = (id: string) => sessions.find((s) => s.id === id)?.name ?? id.slice(0, 8);
  // The source column names a kube forward's pod instead of a session.
  const sourceName = (f: ForwardSpec) => (isKubeForward(f) ? kubeForwardEndpoint(f) : sessionName(f.sessionId));
  const scoped = Boolean(sessionId) && !showAll;
  const all = forwards.data ?? [];
  const currentHostId = sessions.find((s) => s.id === sessionId)?.assetId;
  const list = scoped ? all.filter((f) => f.sessionId === sessionId || Boolean(currentHostId && f.hostId === currentHostId)) : all;
  const localCount = list.filter((f) => f.kind === "local").length;
  const remoteCount = list.filter((f) => f.kind === "remote").length;
  const socksCount = list.filter((f) => f.kind === "socks").length;
  const forwardsFailed = forwards.isError && !forwards.data;
  const forwardsRefreshFailed = forwards.isError && forwards.data !== undefined;
  const envFailed = env.isError && !env.data;
  const envRefreshFailed = env.isError && env.data !== undefined;

  const showForm = !compact || formOpen;
  // The soft keyboard resizes the viewport after focus; bring the field (and the submit button below it) into view.
  const keepFocusedFieldVisible = (event: FocusEvent<HTMLElement>) => {
    const target = event.target;
    if (!(target instanceof HTMLInputElement) || typeof target.scrollIntoView !== "function") return;
    window.setTimeout(() => target.scrollIntoView({ block: "center", behavior: "smooth" }), 250);
  };

  const typeBadge = (f: ForwardSpec) => {
    if (isKubeForward(f)) {
      return (
        <span className="nx-badge nx-badge-blue shrink-0">
          <IconPlug size={11} />
          {tr("Kubernetes forwarding")}
        </span>
      );
    }
    const isSocks = f.kind === "socks";
    const isRemote = f.kind === "remote";
    return (
      <span className={`nx-badge shrink-0 ${isSocks ? "nx-badge-purple" : isRemote ? "nx-badge-blue" : "nx-badge-green"}`}>
        {isSocks ? (
          <>
            <IconGlobe size={11} />
            {tr("SOCKS5 proxy")}
          </>
        ) : isRemote ? (
          <>
            <IconDownload size={11} />
            {tr("Remote forwarding")}
          </>
        ) : (
          <>
            <IconPlug size={11} />
            {tr("Local forwarding")}
          </>
        )}
      </span>
    );
  };

  const statusText = (f: ForwardSpec) => (
    <span className={`shrink-0 ${f.status === "failed" ? "text-red-300" : f.status === "reconnecting" ? "text-amber-300" : "text-green-300"}`}>
      {f.status === "failed" ? tr("Failed") : f.status === "reconnecting" ? tr("Reconnecting") : tr("Running")}
    </span>
  );

  const compactCard = (f: ForwardSpec) => {
    const isSocks = f.kind === "socks";
    const isRemote = f.kind === "remote";
    const host = f.listenHost ?? listenHost;
    const label = `${host || tr("Unknown")}:${f.listenPort}`;
    const target = isSocks ? tr("Set by the client") : isKubeForward(f) ? kubeForwardTarget(f) : `${isRemote ? `${remoteTarget} ` : ""}${f.targetHost}:${f.targetPort}`;
    const open = expandedCards.has(f.id);
    // Truncated text has no hover title on touch screens, so tapping the info block reveals it in full.
    const clip = open ? "break-all" : "truncate";
    return (
      <div key={f.id} className="flex flex-wrap items-center gap-x-2 gap-y-1 border-b border-neutral-800/45 px-2.5 py-1.5">
        <div
          className="min-w-0 flex-1 basis-48 cursor-pointer"
          role="button"
          tabIndex={0}
          aria-expanded={open}
          aria-label={tr("{label} details", { label })}
          onClick={() => toggleCard(f.id)}
          onKeyDown={(e) => {
            if (e.target !== e.currentTarget) return;
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              toggleCard(f.id);
            }
          }}
        >
          <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
            {typeBadge(f)}
            {f.temporary && (
              <span className="nx-badge shrink-0" title={tr("Removed automatically when the session closes; listens on 127.0.0.1 only")}>{tr("Temporary")}</span>
            )}
            <span className={`nx-mono min-w-0 text-[12px] font-semibold text-neutral-100 ${clip}`} title={label}>{label}</span>
            <span className="text-[11px]">{statusText(f)}</span>
          </div>
          <div className={`nx-mono mt-0.5 text-[11px] text-neutral-400 ${clip}`} title={`→ ${target}`}>→ {target}</div>
          <div className={`text-[10.5px] text-neutral-500 ${clip}`} title={f.sessionId}>{sourceName(f)}</div>
          {f.error && <div className="break-words text-[11px] text-red-300" role="alert">{translateMessage(f.error)}</div>}
        </div>
        <div className="flex shrink-0 items-center gap-1 max-[430px]:ml-auto">
          {f.status && f.status !== "active" && (
            <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busyForwardId === f.id} onClick={() => void retry(f)}>
              <IconRefresh size={11} />
              {tr("Retry")}
            </button>
          )}
          <button
            className="nx-btn nx-btn-danger nx-btn-xs"
            disabled={busyForwardId === f.id}
            onClick={() => void remove(f, label)}
          >
            <IconTrash size={11} />
            {f.status === "active" || !f.status ? tr("Stop") : tr("Remove")}
          </button>
        </div>
      </div>
    );
  };

  return (
    <div ref={paneRef} className="nx-pane">
      <div className="nx-toolbar">
        <IconNetwork size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{tr("Port forwarding")}</span>
        <span className="nx-hint hidden min-[560px]:inline">
          {forwards.data
            ? joinStats([
                tr("{count} local forwards", { count: localCount }),
                tr("{count} remote forwards", { count: remoteCount }),
                tr("{count} SOCKS5 proxies", { count: socksCount }),
                tr("refreshes every 5s"),
              ])
            : forwardsFailed
              ? tr("Failed to load forward list")
              : tr("Loading forwards")}
        </span>
        <div className="nx-spacer" />
        {sessionId && (
          <button
            className="nx-btn nx-btn-ghost nx-btn-sm"
            aria-pressed={!showAll}
            title={showAll ? tr("Showing forwards for all sessions; click to show the current session only") : tr("Showing forwards for the current session only; click to show all")}
            onClick={() => setShowAll((v) => !v)}
          >
            {showAll ? tr("All sessions") : tr("Current session only")}
          </button>
        )}
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={refresh}>
          <IconRefresh size={13} />
          {tr("Refresh")}
        </button>
      </div>

      <div className="min-h-0 flex-1 overflow-auto">
        {forwardsRefreshFailed && (
          <div className="flex flex-wrap items-center gap-2 border-b border-neutral-800/60 px-3 py-2 text-[11px] text-amber-300" role="status">
            <span>{tr("Could not refresh the forwarding list: {value}. The last successful result is kept.", { value: describeError(forwards.error) })}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void forwards.refetch()}>
              <IconRefresh size={12} />
              {tr("Retry")}
            </button>
          </div>
        )}
        {compact ? (
          <div>
            {forwards.isPending ? (
              <div className="nx-table-empty">{tr("Loading forward list…")}</div>
            ) : forwardsFailed ? (
              <div className="nx-table-empty">
                <span className="text-red-300">{tr("Could not load the forwarding list: {value}", { value: describeError(forwards.error) })}</span>
                <button className="nx-btn nx-btn-ghost nx-btn-sm ml-2" onClick={() => void forwards.refetch()}>
                  <IconRefresh size={12} />
                  {tr("Retry")}
                </button>
              </div>
            ) : list.length === 0 ? (
              <div className="nx-table-empty">{scoped && all.length > 0 ? tr("This session has no forwards yet") : tr("No forwards yet")}</div>
            ) : (
              list.map(compactCard)
            )}
          </div>
        ) : (
        <table className="nx-table">
          <thead>
            <tr>
              <th style={{ width: 132 }}>{tr("Type")}</th>
              <th style={{ width: 130 }}>{tr("Listen address")}</th>
              <th>{tr("Target")}</th>
              <th style={{ width: 150 }}>{tr("Session")}</th>
              <th style={{ width: 110 }}>{tr("Status")}</th>
              <th className="right-0 w-[150px] shadow-[inset_1px_0_0_var(--nx-border)]" />
            </tr>
          </thead>
          <tbody>
            {forwards.isPending ? (
              <tr>
                <td colSpan={6} className="nx-table-empty">
                  {tr("Loading forward list…")}
                </td>
              </tr>
            ) : forwardsFailed ? (
              <tr>
                <td colSpan={6} className="nx-table-empty">
                  <span className="text-red-300">{tr("Could not load the forwarding list: {value}", { value: describeError(forwards.error) })}</span>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-sm ml-2"
                    onClick={() => void forwards.refetch()}
                  >
                    <IconRefresh size={12} />
                    {tr("Retry")}
                  </button>
                </td>
              </tr>
            ) : list.length === 0 ? (
              <tr>
                <td colSpan={6} className="nx-table-empty">
                  {scoped && all.length > 0 ? tr("This session has no forwards yet") : tr("No forwards yet")}
                </td>
              </tr>
            ) : (
              list.map((f) => {
              const isSocks = f.kind === "socks";
              const isRemote = f.kind === "remote";
              const host = f.listenHost ?? listenHost;
              const label = `${host || tr("Unknown")}:${f.listenPort}`;
              return (
                <tr key={f.id}>
                  <td>
                    {typeBadge(f)}
                    {f.temporary && (
                      <span className="nx-badge ml-1" title={tr("Removed automatically when the session closes; listens on 127.0.0.1 only")}>{tr("Temporary")}</span>
                    )}
                  </td>
                  <td className="nx-mono font-semibold text-neutral-100">{label}</td>
                  <td className="nx-mono">
                    {isSocks ? (
                      <span className="text-neutral-500">
                        {rich(tr("Set by the client (in the browser / curl, enter {address})"), { address: <span className="nx-code">{label}</span> })}
                      </span>
                    ) : isKubeForward(f) ? (
                      <span>{kubeForwardTarget(f)}</span>
                    ) : (
                      <span>
                        {isRemote && <span className="text-neutral-500">{remoteTarget} </span>}
                        {f.targetHost}
                        <span className="text-neutral-600">:</span>
                        {f.targetPort}
                      </span>
                    )}
                  </td>
                  <td className="truncate text-neutral-400" title={f.sessionId}>
                    {sourceName(f)}
                  </td>
                  <td>
                    <span className={f.status === "failed" ? "text-red-300" : f.status === "reconnecting" ? "text-amber-300" : "text-green-300"}>
                      {f.status === "failed" ? tr("Failed") : f.status === "reconnecting" ? tr("Reconnecting") : tr("Running")}
                    </span>
                    {f.error && <div className="max-w-56 break-words text-[11px] text-red-300" role="alert">{translateMessage(f.error)}</div>}
                  </td>
                  <td className="nx-right sticky right-0 bg-[var(--nx-bg-pane)] shadow-[inset_1px_0_0_var(--nx-border)]">
                    <div className="flex justify-end gap-1">
                      {f.status && f.status !== "active" && (
                        <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busyForwardId === f.id} onClick={() => void retry(f)}>
                          <IconRefresh size={11} />
                          {tr("Retry")}
                        </button>
                      )}
                      <button
                        className="nx-btn nx-btn-danger nx-btn-xs pointer-coarse:h-8"
                        disabled={busyForwardId === f.id}
                        onClick={() => void remove(f, label)}
                      >
                        <IconTrash size={11} />
                        {f.status === "active" || !f.status ? tr("Stop") : tr("Remove")}
                      </button>
                    </div>
                  </td>
                </tr>
              );
              })
            )}
          </tbody>
        </table>
        )}
      </div>


      {compact && (
        <div className="flex shrink-0 items-center border-t border-neutral-800/60 bg-neutral-950/40 px-2.5 py-1">
          <button className="nx-btn nx-btn-ghost nx-btn-sm" aria-expanded={formOpen} onClick={() => setFormOpen((v) => !v)}>
            {formOpen ? tr("Collapse") : tr("+ New forward")}
          </button>
        </div>
      )}
      <div
        className={`max-h-[45%] shrink-0 overflow-auto border-t border-neutral-800/60 bg-neutral-950/40 p-3 ${compact ? "overscroll-contain [padding-bottom:calc(0.75rem+var(--nx-safe-bottom,0px))]" : ""} ${showForm ? "" : "hidden"}`}
        onFocus={compact ? keepFocusedFieldVisible : undefined}
      >
        {env.isPending && (
          <div className="mb-2 text-[11px] text-neutral-500" role="status">
            {tr("Checking forwarding environment…")}
          </div>
        )}
        {envFailed && (
          <div className="mb-2 flex flex-wrap items-center gap-2 text-[11px] text-red-300" role="alert">
            <span>{tr("Could not check the forwarding environment: {value}", { value: describeError(env.error) })}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void env.refetch()}>
              <IconRefresh size={12} />
              {tr("Retry")}
            </button>
          </div>
        )}
        {envRefreshFailed && (
          <div className="mb-2 flex flex-wrap items-center gap-2 text-[11px] text-amber-300" role="status">
            <span>{tr("Could not refresh the forwarding environment: {value}. The last successful result is kept.", { value: describeError(env.error) })}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void env.refetch()}>
              <IconRefresh size={12} />
              {tr("Retry")}
            </button>
          </div>
        )}
        <div className={compact ? "mb-2.5 grid grid-cols-3 gap-1.5" : "mb-2.5 flex flex-wrap items-center gap-1.5"}>
          <button
            className={`nx-btn nx-btn-sm ${kind === "local" ? "nx-btn-primary" : "nx-btn-ghost"}`}
            onClick={() => switchKind("local")}
          >
            <IconPlug size={13} />
            {tr("Local forwarding")}
          </button>
          <button
            className={`nx-btn nx-btn-sm ${kind === "remote" ? "nx-btn-primary" : "nx-btn-ghost"}`}
            onClick={() => switchKind("remote")}
          >
            <IconDownload size={13} />
            {tr("Remote forwarding")}
          </button>
          <button
            className={`nx-btn nx-btn-sm ${kind === "socks" ? "nx-btn-primary" : "nx-btn-ghost"}`}
            onClick={() => switchKind("socks")}
          >
            <IconGlobe size={13} />
            {tr("SOCKS5 proxy")}
          </button>
          <span className={compact ? "col-span-3 text-[11px] text-neutral-500" : "ml-1 text-[11px] text-neutral-500"}>
            {kind === "local"
              ? exposed
                ? tr("Map a fixed remote port to the server (for connecting to MySQL / Redis)")
                : tr("Map a fixed remote port to {localMachine} (for connecting to MySQL / Redis)", { localMachine: localMachineInSentence })
              : kind === "remote"
                ? WEB
                  ? tr("Listen on a port on the remote host and forward incoming traffic back to {remoteTarget} (lets the remote side reach {service})", { remoteTarget: localMachineInSentence, service: remoteServiceInSentence })
                  : tr("Listen on a port on the remote host and forward incoming traffic back to {remoteTarget} (lets the remote side reach a local service)", { remoteTarget: localMachineInSentence })
                : exposed
                  ? tr("Open a SOCKS5 proxy on the server; the client specifies the target when connecting (works with browsers, curl and proxychains)")
                  : tr("Open a SOCKS5 proxy on {localMachine}; the client specifies the target when connecting (works with browsers, curl and proxychains)", { localMachine: localMachineInSentence })}
          </span>
        </div>

        <div className={compact ? "grid grid-cols-2 items-start gap-x-2 gap-y-2" : "flex flex-wrap items-center gap-2"}>
          {kind === "remote" && (
            <>
              <div className={compact ? "order-none col-span-2 flex min-w-0 flex-col gap-1" : "contents"}>
              <label className="text-[11.5px] text-neutral-400" htmlFor={bindHostId}>
                {tr("Remote listen")}
              </label>
              <div className={compact ? "min-w-0" : "w-[150px] shrink-0"}>
                <input
                  id={bindHostId}
                  ref={bindHostRef}
                  className="nx-input nx-input-sm font-mono"
                  value={bindHost}
                  onChange={(e) => onBindHostChange(e.target.value)}
                  onBlur={onBindHostBlur}
                  placeholder="127.0.0.1"
                  aria-label={tr("Remote listen address")}
                  autoComplete="off"
                  aria-invalid={bindHostError ? true : undefined}
                  aria-describedby={bindHostError ? bindHostErrorId : undefined}
                />
                {bindHostError && (
                  <p id={bindHostErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                    {bindHostError}
                  </p>
                )}
              </div>
              </div>
              <span className={compact ? "hidden" : "text-neutral-600"}>:</span>
            </>
          )}
          <div className={compact ? "order-1 flex min-w-0 flex-col gap-1" : "contents"}>
          <label className="text-[11.5px] text-neutral-400" htmlFor={listenPortId}>
            {listenPortLabel}
          </label>
          <div className={compact ? "min-w-0" : "w-[92px] shrink-0"}>
            <input
              id={listenPortId}
              ref={listenPortRef}
              className="nx-input nx-input-sm font-mono"
              value={listenPort}
              onChange={(e) => onListenPortChange(e.target.value)}
              onBlur={onListenPortBlur}
              placeholder={DEFAULT_PORT[kind]}
              autoComplete="off"
              inputMode="numeric"
              aria-invalid={listenPortInvalid ? true : undefined}
              aria-describedby={listenPortInvalid ? listenPortErrorId : undefined}
            />
            {listenPortInvalid && (
              <p id={listenPortErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                {tr("{listenPortLabel} must be an integer between 1 and 65535", { listenPortLabel })}
              </p>
            )}
          </div>
          </div>
          {kind !== "socks" && (
            <>
              <span className={compact ? "hidden" : "text-neutral-600"}>→</span>
              <div className={compact ? "order-3 col-span-2 flex min-w-0 flex-col gap-1" : "contents"}>
              {compact && <span className="text-[11.5px] text-neutral-400" aria-hidden="true">{tr("Target host")}</span>}
              <div className={compact ? "min-w-0" : "min-w-[200px] flex-1"}>
                <input
                  ref={targetHostRef}
                  className="nx-input nx-input-sm font-mono"
                  value={targetHost}
                  onChange={(e) => onTargetHostChange(e.target.value)}
                  onBlur={onTargetHostBlur}
                  placeholder={
                    kind === "remote"
                      ? WEB
                        ? tr("Service host (resolved on the machine running NexTerm, e.g. 127.0.0.1)")
                        : tr("Local service host (resolved on this device, e.g. 127.0.0.1)")
                      : tr("Target host (resolved on the remote host, e.g. 172.17.0.5 / db.internal)")
                  }
                  aria-label={tr("Target host")}
                  autoComplete="off"
                  aria-invalid={targetHostError ? true : undefined}
                  aria-describedby={targetHostError ? targetHostErrorId : undefined}
                />
                {targetHostError && (
                  <p id={targetHostErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                    {targetHostError}
                  </p>
                )}
              </div>
              </div>
              <span className={compact ? "hidden" : "text-neutral-600"}>:</span>
              <div className={compact ? "order-2 flex min-w-0 flex-col gap-1" : "contents"}>
              {compact && <span className="text-[11.5px] text-neutral-400" aria-hidden="true">{tr("Target port")}</span>}
              <div className={compact ? "min-w-0" : "w-[92px] shrink-0"}>
                <input
                  ref={targetPortRef}
                  className="nx-input nx-input-sm font-mono"
                  value={targetPort}
                  onChange={(e) => onTargetPortChange(e.target.value)}
                  onBlur={onTargetPortBlur}
                  placeholder="3306"
                  aria-label={tr("Target port")}
                  autoComplete="off"
                  inputMode="numeric"
                  aria-invalid={targetPortError ? true : undefined}
                  aria-describedby={targetPortError ? targetPortErrorId : undefined}
                  onKeyDown={(e) => {
                    if (isImeKeyEvent(e)) return;
                    if (e.key === "Enter") void create();
                  }}
                />
                {targetPortError && (
                  <p id={targetPortErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                    {targetPortError}
                  </p>
                )}
              </div>
              </div>
            </>
          )}
          <button
            className={`nx-btn nx-btn-primary nx-btn-sm ${compact ? "order-4 col-span-2 w-full justify-center" : ""}`}
            disabled={busy || !sessionId || localSession || !env.data}
            title={!env.data ? tr("Waiting for the forwarding environment check to succeed") : undefined}
            onClick={() => void create()}
          >
            {busy ? <IconRefresh size={13} className="animate-spin" /> : null}
            {tr("Create")}
          </button>
        </div>

        <div className="nx-hint mt-2">
          {localSession ? (
            tr("\"This device\" cannot be used as a forwarding exit. Connect an SSH asset first, then create the forward.")
          ) : sessionId && !env.data ? (
            tr("The listen address is shown and creation is allowed only after the forwarding environment check succeeds.")
          ) : sessionId ? (
            kind === "remote" ? (
              <>
                {rich(
                  isLoopbackHost(bindHost)
                    ? tr("Forwarded through the SSH connection of the current session ({session}); the remote listen address is {address} (bound on the remote host, and only the remote machine itself can connect). It will be restored automatically after reconnecting.", { session: sessionName(sessionId) })
                    : tr("Forwarded through the SSH connection of the current session ({session}); the remote listen address is {address} (bound on the remote host, and open to the remote network; the risk is confirmed before creating). It will be restored automatically after reconnecting.", { session: sessionName(sessionId) }),
                  { address: <span className="nx-code">{bindHost}:{listenPort}</span> },
                )}
              </>
            ) : (
            <>
              {rich(
                !exposed
                  ? tr("Forwarded through the SSH connection of the current session ({session}); the listen address is {address}, and only {localMachine} can connect. Forwarding stops automatically when the session disconnects.", { session: sessionName(sessionId), localMachine: localMachineInSentence })
                  : kind === "socks"
                    ? tr("Forwarded through the SSH connection of the current session ({session}); the listen address is {address}, and open to the outside; the risk is confirmed before creating. Forwarding stops automatically when the session disconnects.", { session: sessionName(sessionId) })
                    : tr("Forwarded through the SSH connection of the current session ({session}); the listen address is {address}. Anyone who can reach this port can access the target service, so make sure the target service requires authentication. Forwarding stops automatically when the session disconnects.", { session: sessionName(sessionId) }),
                { address: <span className="nx-code">{listenHost}:{listenPort}</span> },
              )}
            </>
            )
          ) : (
            tr("No SSH session is available. Connect a host first, then create a forward.")
          )}
        </div>
      </div>
      <ForwardRules
        sessionId={sessionId}
        draft={{ listenPort, targetHost, targetPort }}
        canSave={kind === "local" && Boolean(sessionId) && !localSession && Boolean(env.data)}
        visible={visible}
      />
      {!sessionId && (
        <div className="shrink-0 border-t border-neutral-800/60 bg-neutral-950/20 px-3 py-2">
          <ForwardSettingsSection />
        </div>
      )}
      {kubeChallenge?.forward.kube && (
        <ProductionConfirmationDialog
          challenge={kubeChallenge.challenge}
          contentHash={kubeChallenge.challenge.commandHash}
          command={kubeForwardCommand(kubeChallenge.forward.kube.target)}
          onCancel={() => setKubeChallenge(null)}
          onConfirm={(names) => {
            const current = kubeChallenge;
            setKubeChallenge(null);
            void retry(current.forward, kubeConfirmation(current.challenge, names));
          }}
        />
      )}
    </div>
  );
}
