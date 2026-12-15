import type { Asset } from "../../ipc/commands";
import type { MenuItem } from "../../ui/ContextMenu";
import type { DetectedTarget } from "./terminalLinkProvider";
import { t } from "../../i18n";

export interface TargetMenuDeps {
  sessionId: string;
  listAssets: () => Promise<Asset[]>;
  openHostDetail: (assetId: string) => void;
  openAssetDraft: (draft: { kind: "ssh"; name: string; host: string; port: number }) => void;
  // Registered local-forward integration, if any.
  createLocalForward?: (request: { sessionId: string; host: string; port: number }) => void | Promise<void>;
  // Fallback: the session's port forwarding tab.
  openForwardTab: (sessionId: string) => void;
  // False for a session without a command channel (Telnet), which cannot forward ports.
  forwardSupported?: boolean;
  copy: (text: string) => Promise<void>;
  toast: (kind: "info" | "success" | "error", text: string) => void;
  describeError: (error: unknown) => string;
}

export function isIpAddress(host: string): boolean {
  const bare = host.startsWith("[") && host.endsWith("]") ? host.slice(1, -1) : host;
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(bare);
  if (v4) return v4.slice(1).every((part) => Number(part) <= 255);
  return bare.includes(":") && /^[0-9a-fA-F:.]+$/.test(bare) && bare.split(":").length <= 9;
}

async function openExistingAsset(host: string, deps: TargetMenuDeps): Promise<void> {
  let assets: Asset[];
  try {
    assets = await deps.listAssets();
  } catch (error) {
    deps.toast("error", t("Failed to read the asset list: {describeError}", { describeError: deps.describeError(error) }));
    return;
  }
  const wanted = host.toLowerCase();
  const matches = assets.filter((asset) => (asset.host ?? "").toLowerCase() === wanted);
  if (matches.length === 0) {
    deps.toast("info", t("No asset has host {host}", { host }));
    return;
  }
  deps.openHostDetail(matches[0].id);
  if (matches.length > 1) {
    deps.toast("info", t("{length} assets have the host {host}; the first one was opened: {name}", { length: matches.length, host, name: matches[0].name }));
  }
}

export function buildTargetMenu(target: DetectedTarget, deps: TargetMenuDeps): MenuItem[] {
  const items: MenuItem[] = [{ kind: "group", label: t("Address {text}", { text: target.text }) }];
  const bareHost = target.host.replace(/^\[|\]$/g, "");
  if (isIpAddress(target.host)) {
    items.push(
      { kind: "item", label: t("Open existing asset"), onSelect: () => void openExistingAsset(bareHost, deps) },
      {
        kind: "item",
        label: t("New SSH asset"),
        onSelect: () => deps.openAssetDraft({ kind: "ssh", name: bareHost, host: bareHost, port: 22 }),
      },
    );
  }
  if (target.kind === "hostport" && target.port !== undefined && deps.forwardSupported !== false) {
    const port = target.port;
    items.push({
      kind: "item",
      label: t("Create local forward → {bareHost}:{port}", { bareHost, port }),
      onSelect: () => {
        if (deps.createLocalForward) {
          void Promise.resolve(deps.createLocalForward({ sessionId: deps.sessionId, host: bareHost, port })).catch(
            (error: unknown) => deps.toast("error", t("Failed to create local forward: {describeError}", { describeError: deps.describeError(error) })),
          );
          return;
        }
        deps.openForwardTab(deps.sessionId);
        deps.toast("info", t("Enter the target {bareHost}:{port} in port forwarding", { bareHost, port }));
      },
    });
  }
  items.push({
    kind: "item",
    label: t("Copy address"),
    onSelect: () =>
      void deps.copy(target.text).then(
        () => deps.toast("success", t("Address copied")),
        (error: unknown) => deps.toast("error", t("Failed to copy address: {describeError}", { describeError: deps.describeError(error) })),
      ),
  });
  return items;
}
