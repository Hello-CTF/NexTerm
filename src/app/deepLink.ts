import { assetApi, sessionApi, type Asset } from "../ipc/commands";
import { copyTextWithToast } from "../ui/copyWithToast";
import { ask } from "../ui/dialogs";
import { hasJump, hasProxyCommand, openHostDetail } from "../features/hosts/hostDetail";
import { connectAsset, useUi } from "./store";
import { t } from "../i18n";

const DEEP_LINK_PATTERN = /^nexterm:\/\/connect\/([^/?#]+)\/?$/;
const HOST_LINK_PREFIX = "nexterm://host/";
const HOST_LINK_PATTERN = /^nexterm:\/\/host\/([^/?#]+)\/?$/;

export function assetDeepLink(assetId: string): string {
  return `nexterm://connect/${assetId}`;
}

// hostDeepLink opens the host detail page; the id may be a device pseudo asset id (device/<id>), so it is encoded.
export function hostDeepLink(assetId: string): string {
  return `nexterm://host/${encodeURIComponent(assetId)}`;
}

// MAX_HOST_LINK_ID_LENGTH bounds the decoded id of a host link; real asset and device ids are far shorter.
const MAX_HOST_LINK_ID_LENGTH = 256;

function matchId(pattern: RegExp, url: string, maxLength = Infinity): string | null {
  const match = pattern.exec(url.trim());
  if (!match) return null;
  try {
    const id = decodeURIComponent(match[1]);
    return id && id.length <= maxLength ? id : null;
  } catch {
    return null;
  }
}

export function parseDeepLinkAssetId(url: string): string | null {
  return matchId(DEEP_LINK_PATTERN, url);
}

export function parseHostDeepLinkId(url: string): string | null {
  return matchId(HOST_LINK_PATTERN, url, MAX_HOST_LINK_ID_LENGTH);
}

// confirmLinkedConnect lets a link connect at once only to an asset the user already connected to here with its present
// settings; for any other it names the target and asks.
async function confirmLinkedConnect(asset: Asset): Promise<boolean> {
  // Without an answer the question says what the asset itself shows; what it takes from its group stays unsaid.
  const connection = await sessionApi.connectionKnown(asset.id)
    .catch(() => ({ known: false, viaJump: hasJump(asset), runsCommand: hasProxyCommand(asset) }));
  if (connection.known) return true;
  const host = asset.host ? `${asset.username ? `${asset.username}@` : ""}${asset.host}${asset.port ? `:${asset.port}` : ""}` : asset.kind;
  const question = [
    t("A link wants to connect to \"{name}\" ({address}). You have not connected to it here with its present settings. Connect only if you expected this.", { name: asset.name, address: host }),
    connection.viaJump && t("This host connects through a jump host, so connecting will sign in to the jump host."),
    connection.runsCommand && t("This host connects through a ProxyCommand, so connecting will run that command on this computer."),
  ];
  return ask(
    question.filter(Boolean).join("\n\n"),
    { title: t("Connect from a link?"), kind: "warning", confirmLabel: t("Connect") },
  );
}

export async function openDeepLink(url: string): Promise<void> {
  const { pushToast } = useUi.getState();
  // A host link only opens the detail page, which shows a missing or inaccessible host itself; it never connects.
  const hostId = parseHostDeepLinkId(url);
  if (hostId) {
    openHostDetail(hostId);
    return;
  }
  if (url.trim().startsWith(HOST_LINK_PREFIX)) {
    pushToast("error", t("Invalid host link"));
    return;
  }
  const assetId = parseDeepLinkAssetId(url);
  if (!assetId) {
    pushToast("error", t("Unrecognized NexTerm link"));
    return;
  }
  let asset: Asset;
  try {
    asset = await assetApi.get(assetId);
  } catch {
    pushToast("error", t("Failed to open the asset the link points to. Make sure the asset still exists and try again"));
    return;
  }
  if (!asset || asset.deletedAt) {
    pushToast("error", t("Failed to open the asset the link points to. Make sure the asset still exists and try again"));
    return;
  }
  if (!(await confirmLinkedConnect(asset))) return;
  await connectAsset({ id: asset.id, name: asset.name, kind: asset.kind, credId: asset.credId });
}

export function copyAssetDeepLink(assetId: string): void {
  copyLink(assetDeepLink(assetId));
}

export function copyHostDeepLink(assetId: string): void {
  copyLink(hostDeepLink(assetId));
}

function copyLink(link: string): void {
  void copyTextWithToast(link, t("Link copied"));
}
