import { assetApi, sessionApi } from "../ipc/commands";
import type { SshHostKeyProbeDto } from "../ipc/types";
import { ask } from "../ui/dialogs";
import { t } from "../i18n";
import { appError } from "../ui/errorText";
import { joinNames } from "../ui/listText";

export type HostKeyDetail = {
  host?: string;
  port?: number;
  keyType?: string;
  fingerprint?: string;
  key?: string;
  changed?: boolean;
  known?: { keyType?: string; fingerprint?: string }[];
};

type HostKeyPendingError = {
  code: string;
  message: string;
  detail?: HostKeyDetail;
};

export function hostKeyPendingError(e: unknown): HostKeyPendingError | null {
  const err = e as HostKeyPendingError | null;
  return err && err.code === "host_key_pending" ? err : null;
}

export function hostKeyQuestion(detail: HostKeyDetail | undefined): string {
  if (detail?.changed) {
    const previous = joinNames(
      (detail.known ?? []).map((known) => known.fingerprint).filter((fingerprint): fingerprint is string => Boolean(fingerprint)),
    );
    return t("The key of host {host}:{port} has changed\nPrevious fingerprint (SHA-256): {previous}\nNew fingerprint (SHA-256): {fingerprint}\nHost key type: {keyType}\nContinue only if you know the server's key was replaced; otherwise you may be connecting to an impostor.\nTrust the new fingerprint and continue?", { host: detail.host, port: detail.port, previous, fingerprint: detail.fingerprint, keyType: detail.keyType });
  }
  return t("First connection to {host}:{port}\nHost key type: {keyType}\nFingerprint (SHA-256): {fingerprint}\nTrust and continue? The fingerprint will be checked automatically afterward.", { host: detail?.host, port: detail?.port, keyType: detail?.keyType, fingerprint: detail?.fingerprint });
}

const inflightConfirms = new Map<string, Promise<boolean>>();

export function confirmHostKey(detail: HostKeyDetail | undefined): Promise<boolean> {
  const key = `${detail?.host ?? ""}:${detail?.port ?? 0}:${detail?.fingerprint ?? ""}`;
  const existing = inflightConfirms.get(key);
  if (existing) return existing;
  const promise = ask(hostKeyQuestion(detail), {
    title: detail?.changed ? t("Host key change warning") : t("Confirm host fingerprint"),
    kind: "warning",
  }).finally(() => {
    inflightConfirms.delete(key);
  });
  inflightConfirms.set(key, promise);
  return promise;
}

function ensureCurrent(isCurrent?: () => boolean): void {
  if (isCurrent && !isCurrent()) {
    throw appError("account_changed", t("The account was switched and the old connection was canceled"));
  }
}

export async function trustPresentedHostKey(detail: HostKeyDetail | undefined, isCurrent?: () => boolean): Promise<boolean> {
  if (!detail?.host || !detail?.port || !detail?.keyType || !detail?.fingerprint || !detail.key) return false;
  ensureCurrent(isCurrent);
  await assetApi.knownHostAccept(detail.host, detail.port, detail.keyType, detail.fingerprint, detail.key);
  return true;
}

export async function connectWithHostKeyConfirm<T>(connect: () => Promise<T>, isCurrent?: () => boolean): Promise<T | null> {
  try {
    ensureCurrent(isCurrent);
    return await connect();
  } catch (e) {
    ensureCurrent(isCurrent);
    const pending = hostKeyPendingError(e);
    if (!pending) throw e;
    const confirmed = await confirmHostKey(pending.detail);
    ensureCurrent(isCurrent);
    if (!confirmed) return null;
    if (!(await trustPresentedHostKey(pending.detail, isCurrent))) throw e;
    try {
      ensureCurrent(isCurrent);
      return await connect();
    } catch (retryError) {
      const retryPending = hostKeyPendingError(retryError);
      if (retryPending) {
        const detail = retryPending.detail;
        if (!detail?.host || !detail.port || !detail.fingerprint) throw retryPending;
        const previous = joinNames((detail?.known ?? []).map((key) => key.fingerprint).filter((fingerprint): fingerprint is string => Boolean(fingerprint)));
        throw {
          ...retryPending,
          message: detail?.changed
            ? t("The host key changed again after confirmation: {host}:{port}, previous fingerprint {previous}, current fingerprint {fingerprint}. Verify the host and try again.", { host: detail.host, port: detail.port, previous, fingerprint: detail.fingerprint })
            : t("The host key is still pending verification after confirmation: {host}:{port}, current fingerprint {fingerprint}. Verify the host and try again.", { host: detail?.host, port: detail?.port, fingerprint: detail?.fingerprint }),
        };
      }
      throw retryError;
    }
  }
}

export function hostKeyDetailFromProbe(probe: SshHostKeyProbeDto): HostKeyDetail {
  return {
    host: probe.host,
    port: probe.port,
    keyType: probe.keyType,
    fingerprint: probe.fingerprint,
    key: probe.key,
    changed: probe.state === "changed",
    known: probe.known,
  };
}

export async function confirmHostKeyIfNeeded(
  assetId: string,
  kind: string | undefined,
  isCurrent?: () => boolean,
): Promise<boolean> {
  if (kind !== "ssh" && kind !== "docker") return true;
  ensureCurrent(isCurrent);
  let probe: SshHostKeyProbeDto;
  try {
    probe = await sessionApi.probeHostKey(assetId);
  } catch (e) {
    ensureCurrent(isCurrent);
    const pending = hostKeyPendingError(e);
    if (!pending) return true;
    const confirmed = await confirmHostKey(pending.detail);
    ensureCurrent(isCurrent);
    if (!confirmed) return false;
    return trustPresentedHostKey(pending.detail, isCurrent);
  }
  ensureCurrent(isCurrent);
  if (probe.state === "known") return true;
  const detail = hostKeyDetailFromProbe(probe);
  const confirmed = await confirmHostKey(detail);
  ensureCurrent(isCurrent);
  if (!confirmed) return false;
  return trustPresentedHostKey(detail, isCurrent);
}
