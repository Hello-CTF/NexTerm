import { create } from "zustand";
import type { KubeResourceRef } from "../../ipc/kubeApi";

// An object a cluster tab should open: its kind, namespace ("" when cluster-scoped) and name.
export interface KubeFocusTarget {
  resource: KubeResourceRef;
  namespace: string;
  name: string;
}

export type KubeFocusRequest = KubeFocusTarget & { nonce: number };

interface KubeFocusState {
  // One pending request per cluster asset, consumed by that cluster's tab whether it is open already or opens next.
  requests: Record<string, KubeFocusRequest>;
  set: (assetId: string, target: KubeFocusTarget) => number;
  clear: (assetId: string, nonce: number) => void;
}

let nonceCounter = 0;

export const useKubeFocus = create<KubeFocusState>((set, get) => ({
  requests: {},
  set: (assetId, target) => {
    const nonce = ++nonceCounter;
    set({ requests: { ...get().requests, [assetId]: { ...target, nonce } } });
    return nonce;
  },
  clear: (assetId, nonce) => {
    const requests = get().requests;
    if (requests[assetId]?.nonce !== nonce) return;
    const rest = { ...requests };
    delete rest[assetId];
    set({ requests: rest });
  },
}));

export function requestKubeFocus(assetId: string, target: KubeFocusTarget): number {
  return useKubeFocus.getState().set(assetId, target);
}

export function clearKubeFocus(assetId: string, nonce: number): void {
  useKubeFocus.getState().clear(assetId, nonce);
}

// A request no cluster tab has taken this long after the tab was opened is dropped, so a later manual open of that
// cluster does not jump to an old hit.
export const KUBE_FOCUS_EXPIRY_MS = 10_000;

export function expireKubeFocus(assetId: string, nonce: number, delay = KUBE_FOCUS_EXPIRY_MS): void {
  setTimeout(() => clearKubeFocus(assetId, nonce), delay);
}

interface KubeConnectState {
  // Clusters the user asked to connect to, each until its tab has sent that request.
  requests: Record<string, number>;
}

export const useKubeConnect = create<KubeConnectState>(() => ({ requests: {} }));

// requestKubeConnect notes that the user opens this cluster now. A cluster tab that only came back with the saved layout
// has no such request, so the backend refuses it unless the user connected to the cluster here before.
export function requestKubeConnect(assetId: string): void {
  useKubeConnect.setState((state) => ({ requests: { ...state.requests, [assetId]: ++nonceCounter } }));
}

export function takeKubeConnect(assetId: string): boolean {
  const requests = useKubeConnect.getState().requests;
  if (requests[assetId] === undefined) return false;
  const rest = { ...requests };
  delete rest[assetId];
  useKubeConnect.setState({ requests: rest });
  return true;
}
