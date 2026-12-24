import { createContext, useContext, type ReactNode } from "react";

// Explicit contract for the R-11/R-12 settings slice. The production adapter
// lives in forwardSettingsIpc.ts and is mounted once per account generation
// by ForwardSettingsSection; tests inject fakes through
// ForwardSettingsApiProvider.
export interface ForwardRuleSettings {
  id: string;
  assetId: string;
  name: string;
  kind: string;
  listenHost: string;
  listenPort: number;
  targetHost: string;
  targetPort: number;
  autoStart: boolean;
  status: string;
}

// isAutoStartEligible reports whether a rule may offer auto-start: only
// local forwards bound strictly to 127.0.0.1. The check is structural, not
// informational — remote, SOCKS, and any non-loopback listener are excluded.
export function isAutoStartEligible(rule: Pick<ForwardRuleSettings, "kind" | "listenHost">): boolean {
  return rule.kind === "local" && rule.listenHost === "127.0.0.1";
}

export interface ForwardRecoverySettings {
  enabled: boolean;
  maxConcurrentConnections: number;
  skipProduction: boolean;
}

export const DEFAULT_FORWARD_RECOVERY_SETTINGS: ForwardRecoverySettings = {
  enabled: false,
  maxConcurrentConnections: 4,
  skipProduction: true,
};

// ForwardRecoverySkip is one asset the recovery deliberately did not touch,
// with the backend's reason.
export interface ForwardRecoverySkip {
  assetId: string;
  reason: string;
  // The name of a host that was skipped because the user has to connect to it by hand first.
  unconfirmed?: string;
}

export interface ForwardSettingsApi {
  listRules(): Promise<ForwardRuleSettings[]>;
  setRuleAutoStart(id: string, autoStart: boolean): Promise<void>;
  getRecoverySettings(): Promise<ForwardRecoverySettings>;
  setRecoverySettings(settings: ForwardRecoverySettings): Promise<void>;
  recoverNow(): Promise<ForwardRecoverySkip[]>;
}

const ForwardSettingsApiContext = createContext<ForwardSettingsApi | null>(null);

export function ForwardSettingsApiProvider(props: { api: ForwardSettingsApi; children?: ReactNode }) {
  return <ForwardSettingsApiContext.Provider value={props.api}>{props.children}</ForwardSettingsApiContext.Provider>;
}

export function useForwardSettingsApi(): ForwardSettingsApi {
  const api = useContext(ForwardSettingsApiContext);
  if (!api) throw new Error("ForwardSettingsApiProvider is not configured");
  return api;
}
