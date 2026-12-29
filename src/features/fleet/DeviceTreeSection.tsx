// Asset tree device rows: mounts server-enrolled devices into the asset tree as plain rows, with no section chrome of any kind -
// no header row, no count, no refresh button, and no placeholder hints. While the device list is loading, when it failed to load,
// when no devices are enrolled, the component renders null. Offline and agent-less enrolled devices remain visible but disabled;
// management (enrollment, manual refresh, error details) lives in the device management view.
// Devices are not asset table records: they are excluded from asset search/CRUD/sync and cannot be edited or deleted.
// Which group a device sits in is recorded by a kind=device asset row (see AssetTree); row visuals and keyboard/click behavior match regular assets
// (role=treeitem, single/double click/Enter or the play button opens the device workspace).
// Renders nothing and issues no requests when logged out. Revoked devices are not listed at all (the device management view
// reveals them on demand); offline and agent-less devices remain visible with a status badge, disabled for terminal access.
// Revoking from the context menu removes the row immediately. Revocation requires two warning confirmations.
// Convergence cadence matches the device management view: WEB polls every 60s / desktop every 30s as fallback (coming online/newly enrolled/
// revoked elsewhere disappear on refresh), WEB additionally subscribes to device://status for realtime online flips
// (events win within the event threshold, otherwise heartbeat determination), and refetches immediately on event WS reconnect resync;
// the desktop has no event channel and relies on polling alone.

import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { connectDevice, deviceAssetId, useUi } from "../../app/store";
import { hostWorkspaceOf, openHostDetail } from "../hosts/hostDetail";
import { connectionModeMenu, ensureConnectionMode, useDevicePathNote, useDevicePathStore } from "./devicePath";
import { ask } from "../../ui/dialogs";
import { treeRowKeys } from "../../ui/rovingKeys";
import { describeError } from "../../ui/errorText";
import { ContextMenu, type MenuItem } from "../../ui/ContextMenu";
import { IconInfo, IconMonitor, IconPlay, IconTerminal, IconTrash } from "../../ui/icons";
import type { FleetDevice } from "../../ipc/fleetApi";
import { WEB } from "../../ipc/env";
import { EVENTS, listenEvent, type DeviceStatusEvent } from "../../ipc/events";
import { onEventsResync } from "../../ipc/webTransport";
import { fleetClient } from "./clients";
import { useFleetAccount } from "./useFleetAccount";
import { isOnline, ONLINE_THRESHOLD_MS } from "./format";
import { t } from "../../i18n";
import { isTouchShell } from "../../app/shell";

function openDevicesTab(): void {
  useUi.getState().addTab({ id: "devices", kind: "devices", title: t("Devices"), closable: true });
}

export interface DeviceTree {
  devices: FleetDevice[];
  onlineOf: (device: FleetDevice) => boolean;
  busyId: string | null;
  openMenu: (device: FleetDevice, x: number, y: number) => void;
  menuElement: React.ReactNode;
}

// Shared state of the device rows: the polled device list, realtime presence, the row context menu and revocation.
// The asset tree owns one instance and places the rows into groups; the standalone section renders them flat.
export function useDeviceTree(extraMenuItems?: (device: FleetDevice) => MenuItem[], expanded = true): DeviceTree {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const account = useFleetAccount();
  const userId = account.userId;
  const [menu, setMenu] = useState<{ x: number; y: number; device: FleetDevice } | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  // presence is the realtime signal from device://status events (device ID -> online state + receive time),
  // falling back to the heartbeat determination past the heartbeat threshold, same semantics as the device management view; always empty on desktop (no event channel).
  const [presence, setPresence] = useState<Record<string, { online: boolean; at: number }>>({});

  const devicesQuery = useQuery({
    queryKey: ["fleet-devices", userId],
    queryFn: () => fleetClient().devices(),
    enabled: Boolean(userId),
    staleTime: 15_000,
    refetchOnWindowFocus: false,
    // Poll every 60s only while the section is expanded (TanStack Query pauses refetchInterval while the page is hidden).
    refetchInterval: expanded ? 60_000 : false,
  });

  useEffect(() => {
    if (!userId || !expanded) return;
    setNow(Date.now());
    let timer: ReturnType<typeof setInterval> | null = null;
    const start = () => {
      if (timer !== null || (typeof document !== "undefined" && document.hidden)) return;
      timer = setInterval(() => setNow(Date.now()), 30_000);
    };
    const stop = () => {
      if (timer === null) return;
      clearInterval(timer);
      timer = null;
    };
    const onVisibility = () => {
      if (document.hidden) {
        stop();
      } else {
        setNow(Date.now());
        start();
      }
    };
    start();
    if (typeof document !== "undefined") document.addEventListener("visibilitychange", onVisibility);
    return () => {
      stop();
      if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [userId, expanded]);

  useEffect(() => {
    setPresence({});
  }, [userId]);

  // device://status realtime online/offline: only writes presence; badges and row disabled states update on render;
  // IDs not in the current account's device list (other users' devices) are never rendered and are naturally ignored. WEB only.
  useEffect(() => {
    if (!WEB || !userId) return;
    let cancelled = false;
    let unlisten: (() => void) | undefined;
    void listenEvent<DeviceStatusEvent>(EVENTS.deviceStatus, (p) => {
      if (!p || typeof p.deviceId !== "string" || typeof p.online !== "boolean") return;
      setPresence((prev) => ({ ...prev, [p.deviceId]: { online: p.online, at: Date.now() } }));
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, [userId]);

  // Refetch immediately when the event WS reconnects and may have missed events (resync), without waiting for the next poll round.
  useEffect(() => {
    if (!WEB || !userId) return;
    return onEventsResync(() => {
      void qc.invalidateQueries({ queryKey: ["fleet-devices", userId] });
    });
  }, [qc, userId]);

  // Effective online = realtime event first (within the heartbeat threshold), otherwise fall back to the heartbeat determination; non-agent devices are always offline.
  const onlineOf = (d: FleetDevice): boolean => {
    if (d.revoked_at !== 0 || !d.agent) return false;
    const p = presence[d.id];
    if (p && now - p.at <= ONLINE_THRESHOLD_MS) return p.online;
    return isOnline(d.agent.last_seen_at || d.last_seen_at, now);
  };

  const markRevoked = (id: string) => {
    qc.setQueryData<{ devices: FleetDevice[] }>(["fleet-devices", userId], (old) =>
      old ? { devices: old.devices.map((device) => device.id === id ? { ...device, revoked_at: Date.now() } : device) } : old,
    );
  };

  const revoke = async (device: FleetDevice) => {
    if (device.revoked_at !== 0 || busyId === device.id) return;
    const first = await ask(t("Revoke enrollment of the device \"{name}\"?\n\nOnce revoked, the device's sign-in credentials become invalid immediately and remote connections are disconnected.", { name: device.name }), {
      title: t("Revoke enrollment"),
      kind: "warning",
    });
    if (!first) return;
    const second = await ask(
      t("Confirm again: are you sure you want to revoke the enrollment of \"{name}\"?\n\nThis cannot be undone; to use it again, generate a new enrollment code and enroll it again.", { name: device.name }),
      { title: t("Confirm revoke"), kind: "warning" },
    );
    if (!second) return;
    setBusyId(device.id);
    try {
      await fleetClient().revoke(device.id);
      pushToast("success", t("Revoked enrollment of \"{name}\"", { name: device.name }));
      markRevoked(device.id);
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setBusyId(null);
    }
  };

  const buildMenu = (device: FleetDevice, disabledReason: string | null): MenuItem[] => {
    const items: MenuItem[] = [];
    items.push({
      kind: "item",
      label: t("Open workspace"),
      icon: <IconTerminal size={13} />,
      disabled: disabledReason !== null,
      hint: disabledReason ?? undefined,
      onSelect: () => {
        if (disabledReason === null) void connectDevice(device);
      },
    });
    items.push(
      { kind: "item", label: t("Host details"), icon: <IconInfo size={13} />, hint: t("Sessions, containers and metrics"), onSelect: () => openHostDetail(deviceAssetId(device.id)) },
      { kind: "item", label: t("Devices"), icon: <IconMonitor size={13} />, hint: t("Enrollment, autostart and revocation"), onSelect: openDevicesTab },
    );
    const pathItems = device.revoked_at === 0 ? connectionModeMenu(device.id, 13) : [];
    if (pathItems.length > 0) items.push({ kind: "separator" }, ...pathItems);
    const extra = extraMenuItems?.(device) ?? [];
    if (extra.length > 0) items.push({ kind: "separator" }, ...extra);
    if (device.revoked_at === 0) items.push(
      { kind: "separator" },
      {
        kind: "item",
        label: t("Revoke enrollment…"),
        icon: <IconTrash size={13} />,
        danger: true,
        disabled: busyId === device.id,
        hint: t("Sign-in credentials become invalid immediately"),
        onSelect: () => void revoke(device),
      },
    );
    return items;
  };

  // Revoked devices are never listed in the asset tree; they stay reachable only from the device management view.
  const devices = (devicesQuery.data?.devices ?? []).filter((device) => device.revoked_at === 0);
  const menuDevice = menu ? devices.find((device) => device.id === menu.device.id) : undefined;
  // The open menu re-renders once the device's stored connection mode has been read.
  useDevicePathStore((state) => (menuDevice ? state.modes[menuDevice.id] : undefined));

  const menuElement = (
    <ContextMenu
      state={
        menu && menuDevice
          ? {
              x: menu.x,
              y: menu.y,
              title: menuDevice.name,
              items: buildMenu(menuDevice, deviceOpenBlockReason(menuDevice, onlineOf(menuDevice))),
            }
          : null
      }
      onClose={() => setMenu(null)}
    />
  );

  return {
    devices: userId ? devices : [],
    onlineOf,
    busyId,
    openMenu: (device, x, y) => {
      ensureConnectionMode(device.id);
      setMenu({ x, y, device });
    },
    menuElement,
  };
}

export function DeviceTreeSection() {
  const { devices, onlineOf, busyId, openMenu, menuElement } = useDeviceTree();
  if (devices.length === 0) return null;
  return (
    <>
      {devices.map((device) => (
        <DeviceTreeRow
          key={device.id}
          device={device}
          online={onlineOf(device)}
          busy={busyId === device.id}
          onMenu={(x, y) => openMenu(device, x, y)}
        />
      ))}
      {menuElement}
    </>
  );
}

export function deviceOpenBlockReason(device: FleetDevice, online: boolean): string | null {
  if (device.revoked_at !== 0) return t("The device's enrollment was revoked, so the workspace cannot be opened");
  if (!device.agent) return t("The device agent is not installed on this device");
  if (!online) return t("The device is offline, so the workspace cannot be opened");
  if (!device.agent.terminal_enabled) return t("Remote terminal is turned off for this device");
  return null;
}

export function DeviceTreeRow({
  device,
  online,
  busy,
  onMenu,
  level = 1,
  onDragStart,
}: {
  device: FleetDevice;
  online: boolean;
  busy: boolean;
  onMenu: (x: number, y: number) => void;
  level?: number;
  // Present when the row can be dragged into an asset group.
  onDragStart?: (event: React.DragEvent<HTMLElement>) => void;
}) {
  const agent = device.agent;
  const disabledReason = deviceOpenBlockReason(device, online);
  const connectable = disabledReason === null;
  const status = device.revoked_at !== 0 ? t("Enrollment revoked") : !agent ? t("Device agent not installed") : !online ? t("Offline") : null;
  const longPressTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const longPressStart = useRef<{ x: number; y: number } | null>(null);
  const suppressClick = useRef(false);
  const pathNote = useDevicePathNote(useUi((state) => hostWorkspaceOf(state.workspaces, deviceAssetId(device.id))));

  const cancelLongPress = () => {
    if (longPressTimer.current !== null) clearTimeout(longPressTimer.current);
    longPressTimer.current = null;
    longPressStart.current = null;
  };

  useEffect(() => cancelLongPress, []);

  const open = () => {
    if (!connectable || busy) return;
    void connectDevice(device);
  };

  const tip = [
    device.name,
    agent?.platform || "",
    pathNote ?? "",
    disabledReason ?? (isTouchShell() ? t("Tap to open workspace · Long-press to manage") : t("Click to open workspace · Right-click to manage")),
  ]
    .filter(Boolean)
    .join(" · ");

  return (
    <>
      <div
        role="treeitem"
        aria-level={level}
        aria-disabled={!connectable}
        tabIndex={0}
        draggable={onDragStart !== undefined}
        onDragStart={onDragStart}
        className={`nx-row nx-row-oneline nx-row-reserve-actions ${connectable ? "" : "cursor-not-allowed opacity-55"}`}
        onClick={(e) => {
          if (suppressClick.current) {
            e.preventDefault();
            suppressClick.current = false;
            return;
          }
          open();
        }}
        onDoubleClick={open}
        onPointerDown={(e) => {
          suppressClick.current = false;
          if ((e.pointerType !== "touch" && e.pointerType !== "pen") || (e.target as HTMLElement).closest("button")) return;
          cancelLongPress();
          longPressStart.current = { x: e.clientX, y: e.clientY };
          longPressTimer.current = setTimeout(() => {
            longPressTimer.current = null;
            suppressClick.current = true;
            onMenu(e.clientX, e.clientY);
          }, 500);
        }}
        onPointerMove={(e) => {
          const start = longPressStart.current;
          if (start && (Math.abs(e.clientX - start.x) > 10 || Math.abs(e.clientY - start.y) > 10)) cancelLongPress();
        }}
        onPointerUp={cancelLongPress}
        onPointerCancel={cancelLongPress}
        onPointerLeave={cancelLongPress}
        onContextMenu={(e) => {
          e.preventDefault();
          const touchPress = longPressStart.current !== null;
          cancelLongPress();
          if (suppressClick.current) return;
          if (touchPress) suppressClick.current = true;
          onMenu(e.clientX, e.clientY);
        }}
        onKeyDown={(e) => {
          if (e.target !== e.currentTarget) return;
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            open();
            return;
          }
          if (e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) {
            e.preventDefault();
            const rect = e.currentTarget.getBoundingClientRect();
            onMenu(rect.left, rect.bottom);
            return;
          }
          treeRowKeys(e);
        }}
        title={tip}
      >
        <IconMonitor size={14} className="shrink-0 text-neutral-500" />
        <span className="nx-row-name min-w-0 flex-auto truncate">{device.name}</span>
        {status && <span className="nx-badge shrink-0">{status}</span>}
        {agent?.platform && <span className="nx-row-target min-w-0 truncate text-[11px] text-neutral-500">{agent.platform}</span>}
        <span className="nx-row-actions" onClick={(e) => e.stopPropagation()} onDoubleClick={(e) => e.stopPropagation()}>
          <button
            className="nx-icon-btn nx-icon-btn-sm"
            title={disabledReason ?? t("Open workspace")}
            aria-label={t("Open workspace {name}", { name: device.name })}
            disabled={!connectable || busy}
            onClick={open}
          >
            <IconPlay size={12} />
          </button>
        </span>
      </div>
    </>
  );
}
