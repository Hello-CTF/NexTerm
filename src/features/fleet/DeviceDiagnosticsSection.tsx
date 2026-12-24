// Connection diagnostics card of a managed device's detail page: how the client reaches the device (relay or direct) and why.
// It reads on first show and on refresh, and again when the device's path changes. Desktop and mobile only.

import { useCallback, useEffect, useRef, useState } from "react";
import { fleetPathApi, type DeviceP2PDiagnostics } from "../../ipc/fleetPathApi";
import { describeError } from "../../ui/errorText";
import { IconNetwork, IconRefresh } from "../../ui/icons";
import { HostSection, SectionHint } from "../hosts/HostSections";
import { formatListTime } from "../../ui/format";
import { connectionModeLabel, devicePathLabel, devicePathReasonText } from "./devicePath";
import { t } from "../../i18n";

const MAX_SWITCHES = 5;

function natLabel(nat: string): string {
  switch (nat) {
    case "independent":
      return t("Endpoint-independent mapping");
    case "dependent":
      return t("Endpoint-dependent mapping");
    case "blocked":
      return t("UDP blocked");
    default:
      return t("Unknown");
  }
}

function serverPolicyLabel(state: string): string {
  if (state === "on") return t("On");
  if (state === "off") return t("Off");
  return t("Unknown");
}

function devicePolicyLabel(state: string, key: string): string {
  if (state === "on") return t("Enabled");
  if (state === "off") return key === "pending" ? t("Key awaiting confirmation") : t("No direct-connection key registered");
  return t("Unknown");
}

interface Verdict {
  // text is the one line on top: the current path and the first cause that keeps it off a direct connection.
  text: string;
  // mode is the stored connection mode, noting when a policy layer overrides it.
  mode: string;
}

// pathVerdict names the first blocking cause in the order the core checks them: the server switch, the device
// key, the user's relay choice, then whatever the last attempt reported. A layer that could not be read is never
// named as a cause.
function pathVerdict(data: DeviceP2PDiagnostics): Verdict {
  const { status, policy } = data;
  const path = devicePathLabel(status.path);
  const modeLabel = connectionModeLabel(status.mode);
  if (status.path !== "relay") return { text: t("Current: {path}", { path }), mode: modeLabel };
  const overridable = status.mode !== "relay";
  if (policy.server === "off") {
    return {
      text: t("Current: {path} — {cause}", { path, cause: t("The server has turned off direct connections") }),
      mode: overridable ? t("{mode} (the server has not enabled direct connections; using the relay for now)", { mode: modeLabel }) : modeLabel,
    };
  }
  if (policy.device === "off") {
    const cause = policy.deviceKey === "pending" ? t("The device's direct-connection key awaits confirmation") : t("The device has not enabled direct connections (its agent has not registered a direct-connection key)");
    return {
      text: t("Current: {path} — {cause}", { path, cause }),
      mode: overridable ? t("{mode} (the device has not enabled direct connections; using the relay for now)", { mode: modeLabel }) : modeLabel,
    };
  }
  // A refused grant is reported as server_disabled; with the server switch on it was the grant, not the switch.
  const cause =
    status.mode !== "relay" && status.reason === "server_disabled" && policy.server === "on"
      ? t("The server refused the direct connection grant")
      : devicePathReasonText(status.mode === "relay" ? "mode_relay" : status.reason);
  return { text: cause ? t("Current: {path} — {cause}", { path, cause }) : t("Current: {path}", { path }), mode: modeLabel };
}

function ms(value: number | null | undefined): string {
  return value == null ? "—" : `${Math.round(value)} ms`;
}

export function DeviceDiagnosticsSection({ deviceId, visible }: { deviceId: string; visible: boolean }) {
  const [data, setData] = useState<DeviceP2PDiagnostics | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const request = useRef(0);
  const shown = useRef(false);

  const load = useCallback(async () => {
    const id = ++request.current;
    setLoading(true);
    try {
      const next = await fleetPathApi.diagnostics(deviceId);
      if (request.current !== id) return;
      setData(next);
      setError(null);
    } catch (cause) {
      if (request.current === id) setError(describeError(cause));
    } finally {
      if (request.current === id) setLoading(false);
    }
  }, [deviceId]);

  useEffect(() => {
    if (!visible || shown.current) return;
    shown.current = true;
    void load();
  }, [visible, load]);

  useEffect(() => {
    if (!visible) return;
    let cancelled = false;
    let off: (() => void) | undefined;
    void fleetPathApi
      .onPathChange((status) => {
        if (status.deviceId === deviceId) void load();
      })
      .then((unlisten) => {
        if (cancelled) unlisten();
        else off = unlisten;
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
      off?.();
    };
  }, [visible, deviceId, load]);

  useEffect(
    () => () => {
      request.current += 1;
    },
    [],
  );

  const verdict = data ? pathVerdict(data) : null;
  const pair = data?.selectedPair;
  const switches = data ? [...data.recentSwitches].sort((a, b) => b.at - a.at).slice(0, MAX_SWITCHES) : [];
  const probed = data?.probed === true;
  const details: { label: string; value: string }[] = data
    ? [
        { label: t("Server direct connections"), value: serverPolicyLabel(data.policy.server) },
        { label: t("Device direct connections"), value: devicePolicyLabel(data.policy.device, data.policy.deviceKey) },
        { label: t("Local NAT"), value: probed ? natLabel(data.localNat) : t("Not checked") },
        { label: t("Device NAT"), value: probed ? natLabel(data.remoteNat) : t("Not checked") },
        { label: "STUN", value: probed ? (data.stunReachable ? t("Reachable") : t("Unreachable")) : t("Not checked") },
        { label: t("Packet loss"), value: data.lossPct == null ? "—" : `${data.lossPct.toFixed(1)}%` },
        { label: t("Direct RTT"), value: ms(data.directRttMs) },
        { label: t("Relay RTT"), value: ms(data.relayRttMs) },
      ]
    : [];

  return (
    <HostSection
      title={t("Connection diagnostics")}
      icon={<IconNetwork size={14} />}
      testId="host-path-diagnostics"
      actions={
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={loading} onClick={() => void load()}>
          <IconRefresh size={11} className={loading ? "animate-spin" : ""} />
          {t("Refresh")}
        </button>
      }
    >
      {error && <p className="m-0 text-[12px] text-red-300">{t("Could not read: {error}", { error })}</p>}
      {!data ? (
        !error && <SectionHint>{t("Reading…")}</SectionHint>
      ) : (
        <>
          <p className="m-0 break-words text-[12px] text-neutral-100" data-testid="host-path-verdict">
            {verdict?.text}
          </p>
          <dl className="m-0 text-[12px]">
            <div className="min-w-0">
              <dt className="nx-hint text-[11px]">{t("Connection method")}</dt>
              <dd className="m-0 break-words text-neutral-100">{verdict?.mode}</dd>
            </div>
          </dl>
          <SectionHint>{t("The relay forwards traffic through the server and always works; a direct connection is peer-to-peer with lower latency, and needs both the server and the device to support it.")}</SectionHint>
          <details className="min-w-0 text-[12px]">
            <summary className="nx-hint cursor-pointer select-none text-[11px]">{t("Details")}</summary>
            <dl className="m-0 mt-1.5 grid grid-cols-2 gap-x-4 gap-y-1.5">
              {details.map((row) => (
                <div key={row.label} className="min-w-0">
                  <dt className="nx-hint text-[11px]">{row.label}</dt>
                  <dd className="m-0 break-words font-mono text-neutral-100">{row.value}</dd>
                </div>
              ))}
              <div className="col-span-2 min-w-0">
                <dt className="nx-hint text-[11px]">{t("Selected candidate pair")}</dt>
                <dd className="m-0 break-all font-mono text-neutral-100">
                  {pair ? `${pair.local} ↔ ${pair.remote}${pair.type ? ` · ${pair.type}` : ""}` : "—"}
                </dd>
              </div>
            </dl>
            <div className="mt-1.5 flex min-w-0 flex-col gap-0.5">
              <span className="nx-hint text-[11px]">{t("Recent switches")}</span>
              {switches.length === 0 ? (
                <SectionHint>{t("No switches yet")}</SectionHint>
              ) : (
                <ul className="m-0 flex list-none flex-col gap-0.5 p-0" aria-label={t("Recent switches")}>
                  {switches.map((item) => {
                    const why = devicePathReasonText(item.reason);
                    return (
                      <li key={`${item.at}-${item.from}-${item.to}`} className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-neutral-300">
                        <span className="shrink-0 font-mono text-[11px] text-neutral-500">{formatListTime(item.at)}</span>
                        <span className="shrink-0">{`${devicePathLabel(item.from)} → ${devicePathLabel(item.to)}`}</span>
                        {why && <span className="nx-hint min-w-0 [overflow-wrap:anywhere]">{why}</span>}
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          </details>
        </>
      )}
    </HostSection>
  );
}
