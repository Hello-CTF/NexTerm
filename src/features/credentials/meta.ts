import { IconCode, IconKey, IconLock } from "../../ui/icons";
import { t } from "../../i18n";

type Icon = typeof IconKey;

export interface KindMeta {
  label: string;
  Icon: Icon;
  tone: string;
  bg: string;
}

export const KIND_META: Record<string, KindMeta> = {
  password: { label: t("Password"), Icon: IconLock, tone: "text-blue-400", bg: "bg-blue-500/12" },
  private_key: { label: t("Private key"), Icon: IconKey, tone: "text-purple-400", bg: "bg-purple-500/12" },
  api_key: { label: "API Key", Icon: IconCode, tone: "text-neutral-400", bg: "bg-white/[.06]" },
  kube_token: { label: t("Kubernetes token"), Icon: IconKey, tone: "text-sky-400", bg: "bg-sky-500/12" },
  kube_cert: { label: t("Kubernetes client certificate"), Icon: IconKey, tone: "text-sky-400", bg: "bg-sky-500/12" },
  kube_kubeconfig: { label: "Kubeconfig", Icon: IconCode, tone: "text-sky-400", bg: "bg-sky-500/12" },
};

export const NEW_KIND_ORDER = ["password", "private_key", "api_key"];

export function kindMeta(kind: string): KindMeta {
  return (
    KIND_META[kind] ?? {
      label: kind,
      Icon: IconKey,
      tone: "text-neutral-400",
      bg: "bg-white/[.06]",
    }
  );
}

export const KIND_ORDER = Object.keys(KIND_META);

export { formatTime } from "../../ui/format";
