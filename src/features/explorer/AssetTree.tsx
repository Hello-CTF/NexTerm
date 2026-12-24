import { Fragment, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { defaultRangeExtractor, useVirtualizer } from "@tanstack/react-virtual";
import { ask, askChoice, pickKeyFile, promptText } from "../../ui/dialogs";
import { assetApi, sessionApi, vaultApi, type Asset, type AssetGroup } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { onAssetDataChanged } from "../../ipc/assetEvents";
import { browserFilesAvailable } from "../../ipc/webFiles";
import {
  assetConnectionProblemKey,
  connectAsset,
  connectQuickTarget,
  deviceAssetId,
  noticeLiveAssetEdit,
  useConnectionProblem,
  useSessionList,
  useUi,
} from "../../app/store";
import { copyAssetDeepLink } from "../../app/deepLink";
import { isMobileShell, isTouchShell, useCoarsePointer } from "../../app/shell";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { ContextMenu, type MenuItem } from "../../ui/ContextMenu";
import { useServerAccountRestrictions } from "../auth/useServerAccountRestrictions";
import { HOST_APP_LIMIT_TEXT, hostAppLimits } from "./hostAppLimits";
import { ServerRestrictionNote } from "../auth/ServerRestrictionNote";
import { Select } from "../../ui/Select";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { LoadError } from "../../ui/LoadError";
import { resolveInlineKeyContent, useInlineKeyPicker } from "../credentials/keyStaging";
import { useVaultInitGate } from "../credentials/useVaultInitGate";
import { cloneAsset } from "./assetClone";
import { useAssetVisibility } from "./assetVisibility";
import { restrictTemplateForServer, useConnectTemplates, type ConnectTemplate } from "./connectTemplates";
import { formatSshCommand, sshCommandCopyable } from "./sshCommand";
import { useGroupCollapse } from "./groupCollapse";
import { normalizeAssetTags } from "./assetSearch";
import { BACKUP_BEFORE_OVERWRITE_KEY, FILE_CHANNEL_KEY, PASTE_NO_RANDOM_DIR_KEY, PASTE_TERMINAL_DIR_KEY, PASTE_UPLOAD_DIR_KEY, validatePasteDirOptions } from "../terminal/pasteUploadDir";
import {
  ASSET_ICON_NAMES,
  assetIcon,
  IconChevronDown,
  IconChevronRight,
  IconClose,
  IconCommand,
  IconCopy,
  IconCheck,
  IconDownload,
  IconEdit,
  IconEye,
  IconEyeOff,
  IconFolder,
  IconGlobe,
  IconLoader,
  IconLayers,
  IconList,
  IconPlay,
  IconPlug,
  IconPlus,
  IconSearch,
  IconServer,
  IconTerminal,
  IconTrash,
  IconXCircle,
  IconArrowUp,
  IconArrowDown,
} from "../../ui/icons";
import { SnippetsPanel } from "./SnippetsPanel";
import { SshImportDialog } from "./SshImportDialog";
import { InventoryDialog } from "./InventoryDialog";
import { DeviceTreeRow, useDeviceTree } from "../fleet/DeviceTreeSection";
import { hostDetailLabel, openHostDetail } from "../hosts/hostDetail";
import { kubeOverviewTab } from "../kube/kubeModel";
import { KUBE_ASSET_KIND } from "../../ipc/kubeApi";
import { BulkMaintenanceDialog } from "../execbatch/BulkMaintenancePanel";
import { ProjectSelector } from "./ProjectSelector";
import {
  assetKindFields,
  defaultCommandAsCtrl,
  isRemoteDesktopKind,
  readRemoteDesktopOptions,
  optionsForKindChange,
  readTelnetLocalEcho,
  writeTelnetOptions,
  type TelnetLocalEcho,
  validateResolution,
  writeRemoteDesktopOptions,
  readWinRMAuthOptions,
  writeWinRMAuthOptions,
  type AssetFormKind,
  type RemoteDesktopOptions,
  type WinRMAuthOptions,
} from "./assetKindFields";
import { fleetClient } from "../fleet/clients";
import { RemoteDesktopFields } from "./RemoteDesktopFields";
import { WakeFields } from "./WakeFields";
import { WinRMAuthFields } from "./WinRMAuthFields";
import { LocalShellFields } from "./LocalShellFields";
import { formatShellArgs, parseShellArgs, readShellArgs, shellArgsError } from "./shellArgs";
import {
  GroupDefaultsFields,
  editedGroupDefaults,
  groupDefaultsFrom,
  groupDefaultsRequest,
  inheritanceChangesOnMove,
  inheritedPlaceholder,
  InheritanceHint,
  moveConfirmationText,
  useAssetInheritance,
} from "./groupInheritance";
import { canWake, hasWakeErrors, readWakeOptions, validateWakeOptions, writeWakeOptions, type WakeOptions } from "./wakeOptions";
import { wakeAsset } from "./wakeAction";
import { assetInventoryMetadata, inventorySourceLabel, inventoryTargetText, isInventoryOnlyKind } from "./inventory";
import { EVENTS, listenEvent } from "../../ipc/events";
import {
  ALL_PROJECTS,
  filterAssetsForProject,
  filterGroupsForProject,
} from "../../app/projectFocus";
import { t as tr, translateMessage } from "../../i18n";
import { KubeAssetSection, keepsKubeCredential, kubeCredentialKind, readKubeForm, writeKubeOptions, type KubeAssetForm } from "../kube/KubeAssetSection";
import { joinNames, joinSentences, labeled, quoted, withNote } from "../../ui/listText";

const ASSET_IDENTITY_KEY = "nexterm.assetIdentity.v1";

function loadDetailedAssetIdentity(): boolean {
  try {
    return localStorage.getItem(ASSET_IDENTITY_KEY) !== "compact";
  } catch {
    return true;
  }
}

const assetIdentityMeasurements = new Map<Element, () => void>();
let assetIdentityObserver: ResizeObserver | null = null;

function remeasureAssetIdentities(): void {
  for (const measure of new Set(assetIdentityMeasurements.values())) measure();
}

function watchAssetIdentityWidth(nodes: Element[], measure: () => void): () => void {
  if (assetIdentityMeasurements.size === 0) window.addEventListener("resize", remeasureAssetIdentities);
  if (!assetIdentityObserver && typeof ResizeObserver !== "undefined") {
    assetIdentityObserver = new ResizeObserver((entries) => {
      const callbacks = new Set<() => void>();
      for (const entry of entries) {
        const callback = assetIdentityMeasurements.get(entry.target);
        if (callback) callbacks.add(callback);
      }
      for (const callback of callbacks) callback();
    });
  }
  for (const node of nodes) {
    assetIdentityMeasurements.set(node, measure);
    assetIdentityObserver?.observe(node);
  }
  return () => {
    for (const node of nodes) {
      assetIdentityObserver?.unobserve(node);
      assetIdentityMeasurements.delete(node);
    }
    if (assetIdentityMeasurements.size === 0) {
      assetIdentityObserver?.disconnect();
      assetIdentityObserver = null;
      window.removeEventListener("resize", remeasureAssetIdentities);
    }
  };
}

// Declaration order is the order of the kind picker: terminals, remote desktops, databases, then containers.
const KIND_LABEL: Record<string, string> = {
  ssh: "SSH",
  telnet: "Telnet",
  local: tr("Local terminal"),
  winrm: "WinRM",
  rdp: "RDP",
  vnc: "VNC",
  mysql: "MySQL / MariaDB",
  postgres: "PostgreSQL",
  redis: "Redis",
  k8s: tr("Kubernetes cluster"),
  docker: tr("Docker host"),
  "docker-context": tr("Docker context (record only, cannot connect)"),
  kubernetes: tr("Kubernetes (record only, cannot connect)"),
};


const DRAG_ASSET = "application/x-nexterm-asset";
const DRAG_GROUP = "application/x-nexterm-group";
// A dragged group also carries its parent in a type name, because a drop target can read the types but not the
// data while the drag is over it; groups reorder only among the groups that share their parent.
const dragGroupParentType = (parentId: string | null) => `application/x-nexterm-group-parent-${(parentId ?? "root").toLowerCase()}`;

const ASSET_FIELD_IDLE_VALIDATION_MS = 500;

function validateAssetHost(value: string): string | null {
  const h = value.trim();
  if (!h) return tr("Enter a host");
  if (/\s/.test(h)) return tr("The host cannot contain spaces");
  return null;
}

function validateAssetPort(port: number): string | null {
  if (!Number.isInteger(port) || port < 1 || port > 65535) return tr("The port must be between 1 and 65535");
  return null;
}

const TERMINAL_ENCODINGS = ["utf-8", "gbk", "gb18030", "big5", "latin1"];

const ENV_LINE_PATTERN = /^([A-Za-z_][A-Za-z0-9_]*)=(.*)$/;

function isNonDefaultEncoding(value: unknown): boolean {
  return typeof value === "string" && value.trim() !== "" && value.trim().toLowerCase() !== "utf-8" && value.trim().toLowerCase() !== "utf8";
}

function formatEnvText(value: unknown): string {
  if (!value || typeof value !== "object" || Array.isArray(value)) return "";
  return Object.entries(value as Record<string, unknown>)
    .map(([key, item]) => `${key}=${typeof item === "string" ? item : String(item)}`)
    .join("\n");
}

function parseEnvText(text: string): { ok: true; env: Record<string, string> } | { ok: false; error: string } {
  const env: Record<string, string> = {};
  const lines = text.split("\n");
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index].trim();
    if (!line) continue;
    const match = ENV_LINE_PATTERN.exec(line);
    if (!match) {
      return { ok: false, error: tr("Line {value} of the environment variables is not a valid KEY=VALUE: {line}", { value: index + 1, line }) };
    }
    env[match[1]] = match[2];
  }
  return { ok: true, env };
}

function treeRowKeyDown(event: React.KeyboardEvent<HTMLElement>): void {
  if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
  const tree = event.currentTarget.closest("[role='tree']");
  if (!tree) return;
  const rows = [...tree.querySelectorAll<HTMLElement>("[role='treeitem']")];
  const index = rows.indexOf(event.currentTarget);
  const next = event.key === "ArrowDown" ? index + 1 : index - 1;
  if (index < 0 || next < 0 || next >= rows.length) return;
  event.preventDefault();
  rows[next]?.focus();
}

const SKELETON_ROW_WIDTHS = ["w-3/5", "w-2/5", "w-1/2", "w-3/5", "w-2/5"];

function AssetTreeSkeleton() {
  return (
    <div role="status" aria-label={tr("Loading assets")}>
      <span className="nx-sr-only">{tr("Loading assets…")}</span>
      <div aria-hidden="true">
        {SKELETON_ROW_WIDTHS.map((width, i) => (
          <div key={i} className="nx-row cursor-default">
            <span className="h-3.5 w-3.5 shrink-0 animate-pulse rounded-sm bg-neutral-800 motion-reduce:animate-none" />
            <span
              className={`h-3 min-w-0 animate-pulse rounded-sm bg-neutral-800 motion-reduce:animate-none ${width}`}
            />
            <span className="nx-spacer" />
            <span className="h-3 w-12 shrink-0 animate-pulse rounded-sm bg-neutral-800/70 motion-reduce:animate-none" />
          </div>
        ))}
      </div>
    </div>
  );
}

type AssetTreeItem =
  | { key: string; kind: "asset"; asset: Asset; orphaned?: boolean }
  | { key: string; kind: "group"; node: GroupTreeNode };

interface GroupTreeNode {
  group: AssetGroup;
  assets: Asset[];
  children: GroupTreeNode[];
  totalAssets: number;
  path: string;
  issue: "missing-parent" | "cycle" | null;
}

function groupHierarchy(groups: AssetGroup[], assetsByGroup: Map<string | null, Asset[]>): GroupTreeNode[] {
  const groupsById = new Map(groups.map((group) => [group.id, group]));
  const issues = new Map<string, GroupTreeNode["issue"]>();
  for (const group of groups) {
    if (group.parentId && !groupsById.has(group.parentId)) issues.set(group.id, "missing-parent");
  }
  const done = new Set<string>();
  for (const group of groups) {
    const chain: AssetGroup[] = [];
    const seen = new Map<string, number>();
    let cursor: AssetGroup | undefined = group;
    while (cursor && !done.has(cursor.id)) {
      const previous = seen.get(cursor.id);
      if (previous !== undefined) {
        const cycle = chain.slice(previous).map((item) => item.id).sort();
        issues.set(cycle[0], "cycle");
        break;
      }
      seen.set(cursor.id, chain.length);
      chain.push(cursor);
      cursor = cursor.parentId ? groupsById.get(cursor.parentId) : undefined;
    }
    for (const item of chain) done.add(item.id);
  }
  const nodes = new Map<string, GroupTreeNode>(groups.map((group) => [group.id, {
    group, assets: assetsByGroup.get(group.id) ?? [], children: [], totalAssets: 0,
    path: group.name, issue: issues.get(group.id) ?? null,
  }]));
  const roots: GroupTreeNode[] = [];
  for (const group of groups) {
    const node = nodes.get(group.id)!;
    const parent = node.issue ? null : (group.parentId ? nodes.get(group.parentId) : null);
    if (parent) parent.children.push(node);
    else roots.push(node);
  }
  const decorate = (node: GroupTreeNode, parentPath = "") => {
    node.path = parentPath ? `${parentPath} / ${node.group.name}` : node.group.name;
    node.totalAssets = node.assets.length;
    for (const child of node.children) {
      decorate(child, node.path);
      node.totalAssets += child.totalAssets;
    }
  };
  for (const root of roots) decorate(root);
  return roots;
}

function groupContainsAsset(node: GroupTreeNode, assetId: string): boolean {
  return node.assets.some((asset) => asset.id === assetId) || node.children.some((child) => groupContainsAsset(child, assetId));
}

function groupRowEstimate(node: GroupTreeNode): number {
  return 32 + node.assets.length * 30 + node.children.reduce((height, child) => height + groupRowEstimate(child), 0);
}

function groupPathOptions(groups: AssetGroup[]): { id: string; path: string }[] {
  const options: { id: string; path: string }[] = [];
  const visit = (node: GroupTreeNode) => {
    options.push({ id: node.group.id, path: node.path });
    node.children.forEach(visit);
  };
  groupHierarchy(groups, new Map()).forEach(visit);
  return options;
}

function groupIsDescendant(groups: AssetGroup[], candidateId: string, ancestorId: string): boolean {
  const byId = new Map(groups.map((group) => [group.id, group]));
  const seen = new Set<string>();
  let current: AssetGroup | undefined = byId.get(candidateId);
  while (current?.parentId && !seen.has(current.id)) {
    if (current.parentId === ancestorId) return true;
    seen.add(current.id);
    current = byId.get(current.parentId);
  }
  return false;
}

type AssetMoveError = {
  targetGroupId: string | null;
  sourceName: string;
  targetName: string;
  message: string;
};

// The bulk maintenance dialog lists sessions; it subscribes on its own so the tree does not follow them.
function BulkMaintenance({ onClose }: { onClose: () => void }) {
  const sessions = useSessionList();
  return <BulkMaintenanceDialog sessions={sessions} onClose={onClose} />;
}

// ASSET_DELETE_NOTE says what deleting an asset keeps.
const ASSET_DELETE_NOTE = () =>
  tr("The asset is removed from the list; credentials in the credential vault are kept, and existing terminal history can still be viewed.");

export function AssetTree() {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const leftOpen = useUi((s) => s.leftOpen);
  const leftWidth = useUi((s) => s.leftWidth);
  const activeProject = useUi((s) => s.activeProject);
  const [bulkMaintenanceOpen, setBulkMaintenanceOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [detailedIdentity, setDetailedIdentity] = useState(loadDetailedAssetIdentity);
  const [editing, setEditing] = useState<"none" | "asset" | "group">("none");
  const [editingAsset, setEditingAsset] = useState<Asset | null>(null);
  const [editingGroup, setEditingGroup] = useState<AssetGroup | null>(null);
  const [presetGroup, setPresetGroup] = useState<string | null>(null);
  const [renamingGroup, setRenamingGroup] = useState<AssetGroup | null>(null);
  const [groupBusyId, setGroupBusyId] = useState<string | null>(null);
  const [groupError, setGroupError] = useState<{ id: string; message: string; action: "delete" | "repair" } | null>(null);
  const [assetError, setAssetError] = useState<{ id: string; message: string; mode?: "keep" | "disconnect" | "close" } | null>(null);
  const [moveErrors, setMoveErrors] = useState<Record<string, AssetMoveError>>({});
  const [movingTargets, setMovingTargets] = useState<Record<string, string>>({});
  const pendingMovesRef = useRef(new Set<string>());
  const [snippetsOpen, setSnippetsOpen] = useState(false);
  const [importing, setImporting] = useState(false);
  const [inventoryOpen, setInventoryOpen] = useState(false);
  const [rowMenu, setRowMenu] = useState<{ x: number; y: number; asset: Asset } | null>(null);
  const [treeMenu, setTreeMenu] = useState<{ x: number; y: number } | null>(null);
  const [headerMenu, setHeaderMenu] = useState<{ kind: "new" | "view"; x: number; y: number } | null>(null);
  const treeRef = useRef<HTMLDivElement>(null);
  const assetRowElementsRef = useRef(new Map<string, HTMLDivElement>());
  const focusedAssetIdRef = useRef<string | null>(null);
  const [restoreFocusId, setRestoreFocusId] = useState<string | null>(null);
  const { hiddenIds, showHidden, setShowHidden, hide, unhide } = useAssetVisibility();

  const assets = useQuery({
    queryKey: ["assets"],
    queryFn: () => assetApi.list(),
    refetchOnWindowFocus: false,
  });
  // kind=device rows record which group a fleet device sits in; the devices themselves come from the fleet service.
  const deviceRefs = useQuery({
    queryKey: ["device-refs"],
    queryFn: () => assetApi.deviceRefs(),
    refetchOnWindowFocus: false,
  });
  // The menu builder runs while the device tree renders, before the group map below exists, so it reads the latest through a ref.
  const deviceGroupIdsRef = useRef(new Map<string, string>());
  const groupPathsRef = useRef<ReadonlyMap<string, string>>(new Map());
  const deviceTree = useDeviceTree((device) => [
    ...groupMoveItems(deviceAssetId(device.id), deviceGroupIdsRef.current.get(device.id) ?? null),
    ...(deviceGroupIdsRef.current.has(device.id) ? [{
      kind: "item" as const,
      label: tr("Remove from group"),
      icon: <IconFolder size={13} />,
      onSelect: () => void moveAsset(deviceAssetId(device.id), null),
    }] : []),
  ]);
  const groups = useQuery({
    queryKey: ["groups"],
    queryFn: () => assetApi.groupList(),
    refetchOnWindowFocus: false,
  });
  const snippets = useQuery({
    queryKey: ["snippets"],
    queryFn: () => assetApi.snippetList(),
    refetchOnWindowFocus: false,
  });
  const results = useQuery({
    queryKey: ["asset-search", query],
    queryFn: () => assetApi.searchMeta(query),
    enabled: query.trim().length > 0,
  });

  useEffect(() => {
    const refresh = () => {
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["device-refs"] });
      void qc.invalidateQueries({ queryKey: ["groups"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
    };
    const offLocal = onAssetDataChanged(refresh);
    let disposed = false;
    let offRemote: (() => void) | undefined;
    void listenEvent(EVENTS.inventoryChanged, refresh).then((off) => {
      if (disposed) off();
      else offRemote = off;
    }).catch(() => undefined);
    return () => {
      disposed = true;
      offLocal();
      offRemote?.();
    };
  }, [qc]);

  // Each fleet device appears as a pseudo asset so groups, counts, collapse and drag-and-drop treat it like any host.
  // Its id is the stable device pseudo id; the kind=device row (when the device was ever grouped) only supplies the group.
  const deviceRefByDevice = useMemo(() => {
    const refs = new Map<string, Asset>();
    for (const ref of [...(deviceRefs.data ?? [])].sort((a, b) => a.createdAt - b.createdAt)) {
      const deviceId = ref.options?.deviceId;
      if (typeof deviceId === "string" && !refs.has(deviceId)) refs.set(deviceId, ref);
    }
    return refs;
  }, [deviceRefs.data]);
  const deviceGroupIds = useMemo(() => {
    const groupIds = new Map<string, string>();
    for (const [deviceId, ref] of deviceRefByDevice) if (ref.groupId) groupIds.set(deviceId, ref.groupId);
    return groupIds;
  }, [deviceRefByDevice]);
  deviceGroupIdsRef.current = deviceGroupIds;
  const deviceAssets = useMemo<Asset[]>(
    () => deviceTree.devices.map((device) => ({
      id: deviceAssetId(device.id),
      groupId: deviceRefByDevice.get(device.id)?.groupId ?? null,
      kind: "device",
      name: device.name,
      host: null,
      port: null,
      username: null,
      authKind: null,
      keyPath: null,
      credId: null,
      options: { deviceId: device.id },
      tags: "",
      note: "",
      sort: deviceRefByDevice.get(device.id)?.sort ?? 0,
      createdAt: 0,
      updatedAt: 0,
      deletedAt: null,
      builtin: false,
    })),
    [deviceTree.devices, deviceRefByDevice],
  );
  const deviceById = useMemo(() => new Map(deviceTree.devices.map((device) => [device.id, device])), [deviceTree.devices]);
  // Devices are not part of asset search, so they only list while browsing.
  const filtered = useMemo(
    () => query.trim() ? (results.data?.assets ?? []) : [...(assets.data ?? []), ...deviceAssets],
    [query, results.data?.assets, assets.data, deviceAssets],
  );
  const projectFiltered = useMemo(
    () => filterAssetsForProject(filtered, activeProject, groups.data ?? []),
    [filtered, activeProject, groups.data],
  );
  const searchSummary = query.trim() && results.data
    ? { total: results.data.total, returned: results.data.assets.length, truncated: results.data.truncated }
    : null;
  const listError = query.trim()
    ? results.isError
      ? results.error
      : null
    : assets.isError
      ? assets.error
      : null;
  const retryList = () => {
    if (query.trim()) void results.refetch();
    else void assets.refetch();
  };
  const isHidden = (id: string) => hiddenIds.includes(id);
  const visible = useMemo(
    () => projectFiltered.filter((a) => showHidden || !hiddenIds.includes(a.id)),
    [projectFiltered, hiddenIds, showHidden],
  );
  const duplicateNames = useMemo(() => {
    const seen = new Set<string>();
    const duplicates = new Set<string>();
    for (const asset of assets.data ?? []) {
      const name = asset.name.trim();
      if (seen.has(name)) duplicates.add(name);
      else seen.add(name);
    }
    return duplicates;
  }, [assets.data]);
  const duplicateGroupNames = useMemo(() => {
    const seen = new Set<string>();
    const duplicates = new Set<string>();
    for (const group of groups.data ?? []) {
      if (seen.has(group.name)) duplicates.add(group.name);
      else seen.add(group.name);
    }
    return duplicates;
  }, [groups.data]);

  const byGroup = useMemo(() => {
    const map = new Map<string | null, Asset[]>();
    for (const a of visible) {
      const list = map.get(a.groupId) ?? [];
      list.push(a);
      map.set(a.groupId, list);
    }
    return map;
  }, [visible]);
  const focusedGroups = useMemo(
    () => filterGroupsForProject(groups.data ?? [], activeProject),
    [groups.data, activeProject],
  );
  const groupRoots = useMemo(() => groupHierarchy(focusedGroups, byGroup), [focusedGroups, byGroup]);
  const groupPaths = useMemo(() => {
    const paths = new Map<string, string>();
    const visit = (node: GroupTreeNode) => {
      paths.set(node.group.id, node.path);
      node.children.forEach(visit);
    };
    groupRoots.forEach(visit);
    return paths;
  }, [groupRoots]);
  groupPathsRef.current = groupPaths;

  // The device section is anchored after "current device/local terminal" (the builtin local asset) and before other assets/groups;
  // devices are excluded from asset search, so the section is not rendered while searching. Falls back to rendering first when the builtin asset is missing.
  const treeItems = useMemo(() => {
    const items: AssetTreeItem[] = [];
    const orphaned = groups.data
      ? visible.filter((asset) => asset.groupId !== null && !groupPaths.has(asset.groupId))
      : [];
    const orphanedIds = new Set(orphaned.map((asset) => asset.id));
    const ungrouped = [...(byGroup.get(null) ?? []), ...orphaned];
    // The built-in local asset always leads; assets placed first in the root follow it.
    const headAssets = ungrouped.filter((a) => a.builtin && a.kind === "local");
    const afterHead = ungrouped.filter((a) => !(a.builtin && a.kind === "local"));
    // Ungrouped devices sit right after the local terminal, ahead of other assets.
    const restAssets = [...afterHead.filter((a) => a.kind === "device"), ...afterHead.filter((a) => a.kind !== "device")];
    for (const asset of headAssets) items.push({ key: `asset:${asset.id}`, kind: "asset", asset, orphaned: orphanedIds.has(asset.id) });
    for (const asset of restAssets) items.push({ key: `asset:${asset.id}`, kind: "asset", asset, orphaned: orphanedIds.has(asset.id) });
    for (const node of groupRoots) {
      items.push({ key: `group:${node.group.id}`, kind: "group", node });
    }
    return items;
  }, [byGroup, groupRoots, groupPaths, groups.data, visible]);
  const treeWindowCount = treeItems.reduce(
    (count, item) => count + (item.kind === "group" ? 1 + item.node.totalAssets + item.node.children.length : 1),
    0,
  );
  const treeVirtualized = treeWindowCount > 40;
  const treeVirtualizer = useVirtualizer({
    count: treeItems.length,
    getScrollElement: () => treeRef.current,
    estimateSize: (index) => {
      const item = treeItems[index];
      if (item.kind === "group") return groupRowEstimate(item.node);
      return item.kind === "asset" && item.orphaned ? 58 : 30;
    },
    overscan: 6,
    rangeExtractor: (range) => {
      const indexes = defaultRangeExtractor(range);
      if (!query.trim()) return indexes;
      const matched = new Set(indexes);
      treeItems.forEach((item, index) => {
        if (item.kind === "asset" || (item.kind === "group" && item.node.totalAssets > 0)) matched.add(index);
      });
      return [...matched].sort((a, b) => a - b);
    },
    enabled: treeVirtualized,
    getItemKey: (index) => treeItems[index]?.key ?? index,
    initialRect: { width: leftWidth, height: 600 },
  });

  useEffect(() => {
    if (!restoreFocusId || query.trim()) return;
    const index = treeItems.findIndex((item) =>
      item.kind === "asset"
        ? item.asset.id === restoreFocusId
        : item.kind === "group" && groupContainsAsset(item.node, restoreFocusId),
    );
    if (index < 0) {
      setRestoreFocusId(null);
      return;
    }
    const row = assetRowElementsRef.current.get(restoreFocusId);
    if (row?.isConnected) {
      row.focus({ preventScroll: true });
      setRestoreFocusId(null);
      return;
    }
    if (treeVirtualized) treeVirtualizer.scrollToIndex(index, { align: "auto" });
  }, [restoreFocusId, query, treeItems, treeVirtualized, treeVirtualizer]);

  const onClone = async (a: Asset) => {
    try {
      const created = await cloneAsset(a);
      if (!created) return;
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      pushToast("success", tr("Cloned as \"{name}\"", { name: created.name }));
    } catch (e) {
      pushToast("error", tr("Cannot clone asset: {value}", { value: describeError(e) }));
    }
  };

  const onHide = (a: Asset) => {
    hide(a.id);
    pushToast("info", tr("Hid \"{name}\". Choose \"Show hidden assets\" in the View menu to restore it", { name: a.name }));
  };

  const onUnhide = (a: Asset) => {
    unhide(a.id);
    pushToast("info", tr("Unhide canceled for \"{name}\"", { name: a.name }));
  };

  const onCopySshCommand = async (a: Asset) => {
    const command = formatSshCommand(a);
    try {
      await copyText(command);
      pushToast("success", tr("Copied SSH command: {command}", { command }));
    } catch (e) {
      pushToast("error", tr("Cannot copy: {value}", { value: describeError(e) }));
    }
  };

  const onConnectAsUser = async (a: Asset) => {
    const host = a.host?.trim();
    if (!host) return;
    const epoch = useUi.getState().accountEpoch;
    const username = (await promptText(tr("Connect to \"{name}\" with a different username", { name: a.name }), a.username ?? ""))?.trim();
    if (!username || useUi.getState().accountEpoch !== epoch) return;
    void connectQuickTarget({ host, port: a.port ?? 22, username });
  };

  const runDeleteAsset = async (a: Asset, epoch: number, mode: "keep" | "disconnect" | "close" = "keep") => {
    // The confirmed delete is account-scoped: after every await, a changed epoch aborts the
    // flow before the next RPC/cache/UI side effect — most importantly before assetApi.delete,
    // which a late disconnect resolution would otherwise issue under the new account.
    const stale = () => useUi.getState().accountEpoch !== epoch;
    setAssetError(null);
    let closedWorkspaceCount = 0;
    try {
      if (mode === "disconnect") {
        const sessionIds = useUi.getState().sessions
          .filter((s) => s.assetId === a.id && s.status !== "disconnected" && s.status !== "failed")
          .map((s) => s.id);
        for (const id of sessionIds) {
          await sessionApi.disconnect(id);
          if (stale()) return;
        }
        await useUi.getState().resyncSessions({ silent: true });
        if (stale()) return;
      }
      if (mode === "close") {
        const workspaceIds = useUi.getState().workspaces.filter((w) => w.assetId === a.id).map((w) => w.id);
        for (const id of workspaceIds) {
          if (!useUi.getState().workspaces.some((w) => w.id === id)) continue;
          if (!(await useUi.getState().closeWorkspace(id))) return;
          if (stale()) return;
          closedWorkspaceCount++;
        }
      }
      if (stale()) return;
      await assetApi.delete(a.id);
      if (stale()) return;
      if (mode !== "close") useUi.getState().markDeletedAssetWorkspaces(a.id);
      unhide(a.id);
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
      pushToast("info", tr("Deleted asset \"{name}\"", { name: a.name }));
    } catch (e) {
      if (stale()) return;
      const detail = closedWorkspaceCount > 0
        ? tr("{value}. Closed workspaces can be reopened from the asset list", { value: describeError(e) })
        : describeError(e);
      setAssetError({ id: a.id, message: detail, mode });
    }
  };

  // Groups that use this asset as their default jump host: deleting it makes their members' connections fail.
  const jumpGroupNotice = (a: Asset) => {
    const names = (groups.data ?? []).filter((group) => group.defaultJumpAssetId === a.id).map((group) => quoted(group.name));
    return names.length === 0 ? "" : tr("\n\nGroups {join} use it as their default jump host. After it is deleted, the assets in those groups will fail to connect, and you will need to select a new one in the groups' connection defaults.", { join: joinNames(names) });
  };
  const onDelete = async (a: Asset) => {
    const epoch = useUi.getState().accountEpoch;
    const state = useUi.getState();
    const workspaces = state.workspaces.filter((w) => w.assetId === a.id);
    const liveSessions = state.sessions.filter((s) =>
      s.assetId === a.id && s.status !== "disconnected" && s.status !== "failed",
    );
    if (workspaces.length > 0 || liveSessions.length > 0) {
      const workspaceNotice = workspaces.length > 0 ? tr("{length} workspaces are using this asset.", { length: workspaces.length }) : "";
      const sessionNotice = liveSessions.length > 0 ? tr("{length} background sessions are using this asset.", { length: liveSessions.length }) : "";
      const action = await askChoice(
        `${tr("Delete asset \"{name}\"?", { name: a.name })}\n\n${joinSentences([workspaceNotice, sessionNotice, ASSET_DELETE_NOTE()].filter(Boolean))}${jumpGroupNotice(a)}`,
        {
          title: tr("Delete asset"),
          level: "warning",
          choices: [
            { key: "keep", label: workspaces.length > 0 ? tr("Keep workspaces and delete asset") : tr("Keep sessions and delete asset"), hint: tr("The workspace will show that the asset was deleted; you can still view or close it."), primary: true },
            ...(liveSessions.length > 0 ? [{ key: "disconnect", label: tr("Disconnect the session and delete the asset"), hint: tr("Disconnect the session and stop port forwarding. The workspace is kept."), danger: true }] : []),
            ...(workspaces.length > 0 ? [{ key: "close", label: tr("Close workspace and delete asset"), hint: tr("Close the related workspaces before deleting; if you cancel midway, nothing is deleted."), danger: true }] : []),
          ],
        },
      );
      if (action !== "keep" && action !== "disconnect" && action !== "close") return;
      if (useUi.getState().accountEpoch !== epoch) return;
      await runDeleteAsset(a, epoch, action);
      return;
    }
    const ok = await ask(`${tr("Delete asset \"{name}\"?", { name: a.name })}\n\n${ASSET_DELETE_NOTE()}${jumpGroupNotice(a)}`, { kind: "warning" });
    if (ok && useUi.getState().accountEpoch === epoch) await runDeleteAsset(a, epoch);
  };

  // A device is grouped by its kind=device row: update it, or create it the first time the device enters a group.
  const moveDevice = async (asset: Asset, groupId: string | null) => {
    const deviceId = String(asset.options?.deviceId ?? "");
    const ref = deviceRefByDevice.get(deviceId);
    if (ref) {
      await assetApi.update({ id: ref.id, groupId });
    } else if (groupId !== null) {
      await assetApi.create({ kind: "device", name: asset.name, groupId, options: { deviceId } });
    }
  };

  const moveAsset = async (assetId: string, groupId: string | null) => {
    if (pendingMovesRef.current.has(assetId)) return;
    const asset = [...(assets.data ?? []), ...deviceAssets].find((item) => item.id === assetId) ?? filtered.find((item) => item.id === assetId);
    if (!asset) {
      pushToast("error", tr("Cannot move: the asset is no longer in the list. Refresh and try again."));
      return;
    }
    const groupName = (id: string | null) =>
      id === null ? tr("Root directory") : groupPaths.get(id) ?? tr("Unknown group");
    if (asset.kind !== "device") {
      // A move can change which credential, authentication or jump host the asset really uses; say so first.
      const changes = await inheritanceChangesOnMove(asset, groupId);
      if (changes.length > 0 && !(await ask(moveConfirmationText([{ name: asset.name, targetName: groupName(groupId), changes }]), { kind: "warning" }))) {
        return;
      }
    }
    pendingMovesRef.current.add(assetId);
    setMovingTargets((prev) => ({ ...prev, [assetId]: groupName(groupId) }));
    setMoveErrors((prev) => {
      const next = { ...prev };
      delete next[assetId];
      return next;
    });
    try {
      if (asset.kind === "device") {
        await moveDevice(asset, groupId);
        void qc.invalidateQueries({ queryKey: ["device-refs"] });
        pushToast("info", groupId ? tr("Moved \"{name}\" into the group", { name: asset.name }) : tr("Moved \"{name}\" out of the group", { name: asset.name }));
        return;
      }
      await assetApi.update({ id: assetId, groupId, openedRevision: asset.revision });
      const updateCachedGroup = (rows: Asset[] | undefined) =>
        rows?.map((row) => row.id === assetId ? { ...row, groupId } : row);
      qc.setQueryData<Asset[]>(["assets"], updateCachedGroup);
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      pushToast("info", groupId ? tr("Moved \"{name}\" into the group", { name: asset.name }) : tr("Moved \"{name}\" out of the group", { name: asset.name }));
    } catch (e) {
      const message = describeError(e);
      setMoveErrors((prev) => ({
        ...prev,
        [assetId]: {
          targetGroupId: groupId,
          sourceName: groupName(asset.groupId),
          targetName: groupName(groupId),
          message,
        },
      }));
      if (asset.groupId && useGroupCollapse.getState().collapsedIds.includes(asset.groupId)) {
        useGroupCollapse.getState().toggle(asset.groupId);
      }
      pushToast("error", tr("Cannot move \"{name}\"; it is still in its original location. Choose \"Retry move\" below the asset. Reason: {message}", { name: asset.name, message }));
    } finally {
      pendingMovesRef.current.delete(assetId);
      setMovingTargets((prev) => {
        const next = { ...prev };
        delete next[assetId];
        return next;
      });
    }
  };

  // The assets of one group (null for the root) in the order the tree shows them; the built-in local asset, fleet
  // devices and orphans have no place in that order.
  const orderedSiblings = (groupId: string | null) =>
    (byGroup.get(groupId) ?? []).filter((a) => !a.builtin && a.kind !== "device");
  const canReorder = (asset: Asset) =>
    !query.trim() && !asset.builtin && asset.kind !== "device" && (asset.groupId === null || groupPaths.has(asset.groupId));

  // placeAsset puts an asset in a group in front of beforeId ("" for last). The backend computes the order from every
  // asset of the group, so assets this view hides keep their relative places.
  const placeAsset = async (asset: Asset, groupId: string | null, beforeId: string) => {
    if (pendingMovesRef.current.has(asset.id)) return;
    const groupName = (id: string | null) => id === null ? tr("Root directory") : groupPaths.get(id) ?? tr("Unknown group");
    if (asset.groupId !== groupId) {
      const changes = await inheritanceChangesOnMove(asset, groupId);
      if (changes.length > 0 && !(await ask(moveConfirmationText([{ name: asset.name, targetName: groupName(groupId), changes }]), { kind: "warning" }))) {
        return;
      }
    }
    pendingMovesRef.current.add(asset.id);
    try {
      await assetApi.move(asset.id, groupId, beforeId || undefined);
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
    } catch (e) {
      pushToast("error", tr("Could not move \"{name}\": {error}", { name: asset.name, error: describeError(e) }));
    } finally {
      pendingMovesRef.current.delete(asset.id);
    }
  };

  // reorderAsset handles a drop on a row: the dragged asset goes before or after that row, in the row's group.
  const reorderAsset = (draggedId: string, target: Asset, position: "before" | "after") => {
    const dragged = (assets.data ?? []).find((a) => a.id === draggedId);
    if (!dragged || !canReorder(dragged) || dragged.id === target.id) return;
    const groupId = target.builtin ? null : target.groupId;
    if (groupId !== null && !groupPaths.has(groupId)) return;
    const siblings = orderedSiblings(groupId).filter((a) => a.id !== dragged.id);
    let beforeId = "";
    if (target.builtin) {
      beforeId = siblings[0]?.id ?? "";
    } else if (position === "before") {
      beforeId = target.id;
    } else {
      const index = siblings.findIndex((a) => a.id === target.id);
      beforeId = siblings[index + 1]?.id ?? "";
    }
    void placeAsset(dragged, groupId, beforeId);
  };

  // reorderGroup handles a group dropped on a sibling group's header: it goes before or after that group.
  const reorderGroup = (draggedId: string, target: AssetGroup, position: "before" | "after") => {
    const dragged = (groups.data ?? []).find((g) => g.id === draggedId);
    if (!dragged || dragged.id === target.id || (dragged.parentId ?? null) !== (target.parentId ?? null)) return;
    const siblings = (groups.data ?? []).filter((g) => (g.parentId ?? null) === (target.parentId ?? null) && g.id !== dragged.id);
    const index = siblings.findIndex((g) => g.id === target.id);
    const beforeId = position === "before" ? target.id : siblings[index + 1]?.id ?? "";
    void assetApi.groupMove(dragged.id, beforeId || undefined).then(
      () => void qc.invalidateQueries({ queryKey: ["groups"] }),
      (e: unknown) => pushToast("error", tr("Could not move group \"{name}\": {error}", { name: dragged.name, error: describeError(e) })),
    );
  };

  // Dragging a header needs a pointer and hides the target under a finger; the menu moves the group one place.
  const groupOrderItems = (group: AssetGroup): MenuItem[] => {
    if (query.trim()) return [];
    const siblings = (groups.data ?? []).filter((g) => (g.parentId ?? null) === (group.parentId ?? null));
    const index = siblings.findIndex((g) => g.id === group.id);
    if (index < 0) return [];
    const previous = siblings[index - 1];
    const next = siblings[index + 1];
    return [
      ...(previous ? [{ kind: "item" as const, label: tr("Move up"), icon: <IconArrowUp size={13} />, onSelect: () => reorderGroup(group.id, previous, "before") }] : []),
      ...(next ? [{ kind: "item" as const, label: tr("Move down"), icon: <IconArrowDown size={13} />, onSelect: () => reorderGroup(group.id, next, "after") }] : []),
    ];
  };

  // Moving a row into a group is a drag; touch gets the groups as a submenu.
  function groupMoveItems(assetId: string, current: string | null): MenuItem[] {
    const targets = [...groupPathsRef.current].filter(([id]) => id !== current);
    if (!isTouchShell() || targets.length === 0) return [];
    return [{
      kind: "item",
      label: tr("Move to group"),
      icon: <IconFolder size={13} />,
      submenu: targets.map(([id, path]) => ({ kind: "item", label: path, onSelect: () => void moveAsset(assetId, id) })),
    }];
  }

  const orderMenuItems = (asset: Asset): MenuItem[] => {
    if (!canReorder(asset)) return [];
    const siblings = orderedSiblings(asset.groupId);
    const index = siblings.findIndex((a) => a.id === asset.id);
    if (index < 0 || siblings.length < 2) return [];
    const items: MenuItem[] = [];
    if (index > 0) {
      items.push(
        { kind: "item", label: tr("Move to top"), icon: <IconArrowUp size={13} />, onSelect: () => void placeAsset(asset, asset.groupId, siblings[0]!.id) },
        { kind: "item", label: tr("Move up"), icon: <IconArrowUp size={13} />, onSelect: () => void placeAsset(asset, asset.groupId, siblings[index - 1]!.id) },
      );
    }
    if (index < siblings.length - 1) {
      items.push({ kind: "item", label: tr("Move down"), icon: <IconArrowDown size={13} />, onSelect: () => void placeAsset(asset, asset.groupId, siblings[index + 2]?.id ?? "") });
    }
    return items;
  };

  const dismissMoveError = (assetId: string) => setMoveErrors((prev) => {
    const next = { ...prev };
    delete next[assetId];
    return next;
  });

  const runDeleteGroup = async (g: AssetGroup, epoch: number) => {
    // The confirmed group delete is account-scoped: a late resolution after a switch must not
    // settle UI or invalidations in the new account.
    const stale = () => useUi.getState().accountEpoch !== epoch;
    setGroupBusyId(g.id);
    setGroupError(null);
    try {
      await assetApi.groupDelete(g.id);
      if (stale()) return;
      void qc.invalidateQueries({ queryKey: ["groups"] });
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      pushToast("info", tr("Deleted group \"{name}\"", { name: g.name }));
    } catch (e) {
      if (stale()) return;
      setGroupError({ id: g.id, message: describeError(e), action: "delete" });
    } finally {
      setGroupBusyId(null);
    }
  };

  const deleteGroup = async (g: AssetGroup) => {
    if (groupBusyId) return;
    const epoch = useUi.getState().accountEpoch;
    const ok = await ask(tr("Delete group \"{name}\"?\nAssets in it move to \"Ungrouped\" and no longer inherit this group's connection defaults; subgroups are deleted with it.", { name: g.name }), {
      kind: "warning",
    });
    if (!ok || useUi.getState().accountEpoch !== epoch) return;
    await runDeleteGroup(g, epoch);
  };

  const repairGroup = async (g: AssetGroup) => {
    if (groupBusyId) return;
    const epoch = useUi.getState().accountEpoch;
    const stale = () => useUi.getState().accountEpoch !== epoch;
    setGroupBusyId(g.id);
    setGroupError(null);
    try {
      await assetApi.groupUpdate(g.id, undefined, null);
      if (stale()) return;
      await qc.invalidateQueries({ queryKey: ["groups"] });
      if (stale()) return;
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      pushToast("success", tr("Moved \"{name}\" to the root", { name: g.name }));
    } catch (e) {
      if (stale()) return;
      setGroupError({ id: g.id, message: describeError(e), action: "repair" });
    } finally {
      setGroupBusyId(null);
    }
  };

  const toggleDetailedIdentity = () => {
    const next = !detailedIdentity;
    setDetailedIdentity(next);
    try {
      localStorage.setItem(ASSET_IDENTITY_KEY, next ? "detailed" : "compact");
    } catch {
      // Keep the current display choice for this session when storage is unavailable.
    }
  };
  const headerMenuItems = (kind: "new" | "view"): MenuItem[] =>
    kind === "new"
      ? [
          {
            kind: "item",
            label: tr("New asset"),
            icon: <IconPlus size={13} />,
            onSelect: () => {
              setPresetGroup(null);
              setEditing("asset");
            },
          },
          { kind: "item", label: tr("New group"), icon: <IconFolder size={13} />, onSelect: () => setEditing("group") },
          { kind: "separator" },
          {
            kind: "item",
            label: tr("Import SSH config"),
            icon: <IconDownload size={13} />,
            hint: tr("~/.ssh/config or Termius"),
            onSelect: () => setImporting(true),
          },
          {
            kind: "item",
            label: tr("Sync hosts from an external source"),
            icon: <IconGlobe size={13} />,
            hint: joinNames(["SSH", "Docker", "Kubernetes"]),
            onSelect: () => setInventoryOpen(true),
          },
        ]
      : [
          { kind: "group", label: tr("Show") },
          {
            kind: "item",
            label: detailedIdentity ? tr("Compact view (hide host addresses)") : tr("Show host address"),
            icon: detailedIdentity ? <IconCheck size={13} /> : <IconList size={13} />,
            onSelect: toggleDetailedIdentity,
          },
          ...(hiddenIds.length > 0
            ? [{
                kind: "item" as const,
                label: showHidden ? tr("Collapse hidden assets") : tr("Show hidden assets ({length})", { length: hiddenIds.length }),
                icon: showHidden ? <IconEyeOff size={13} /> : <IconEye size={13} />,
                onSelect: () => setShowHidden(!showHidden),
              }]
            : []),
          { kind: "separator" },
          { kind: "group", label: tr("Maintenance") },
          {
            kind: "item",
            label: tr("Bulk maintenance"),
            icon: <IconServer size={13} />,
            hint: tr("Run maintenance actions in bulk"),
            onSelect: () => setBulkMaintenanceOpen(true),
          },
        ];

  // Single menu definition shared by right-click, the "..." button and the keyboard menu key.
  const buildRowMenu = (asset: Asset): MenuItem[] => {
    const connectable = !isInventoryOnlyKind(asset.kind);
    const canConnectAs = !WEB && asset.kind === "ssh" && Boolean(asset.host?.trim());
    const detailLabel = hostDetailLabel(asset.kind);
    const main: MenuItem[] = [
      ...(connectable
        ? [{ kind: "item" as const, label: tr("Connect"), icon: <IconPlay size={13} />, onSelect: () => void connectAsset(asset) }]
        : []),
      // Connecting a remote desktop again shows its open workspace; a second, parallel connection is asked for here.
      ...(connectable && (asset.kind === "rdp" || asset.kind === "vnc")
        ? [{
            kind: "item" as const,
            label: tr("New connection"),
            icon: <IconPlus size={13} />,
            hint: tr("Opens a separate workspace"),
            onSelect: () => void connectAsset(asset, { newConnection: true }),
          }]
        : []),
      ...(detailLabel
        ? [{ kind: "item" as const, label: detailLabel, icon: <IconServer size={13} />, onSelect: () => openHostDetail(asset.id) }]
        : []),
      ...(asset.kind === KUBE_ASSET_KIND
        ? [{ kind: "item" as const, label: tr("Kubernetes overview"), icon: <IconLayers size={13} />, onSelect: () => useUi.getState().addTab(kubeOverviewTab()) }]
        : []),
      ...(canWake(asset.options)
        ? [{
            kind: "item" as const,
            label: tr("Wake"),
            icon: <IconPlug size={13} />,
            hint: tr("Only sends a wake packet; the host is not guaranteed to power on"),
            onSelect: () => void wakeAsset(asset.id, asset.name),
          }]
        : []),
      { kind: "item", label: tr("Edit"), icon: <IconEdit size={13} />, onSelect: () => setEditingAsset(asset) },
    ];
    const share: MenuItem[] = [
      {
        kind: "item",
        label: tr("Clone"),
        icon: <IconCopy size={13} />,
        hint: tr("Share the same sign-in credentials"),
        onSelect: () => void onClone(asset),
      },
      ...(sshCommandCopyable(asset)
        ? [{
            kind: "item" as const,
            label: tr("Copy SSH command"),
            icon: <IconTerminal size={13} />,
            hint: tr("Paste into any terminal to use"),
            onSelect: () => void onCopySshCommand(asset),
          }]
        : []),
      ...(canConnectAs
        ? [{
            kind: "item" as const,
            label: tr("Connect with a different username"),
            icon: <IconPlug size={13} />,
            hint: tr("Temporary input, not saved"),
            onSelect: () => void onConnectAsUser(asset),
          }]
        : []),
      {
        kind: "item",
        label: tr("Copy asset link"),
        icon: <IconGlobe size={13} />,
        hint: tr("Open this asset with NexTerm"),
        onSelect: () => copyAssetDeepLink(asset.id),
      },
    ];
    const careful: MenuItem[] = [
      isHidden(asset.id)
        ? { kind: "item", label: tr("Unhide"), icon: <IconEye size={13} />, onSelect: () => onUnhide(asset) }
        : {
            kind: "item",
            label: tr("Hide from list"),
            icon: <IconEyeOff size={13} />,
            hint: tr("Assets will not be deleted"),
            onSelect: () => onHide(asset),
          },
      ...(asset.builtin
        ? []
        : [{
            kind: "item" as const,
            label: tr("Delete asset..."),
            icon: <IconClose size={13} />,
            hint: tr("Credentials in the credential vault are kept"),
            danger: true,
            onSelect: () => void onDelete(asset),
          }]),
    ];
    const movable = canReorder(asset) && assetInventoryMetadata(asset) === null;
    const order = [
      ...(movable ? groupMoveItems(asset.id, asset.groupId) : []),
      ...(isTouchShell() && movable && asset.groupId !== null
        ? [{ kind: "item" as const, label: tr("Remove from group"), icon: <IconFolder size={13} />, onSelect: () => void moveAsset(asset.id, null) }]
        : []),
      ...orderMenuItems(asset),
    ];
    return [...main, ...(order.length > 0 ? [{ kind: "separator" as const }, ...order] : []), { kind: "separator" }, ...share, { kind: "separator" }, ...careful];
  };

  const registerAssetRow = (asset: Asset, node: HTMLDivElement | null) => {
    if (node) assetRowElementsRef.current.set(asset.id, node);
    else assetRowElementsRef.current.delete(asset.id);
  };
  const onAssetFocus = (asset: Asset) => {
    focusedAssetIdRef.current = asset.id;
  };
  const renderDeviceRow = (asset: Asset, level: number) => {
    const deviceId = typeof asset.options?.deviceId === "string" ? asset.options.deviceId : "";
    const device = deviceById.get(deviceId);
    if (!device) return null;
    return (
      <DeviceTreeRow
        key={asset.id}
        device={device}
        level={level}
        online={deviceTree.onlineOf(device)}
        busy={deviceTree.busyId === device.id}
        onMenu={(x, y) => deviceTree.openMenu(device, x, y)}
        onDragStart={(e) => {
          e.dataTransfer.setData(DRAG_ASSET, asset.id);
          e.dataTransfer.effectAllowed = "move";
        }}
      />
    );
  };
  const renderAssetRow = (asset: Asset, level: number) => asset.kind === "device" ? renderDeviceRow(asset, level) : (
    <AssetRow
      asset={asset}
      level={level}
      rowRef={(node) => registerAssetRow(asset, node)}
      onFocus={() => onAssetFocus(asset)}
      hidden={isHidden(asset.id)}
      showIdentity={detailedIdentity || duplicateNames.has(asset.name.trim())}
      onMore={(x, y) => setRowMenu({ x, y, asset })}
      error={assetError?.id === asset.id ? assetError.message : null}
      onRetry={() => void runDeleteAsset(asset, useUi.getState().accountEpoch, assetError?.mode)}
      onDismissError={() => setAssetError(null)}
      moveError={moveErrors[asset.id]}
      movingTarget={movingTargets[asset.id]}
      onRetryMove={() => {
        const failure = moveErrors[asset.id];
        if (failure) void moveAsset(asset.id, failure.targetGroupId);
      }}
      onCancelMove={() => dismissMoveError(asset.id)}
      onReorderDrop={!query.trim() && (asset.builtin || asset.groupId === null || groupPaths.has(asset.groupId))
        ? (draggedId, position) => reorderAsset(draggedId, asset, position)
        : undefined}
    />
  );

  const renderGroupNode = (node: GroupTreeNode, level: number): React.ReactNode => {
    const group = node.group;
    return (
      <GroupNode
        key={group.id}
        group={group}
        path={node.path}
        contextPath={group.parentId ? groupPaths.get(group.parentId) ?? tr("Parent group is missing") : tr("Root directory")}
        showPath={duplicateGroupNames.has(group.name)}
        issue={node.issue}
        level={level}
        assets={node.assets}
        totalAssets={node.totalAssets}
        children={node.children}
        renderChildGroup={(child) => renderGroupNode(child, level + 1)}
        virtualizeAssets={treeVirtualized && node.assets.length > 40}
        searching={Boolean(query.trim())}
        restoreFocusId={restoreFocusId}
        getTreeScrollElement={() => treeRef.current}
        registerAssetRow={registerAssetRow}
        onAssetFocus={onAssetFocus}
        hiddenIds={hiddenIds}
        duplicateNames={duplicateNames}
        detailedIdentity={detailedIdentity}
        onMore={(asset, x, y) => setRowMenu({ x, y, asset })}
        renderDeviceRow={renderDeviceRow}
        onMoveAsset={(assetId, groupId) => void moveAsset(assetId, groupId)}
        onReorderAsset={query.trim() ? undefined : reorderAsset}
        orderItems={() => (node.issue ? [] : groupOrderItems(group))}
        onReorderGroup={query.trim() || node.issue ? undefined : reorderGroup}
        onCreateIn={() => {
          setPresetGroup(group.id);
          setEditing("asset");
        }}
        onCreateChild={() => {
          setPresetGroup(group.id);
          setEditing("group");
        }}
        busy={groupBusyId === group.id}
        error={groupError?.id === group.id ? groupError.message : null}
        errorAction={groupError?.id === group.id ? groupError.action : "delete"}
        onRename={() => setRenamingGroup(group)}
        onEditDefaults={() => setEditingGroup(group)}
        onDeleteGroup={() => void deleteGroup(group)}
        onRepair={() => void repairGroup(group)}
        onRetry={() => void (groupError?.id === group.id && groupError.action === "repair" ? repairGroup(group) : runDeleteGroup(group, useUi.getState().accountEpoch))}
        onDismissError={() => setGroupError(null)}
        assetError={assetError}
        onRetryAssetDelete={(asset) => void runDeleteAsset(asset, useUi.getState().accountEpoch, assetError?.mode)}
        onDismissAssetError={() => setAssetError(null)}
        moveErrors={moveErrors}
        movingTargets={movingTargets}
        onRetryMove={(asset) => {
          const failure = moveErrors[asset.id];
          if (failure) void moveAsset(asset.id, failure.targetGroupId);
        }}
        onCancelMove={(asset) => dismissMoveError(asset.id)}
      />
    );
  };
  const renderTreeItem = (item: AssetTreeItem) => {
    if (item.kind === "asset") return item.orphaned ? (
      <div>
        {renderAssetRow(item.asset, 1)}
        <div className="mx-1 mb-1 flex items-center gap-2 rounded bg-amber-500/10 px-2 py-1.5 text-[11.5px] text-amber-300">
          <span className="min-w-0 flex-1">{tr("The group no longer exists, so the item was temporarily placed in the root.")}</span>
          <button className="nx-link shrink-0" onClick={() => void moveAsset(item.asset.id, null)}>{tr("Move to root")}</button>
        </div>
      </div>
    ) : renderAssetRow(item.asset, 1);
    return renderGroupNode(item.node, 1);
  };

  if (!leftOpen) return null;

  return (
    <div
      className="flex h-full shrink-0 flex-col border-r border-neutral-800/60 bg-neutral-950"
      style={{ width: leftWidth }}
    >
      <div className="nx-panel-head flex min-h-[34px] shrink-0 flex-wrap items-center gap-1 px-2.5">
        <span className="shrink-0 whitespace-nowrap text-xs font-semibold tracking-wide text-neutral-200">{tr("Assets")}</span>
        <div className="nx-spacer" />
        <button
          type="button"
          className="nx-btn nx-btn-sm nx-btn-primary"
          aria-haspopup="menu"
          title={tr("Create an asset or group, or import an existing configuration")}
          onClick={(e) => {
            const r = e.currentTarget.getBoundingClientRect();
            setHeaderMenu({ kind: "new", x: r.left, y: r.bottom });
          }}
        >
          <IconPlus size={12} />
          {tr("New")}
        </button>
        <button
          type="button"
          className={`nx-icon-btn nx-icon-btn-sm ${detailedIdentity || showHidden ? "is-active" : ""}`}
          aria-haspopup="menu"
          title={tr("View: display options and bulk maintenance")}
          aria-label={tr("View mode")}
          onClick={(e) => {
            const r = e.currentTarget.getBoundingClientRect();
            setHeaderMenu({ kind: "view", x: r.left, y: r.bottom });
          }}
        >
          <IconList size={14} />
        </button>
      </div>

      <ProjectSelector groups={groups.data ?? []} />

      <div className="px-2 pb-2">
        <div className="nx-field">
          <span className="nx-field-icon">
            <IconSearch size={13} />
          </span>
          <input
            className="nx-input nx-input-sm"
            placeholder={tr("Search asset names, addresses or users")}
            aria-label={tr("Search asset names, addresses or users")}
            value={query}
            onChange={(e) => {
              const next = e.target.value;
              if (query.trim() && !next.trim() && focusedAssetIdRef.current) {
                setRestoreFocusId(focusedAssetIdRef.current);
              }
              setQuery(next);
            }}
          />
        </div>
      </div>

      {searchSummary && !listError && (
        <div className="px-2 pb-1 text-[11px] text-neutral-500" role="status">
          {searchSummary.truncated
            ? tr("{total} matches found, showing only the first {returned}. Enter a more specific keyword.", { total: searchSummary.total, returned: searchSummary.returned })
            : tr("{total} matches found", { total: searchSummary.total })}
        </div>
      )}

      <div
        ref={treeRef}
        role="tree"
        aria-label={tr("Assets")}
        className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden px-1.5 pb-2"
        onDragOver={(e) => {
          if (e.dataTransfer.types.includes(DRAG_ASSET)) e.preventDefault();
        }}
        onDrop={(e) => {
          const id = e.dataTransfer.getData(DRAG_ASSET);
          if (id) void moveAsset(id, null);
        }}
        onContextMenu={(e) => {
          if (e.target !== e.currentTarget) return;
          e.preventDefault();
          setTreeMenu({ x: e.clientX, y: e.clientY });
        }}
      >
        {assets.isPending ? (
          <AssetTreeSkeleton />
        ) : listError ? (
          <LoadError title={query.trim() ? tr("Search failed") : tr("Failed to load asset list")} error={listError} onRetry={retryList} />
        ) : (
          <>
            {treeVirtualized ? (
              <div className="relative" style={{ height: treeVirtualizer.getTotalSize() }}>
                {treeVirtualizer.getVirtualItems().map((virtualItem) => (
                  <div
                    key={virtualItem.key}
                    ref={treeVirtualizer.measureElement}
                    data-index={virtualItem.index}
                    className="absolute left-0 right-0 top-0 flow-root"
                    style={{ transform: `translateY(${virtualItem.start}px)` }}
                  >
                    {renderTreeItem(treeItems[virtualItem.index])}
                  </div>
                ))}
              </div>
            ) : (
              treeItems.map((item) => <Fragment key={item.key}>{renderTreeItem(item)}</Fragment>)
            )}
            {visible.length === 0 && (
              <div className="nx-hint px-2 py-8 text-center">
                {query
                  ? tr("No matching assets")
                  : activeProject !== ALL_PROJECTS
                    ? tr("No assets to show in the current project")
                    : (assets.data?.length ?? 0) > 0
                      ? tr("All assets are hidden. Choose \"Show hidden assets\" in the View menu to see them")
                      : tr("No assets yet. Choose \"New\" above to add one.")}
              </div>
            )}
          </>
        )}
      </div>

      <button
        className="mx-1.5 mb-1 mt-auto flex h-[32px] pointer-coarse:h-10 shrink-0 items-center gap-2 rounded-md border border-transparent px-2.5 text-[12.5px] text-neutral-400 transition-colors hover:bg-neutral-800/70 hover:text-neutral-100"
        title={tr("Open command snippets")}
        onClick={() => setSnippetsOpen(true)}
      >
        <IconCommand size={14} className="shrink-0 text-neutral-500" />
        <span className="flex-1 text-left">{tr("Command snippets")}</span>
        <span className="nx-count">{snippets.data?.length ?? "…"}</span>
        <IconChevronRight size={12} className="shrink-0 text-neutral-600" />
      </button>

      {editing !== "none" && (
        <AssetEditor
          kind={editing}
          presetGroupId={presetGroup}
          onClose={() => {
            setEditing("none");
            setPresetGroup(null);
          }}
          onSaved={() => {
            setEditing("none");
            setPresetGroup(null);
            void qc.invalidateQueries({ queryKey: ["assets"] });
            void qc.invalidateQueries({ queryKey: ["asset-search"] });
            void qc.invalidateQueries({ queryKey: ["groups"] });
            void qc.invalidateQueries({ queryKey: ["credentials"] });
          }}
        />
      )}
      {editingAsset && (
        <AssetEditor
          kind="asset"
          initial={editingAsset}
          onClose={() => setEditingAsset(null)}
          onSaved={() => {
            setEditingAsset(null);
            void qc.invalidateQueries({ queryKey: ["assets"] });
            void qc.invalidateQueries({ queryKey: ["asset-search"] });
            void qc.invalidateQueries({ queryKey: ["credentials"] });
          }}
        />
      )}
      {editingGroup && (
        <AssetEditor
          kind="group"
          initialGroup={editingGroup}
          onClose={() => setEditingGroup(null)}
          onSaved={() => {
            setEditingGroup(null);
            void qc.invalidateQueries({ queryKey: ["groups"] });
            void qc.invalidateQueries({ queryKey: ["assets"] });
            void qc.invalidateQueries({ queryKey: ["asset-search"] });
            void qc.invalidateQueries({ queryKey: ["asset-inheritance"] });
          }}
        />
      )}
      {renamingGroup && (
        <GroupRenameDialog
          group={renamingGroup}
          groups={groups.data ?? []}
          onClose={() => setRenamingGroup(null)}
          onRenamed={() => {
            setRenamingGroup(null);
            void qc.invalidateQueries({ queryKey: ["groups"] });
            void qc.invalidateQueries({ queryKey: ["asset-search"] });
          }}
        />
      )}
      {snippetsOpen && <SnippetsPanel onClose={() => setSnippetsOpen(false)} />}
      {importing && <SshImportDialog onClose={() => setImporting(false)} />}
      {inventoryOpen && <InventoryDialog onClose={() => setInventoryOpen(false)} />}
      {bulkMaintenanceOpen && <BulkMaintenance onClose={() => setBulkMaintenanceOpen(false)} />}
      <ContextMenu
        state={
          rowMenu
            ? {
                x: rowMenu.x,
                y: rowMenu.y,
                title: rowMenu.asset.name,
                items: buildRowMenu(rowMenu.asset),
              }
            : null
        }
        onClose={() => setRowMenu(null)}
      />
      {deviceTree.menuElement}
      <ContextMenu
        state={headerMenu ? { x: headerMenu.x, y: headerMenu.y, items: headerMenuItems(headerMenu.kind) } : null}
        onClose={() => setHeaderMenu(null)}
      />
      <ContextMenu
        state={
          treeMenu
            ? {
                x: treeMenu.x,
                y: treeMenu.y,
                items: [
                  {
                    kind: "item",
                    label: tr("New group"),
                    icon: <IconFolder size={13} />,
                    onSelect: () => setEditing("group"),
                  },
                ],
              }
            : null
        }
        onClose={() => setTreeMenu(null)}
      />
    </div>
  );
}

// The row badge is a transient hint; the workspace problem log keeps the full record.
const CONNECTION_BADGE_TTL_MS = 60_000;

function useRecentProblem<T extends { createdAt: number }>(problem: T | undefined): T | undefined {
  const expiresAt = problem ? problem.createdAt + CONNECTION_BADGE_TTL_MS : 0;
  const [, setExpired] = useState(0);
  const live = expiresAt > Date.now();
  useEffect(() => {
    if (!live) return;
    const timer = window.setTimeout(() => setExpired(expiresAt), expiresAt - Date.now());
    return () => window.clearTimeout(timer);
  }, [expiresAt, live]);
  return live ? problem : undefined;
}

function AssetRow({
  asset,
  level,
  rowRef,
  onFocus,
  hidden,
  showIdentity,
  onMore,
  error,
  onRetry,
  onDismissError,
  moveError,
  movingTarget,
  onRetryMove,
  onCancelMove,
  onReorderDrop,
}: {
  asset: Asset;
  level: number;
  rowRef?: (node: HTMLDivElement | null) => void;
  onFocus?: () => void;
  hidden?: boolean;
  showIdentity?: boolean;
  onMore: (x: number, y: number) => void;
  error?: string | null;
  onRetry?: () => void;
  onDismissError?: () => void;
  moveError?: AssetMoveError;
  movingTarget?: string;
  onRetryMove?: () => void;
  onCancelMove?: () => void;
  // Set when another asset may be dropped on this row to be placed before or after it.
  onReorderDrop?: (draggedId: string, position: "before" | "after") => void;
}) {
  const coarse = useCoarsePointer();
  const [dropAt, setDropAt] = useState<"before" | "after" | null>(null);
  const Icon = assetIcon(asset.kind, typeof asset.options?.icon === "string" ? asset.options.icon : undefined);
  const connecting = useUi((s) => s.connectingAssetIds.includes(asset.id));
  const connectionProblem = useRecentProblem(useConnectionProblem(assetConnectionProblemKey(asset.id)));
  const managed = assetInventoryMetadata(asset);
  const inventoryOnly = isInventoryOnlyKind(asset.kind);
  const label = asset.name;
  const target = asset.host ? `${asset.host}${asset.port ? `:${asset.port}` : ""}` : "";
  const targetSummary = inventoryTargetText(asset.options);
  const identity = target ? `${asset.username?.trim() ? `${asset.username.trim()}@` : ""}${target}` : targetSummary || (asset.builtin ? tr("This computer") : "");
  const env = asset.options?.env;
  const envCount = env && typeof env === "object" && !Array.isArray(env) ? Object.keys(env).length : 0;
  const identityAreaRef = useRef<HTMLSpanElement>(null);
  const nameMeasureRef = useRef<HTMLSpanElement>(null);
  const actionsRef = useRef<HTMLSpanElement>(null);
  const moreRef = useRef<HTMLButtonElement>(null);
  const actionCount = inventoryOnly ? 0 : 1;
  const [inlineCount, setInlineCount] = useState(actionCount);
  const [identitySpace, setIdentitySpace] = useState(true);
  useLayoutEffect(() => {
    const area = identityAreaRef.current;
    const nameNode = nameMeasureRef.current;
    const actions = actionsRef.current;
    const more = moreRef.current;
    if (!area || !nameNode || !more) return;
    const measure = () => {
      const available = area.clientWidth;
      const nameWidth = nameNode.getBoundingClientRect().width;
      setIdentitySpace(available === 0 || available - nameWidth > 6);
      const actionsWidth = actions?.getBoundingClientRect().width ?? 0;
      if (coarse || !actions || (available === 0 && actionsWidth === 0)) return;
      const rowGap = parseFloat(getComputedStyle(area.parentElement!).columnGap) || 7;
      const actionGap = parseFloat(getComputedStyle(actions).columnGap) || 2;
      const buttonWidth = more.getBoundingClientRect().width || 22;
      const total = available + actionsWidth + rowGap;
      const remaining = total - nameWidth - rowGap - buttonWidth;
      const identityWidth = showIdentity && identity ? Math.min(36, Math.max(0, remaining)) : 0;
      setInlineCount(Math.max(0, Math.min(actionCount, Math.floor((remaining - identityWidth) / (buttonWidth + actionGap)))));
    };
    measure();
    return watchAssetIdentityWidth([area, nameNode, more, ...(actions ? [actions] : [])], measure);
  }, [coarse, actionCount, label, showIdentity, identity]);
  const compactActions = coarse;
  const tip = [
    asset.name,
    target || targetSummary || (asset.builtin ? tr("This computer") : ""),
    managed ? tr("Synced from \"{value}\" · name and connection details follow the source", { value: inventorySourceLabel(managed.source) }) : "",
    asset.builtin ? tr("Local asset · cannot be deleted") : "",
    hidden ? tr("Hidden") : "",
    connectionProblem ? tr("Connection failed: {summary}", { summary: connectionProblem.summary }) : "",
    inventoryOnly ? tr("Inventory record only · cannot open a terminal yet") : isTouchShell() ? tr("Double-tap to connect") : tr("Double-click to connect · drag to reorder or into a group"),
  ]
    .filter(Boolean)
    .join(" · ");
  return (
    <>
    <div
      ref={rowRef}
      role="treeitem"
      aria-level={level}
      tabIndex={0}
      className={`nx-row nx-row-oneline nx-row-reserve-actions nx-asset-row ${hidden ? "opacity-55" : ""} ${
        dropAt === "before" ? "shadow-[inset_0_2px_0_0_rgb(59_130_246)]" : dropAt === "after" ? "shadow-[inset_0_-2px_0_0_rgb(59_130_246)]" : ""
      }`}
      data-drop-position={dropAt ?? undefined}
      onFocusCapture={onFocus}
      draggable={!movingTarget && !managed}
      onDragStart={(e) => {
        if (managed) {
          e.preventDefault();
          return;
        }
        e.dataTransfer.setData(DRAG_ASSET, asset.id);
        e.dataTransfer.effectAllowed = "move";
      }}
      onDragOver={onReorderDrop ? (e) => {
        if (!e.dataTransfer.types.includes(DRAG_ASSET)) return;
        e.preventDefault();
        e.stopPropagation();
        const rect = e.currentTarget.getBoundingClientRect();
        // Nothing goes above the built-in local asset.
        setDropAt(asset.builtin || e.clientY >= rect.top + rect.height / 2 ? "after" : "before");
      } : undefined}
      onDragLeave={onReorderDrop ? (e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) setDropAt(null);
      } : undefined}
      onDrop={onReorderDrop ? (e) => {
        if (!e.dataTransfer.types.includes(DRAG_ASSET)) return;
        e.preventDefault();
        e.stopPropagation();
        const position = dropAt ?? "after";
        setDropAt(null);
        const id = e.dataTransfer.getData(DRAG_ASSET);
        if (id && id !== asset.id) onReorderDrop(id, position);
      } : undefined}
      onDoubleClick={() => {
        if (!inventoryOnly) void connectAsset(asset);
      }}
      onContextMenu={(e) => {
        e.preventDefault();
        onMore(e.clientX, e.clientY);
      }}
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget) return;
        if (e.key === "Enter") {
          e.preventDefault();
          if (!inventoryOnly) void connectAsset(asset);
          return;
        }
        // Space is the tree's select key: on an asset row, whose focus already marks it, it never connects.
        if (e.key === " ") {
          e.preventDefault();
          return;
        }
        if (e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) {
          e.preventDefault();
          const rect = e.currentTarget.getBoundingClientRect();
          onMore(rect.left, rect.bottom);
          return;
        }
        treeRowKeyDown(e);
      }}
      title={tip}
    >
      <Icon size={14} className="shrink-0 text-neutral-500" />
      <span ref={identityAreaRef} className="nx-row-name min-w-0 flex-1 overflow-hidden">
        <span className="nx-asset-row-name break-all" style={{ whiteSpace: "normal", overflowX: "visible" }}>{label}</span>
        {showIdentity && identity && identitySpace && (
          <span className="nx-asset-row-identity text-[11px] text-neutral-400" title={identity}>{identity}</span>
        )}
      </span>
      <span aria-hidden="true" className="nx-asset-row-measures pointer-events-none invisible whitespace-nowrap" style={{ position: "absolute", width: 0, height: 0, overflow: "hidden" }}>
        <span ref={nameMeasureRef} className="nx-asset-row-name-measure inline-block whitespace-nowrap">{label}</span>
      </span>
      {managed && <span className="nx-badge nx-badge-blue shrink-0" title={tr("Synced from \"{value}\". The name and connection details follow the source and cannot be edited here.", { value: inventorySourceLabel(managed.source) })}>{inventorySourceLabel(managed.source)}</span>}
      {envCount > 0 && <span className="nx-badge nx-badge-amber" title={tr("{envCount} environment variables set", { envCount })}>env {envCount}</span>}
      {hidden && <span className="nx-badge">{tr("Hidden")}</span>}
      {asset.builtin && <span className="nx-badge nx-badge-blue">{tr("This computer")}</span>}
      {connectionProblem && !inventoryOnly && (
        <button
          type="button"
          className="nx-badge nx-badge-red shrink-0 cursor-pointer"
          title={tr("Connection failed: {summary}. Select to retry.", { summary: connectionProblem.summary })}
          aria-label={tr("Retry connecting to {name}", { name: asset.name })}
          onClick={(event) => {
            event.stopPropagation();
            void connectAsset(asset);
          }}
          onDoubleClick={(event) => event.stopPropagation()}
        >
          {tr("Connection failed, retry")}
        </button>
      )}
      {compactActions ? (
        <button
          ref={moreRef}
          className="nx-icon-btn nx-icon-btn-sm nx-row-more"
          title={tr("More actions")}
          aria-label={tr("More actions for {name}", { name: asset.name })}
          onClick={(e) => {
            e.stopPropagation();
            const r = e.currentTarget.getBoundingClientRect();
            onMore(r.left, r.bottom);
          }}
          onDoubleClick={(e) => e.stopPropagation()}
        >
          ⋯
        </button>
      ) : (
        <span ref={actionsRef} className="nx-row-actions" onDoubleClick={(e) => e.stopPropagation()}>
          {!inventoryOnly && inlineCount > 0 && (connecting ? (
            <span
              className="nx-icon-btn nx-icon-btn-sm"
              title={tr("Connecting…")}
              aria-label={tr("Connecting to {name}", { name: asset.name })}
            >
              <IconLoader size={12} className="animate-spin" />
            </span>
          ) : (
            <button
              className="nx-icon-btn nx-icon-btn-sm"
              title={tr("Connect")}
              aria-label={tr("Connect {name}", { name: asset.name })}
              onClick={(e) => {
                e.stopPropagation();
                void connectAsset(asset);
              }}
            >
              <IconPlay size={12} />
            </button>
          ))}
          <button
            ref={moreRef}
            className={`nx-icon-btn nx-icon-btn-sm ${inlineCount === 0 ? "nx-row-more" : ""}`}
            title={tr("More actions")}
            aria-label={tr("More actions for {name}", { name: asset.name })}
            onClick={(e) => {
              e.stopPropagation();
              const r = e.currentTarget.getBoundingClientRect();
              onMore(r.left, r.bottom);
            }}
          >
            ⋯
          </button>
        </span>
      )}
    </div>
    {error && (
      <div className="mx-1 mb-1 flex items-center gap-2 rounded bg-red-500/10 px-2 py-1.5 text-[11.5px] text-red-400">
        <IconXCircle size={12} className="shrink-0" />
        <span className="min-w-0 flex-1 truncate" title={error}>
          {tr("Delete failed: {error}", { error })}
        </span>
        <button className="nx-link shrink-0" onClick={onRetry}>
          {tr("Retry")}
        </button>
        <button className="nx-link shrink-0" onClick={onDismissError}>
          {tr("Got it")}
        </button>
      </div>
    )}
    {moveError && (
      <div role="alert" className="mx-1 mb-1 flex items-center gap-2 rounded bg-red-500/10 px-2 py-1.5 text-[11.5px] text-red-400">
        <IconXCircle size={12} className="shrink-0" />
        <span className="min-w-0 flex-1" title={moveError.message}>
          {tr("Could not move; it is still in \"{sourceName}\" (target: \"{targetName}\"). Reason: {message}", { sourceName: moveError.sourceName, targetName: moveError.targetName, message: moveError.message })}
        </span>
        <button className="nx-link shrink-0" onClick={onRetryMove}>{tr("Retry move")}</button>
        <button className="nx-link shrink-0" onClick={onCancelMove}>{tr("Cancel move")}</button>
      </div>
    )}
    {movingTarget && (
      <div role="status" className="nx-alert nx-alert-info mx-1 mb-1 px-2 py-1.5 text-[11.5px]">
        {tr("Moving to \"{movingTarget}\"…", { movingTarget })}</div>
    )}
    </>
  );
}

function GroupNode({
  group,
  path,
  contextPath,
  showPath,
  issue,
  level,
  assets,
  totalAssets,
  children,
  renderChildGroup,
  virtualizeAssets,
  searching,
  restoreFocusId,
  getTreeScrollElement,
  registerAssetRow,
  onAssetFocus,
  hiddenIds,
  duplicateNames,
  detailedIdentity,
  onMore,
  onMoveAsset,
  onReorderAsset,
  orderItems,
  onReorderGroup,
  onCreateIn,
  onCreateChild,
  busy,
  error,
  errorAction,
  onRename,
  onEditDefaults,
  onDeleteGroup,
  onRepair,
  onRetry,
  onDismissError,
  assetError,
  onRetryAssetDelete,
  onDismissAssetError,
  moveErrors,
  movingTargets,
  onRetryMove,
  onCancelMove,
  renderDeviceRow,
}: {
  group: AssetGroup;
  path: string;
  contextPath: string;
  showPath: boolean;
  issue: GroupTreeNode["issue"];
  level: number;
  assets: Asset[];
  totalAssets: number;
  children: GroupTreeNode[];
  renderChildGroup: (child: GroupTreeNode) => React.ReactNode;
  virtualizeAssets: boolean;
  searching: boolean;
  restoreFocusId: string | null;
  getTreeScrollElement: () => HTMLDivElement | null;
  registerAssetRow: (asset: Asset, node: HTMLDivElement | null) => void;
  onAssetFocus: (asset: Asset) => void;
  hiddenIds: string[];
  duplicateNames: Set<string>;
  detailedIdentity: boolean;
  onMore: (a: Asset, x: number, y: number) => void;
  onMoveAsset: (assetId: string, groupId: string | null) => void;
  onReorderAsset?: (draggedId: string, target: Asset, position: "before" | "after") => void;
  // Menu entries that move the group among its siblings.
  orderItems: () => MenuItem[];
  onReorderGroup?: (draggedId: string, target: AssetGroup, position: "before" | "after") => void;
  onCreateIn: () => void;
  onCreateChild: () => void;
  busy: boolean;
  error: string | null;
  errorAction: "delete" | "repair";
  onRename: () => void;
  onEditDefaults: () => void;
  onDeleteGroup: () => void;
  onRepair: () => void;
  onRetry: () => void;
  onDismissError: () => void;
  assetError: { id: string; message: string } | null;
  onRetryAssetDelete: (a: Asset) => void;
  onDismissAssetError: () => void;
  moveErrors: Record<string, AssetMoveError>;
  movingTargets: Record<string, string>;
  onRetryMove: (a: Asset) => void;
  onCancelMove: (a: Asset) => void;
  renderDeviceRow: (asset: Asset, level: number) => React.ReactNode;
}) {
  const collapsed = useGroupCollapse((s) => s.collapsedIds.includes(group.id));
  const toggleCollapsed = useGroupCollapse((s) => s.toggle);
  const open = !collapsed;
  const [over, setOver] = useState(false);
  const [groupDropAt, setGroupDropAt] = useState<"before" | "after" | null>(null);
  const [menu, setMenu] = useState<{ x: number; y: number } | null>(null);
  const coarse = useCoarsePointer();
  const assetsRef = useRef<HTMLDivElement>(null);
  const focusedGroupAssetIdRef = useRef<string | null>(null);
  const [assetsScrollMargin, setAssetsScrollMargin] = useState(0);
  const assetVirtualizer = useVirtualizer({
    count: assets.length,
    getScrollElement: getTreeScrollElement,
    estimateSize: () => 30,
    overscan: 6,
    rangeExtractor: (range) => searching ? assets.map((_, index) => index) : defaultRangeExtractor(range),
    enabled: virtualizeAssets && open,
    getItemKey: (index) => assets[index]?.id ?? index,
    scrollMargin: assetsScrollMargin,
    initialRect: { width: 360, height: 600 },
  });
  useLayoutEffect(() => {
    if (!virtualizeAssets || !open) return;
    const list = assetsRef.current;
    const scroller = getTreeScrollElement();
    if (!list || !scroller) return;
    const next = list.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop;
    setAssetsScrollMargin((current) => (Math.abs(current - next) < 1 ? current : next));
  }, [virtualizeAssets, open, getTreeScrollElement]);
  useEffect(() => {
    if (!restoreFocusId || !virtualizeAssets || !open) return;
    const index = assets.findIndex((asset) => asset.id === restoreFocusId);
    if (index >= 0) assetVirtualizer.scrollToIndex(index, { align: "auto" });
  });
  useEffect(() => {
    if (!open || !virtualizeAssets) return;
    const focusedId = focusedGroupAssetIdRef.current;
    if (!focusedId) return;
    const index = assets.findIndex((asset) => asset.id === focusedId);
    if (index >= 0) assetVirtualizer.scrollToIndex(index, { align: "auto" });
  }, [open, assets, assetVirtualizer, virtualizeAssets]);
  const isAssetDrag = (e: React.DragEvent) =>
    e.dataTransfer.types.includes(DRAG_ASSET);
  const renderGroupAsset = (a: Asset) => a.kind === "device" ? renderDeviceRow(a, level + 1) : (
    <AssetRow
      key={a.id}
      asset={a}
      level={level + 1}
      rowRef={(node) => registerAssetRow(a, node)}
      onFocus={() => {
        focusedGroupAssetIdRef.current = a.id;
        onAssetFocus(a);
      }}
      hidden={hiddenIds.includes(a.id)}
      showIdentity={detailedIdentity || duplicateNames.has(a.name.trim())}
      onMore={(x, y) => onMore(a, x, y)}
      error={assetError?.id === a.id ? assetError.message : null}
      onRetry={() => onRetryAssetDelete(a)}
      onDismissError={onDismissAssetError}
      moveError={moveErrors[a.id]}
      movingTarget={movingTargets[a.id]}
      onRetryMove={() => onRetryMove(a)}
      onCancelMove={() => onCancelMove(a)}
      onReorderDrop={onReorderAsset ? (draggedId, position) => onReorderAsset(draggedId, a, position) : undefined}
    />
  );
  return (
    <div
      role="treeitem"
      aria-expanded={open}
      aria-level={level}
      tabIndex={0}
      className={`mb-0.5 rounded ${over ? "bg-blue-500/10 ring-1 ring-inset ring-blue-500/40" : ""}`}
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget) return;
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          toggleCollapsed(group.id);
          return;
        }
        if (e.key === "ArrowRight") {
          if (!open) {
            e.preventDefault();
            toggleCollapsed(group.id);
          }
          return;
        }
        if (e.key === "ArrowLeft") {
          if (open) {
            e.preventDefault();
            toggleCollapsed(group.id);
          }
          return;
        }
        treeRowKeyDown(e);
      }}
      onContextMenu={(e) => {
        if (e.target instanceof Element && e.target.closest("[role='treeitem']") !== e.currentTarget) return;
        e.preventDefault();
        setMenu({ x: e.clientX, y: e.clientY });
      }}
      onDragOver={(e) => {
        if (isAssetDrag(e)) {
          e.preventDefault();
          setOver(true);
        }
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) setOver(false);
      }}
      onDrop={(e) => {
        if (!isAssetDrag(e)) return;
        e.preventDefault();
        e.stopPropagation();
        setOver(false);
        const id = e.dataTransfer.getData(DRAG_ASSET);
        if (id) onMoveAsset(id, group.id);
      }}
    >
      <div
        className={`nx-row nx-row-oneline nx-row-reserve-actions w-full text-neutral-400 ${
          groupDropAt === "before" ? "shadow-[inset_0_2px_0_0_rgb(59_130_246)]" : groupDropAt === "after" ? "shadow-[inset_0_-2px_0_0_rgb(59_130_246)]" : ""
        }`}
        data-drop-position={groupDropAt ?? undefined}
        draggable={onReorderGroup !== undefined}
        onDragStart={onReorderGroup ? (e) => {
          e.stopPropagation();
          e.dataTransfer.setData(DRAG_GROUP, group.id);
          e.dataTransfer.setData(dragGroupParentType(group.parentId), "");
          e.dataTransfer.effectAllowed = "move";
        } : undefined}
        onDragOver={onReorderGroup ? (e) => {
          if (!e.dataTransfer.types.includes(DRAG_GROUP) || !e.dataTransfer.types.includes(dragGroupParentType(group.parentId))) return;
          e.preventDefault();
          e.stopPropagation();
          const rect = e.currentTarget.getBoundingClientRect();
          setGroupDropAt(e.clientY >= rect.top + rect.height / 2 ? "after" : "before");
        } : undefined}
        onDragLeave={onReorderGroup ? (e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node)) setGroupDropAt(null);
        } : undefined}
        onDrop={onReorderGroup ? (e) => {
          if (!e.dataTransfer.types.includes(DRAG_GROUP)) return;
          e.preventDefault();
          e.stopPropagation();
          const position = groupDropAt ?? "after";
          setGroupDropAt(null);
          const id = e.dataTransfer.getData(DRAG_GROUP);
          if (id && id !== group.id) onReorderGroup(id, group, position);
        } : undefined}
      >
        <button
          className="flex min-w-0 flex-auto items-center gap-1 text-left pointer-coarse:-my-px pointer-coarse:self-stretch"
          onClick={() => toggleCollapsed(group.id)}
        >
          {open ? (
            <IconChevronDown size={12} className="shrink-0" />
          ) : (
            <IconChevronRight size={12} className="shrink-0" />
          )}
          <IconFolder size={13} className="shrink-0 text-neutral-500" />
          <span className="nx-row-name min-w-0 flex-1 truncate text-xs font-medium" title={path}>{group.name}</span>
          {showPath && <span className="nx-hint max-w-[90px] shrink truncate text-[10px]" title={contextPath}>{contextPath}</span>}
        </button>
        <span className="nx-count">{totalAssets}</span>
        {coarse ? (
          <button
            className="nx-icon-btn nx-icon-btn-sm nx-row-more"
            title={tr("More actions")}
            aria-label={tr("More actions for {name}", { name: group.name })}
            disabled={busy}
            onClick={(e) => {
              e.stopPropagation();
              const r = e.currentTarget.getBoundingClientRect();
              setMenu({ x: r.left, y: r.bottom });
            }}
            onDoubleClick={(e) => e.stopPropagation()}
          >
            ⋯
          </button>
        ) : (
          <span className="nx-row-actions">
            <button
              className="nx-icon-btn nx-icon-btn-sm"
              title={tr("New asset in this group")}
              aria-label={tr("New asset in group \"{name}\"", { name: group.name })}
              disabled={busy}
              onClick={(e) => {
                e.stopPropagation();
                onCreateIn();
              }}
            >
              <IconPlus size={12} />
            </button>
            <button
              className="nx-icon-btn nx-icon-btn-sm"
              title={tr("More actions")}
              aria-label={tr("More actions for {name}", { name: group.name })}
              disabled={busy}
              onClick={(e) => {
                e.stopPropagation();
                const r = e.currentTarget.getBoundingClientRect();
                setMenu({ x: r.left, y: r.bottom });
              }}
            >
              {busy ? <IconLoader size={12} className="animate-spin" /> : "⋯"}
            </button>
          </span>
        )}
      </div>
      {issue && (
        <div className="mx-1 mb-1 flex items-center gap-2 rounded bg-amber-500/10 px-2 py-1.5 text-[11.5px] text-amber-300">
          <IconXCircle size={12} className="shrink-0" />
          <span className="min-w-0 flex-1">{issue === "cycle" ? tr("The group hierarchy contains a cycle; the group was temporarily placed in the root.") : tr("The parent group no longer exists; the item was temporarily placed in the root.")}</span>
          <button className="nx-link shrink-0" disabled={busy} onClick={onRepair}>{tr("Move to root")}</button>
        </div>
      )}
      {error && (
        <div className="mx-1 mb-1 flex items-center gap-2 rounded bg-red-500/10 px-2 py-1.5 text-[11.5px] text-red-400">
          <IconXCircle size={12} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate" title={error}>
            {labeled(errorAction === "repair" ? tr("Repair failed") : tr("Delete failed"), error)}
          </span>
          <button className="nx-link shrink-0" onClick={onRetry}>
            {tr("Retry")}
          </button>
          <button className="nx-link shrink-0" onClick={onDismissError}>
            {tr("Got it")}
          </button>
        </div>
      )}
      {open && <div role="group" className="ml-3.5">{virtualizeAssets ? (
        <div
          ref={assetsRef}
          className="relative"
          style={{ height: assetVirtualizer.getTotalSize() }}
        >
          {assetVirtualizer.getVirtualItems().map((virtualItem) => (
            <div
              key={virtualItem.key}
              ref={assetVirtualizer.measureElement}
              data-index={virtualItem.index}
              className="absolute left-0 right-0 top-0 flow-root"
              style={{ transform: `translateY(${virtualItem.start - assetsScrollMargin}px)` }}
            >
              {renderGroupAsset(assets[virtualItem.index])}
            </div>
          ))}
        </div>
      ) : (
        <div>
          {assets.map(renderGroupAsset)}
          {assets.length === 0 && children.length === 0 && (
            <div className="px-2 py-1.5 text-[11px] text-neutral-500">{isTouchShell() ? tr("This group is empty. Choose \"New asset\", or move an asset here from its menu.") : tr("This group is empty. Drag assets into it, or choose \"New asset\".")}</div>
          )}
        </div>
      )}{children.map(renderChildGroup)}</div>}
      <ContextMenu
        state={
          menu
            ? {
                x: menu.x,
                y: menu.y,
                title: path,
                items: [
                  {
                    kind: "item",
                    label: tr("New asset in this group"),
                    icon: <IconPlus size={13} />,
                    disabled: busy,
                    onSelect: onCreateIn,
                  },
                  {
                    kind: "item",
                    label: tr("New subgroup"),
                    icon: <IconFolder size={13} />,
                    disabled: busy,
                    onSelect: onCreateChild,
                  },
                  {
                    kind: "item",
                    label: tr("Rename group"),
                    icon: <IconEdit size={13} />,
                    disabled: busy,
                    onSelect: onRename,
                  },
                  {
                    kind: "item",
                    label: tr("Connection defaults…"),
                    icon: <IconPlug size={13} />,
                    hint: tr("Assets in the group inherit this when left empty"),
                    disabled: busy,
                    onSelect: onEditDefaults,
                  },
                  ...orderItems(),
                  {
                    kind: "item",
                    label: tr("Delete group..."),
                    icon: <IconTrash size={13} />,
                    hint: tr("The asset becomes ungrouped and no longer inherits defaults"),
                    danger: true,
                    disabled: busy,
                    onSelect: onDeleteGroup,
                  },
                ] satisfies MenuItem[],
              }
            : null
        }
        onClose={() => setMenu(null)}
      />
    </div>
  );
}

function GroupRenameDialog({
  group,
  groups,
  onClose,
  onRenamed,
}: {
  group: AssetGroup;
  groups: AssetGroup[];
  onClose: () => void;
  onRenamed: () => void;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const [name, setName] = useState(group.name);
  const [parentId, setParentId] = useState<string | null>(group.parentId);
  const parentOptions = groupPathOptions(groups).filter((option) =>
    option.id !== group.id && !groupIsDescendant(groups, option.id, group.id));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const nameInputRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: () => nameInputRef.current,
    selectInitial: true,
  });

  const requestClose = async () => {
    if (saving) return;
    if (name === group.name && parentId === group.parentId) {
      onClose();
      return;
    }
    const ok = await ask(tr("Discard unsaved changes?"), { kind: "warning" });
    if (ok) onClose();
  };

  const save = async () => {
    if (saving) return;
    const next = name.trim();
    if (!next) {
      setError(tr("The group name cannot be empty"));
      return;
    }
    if (next === group.name && parentId === group.parentId) {
      onClose();
      return;
    }
    setSaving(true);
    setError(null);
    try {
      if (parentId !== group.parentId) await assetApi.groupUpdate(group.id, next !== group.name ? next : undefined, parentId);
      else await assetApi.groupUpdate(group.id, next);
      pushToast("success", parentId !== group.parentId ? tr("Group position updated") : tr("Renamed"));
      onRenamed();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="nx-overlay" onClick={() => void requestClose()}>
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-sm flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          e.stopPropagation();
          if (!layer.isTopmost()) return;
          if (e.key === "Escape" && !e.repeat && !isImeKeyEvent(e)) {
            e.preventDefault();
            void requestClose();
            return;
          }
          trapOverlayTab(e, modalRef.current);
        }}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">
            {tr("Rename group")}
          </span>
        </div>
        <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
          <div className="nx-form-row">
            <label className="nx-label">{tr("Name")}</label>
            <input
              ref={nameInputRef}
              className="nx-input"
              value={name}
              onChange={(e) => setName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !isImeKeyEvent(e)) void save();
              }}
            />
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{tr("Parent group")}</label>
            <Select
              ariaLabel={tr("Parent group")}
              value={parentId ?? ""}
              onChange={(value) => setParentId(value || null)}
              options={[{ value: "", label: tr("(root directory)") }, ...parentOptions.map((option) => ({ value: option.id, label: option.path }))]}
            />
          </div>
          {error && (
            <div className="mb-2 flex items-center gap-1.5 text-[12px] text-red-400">
              <IconXCircle size={13} /> {error}
            </div>
          )}
        </div>
        <div className="nx-modal-footer shrink-0">
          <button className="nx-btn nx-btn-ghost" onClick={() => void requestClose()} disabled={saving}>
            {tr("Cancel")}
          </button>
          <button
            className="nx-btn nx-btn-primary"
            disabled={saving || !name.trim()}
            onClick={() => void save()}
          >
            {saving ? tr("Saving…") : tr("Save")}
          </button>
        </div>
      </div>
    </div>
  );
}

type CredChoice = "new" | "none" | string;

const CRED_KIND_LABEL: Record<string, string> = {
  password: tr("Password"),
  private_key: tr("Private key"),
  api_key: "API Key",
};

export function AssetEditor({
  kind,
  initial,
  initialGroup,
  presetGroupId,
  draft,
  onClose,
  onSaved,
}: {
  kind: "asset" | "group";
  initial?: Asset;
  // Initial values for a new asset; ignored when editing an existing one. A key path starts the key as a file
  // reference, and options seed the jump host, proxy command and agent settings.
  draft?: Partial<Pick<Asset, "kind" | "name" | "host" | "port" | "username" | "authKind" | "keyPath" | "options">>;
  // Editing an existing group: name, parent and connection defaults.
  initialGroup?: AssetGroup;
  presetGroupId?: string | null;
  onClose: () => void;
  onSaved: (asset?: Asset) => void;
}) {
  const managed = assetInventoryMetadata(initial);
  const seedOptions = initial ? initial.options : draft?.options;
  const [name, setName] = useState(initial?.name ?? initialGroup?.name ?? draft?.name ?? "");
  const [groupDefaults, setGroupDefaults] = useState(() => groupDefaultsFrom(initialGroup));
  // The row this form was filled from; the prop may show a newer one by the time of the save.
  const [openedRevision] = useState((initial ?? initialGroup)?.revision);
  const [groupKind, setGroupKind] = useState<AssetFormKind>(((initial?.kind ?? draft?.kind) as AssetFormKind) ?? "ssh");
  const kindFields = assetKindFields(groupKind);
  const inventoryOnly = isInventoryOnlyKind(groupKind);
  const [groupId, setGroupId] = useState<string | null>(initial?.groupId ?? initialGroup?.parentId ?? presetGroupId ?? null);
  const [tags, setTags] = useState(initial?.tags ?? "");
  const [note, setNote] = useState(initial?.note ?? "");
  const [host, setHost] = useState(initial?.host ?? draft?.host ?? "");
  const [port, setPort] = useState(initial?.port ?? draft?.port ?? assetKindFields(initial?.kind ?? draft?.kind ?? "ssh").defaultPort);
  // A new asset starts with no username: the field shows what it would inherit or the protocol default, and a
  // value is stored only when the user types one (or nothing is inherited, see save).
  const [username, setUsername] = useState(initial?.username ?? draft?.username ?? "");
  // An empty authentication method means "inherit the group's"; a new asset starts with its own password choice.
  const [authKind, setAuthKind] = useState(initial ? (initial.authKind === "none" ? "password" : initial.authKind ?? "") : draft?.authKind ?? "password");
  const [keyPath, setKeyPath] = useState(initial?.keyPath ?? (initial ? "" : draft?.keyPath) ?? "");
  const [password, setPassword] = useState("");
  const [shell, setShell] = useState(
    typeof initial?.options?.shell === "string" ? (initial.options.shell as string) : "",
  );
  const [shellArgs, setShellArgs] = useState(() => formatShellArgs(readShellArgs(initial?.options)));
  const shellArgsProblem = shellArgsError(parseShellArgs(shellArgs));
  const [cwd, setCwd] = useState(
    typeof initial?.options?.cwd === "string" ? (initial.options.cwd as string) : "",
  );
  const [jumpAssetId, setJumpAssetId] = useState(
    typeof seedOptions?.jumpAssetId === "string" ? seedOptions.jumpAssetId : "",
  );
  const [viaAssetId, setViaAssetId] = useState(
    assetKindFields(initial?.kind ?? "").via !== null && typeof initial?.options?.viaAssetId === "string"
      ? (initial?.options?.viaAssetId as string)
      : "",
  );
  const [kubeForm, setKubeForm] = useState<KubeAssetForm>(() => readKubeForm(initial));
  const patchKube = (patch: Partial<KubeAssetForm>) => setKubeForm((current) => ({ ...current, ...patch }));
  const [remoteOptions, setRemoteOptions] = useState<RemoteDesktopOptions>(() =>
    readRemoteDesktopOptions(initial?.kind ?? "", initial?.options),
  );
  // Command-as-Ctrl follows the chosen kind's default until the user sets it, so a new RDP asset starts with it on.
  const [commandAsCtrlChoice, setCommandAsCtrlChoice] = useState<boolean | null>(() =>
    typeof initial?.options?.commandAsCtrl === "boolean" ? initial.options.commandAsCtrl : null,
  );
  const remoteValues: RemoteDesktopOptions = { ...remoteOptions, commandAsCtrl: commandAsCtrlChoice ?? defaultCommandAsCtrl(groupKind) };
  const patchRemote = (patch: Partial<RemoteDesktopOptions>) => {
    if (patch.commandAsCtrl !== undefined) setCommandAsCtrlChoice(patch.commandAsCtrl);
    setRemoteOptions((current) => ({ ...current, ...patch }));
  };
  const [resolutionError, setResolutionError] = useState<string | null>(null);
  const [wakeOptions, setWakeOptions] = useState<WakeOptions>(() => readWakeOptions(initial?.options));
  const [winrmAuth, setWinrmAuth] = useState<WinRMAuthOptions>(() => readWinRMAuthOptions(initial?.options));
  const patchWinrmAuth = (patch: Partial<WinRMAuthOptions>) => setWinrmAuth((current) => ({ ...current, ...patch }));
  const [wakeShowErrors, setWakeShowErrors] = useState(false);
  const wakeErrors = validateWakeOptions(wakeOptions);
  const patchWake = (patch: Partial<WakeOptions>) => setWakeOptions((current) => ({ ...current, ...patch }));
  const [proxyCommand, setProxyCommand] = useState(
    typeof seedOptions?.proxyCommand === "string" ? seedOptions.proxyCommand : "",
  );
  const [forwardAgent, setForwardAgent] = useState(seedOptions?.forwardAgent === true);
  const [agentSocket, setAgentSocket] = useState(
    typeof seedOptions?.agentSocket === "string" ? seedOptions.agentSocket : "",
  );
  const [certPath, setCertPath] = useState(
    typeof seedOptions?.certPath === "string" ? seedOptions.certPath : "",
  );
  const [startupCommand, setStartupCommand] = useState(
    typeof initial?.options?.startupCommand === "string" ? (initial.options.startupCommand as string) : "",
  );
  const [pasteUploadDir, setPasteUploadDir] = useState(
    typeof initial?.options?.[PASTE_UPLOAD_DIR_KEY] === "string" ? (initial.options[PASTE_UPLOAD_DIR_KEY] as string) : "",
  );
  const [pasteTerminalDir, setPasteTerminalDir] = useState(
    typeof initial?.options?.[PASTE_TERMINAL_DIR_KEY] === "string" ? (initial.options[PASTE_TERMINAL_DIR_KEY] as string) : "",
  );
  const [pasteNoRandomDir, setPasteNoRandomDir] = useState(initial?.options?.[PASTE_NO_RANDOM_DIR_KEY] === true);
  const [backupBeforeOverwrite, setBackupBeforeOverwrite] = useState(initial?.options?.[BACKUP_BEFORE_OVERWRITE_KEY] === true);
  const [fileChannel, setFileChannel] = useState<"auto" | "sftp">(
    initial?.options?.[FILE_CHANNEL_KEY] === "sftp" ? "sftp" : "auto",
  );
  const [terminalMode, setTerminalMode] = useState<"auto" | "durable" | "regular">(
    initial?.options?.terminalMode === "regular" || initial?.options?.terminalMode === "durable"
      ? initial.options.terminalMode
      : "auto",
  );
  const [encoding, setEncoding] = useState(() => {
    const raw = typeof initial?.options?.encoding === "string" ? (initial.options.encoding as string) : "";
    const normalized = raw.trim().toLowerCase() === "utf8" ? "utf-8" : raw.trim().toLowerCase() === "iso-8859-1" ? "latin1" : raw.trim().toLowerCase();
    return TERMINAL_ENCODINGS.includes(normalized) ? normalized : "utf-8";
  });
  const [envText, setEnvText] = useState(() => formatEnvText(initial?.options?.env));
  const [telnetEcho, setTelnetEcho] = useState<TelnetLocalEcho>(() => readTelnetLocalEcho(initial?.options));
  const [sendCrlf, setSendCrlf] = useState(initial?.options?.sendCrlf === true);
  const [icon, setIcon] = useState(
    typeof initial?.options?.icon === "string" ? (initial.options.icon as string) : "",
  );
  const [iconPickerOpen, setIconPickerOpen] = useState(false);
  // A saved terminal mode override lives in the advanced section, so open it to keep the override visible.
  // A multi-user server rejects some SSH settings; they stay visible (disabled) so old values can be seen and cleared.
  const { restricted: serverLimited, text: serverText } = useServerAccountRestrictions();
  const appLimits = hostAppLimits();
  const [advancedOpen, setAdvancedOpen] = useState(
    terminalMode !== "auto" ||
      (serverLimited && (!!proxyCommand || forwardAgent || !!agentSocket || !!certPath)) ||
      (appLimits.proxyCommand && !!proxyCommand) || (appLimits.agent && forwardAgent) ||
      // A drafted connection (a pasted ssh command) shows the advanced settings it filled in for review.
      (!initial && (!!jumpAssetId || !!proxyCommand || forwardAgent || !!agentSocket || !!certPath)),
  );
  const pushToast = useUi((s) => s.pushToast);
  const [saving, setSaving] = useState(false);
  const savingRef = useRef(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const [probe, setProbe] = useState<{ status: "idle" | "pending" | "ok" | "fail"; error?: string }>({
    status: "idle",
  });
  const probeSeq = useRef(0);
  const probeAtRef = useRef(0);
  const hostRef = useRef(host);
  hostRef.current = host;
  const portRef = useRef(port);
  portRef.current = port;

  useEffect(() => {
    probeSeq.current += 1;
    setProbe({ status: "idle" });
  }, [host, port, groupKind]);

  const advancedPanelId = useId();
  const pasteUploadDirId = useId();
  const pasteTerminalDirId = useId();
  const terminalModeId = useId();
  const fileChannelId = useId();
  const IconPreview = assetIcon(groupKind, icon);
  const hostInputId = useId();
  const portInputId = useId();
  const hostErrorId = useId();
  const portErrorId = useId();
  const [hostError, setHostError] = useState<string | null>(null);
  const [portError, setPortError] = useState<string | null>(null);
  const hostValidateTimer = useRef<number | null>(null);
  const portValidateTimer = useRef<number | null>(null);

  useEffect(
    () => () => {
      if (hostValidateTimer.current !== null) window.clearTimeout(hostValidateTimer.current);
      if (portValidateTimer.current !== null) window.clearTimeout(portValidateTimer.current);
    },
    [],
  );

  const onHostChange = (value: string) => {
    setHost(value);
    if (hostValidateTimer.current !== null) window.clearTimeout(hostValidateTimer.current);
    hostValidateTimer.current = window.setTimeout(() => {
      hostValidateTimer.current = null;
      setHostError(validateAssetHost(value));
    }, ASSET_FIELD_IDLE_VALIDATION_MS);
  };
  const onHostBlur = () => {
    if (hostValidateTimer.current !== null) {
      window.clearTimeout(hostValidateTimer.current);
      hostValidateTimer.current = null;
    }
    setHostError(validateAssetHost(hostRef.current));
  };
  const onPortChange = (value: number) => {
    setPort(value);
    if (portValidateTimer.current !== null) window.clearTimeout(portValidateTimer.current);
    portValidateTimer.current = window.setTimeout(() => {
      portValidateTimer.current = null;
      setPortError(validateAssetPort(value));
    }, ASSET_FIELD_IDLE_VALIDATION_MS);
  };
  const onPortBlur = () => {
    if (portValidateTimer.current !== null) {
      window.clearTimeout(portValidateTimer.current);
      portValidateTimer.current = null;
    }
    setPortError(validateAssetPort(portRef.current));
  };

  const runProbe = async () => {
    const h = host.trim();
    const p = Number(port);
    if (!h || !Number.isFinite(p) || p <= 0 || p > 65535) {
      pushToast("error", tr("Enter a valid host address and port first"));
      return;
    }
    if (probe.status === "pending") return;
    const now = Date.now();
    if (now - probeAtRef.current < 1500) return;
    probeAtRef.current = now;
    const seq = ++probeSeq.current;
    setProbe({ status: "pending" });
    try {
      const res = await sessionApi.probe(h, p, 3000);
      if (seq !== probeSeq.current) return;
      if (hostRef.current.trim() !== h || Number(portRef.current) !== p) {
        setProbe({ status: "idle" });
        return;
      }
      setProbe(res.open ? { status: "ok" } : { status: "fail", error: res.error || tr("Port cannot be reached") });
    } catch (e) {
      if (seq !== probeSeq.current) return;
      setProbe({ status: "fail", error: describeError(e) });
    }
  };

  const [credChoice, setCredChoice] = useState<CredChoice>(
    initial?.credId ?? ((initial?.kind === "rdp" || initial?.kind === "vnc" || initial?.kind === "winrm") && initial.authKind === "none" ? "none" : "new"),
  );
  const [credName, setCredName] = useState(initial?.name ?? "");
  const credNameTouched = useRef(false);
  const credentials = useQuery({
    queryKey: ["credentials"],
    queryFn: () => vaultApi.listCredentials(),
    refetchOnWindowFocus: false,
  });
  const qc = useQueryClient();
  const groups = useQuery({
    queryKey: ["groups"],
    queryFn: () => assetApi.groupList(),
    refetchOnWindowFocus: false,
  });
  const groupOptions = useMemo(() => groupPathOptions(groups.data ?? []), [groups.data]);
  const assets = useQuery({
    queryKey: ["assets"],
    queryFn: () => assetApi.list(),
    refetchOnWindowFocus: false,
  });
  const jumpCandidates = (assets.data ?? []).filter(
    (a) => (a.kind === "ssh" || a.kind === "docker") && a.id !== initial?.id,
  );
  const inheritance = useAssetInheritance({
    assetId: initial?.id,
    kind: groupKind,
    groupId,
    username,
    authKind:
      groupKind === "ssh" || groupKind === "docker"
        ? authKind
        : credChoice === "none" && (groupKind === "rdp" || groupKind === "vnc" || groupKind === "winrm")
          ? "none"
          : "",
    promptPassword: kindFields.remote !== null && remoteOptions.promptPassword,
    keyPath: authKind === "key" ? keyPath : "",
    credId: credChoice !== "new" && credChoice !== "none" ? credChoice : "",
    jumpAssetId: kindFields.via ? viaAssetId : jumpAssetId,
    hasSecret: password.length > 0,
    enabled: kind === "asset" && managed === null && !inventoryOnly,
  });
  // The asset list holds no devices (a device row only records a group), so fleet devices come from the fleet itself.
  const fleetDevices = useQuery({
    queryKey: ["fleet-devices-via"],
    queryFn: () => fleetClient().devices().then((result) => result.devices ?? [], () => []),
    enabled: kindFields.via === "ssh-or-device",
    refetchOnWindowFocus: false,
  });
  const viaCandidates = [
    ...(assets.data ?? [])
      .filter((a) => a.kind === "ssh" && a.id !== initial?.id)
      .map((a) => ({ id: a.id, label: withNote(a.name, `${a.host}:${a.port}`) })),
    ...(kindFields.via === "ssh-or-device"
      ? (fleetDevices.data ?? [])
          .filter((device) => device.revoked_at === 0)
          .map((device) => ({ id: deviceAssetId(device.id), label: tr("{name} (managed device)", { name: device.name }) }))
      : []),
  ];

  const createGroupInline = async () => {
    const name = (await promptText(tr("New group"), ""))?.trim();
    if (!name) return;
    try {
      const group = groupId ? await assetApi.groupCreate(name, groupId) : await assetApi.groupCreate(name);
      await qc.invalidateQueries({ queryKey: ["groups"] });
      setGroupId(group.id);
    } catch (e) {
      pushToast("error", tr("Cannot create group: {value}", { value: describeError(e) }));
    }
  };

  const boundCred = credentials.data?.find((c) => c.id === initial?.credId);
  const boundIsVaultKey = boundCred?.kind === "private_key";
  const boundIsRefKey = boundIsVaultKey && boundCred?.source === "file";
  const privateKeys = (credentials.data ?? []).filter((c) => c.kind === "private_key");

  const webFiles = browserFilesAvailable();
  const [keyOrigin, setKeyOrigin] = useState<"ref" | "vault">(
    boundIsRefKey || initial?.keyPath || (!initial && draft?.keyPath) ? "ref" : "vault",
  );
  const keyOriginTouchedRef = useRef(false);
  const [vaultMode, setVaultMode] = useState<"new" | "existing">(
    boundIsVaultKey && !boundIsRefKey ? "existing" : "new",
  );
  const [keyContentMode, setKeyContentMode] = useState<"file" | "paste">("file");
  const [inlineKeyContent, setInlineKeyContent] = useState<string | null>(null);
  const [pastedKey, setPastedKey] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [vaultCredId, setVaultCredId] = useState(boundIsVaultKey ? (initial?.credId ?? "") : "");

  // The credential list loads after the first render, so the initial state above cannot know the bound
  // key yet; fill it in once, and never override what the user has already picked.
  const vaultBindingAppliedRef = useRef(false);
  useEffect(() => {
    if (vaultBindingAppliedRef.current || !initial?.credId || !boundIsVaultKey || boundIsRefKey) return;
    vaultBindingAppliedRef.current = true;
    if (keyOriginTouchedRef.current || initial.keyPath) return;
    setKeyOrigin("vault");
    setVaultMode("existing");
    setVaultCredId((current) => current || (initial.credId ?? ""));
  }, [initial?.credId, initial?.keyPath, boundIsVaultKey, boundIsRefKey]);

  useEffect(() => {
    if (keyOriginTouchedRef.current || !boundIsRefKey) return;
    setKeyOrigin("ref");
    if (!keyPath && boundCred?.refPath) setKeyPath(boundCred.refPath);
  }, [boundIsRefKey, boundCred?.refPath, keyPath]);

  const keyAuth = authKind === "key" && kindFields.authMethod;
  const usesCred = kindFields.password
    ? !(kindFields.remote && remoteOptions.promptPassword)
    : kindFields.authMethod && (authKind === "password" || authKind === "keyboard-interactive");
  const credKind = "password";
  const hasBoundPassphrase = boundCred?.kind === "passphrase";

  const { ensureVaultInit, ensureVaultReady, vaultInitGate, vaultStatus } = useVaultInitGate();
  const vaultPromptedRef = useRef(false);
  const credFlowNeedsVault =
    kind === "asset" && !initial && (usesCred || (keyAuth && keyOrigin === "vault"));
  const editAddsVaultSecret =
    kind === "asset" &&
    !!initial &&
    !managed &&
    ((usesCred && credChoice === "new" && password.length > 0) ||
      (keyAuth && keyOrigin === "ref" && passphrase.length > 0) ||
      (keyAuth && keyOrigin === "vault" && vaultMode === "new"));
  const vaultGateNeeded = credFlowNeedsVault || editAddsVaultSecret;
  useEffect(() => {
    if (vaultPromptedRef.current || !vaultGateNeeded) return;
    if (!vaultStatus || vaultStatus.initialized) return;
    vaultPromptedRef.current = true;
    void ensureVaultInit();
  }, [vaultGateNeeded, vaultStatus, ensureVaultInit]);

  const syncCredName = (assetName: string) => {
    setName(assetName);
    if (!credNameTouched.current) setCredName(assetName);
  };

  const inlinePicker = useInlineKeyPicker();
  const pickInline = async () => {
    try {
      const selection = await inlinePicker.pick();
      if (!selection) return;
      setKeyPath(selection.path);
      setInlineKeyContent(selection.content);
      setDirty(true);
    } catch (e) {
      pushToast("error", describeError(e));
    }
  };
  const changeKeyOrigin = (next: "ref" | "vault") => {
    keyOriginTouchedRef.current = true;
    inlinePicker.invalidate();
    if (next === "ref" && inlineKeyContent !== null) {
      setKeyPath("");
      setInlineKeyContent(null);
    }
    setKeyOrigin(next);
    setDirty(true);
  };
  const changeInlinePath = (next: string) => {
    inlinePicker.invalidate();
    setKeyPath(next);
    setInlineKeyContent(null);
  };

  // The stored options without the ones only the asset's previous kind used.
  const kindBaseOptions = () => optionsForKindChange(initial?.kind ?? groupKind, groupKind, initial?.options ?? {});
  const sshConnectivityOptions = () => {
    const options: Record<string, unknown> = kindBaseOptions();
    const setOrDelete = (key: string, value: string) => {
      if (value.trim()) options[key] = value.trim();
      else delete options[key];
    };
    setOrDelete("jumpAssetId", jumpAssetId);
    setOrDelete("proxyCommand", proxyCommand);
    setOrDelete("agentSocket", agentSocket);
    setOrDelete("certPath", certPath);
    setOrDelete("startupCommand", startupCommand);
    if (groupKind === "ssh" && terminalMode !== "auto") options.terminalMode = terminalMode;
    else delete options.terminalMode;
    if (encoding !== "utf-8") options.encoding = encoding;
    else delete options.encoding;
    const parsedEnv = parseEnvText(envText);
    if (parsedEnv.ok && Object.keys(parsedEnv.env).length > 0) options.env = parsedEnv.env;
    else delete options.env;
    if (forwardAgent) options.forwardAgent = true;
    else delete options.forwardAgent;
    const pasteDirs = validatePasteDirOptions(pasteUploadDir, pasteTerminalDir);
    if (groupKind === "ssh" && pasteDirs.ok && pasteDirs.uploadDir) {
      options[PASTE_UPLOAD_DIR_KEY] = pasteDirs.uploadDir;
      if (pasteDirs.terminalDir && pasteDirs.terminalDir !== pasteDirs.uploadDir) {
        options[PASTE_TERMINAL_DIR_KEY] = pasteDirs.terminalDir;
      } else delete options[PASTE_TERMINAL_DIR_KEY];
    } else {
      delete options[PASTE_UPLOAD_DIR_KEY];
      delete options[PASTE_TERMINAL_DIR_KEY];
    }
    if (groupKind === "ssh" && fileChannel === "sftp") options[FILE_CHANNEL_KEY] = "sftp";
    else delete options[FILE_CHANNEL_KEY];
    if (groupKind === "ssh" && pasteNoRandomDir) options[PASTE_NO_RANDOM_DIR_KEY] = true;
    else delete options[PASTE_NO_RANDOM_DIR_KEY];
    if ((groupKind === "ssh" || groupKind === "docker") && backupBeforeOverwrite) options[BACKUP_BEFORE_OVERWRITE_KEY] = true;
    else delete options[BACKUP_BEFORE_OVERWRITE_KEY];
    return options;
  };

  const save = async () => {
    if (savingRef.current) return;
    // The save is account-scoped: after every await, a changed epoch aborts the flow before
    // the next RPC/cache/UI side effect — a credential or asset written after a switch would
    // otherwise land in the new account.
    const epoch = useUi.getState().accountEpoch;
    const stale = () => useUi.getState().accountEpoch !== epoch;
    if (kind === "asset" && groupKind !== "local" && !inventoryOnly) {
      const nextHostError = validateAssetHost(hostRef.current);
      const nextPortError = validateAssetPort(portRef.current);
      setHostError(nextHostError);
      setPortError(nextPortError);
      if (nextHostError || nextPortError) return;
    }
    // A stored credential only serves the authentication it was saved for; switching the method needs a new one.
    // A stored credential only serves a cluster asset of the same authentication; an asset whose kind changes to a
    // cluster keeps no credential of its old kind (an SSH password must never be sent as a token).
    if (kind === "asset" && kindFields.kube && !kubeForm.secret.trim() && !keepsKubeCredential(initial, kubeForm.authKind)) {
      setSaveError(tr("Add a bearer token, client certificate or kubeconfig for the cluster"));
      return;
    }
    if (kind === "asset" && kindFields.wake && hasWakeErrors(wakeErrors)) {
      setWakeShowErrors(true);
      return;
    }
    if (kind === "asset" && groupKind === "local" && shellArgsProblem) return;
    if (kind === "asset" && groupKind === "rdp" && remoteOptions.resolution === "fixed") {
      const problem = validateResolution(remoteOptions.width, remoteOptions.height);
      setResolutionError(problem);
      if (problem) return;
    }
    if (kind === "asset" && (groupKind === "ssh" || groupKind === "docker")) {
      const parsedEnv = parseEnvText(envText);
      if (!parsedEnv.ok) {
        setSaveError(parsedEnv.error);
        return;
      }
    }
    if (kind === "asset" && groupKind === "ssh") {
      const pasteDirs = validatePasteDirOptions(pasteUploadDir, pasteTerminalDir);
      if (!pasteDirs.ok) {
        setAdvancedOpen(true);
        setSaveError(pasteDirs.error);
        return;
      }
    }
    savingRef.current = true;
    setSaving(true);
    setSaveError(null);
    try {
      if (kind === "group") {
        const defaults = groupDefaultsRequest(groupDefaults);
        // A new group with no defaults is created exactly as before; an edit always sends them so they can be cleared.
        const hasDefaults = Object.values(defaults).some((value) => !!value);
        // Sync may fill in a parent or a default that was missing when the editor opened. An edit sends only what was
        // changed here, so saving does not remove it again.
        if (initialGroup) {
          const opened = groupDefaultsRequest(groupDefaultsFrom(initialGroup));
          let changed: typeof defaults | undefined;
          let revision = openedRevision;
          if (JSON.stringify(defaults) !== JSON.stringify(opened)) {
            const read = (await assetApi.groupList()).find((group) => group.id === initialGroup.id);
            if (stale()) return;
            const now = read ?? initialGroup;
            // Values merged from a newer row were not entered here, so this save must not vouch for them.
            if (read?.revision !== openedRevision) revision = undefined;
            changed = editedGroupDefaults(opened, defaults, groupDefaultsRequest(groupDefaultsFrom(now)));
          }
          await assetApi.groupUpdate(initialGroup.id, name, (initialGroup.parentId ?? null) === groupId ? undefined : groupId, changed, revision);
        } else if (groupId) await (hasDefaults ? assetApi.groupCreate(name, groupId, defaults) : assetApi.groupCreate(name, groupId));
        else await (hasDefaults ? assetApi.groupCreate(name, undefined, defaults) : assetApi.groupCreate(name));
        if (stale()) return;
        onSaved();
        return;
      }
      const willWriteVault = !managed && (
        (usesCred && credChoice === "new" && password.length > 0) ||
        (keyAuth && keyOrigin === "ref" && (passphrase.length > 0 || boundIsRefKey)) ||
        (keyAuth && keyOrigin === "vault" && vaultMode === "new") ||
        (kindFields.kube && kubeForm.secret.trim().length > 0)
      );
      if (willWriteVault && !(await ensureVaultReady(tr("Unlock the credential vault before saving credentials")))) return;
      if (stale()) return;
      let finalKeyPath: string | null = null;
      let credId: string | null = null;
      let keepOwnAuth = false;
      const reuseCredId = boundIsVaultKey ? (initial?.credId ?? undefined) : undefined;
      const credLabel = credName.trim() || name.trim();
      if (managed) {
        finalKeyPath = initial?.keyPath ?? null;
        credId = initial?.credId ?? null;
      } else if (keyAuth) {
        if (keyOrigin === "ref") {
          const path = keyPath.trim();
          if (!path && !initial) {
            pushToast("error", tr("Choose a private key file, or switch to \"Save to credential vault\""));
            return;
          }
          if (passphrase || boundIsRefKey) {
            const res = await vaultApi.setCredential(credLabel, "private_key", path, {
              id: reuseCredId,
              source: "file",
              ...(passphrase ? { passphrase } : {}),
            });
            if (stale()) return;
            credId = res.id;
            finalKeyPath = null;
          } else {
            finalKeyPath = path || null;
            credId = hasBoundPassphrase ? (initial?.credId ?? null) : null;
          }
        } else if (vaultMode === "existing") {
          if (!vaultCredId) {
            pushToast("error", tr("Choose a private key credential"));
            return;
          }
          finalKeyPath = null;
          credId = vaultCredId;
        } else {
          if (keyContentMode === "paste") {
            if (!pastedKey.trim()) {
              pushToast("error", tr("Paste the private key content"));
              return;
            }
          } else if (!keyPath.trim()) {
            pushToast("error", tr("Choose a private key file"));
            return;
          }
          const content =
            keyContentMode === "paste"
              ? pastedKey.trim()
              : await resolveInlineKeyContent(
                  { path: keyPath.trim(), content: inlineKeyContent },
                  assetApi.readKeyFile,
                );
          if (stale()) return;
          const res = await vaultApi.setCredential(credLabel, "private_key", content, {
            id: reuseCredId,
            source: "inline",
            ...(passphrase ? { passphrase } : {}),
          });
          if (stale()) return;
          credId = res.id;
          finalKeyPath = null;
        }
      } else if (authKind === "" && (groupKind === "ssh" || groupKind === "docker")) {
        if (initial && !initial.authKind && (initial.credId || initial.keyPath)) {
          // An asset that already had a credential or key path without an authKind keeps them; an unrelated
          // edit must not clear what it authenticates with.
          keepOwnAuth = true;
          finalKeyPath = initial.keyPath ?? null;
          credId = initial.credId ?? null;
        } else {
          // Choosing to inherit: the asset keeps no authentication field of its own.
          finalKeyPath = null;
          credId = null;
        }
      } else if (kindFields.kube) {
        const keeps = keepsKubeCredential(initial, kubeForm.authKind);
        credId = keeps ? (initial?.credId ?? null) : null;
        if (kubeForm.secret.trim()) {
          // A new secret of the same method replaces the stored one instead of leaving it behind in the vault.
          const res = await vaultApi.setCredential(credLabel, kubeCredentialKind(kubeForm.authKind), kubeForm.secret.trim(), keeps && initial?.credId ? { id: initial.credId } : {});
          if (stale()) return;
          credId = res.id;
        }
      } else if (credChoice === "new") {
        if (usesCred && password) {
          const res = await vaultApi.setCredential(
            credName.trim() || name.trim(),
            credKind,
            password,
          );
          if (stale()) return;
          credId = res.id;
        }
      } else if (credChoice !== "none" && (kindFields.password || kindFields.authMethod)) {
        // A kind without credentials (local) does not keep the one the asset had under its previous kind.
        credId = credChoice;
      }
      let baseOptions: Record<string, unknown> =
        groupKind === "local"
          ? {
              ...(shell.trim() ? { shell: shell.trim() } : {}),
              ...(parseShellArgs(shellArgs).length > 0 ? { shellArgs: parseShellArgs(shellArgs) } : {}),
              ...(cwd.trim() ? { cwd: cwd.trim() } : {}),
            }
          : groupKind === "ssh" || groupKind === "docker"
            ? sshConnectivityOptions()
            : kindBaseOptions();
      if (kindFields.terminalEncoding && !kindFields.sshAdvanced) {
        if (encoding !== "utf-8") baseOptions.encoding = encoding;
        else delete baseOptions.encoding;
      }
      if (kindFields.telnetOptions) baseOptions = writeTelnetOptions(baseOptions, telnetEcho, sendCrlf);
      if (kindFields.via && viaAssetId) baseOptions.viaAssetId = viaAssetId;
      else delete baseOptions.viaAssetId;
      if (icon.trim()) baseOptions.icon = icon.trim();
      else delete baseOptions.icon;
      const remoteWritten = isRemoteDesktopKind(groupKind)
        ? writeRemoteDesktopOptions(groupKind, baseOptions, remoteValues)
        : baseOptions;
      const winrmWritten = kindFields.winrmAuth ? writeWinRMAuthOptions(remoteWritten, winrmAuth) : remoteWritten;
      const wakeWritten = kindFields.wake ? writeWakeOptions(winrmWritten, wakeOptions) : winrmWritten;
      const options = kindFields.kube ? writeKubeOptions(wakeWritten, kubeForm) : wakeWritten;
      // The editor never invents a username: an empty field stays empty, so a group default (or the connector's
      // own fallback for ssh, docker and winrm) decides. A field that was NULL and is still empty stays NULL, so an
      // unrelated edit does not rewrite it.
      const unchangedEmpty = (value: string, stored: string | null | undefined) =>
        initial !== undefined && value === "" && (stored ?? "") === "";
      const savedUsername = unchangedEmpty(username, initial?.username) ? initial?.username ?? null : username;
      const passwordKind = groupKind === "rdp" || groupKind === "vnc" || groupKind === "winrm";
      // No password is an explicit stored choice that no group default overrides.
      // A host switched from SSH keeps its key or agent choice in state; these protocols authenticate only by password.
      const ownAuthKind = passwordKind && authKind !== "" ? "password" : authKind;
      // A kind that authenticates inside its terminal (local, telnet) stores no authentication of its own.
      const savedAuthKind = kindFields.kube
        ? kubeForm.authKind
        : groupKind === "local" || (!kindFields.authMethod && !kindFields.password && !kindFields.username)
        ? "none"
        : passwordKind && credChoice === "none"
          ? "none"
          : unchangedEmpty(ownAuthKind, initial?.authKind) ? initial?.authKind ?? null : ownAuthKind;
      const fields = {
        kind: managed ? initial?.kind ?? groupKind : groupKind,
        name: managed ? initial?.name ?? name : name,
        groupId: managed ? initial?.groupId ?? null : groupId,
        host: managed ? initial?.host ?? null : groupKind === "local" ? null : host,
        port: managed ? initial?.port ?? null : groupKind === "local" ? null : Number(port),
        username: managed
          ? initial?.username ?? null
          : groupKind === "local"
            ? null
            : kindFields.username
              ? savedUsername
              : "",
        authKind: managed ? initial?.authKind ?? null : savedAuthKind,
        keyPath: managed ? initial?.keyPath ?? null : keyAuth || keepOwnAuth ? finalKeyPath : null,
        credId,
        options,
        tags: normalizeAssetTags(tags),
        note,
      };
      // The group or the credential may have been missing when the editor opened and arrive by sync before the save.
      // One that was empty and still is, is not sent.
      const { groupId: savedGroupId, credId: savedCredId, ...others } = fields;
      const saved = initial
        ? await assetApi.update({
            id: initial.id,
            openedRevision,
            ...others,
            ...(savedGroupId || initial.groupId ? { groupId: savedGroupId } : {}),
            ...(savedCredId || initial.credId ? { credId: savedCredId } : {}),
          })
        : await assetApi.create(fields);
      if (stale()) return;
      // Every editor entry point (asset tree, jump palette, terminal pane) tells about a live connection the edit
      // does not reach yet.
      if (initial) noticeLiveAssetEdit(initial, saved);
      onSaved(saved);
    } catch (e) {
      if (stale()) return;
      setSaveError(describeError(e));
    } finally {
      savingRef.current = false;
      if (!stale()) setSaving(false);
    }
  };

  const modalRef = useRef<HTMLDivElement>(null);
  const nameInputRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const [dirty, setDirty] = useState(false);
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: () => nameInputRef.current,
  });

  const templates = useConnectTemplates((s) => s.templates);
  const [templateId, setTemplateId] = useState("");

  const applyTemplate = (original: ConnectTemplate) => {
    let t = original;
    if (serverLimited) {
      const restricted = restrictTemplateForServer(original);
      t = restricted.template;
      if (restricted.dropped.length > 0) pushToast("info", tr("Not supported by the multi-user server and ignored: {join}", { join: joinNames(restricted.dropped) }));
    }
    setGroupKind(t.kind);
    setHostError(null);
    setPortError(null);
    setPort(t.port);
    setUsername(t.username);
    setAuthKind(t.authKind);
    setKeyOrigin(t.keyOrigin);
    setKeyPath(t.keyPath);
    setVaultCredId(t.vaultCredId);
    if (t.vaultCredId) setVaultMode("existing");
    setJumpAssetId(t.jumpAssetId);
    setProxyCommand(t.proxyCommand);
    setForwardAgent(t.forwardAgent);
    setAgentSocket(t.agentSocket);
    setCertPath(t.certPath);
    setStartupCommand(t.startupCommand);
    setEncoding(TERMINAL_ENCODINGS.includes(t.encoding) ? t.encoding : "utf-8");
    setEnvText(t.envText);
    setAdvancedOpen(
      !!t.jumpAssetId ||
        !!t.proxyCommand ||
        t.forwardAgent ||
        !!t.agentSocket ||
        !!t.certPath ||
        !!t.startupCommand ||
        isNonDefaultEncoding(t.encoding) ||
        !!t.envText.trim(),
    );
    setDirty(true);
  };

  const saveAsTemplate = async () => {
    const templateName = (await promptText(tr("Template name"), name.trim()))?.trim();
    if (!templateName) return;
    const saved = useConnectTemplates.getState().add({
      name: templateName,
      kind: groupKind,
      port: validateAssetPort(port) === null ? port : 22,
      username,
      authKind,
      keyOrigin,
      keyPath,
      vaultCredId: keyAuth && keyOrigin === "vault" && vaultMode === "existing" ? vaultCredId : "",
      jumpAssetId,
      proxyCommand,
      forwardAgent,
      agentSocket,
      certPath,
      startupCommand,
      encoding,
      envText,
    });
    if (!saved) {
      pushToast("error", tr("This host type cannot be saved as a template"));
      return;
    }
    if ((keyPath && !saved.keyPath) || (certPath && !saved.certPath)) {
      pushToast("info", tr("The picked file is only a temporary copy, so the template does not keep its path. Store the key in the vault to reuse it."));
    }
    pushToast("success", tr("Saved as template \"{templateName}\"", { templateName }));
  };

  const deleteTemplate = () => {
    useConnectTemplates.getState().remove(templateId);
    setTemplateId("");
    pushToast("info", tr("Template deleted"));
  };

  const requestClose = async () => {
    if (savingRef.current) return;
    if (!dirty) {
      onClose();
      return;
    }
    const ok = await ask(tr("Discard unsaved changes?"), { kind: "warning" });
    if (ok) onClose();
  };

  return (
    <>
    <div className="nx-overlay" onClick={() => void requestClose()}>
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-sm flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          e.stopPropagation();
          if (!layer.isTopmost()) return;
          if (e.key === "Escape" && !e.repeat && !isImeKeyEvent(e)) {
            e.preventDefault();
            void requestClose();
            return;
          }
          trapOverlayTab(e, modalRef.current);
        }}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">
            {kind === "group" ? (initialGroup ? tr("Edit group") : tr("New group")) : initial ? tr("Edit asset") : tr("New asset")}
          </span>
        </div>
        <div
          className="nx-modal-body min-h-0 flex-1 overflow-y-auto"
          onChange={() => setDirty(true)}
        >
          {managed && (
            <div className="mb-3 rounded-md border border-blue-500/25 bg-blue-500/10 px-3 py-2 text-[12px] text-blue-300" role="note">
              {tr("Synced from {value}. The name, group, address, and authentication method follow the source and cannot be changed here.", { value: inventorySourceLabel(managed.source) })}
            </div>
          )}
          {kind === "asset" && (
            <div className="nx-form-row">
              <label className="nx-label">{tr("Type")}</label>
              <Select
                ariaLabel={tr("Type")}
                value={groupKind}
                disabled={initial?.builtin || managed !== null}
                options={Object.entries(KIND_LABEL)
                  .filter(([k]) => (k !== "local" || !isMobileShell() || initial?.builtin === true) && (!isInventoryOnlyKind(k) || initial?.kind === k))
                  .map(([k, label]) => ({
                    value: k,
                    label,
                    ...(k === "local" && serverLimited && initial?.kind !== "local"
                      ? { disabled: true, description: tr("Multi-user server unavailable") }
                      : {}),
                  }))}
                onChange={(value) => {
                  const v = value as typeof groupKind;
                  setGroupKind(v);
                  setHostError(null);
                  setPortError(null);
                  setPort(assetKindFields(v).defaultPort);
                  if (assetKindFields(v).via === null) setViaAssetId("");
                  // The SSH default user would be wrong for a Windows desktop.
                  if (v === "rdp" && username === "root") setUsername("");
                  // A private key bound for SSH is not a password the new protocol could send.
                  if (assetKindFields(v).password && credentials.data?.find((c) => c.id === credChoice)?.kind === "private_key") {
                    setCredChoice("new");
                  }
                }}
              />
              {serverLimited && initial?.kind !== "local" && <ServerRestrictionNote text={serverText.local} />}
              {initial?.builtin && (
                <div className="nx-hint mt-1">
                  {tr("↳ The built-in \"This device\" always points to this machine. Its type cannot be changed, but its name can.")}
                </div>
              )}
            </div>
          )}

          {kind === "asset" && !initial && templates.length > 0 && (
            <div className="nx-form-row">
              <label className="nx-label">{tr("Template")}</label>
              <div className="flex min-w-0 items-center gap-2">
                <Select
                  className="min-w-0 flex-1"
                  ariaLabel={tr("Create from template")}
                  value={templateId}
                  options={[{ value: "", label: tr("Create from template...") }, ...templates.map((t) => ({ value: t.id, label: t.name }))]}
                  onChange={(id) => {
                    setTemplateId(id);
                    const t = templates.find((x) => x.id === id);
                    if (t) applyTemplate(t);
                  }}
                />
                {templateId && (
                  <button
                    type="button"
                    className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
                    onClick={deleteTemplate}
                  >
                    {tr("Delete template")}
                  </button>
                )}
              </div>
            </div>
          )}

          <div className="nx-form-row">
            <label className="nx-label">{tr("Name")}</label>
            <input
              ref={nameInputRef}
              className="nx-input"
              value={name}
              disabled={managed !== null}
              onChange={(e) => (kind === "group" ? setName(e.target.value) : syncCredName(e.target.value))}
              placeholder={kind === "group" ? tr("Production environment") : "web-01"}
            />
          </div>

          {kind === "asset" && (
            <div className="nx-form-row">
              <label className="nx-label">{tr("Icon")}</label>
              <div className="min-w-0">
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    className="nx-btn nx-btn-outline nx-btn-sm"
                    aria-pressed={iconPickerOpen}
                    onClick={() => setIconPickerOpen((v) => !v)}
                  >
                    <IconPreview size={14} />
                    {tr("Choose icon")}
                  </button>
                  {icon && (
                    <button
                      type="button"
                      className="nx-btn nx-btn-ghost nx-btn-sm"
                      onClick={() => {
                        setIcon("");
                        setDirty(true);
                      }}
                    >
                      {tr("Restore defaults")}
                    </button>
                  )}
                </div>
                {iconPickerOpen && (
                  <div id="asset-icon-picker" className="mt-2 max-h-44 overflow-y-auto rounded-lg border border-neutral-800/60 p-1.5">
                    <div className="grid grid-cols-8 gap-1">
                      {ASSET_ICON_NAMES.map((name) => {
                        const Icon = assetIcon(groupKind, name);
                        return (
                          <button
                            key={name}
                            type="button"
                            className={`flex h-8 items-center justify-center rounded-md border ${
                              icon === name
                                ? "border-blue-500/60 bg-blue-500/15 text-blue-300"
                                : "border-transparent text-neutral-400 hover:bg-neutral-800/60 hover:text-neutral-100"
                            }`}
                            title={name}
                            aria-label={tr("Choose icon {name}", { name })}
                            onClick={() => {
                              setIcon(name);
                              setDirty(true);
                              setIconPickerOpen(false);
                            }}
                          >
                            <Icon size={15} />
                          </button>
                        );
                      })}
                    </div>
                  </div>
                )}
              </div>
            </div>
          )}

          {(kind === "asset" || kind === "group") && (
            <div className="nx-form-row">
              <label className="nx-label">{kind === "group" ? tr("Parent group") : tr("Group")}</label>
              <div className="flex min-w-0 items-center gap-2">
                <Select
                  className="min-w-0 flex-1"
                  ariaLabel={kind === "group" ? tr("Parent group") : tr("Group")}
                  value={groupId ?? ""}
                  disabled={managed !== null}
                  onChange={(value) => setGroupId(value || null)}
                  options={[
                    { value: "", label: kind === "group" ? tr("(root directory)") : tr("(no group)") },
                    ...groupOptions.filter((g) => g.id !== initialGroup?.id).map((g) => ({ value: g.id, label: g.path })),
                  ]}
                />
                {kind === "asset" && !managed && <button
                  type="button"
                  className="nx-btn nx-btn-outline shrink-0"
                  onClick={() => void createGroupInline()}
                >
                  <IconPlus size={11} />
                  {tr("New group")}
                </button>}
              </div>
            </div>
          )}

          {kind === "group" && (
            <GroupDefaultsFields value={groupDefaults} onChange={(next) => { setGroupDefaults(next); setDirty(true); }} groupId={initialGroup?.id ?? null} />
          )}

          {kind === "asset" && inventoryOnly && (
            <div className="nx-form-row">
              <span className="nx-label">{tr("Sync source")}</span>
              <div className="rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2 text-[12px] text-neutral-400">
                <div className="break-all">{initial?.host || inventoryTargetText(initial?.options) || tr("Record only, cannot connect")}</div>
                <div className="nx-hint mt-1">{tr("This type is shown in the inventory only and cannot open a terminal yet. Connection details follow the sync source.")}</div>
              </div>
            </div>
          )}

          {kind === "asset" && groupKind === "local" && (
            <>
              <LocalShellFields
                shell={shell}
                args={shellArgs}
                argsError={shellArgsProblem}
                onShellChange={setShell}
                onArgsChange={setShellArgs}
              />
              <div className="nx-form-row">
                <label className="nx-label">{tr("Start directory")}</label>
                <input
                  className="nx-input font-mono text-[12px]"
                  value={cwd}
                  onChange={(e) => setCwd(e.target.value)}
                  placeholder={tr("Leave empty to use the user's home directory")}
                />
              </div>
              <div className="nx-hint mb-3">
                {tr("↳ Applies only to newly opened terminals; open tabs are unchanged. Local assets connect directly and need no credentials.")}
              </div>
            </>
          )}

          {kind === "asset" && groupKind !== "local" && !inventoryOnly && (
            <>
              <fieldset disabled={managed !== null} className="contents">
              <div className="mb-3 flex gap-2">
                <div className="min-w-0 flex-1">
                  <label className="nx-label" htmlFor={hostInputId}>{tr("Host")}</label>
                  <input
                    id={hostInputId}
                    className="nx-input"
                    value={host}
                    onChange={(e) => onHostChange(e.target.value)}
                    onBlur={onHostBlur}
                    placeholder="1.2.3.4"
                    aria-invalid={hostError ? true : undefined}
                    aria-describedby={hostError ? hostErrorId : undefined}
                  />
                  {hostError && (
                    <p id={hostErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                      {hostError}
                    </p>
                  )}
                </div>
                <div className="w-[86px] shrink-0">
                  <label className="nx-label" htmlFor={portInputId}>{tr("Ports")}</label>
                  <input
                    id={portInputId}
                    type="number"
                    className="nx-input"
                    value={port}
                    onChange={(e) => onPortChange(Number(e.target.value))}
                    onBlur={onPortBlur}
                    aria-invalid={portError ? true : undefined}
                    aria-describedby={portError ? portErrorId : undefined}
                  />
                  {portError && (
                    <p id={portErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                      {portError}
                    </p>
                  )}
                </div>
              </div>

              <div className="mb-3 flex items-center gap-2">
                <button
                  type="button"
                  className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
                  disabled={!host.trim() || probe.status === "pending"}
                  onClick={() => void runProbe()}
                >
                  {probe.status === "pending" ? (
                    <IconLoader size={12} className="animate-spin" />
                  ) : (
                    <IconPlug size={12} />
                  )}
                  {tr("Test port")}
                </button>
                {probe.status === "ok" && (
                  <span className="text-[11.5px] text-green-300">{tr("Port reachable")}</span>
                )}
                {probe.status === "fail" && (
                  <span className="min-w-0 truncate text-[11.5px] text-red-400" title={probe.error ? translateMessage(probe.error) : probe.error}>
                    {labeled(tr("Port unreachable"), probe.error ? translateMessage(probe.error) : probe.error)}
                  </span>
                )}
                <span className="nx-hint ml-auto">{tr("Probes the port only, without credentials")}</span>
              </div>

              {kindFields.plaintext && (
                <div className="mb-3 rounded-md border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-[12px] text-amber-300" role="note">
                  {tr("Telnet is unencrypted: usernames, passwords and all terminal content travel as plain text. Use it only on trusted networks, and switch to SSH when the device supports it.")}
                </div>
              )}

              {kindFields.terminalEncoding && !kindFields.sshAdvanced && (
                <div className="nx-form-row">
                  <label className="nx-label">{tr("Terminal encoding")}</label>
                  <Select
                    ariaLabel={tr("Terminal encoding")}
                    value={encoding}
                    onChange={setEncoding}
                    options={TERMINAL_ENCODINGS.map((option) => ({ value: option, label: option }))}
                  />
                  <div className="nx-hint mt-1.5">{tr("↳ Enter the username and password in the terminal when the device asks. The encoding applies after connecting and can be switched temporarily under \"More terminal actions\".")}</div>
                </div>
              )}

              {kindFields.telnetOptions && (
                <div className="nx-form-row">
                  <label className="nx-label">{tr("Local echo")}</label>
                  <Select
                    ariaLabel={tr("Local echo")}
                    value={telnetEcho}
                    onChange={(value) => setTelnetEcho(value as TelnetLocalEcho)}
                    options={[
                      { value: "auto", label: tr("Auto (echo locally when the host does not)") },
                      { value: "on", label: tr("Always echo locally") },
                      { value: "off", label: tr("No local echo") },
                    ]}
                  />
                  <div className="nx-hint mt-1.5">{tr("↳ Choose \"Always echo locally\" when typed characters do not appear, or \"No local echo\" when they appear twice.")}</div>
                </div>
              )}

              {kindFields.telnetOptions && (
                <div className="nx-form-row">
                  <label className="flex cursor-pointer items-start gap-3">
                    <div className="min-w-0 flex-1">
                      <div className="text-[12.5px] text-neutral-200">{tr("Enter sends CR LF")}</div>
                      <p className="nx-hint mt-0.5">
                        {tr("By default Enter sends CR NUL as the Telnet standard requires; turn this on for SMTP, HTTP and other text protocol ports.")}
                      </p>
                    </div>
                    <input
                      type="checkbox"
                      className="mt-0.5 h-4 w-4 shrink-0"
                      aria-label={tr("Enter sends CR LF")}
                      checked={sendCrlf}
                      onChange={(e) => setSendCrlf(e.target.checked)}
                    />
                  </label>
                </div>
              )}

              {kindFields.username && (
              <div className="nx-form-row">
                <label className="nx-label">{tr("Username")}</label>
                <input
                  className="nx-input"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  placeholder={inheritedPlaceholder(inheritance, "username", groupKind === "rdp" ? "Administrator" : "root")}
                />
                <InheritanceHint view={inheritance} field="username" empty={username.trim() === ""} />
              </div>
              )}

              {kindFields.authMethod && (
                <div className="nx-form-row">
                  <label className="nx-label">{tr("Authentication method")}</label>
                  <Select
                    ariaLabel={tr("Authentication method")}
                    value={authKind}
                    onChange={setAuthKind}
                    options={[
                      ...(groupKind === "ssh" || groupKind === "docker"
                        ? [{ value: "", label: inheritedPlaceholder(inheritance, "auth", tr("(not set)")) ?? tr("(not set)") }]
                        : []),
                      { value: "password", label: tr("Password") },
                      { value: "keyboard-interactive", label: tr("Keyboard-interactive (password)") },
                      { value: "key", label: tr("Private key file") },
                      { value: "agent", label: serverLimited ? tr("SSH Agent (not available on a multi-user server)") : appLimits.agent ? HOST_APP_LIMIT_TEXT.agentOption : "SSH Agent", disabled: serverLimited || appLimits.agent },
                    ]}
                  />
                  {serverLimited && authKind === "agent" && <ServerRestrictionNote text={serverText.agentAuth} />}
                  {appLimits.agent && authKind === "agent" && <ServerRestrictionNote text={HOST_APP_LIMIT_TEXT.agentAuth} />}
                  {(groupKind === "ssh" || groupKind === "docker") && (
                    <InheritanceHint view={inheritance} field="auth" empty={authKind === ""} />
                  )}
                </div>
              )}

              {kindFields.via && (
                <div className="nx-form-row">
                  <label className="nx-label">{kindFields.via === "ssh" ? tr("Connect through an SSH asset") : tr("Connect through a jump host")}</label>
                  <Select
                    ariaLabel={kindFields.via === "ssh" ? tr("Connect through an SSH asset") : tr("Connect through a jump host")}
                    value={viaAssetId}
                    onChange={setViaAssetId}
                    options={[
                      { value: "", label: tr("(direct, not through SSH)") },
                      ...(viaAssetId && !viaCandidates.some((a) => a.id === viaAssetId)
                        ? [{ value: viaAssetId, label: tr("Currently configured SSH asset (not in the selectable list)") }]
                        : []),
                      ...viaCandidates.map((a) => ({ value: a.id, label: a.label })),
                    ]}
                  />
                  <div className="nx-hint mt-1.5">
                    {kindFields.kube
                      ? tr("↳ Connects directly by default; if selected, the cluster is reached through that SSH asset's connection, which is opened first when it is not connected.")
                      : kindFields.via === "ssh"
                      ? tr("↳ Connects directly by default; if selected, the SSH connection already established by that asset is reused and no connection is started automatically.")
                      : tr("↳ Connects directly by default; if you select an SSH asset or managed device, traffic is forwarded through it to the target host.")}
                  </div>
                  <InheritanceHint view={inheritance} field="jump" empty={viaAssetId === ""} />
                </div>
              )}

              {kindFields.kube && (
                <KubeAssetSection
                  value={kubeForm}
                  onChange={(patch) => {
                    patchKube(patch);
                    setDirty(true);
                  }}
                  hasStoredCredential={keepsKubeCredential(initial, kubeForm.authKind)}
                  onImport={(context) => {
                    setHost(context.host);
                    setPort(context.port);
                    if (!name.trim()) setName(context.name);
                  }}
                />
              )}

              {kindFields.winrmAuth && <WinRMAuthFields values={winrmAuth} onChange={patchWinrmAuth} />}

              {kindFields.remote && (
                <RemoteDesktopFields
                  protocol={kindFields.remote}
                  values={remoteValues}
                  onChange={patchRemote}
                  resolutionError={resolutionError}
                />
              )}

              {kindFields.wake && (
                <WakeFields
                  values={wakeOptions}
                  errors={wakeShowErrors ? wakeErrors : { mac: wakeErrors.mac && wakeOptions.mac.trim() ? wakeErrors.mac : null, broadcast: null, port: null }}
                  onChange={patchWake}
                />
              )}

              {keyAuth && (
                <div className="nx-form-row">
                  <label className="nx-label">{tr("Private key source")}</label>
                  <div className="nx-segment mb-2">
                    <button
                      type="button"
                      className={`nx-segment-item ${keyOrigin === "vault" ? "is-active" : ""}`}
                      onClick={() => changeKeyOrigin("vault")}
                    >
                      {tr("Save to credential vault")}
                    </button>
                    <button
                      type="button"
                      className={`nx-segment-item ${keyOrigin === "ref" ? "is-active" : ""}`}
                      disabled={serverLimited}
                      title={serverLimited ? serverText.keyPath : undefined}
                      onClick={() => changeKeyOrigin("ref")}
                    >
                      {tr("Reference file path")}
                    </button>
                  </div>

                  {keyOrigin === "ref" ? (
                    <>
                      <div className="flex gap-1.5">
                        <input
                          className="nx-input font-mono text-[12px]"
                          value={keyPath}
                          disabled={serverLimited}
                          onChange={(e) => setKeyPath(e.target.value)}
                          placeholder={tr("Choose or enter a private key path")}
                        />
                        {!webFiles && !serverLimited && (
                          <button
                            type="button"
                            className="nx-btn nx-btn-outline shrink-0"
                            onClick={() =>
                              void pickKeyFile().then((p) => {
                                if (p) {
                                  setKeyPath(p);
                                  setDirty(true);
                                }
                              })
                            }
                          >
                            {tr("Browse…")}
                          </button>
                        )}
                      </div>
                      {serverLimited && (
                        <ServerRestrictionNote
                          text={boundIsRefKey ? serverText.fileCredential : serverText.keyPath}
                          onClear={keyPath ? () => { setKeyPath(""); setDirty(true); } : undefined}
                        />
                      )}
                      <div className="nx-hint mt-1.5">
                        {webFiles
                          ? tr("↳ In web mode you can only enter a private key path on the server; for a browser-side key, use \"Save to credential vault\".")
                          : tr("↳ Only the path is saved; the private key is not stored in the credential vault. Update the path if the file moves.")}
                      </div>
                    </>
                  ) : (
                    <>
                      <Select
                        ariaLabel={tr("Private key credential source")}
                        value={vaultMode}
                        onChange={(value) => setVaultMode(value as "new" | "existing")}
                        options={[
                          { value: "new", label: tr("New credential") },
                          { value: "existing", label: tr("Choose an existing private key credential") },
                        ]}
                      />

                      {vaultMode === "new" ? (
                        <>
                          <div className="nx-segment mt-2 mb-2">
                            <button
                              type="button"
                              className={`nx-segment-item ${keyContentMode === "file" ? "is-active" : ""}`}
                              onClick={() => {
                                setDirty(true);
                                setKeyContentMode("file");
                              }}
                            >
                              {tr("Private key file")}
                            </button>
                            <button
                              type="button"
                              className={`nx-segment-item ${keyContentMode === "paste" ? "is-active" : ""}`}
                              onClick={() => {
                                setDirty(true);
                                setKeyContentMode("paste");
                              }}
                            >
                              {tr("Pasted content")}
                            </button>
                          </div>
                          {keyContentMode === "file" ? (
                            <div className="flex gap-1.5">
                              <input
                                className="nx-input font-mono text-[12px]"
                                value={keyPath}
                                onChange={(e) => changeInlinePath(e.target.value)}
                                placeholder={tr("Choose private key file")}
                              />
                              <button
                                type="button"
                                className="nx-btn nx-btn-outline shrink-0"
                                onClick={() => void pickInline()}
                                disabled={inlinePicker.pending}
                              >
                                {tr("Browse…")}
                              </button>
                            </div>
                          ) : (
                            <textarea
                              className="nx-textarea font-mono text-[11.5px]"
                              rows={4}
                              data-no-dictation=""
                              value={pastedKey}
                              onChange={(e) => setPastedKey(e.target.value)}
                              placeholder={
                                "-----BEGIN OPENSSH PRIVATE KEY-----\n…\n-----END OPENSSH PRIVATE KEY-----"
                              }
                            />
                          )}
                          <div className="nx-hint mt-1.5">
                            {keyContentMode === "file"
                              ? tr("↳ The private key is read, encrypted and stored on save; the original file is no longer needed afterwards.")
                              : tr("↳ The pasted private key is encrypted and stored on save.")}
                          </div>
                        </>
                      ) : (
                        <>
                          <Select
                            className="mt-2"
                            ariaLabel={tr("Choose private key credential")}
                            value={vaultCredId}
                            onChange={setVaultCredId}
                            options={[
                              { value: "", label: tr("Choose private key credential…") },
                              ...privateKeys.map((c) => ({
                                value: c.id,
                                label: `${c.name}${c.source === "file" ? tr("(referenced file)") : tr("(saved to vault)")}${
                                  c.usedBy.length > 0 ? tr(" · Used by {length} assets", { length: c.usedBy.length }) : tr(" · Unused")
                                }${serverLimited && c.source === "file" ? tr(" · Not available on a multi-user server") : ""}`,
                                disabled: serverLimited && c.source === "file",
                              })),
                            ]}
                          />
                          {privateKeys.length === 0 && (
                            <div className="nx-hint mt-1.5">
                              {tr("↳ The credential vault has no private keys yet: switch to \"New credential\", or create one first under \"Credentials\" in the left sidebar.")}
                            </div>
                          )}
                          {vaultCredId && (
                            <div className="nx-hint mt-1.5">{tr("↳ Changing this credential affects all assets that use it.")}</div>
                          )}
                        </>
                      )}
                    </>
                  )}

                  <div className="mt-3 border-t border-neutral-800/60 pt-2.5">
                    <label className="nx-label">{tr("Private key passphrase")}</label>
                    <input
                      type="password"
                      className="nx-input font-mono"
                      autoComplete="off"
                      value={passphrase}
                      disabled={keyOrigin === "vault" && vaultMode === "existing"}
                      onChange={(e) => setPassphrase(e.target.value)}
                      placeholder={
                        keyOrigin === "vault" && vaultMode === "existing"
                          ? tr("The passphrase is managed with the selected credential; change it in the credential vault")
                          : tr("Leave empty if there is no passphrase")
                      }
                    />
                    <div className="nx-hint mt-1.5">
                      {tr("↳ Fill in if the private key has a passphrase; it is used automatically when connecting. {value}", { value: keyOrigin === "ref" && !passphrase
                        ? tr(" Leave empty to reference the local file only without saving the private key content.")
                        : "" })}
                    </div>
                  </div>
                </div>
              )}

              {usesCred && (
                <div className="nx-form-row">
                  <label className="nx-label">{tr("Password")}</label>
                  <Select
                    ariaLabel={tr("Password")}
                    value={credChoice}
                    onChange={setCredChoice}
                    options={[
                      { value: "new", label: tr("New credential") },
                      ...(credentials.data ?? []).filter((c) => !c.kind.startsWith("kube_")).map((c) => ({
                        value: c.id,
                        label: withNote(c.name, `${CRED_KIND_LABEL[c.kind] ?? c.kind} · ${
                          c.usedBy.length > 0 ? tr("Used by {length} assets", { length: c.usedBy.length }) : tr("Unused")
                        }`),
                      })),
                      {
                        value: "none",
                        label: groupKind === "rdp" || groupKind === "vnc" || groupKind === "winrm" ? tr("No password") : tr("(no credential)"),
                      },
                    ]}
                  />
                  {credChoice === "new" ? (
                    <>
                      <input
                        className="nx-input mt-1.5"
                        placeholder={tr("Credential name (defaults to the asset name)")}
                        value={credName}
                        onChange={(e) => {
                          credNameTouched.current = true;
                          setCredName(e.target.value);
                        }}
                      />
                      <input
                        type="password"
                        className="nx-input mt-1.5"
                        value={password}
                        autoComplete="off"
                        onChange={(e) => setPassword(e.target.value)}
                        placeholder={tr("Password")}
                        aria-label={tr("Credential password")}
                      />
                      <div className="nx-hint mt-1">
                        {tr("↳ Saved to the credential vault on save; it can be renamed and used by other assets.")}
                      </div>
                    </>
                  ) : credChoice !== "none" ? (
                    <div className="nx-hint mt-1">{tr("↳ Changing this credential affects all assets that use it.")}</div>
                  ) : null}
                  {groupKind !== "ssh" && groupKind !== "docker" && (
                    <InheritanceHint
                      view={inheritance}
                      field="auth"
                      empty={(credChoice === "new" && password.length === 0) || credChoice === "none"}
                    />
                  )}
                </div>
              )}
              </fieldset>

              {(groupKind === "ssh" || groupKind === "docker") && (
                <div className="mt-3 border-t border-neutral-800/60 pt-2.5">
                  <button
                    type="button"
                    className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
                    aria-expanded={advancedOpen}
                    aria-controls={advancedPanelId}
                    onClick={() => setAdvancedOpen((v) => !v)}
                  >
                    {advancedOpen ? (
                      <IconChevronDown size={12} className="shrink-0" />
                    ) : (
                      <IconChevronRight size={12} className="shrink-0" />
                    )}
                    {tr("Advanced options")}
                  </button>
                  {advancedOpen && (
                    <div id={advancedPanelId} className="mt-2.5">
                      {groupKind === "ssh" && (
                        <div className="nx-form-row">
                          <label className="nx-label" htmlFor={terminalModeId}>{tr("Terminal mode")}</label>
                          <Select
                            id={terminalModeId}
                            ariaLabel={tr("Terminal mode")}
                            value={terminalMode}
                            onChange={(value) => setTerminalMode(value as "auto" | "durable" | "regular")}
                            options={[
                              { value: "auto", label: tr("Default (use global setting)") },
                              { value: "durable", label: tr("Persistent terminal (can be taken over in the background after disconnecting)") },
                              { value: "regular", label: tr("Temporary terminal (ends when the connection drops)") },
                            ]}
                          />
                          <div className="nx-hint mt-1.5">{tr("The first connection installs the persistent terminal component automatically and uses a temporary terminal in the meantime. Only newly opened terminals are affected.")}</div>
                        </div>
                      )}
                      {groupKind === "ssh" && (
                        <div className="nx-form-row">
                          <label className="nx-label" htmlFor={fileChannelId}>{tr("File channel")}</label>
                          <Select
                            id={fileChannelId}
                            ariaLabel={tr("File channel")}
                            value={fileChannel}
                            onChange={(value) => setFileChannel(value === "sftp" ? "sftp" : "auto")}
                            options={[
                              { value: "auto", label: tr("Automatic (prefer the NexTerm file channel)") },
                              { value: "sftp", label: tr("Always use SFTP") },
                            ]}
                          />
                          <div className="nx-hint mt-1.5">
                            {tr("The NexTerm file channel is provided by the persistent terminal component. It accesses files with the login user's permissions and syncs file changes in real time; hosts that do not support it use SFTP automatically. Changes apply without reconnecting.")}
                          </div>
                        </div>
                      )}
                      <div className="nx-form-row">
                        <label className="nx-label">{tr("Jump host")}</label>
                        <Select
                          ariaLabel={tr("Jump host")}
                          value={jumpAssetId}
                          disabled={managed !== null}
                          onChange={setJumpAssetId}
                          options={[
                            { value: "", label: tr("(no jump host)") },
                            ...jumpCandidates.map((a) => ({ value: a.id, label: withNote(a.name, `${a.host}:${a.port}`) })),
                          ]}
                        />
                        <div className="nx-hint mt-1.5">
                          {tr("↳ Sign in to the jump host first, then connect to the target asset; credentials are verified separately for each.")}
                        </div>
                        <InheritanceHint view={inheritance} field="jump" empty={jumpAssetId === ""} />
                      </div>

                      <div className="nx-form-row">
                        <label className="nx-label">ProxyCommand</label>
                        <input
                          className="nx-input font-mono text-[12px]"
                          value={proxyCommand}
                          aria-label="ProxyCommand"
                          disabled={serverLimited || appLimits.proxyCommand}
                          onChange={(e) => setProxyCommand(e.target.value)}
                          placeholder="nc %h %p"
                        />
                        {serverLimited && (
                          <ServerRestrictionNote
                            text={serverText.proxyCommand}
                            onClear={proxyCommand ? () => { setProxyCommand(""); setDirty(true); } : undefined}
                          />
                        )}
                        {appLimits.proxyCommand && <ServerRestrictionNote text={HOST_APP_LIMIT_TEXT.proxyCommand} />}
                        <div className="nx-hint mt-1.5">{tr("↳ Optional. %h is the host, %p is the port, %% is a percent sign.")}</div>
                      </div>

                      <div className="nx-form-row">
                        <label className="flex cursor-pointer items-start gap-3">
                          <div className="min-w-0 flex-1">
                            <div className="text-[12.5px] text-neutral-200">{tr("ssh-agent forwarding")}</div>
                            <p className="nx-hint mt-0.5">
                              {tr("The remote host can use this machine's ssh-agent to sign in to other hosts, and the private key never leaves this machine. Turn this on only for trusted hosts.")}
                            </p>
                          </div>
                          <input
                            type="checkbox"
                            className="mt-0.5 h-4 w-4 shrink-0"
                            aria-label={tr("ssh-agent forwarding")}
                            checked={forwardAgent}
                            disabled={(serverLimited && !forwardAgent) || appLimits.agent}
                            onChange={(e) => setForwardAgent(e.target.checked)}
                          />
                        </label>
                        {serverLimited && <ServerRestrictionNote text={serverText.forwardAgent} />}
                        {appLimits.agent && <ServerRestrictionNote text={HOST_APP_LIMIT_TEXT.forwardAgent} />}
                        {forwardAgent && (
                          <input
                            className="nx-input font-mono text-[12px] mt-1.5"
                            value={agentSocket}
                            aria-label="Agent socket"
                            disabled={serverLimited || appLimits.agent}
                            onChange={(e) => setAgentSocket(e.target.value)}
                            placeholder={tr("Leave empty to use $SSH_AUTH_SOCK")}
                          />
                        )}
                        {serverLimited && agentSocket && (
                          <ServerRestrictionNote
                            text={serverText.agentSocket}
                            onClear={() => { setAgentSocket(""); setDirty(true); }}
                          />
                        )}
                      </div>

                      {keyAuth && (
                        <div className="nx-form-row">
                          <label className="nx-label">{tr("SSH certificate")}</label>
                          <input
                            className="nx-input font-mono text-[12px]"
                            value={certPath}
                            aria-label={tr("SSH certificate")}
                            disabled={serverLimited}
                            onChange={(e) => setCertPath(e.target.value)}
                            placeholder={tr("id_ed25519-cert.pub (optional)")}
                          />
                          {serverLimited && (
                            <ServerRestrictionNote
                              text={serverText.certPath}
                              onClear={certPath ? () => { setCertPath(""); setDirty(true); } : undefined}
                            />
                          )}
                          <div className="nx-hint mt-1.5">{tr("↳ Optional. The certificate file paired with the private key.")}</div>
                        </div>
                      )}

                      <div className="mt-3 border-t border-neutral-800/60 pt-2.5">
                        <div className="nx-form-row">
                          <label className="nx-label">{tr("Startup command")}</label>
                          <input
                            className="nx-input font-mono text-[12px]"
                            value={startupCommand}
                            onChange={(e) => setStartupCommand(e.target.value)}
                            placeholder={tr("Run automatically in this terminal after connecting")}
                          />
                          <div className="nx-hint mt-1.5">{tr("↳ Optional. Equivalent to typing it manually after connecting and pressing Enter; failure does not affect the connection. Runs for SSH/Docker assets only.")}</div>
                        </div>

                        <div className="nx-form-row">
                          <label className="nx-label">{tr("Terminal encoding")}</label>
                          <Select
                            ariaLabel={tr("Terminal encoding")}
                            value={encoding}
                            onChange={setEncoding}
                            options={TERMINAL_ENCODINGS.map((option) => ({ value: option, label: option }))}
                          />
                          <div className="nx-hint mt-1.5">{tr("↳ Applied automatically after connecting; you can also switch it temporarily from \"More terminal actions\" in the terminal.")}</div>
                        </div>

                        <div className="nx-form-row">
                          <label className="nx-label">{tr("Environment variables")}</label>
                          <textarea
                            className="nx-textarea font-mono text-[11.5px]"
                            rows={3}
                            value={envText}
                            onChange={(e) => setEnvText(e.target.value)}
                            placeholder={tr("One KEY=VALUE per line\nFor example:\nLANG=en_US.UTF-8")}
                          />
                          <div className="nx-hint mt-1.5">{tr("↳ Optional. Requires AcceptEnv in the server's sshd config; being rejected does not affect the connection.")}</div>
                        </div>

                        <div className="nx-form-row">
                          <label className="flex cursor-pointer items-start gap-3">
                            <div className="min-w-0 flex-1">
                              <div className="text-[12.5px] text-neutral-200">{tr("Keep a .nexterm-bak backup on the host before overwriting a file")}</div>
                              <p className="nx-hint mt-0.5">
                                {tr("Before the AI writes a file or a Compose redeploy overwrites one, keep a backup in the same directory.")}
                              </p>
                            </div>
                            <input
                              type="checkbox"
                              className="mt-0.5 h-4 w-4 shrink-0"
                              aria-label={tr("Keep a .nexterm-bak backup before overwriting a file")}
                              checked={backupBeforeOverwrite}
                              onChange={(e) => setBackupBeforeOverwrite(e.target.checked)}
                            />
                          </label>
                        </div>
                      </div>

                      {groupKind === "ssh" && (
                        <div className="mt-3 border-t border-neutral-800/60 pt-2.5">
                          <div className="nx-form-row">
                            <label className="nx-label" htmlFor={pasteUploadDirId}>
                              {tr("Paste upload directory")}
                            </label>
                            <input
                              id={pasteUploadDirId}
                              className="nx-input font-mono text-[12px]"
                              value={pasteUploadDir}
                              onChange={(e) => setPasteUploadDir(e.target.value)}
                              placeholder="/tmp"
                            />
                          </div>
                          <div className="nx-form-row">
                            <label className="nx-label" htmlFor={pasteTerminalDirId}>
                              {tr("Matching path in the terminal")}
                            </label>
                            <input
                              id={pasteTerminalDirId}
                              className="nx-input font-mono text-[12px]"
                              value={pasteTerminalDir}
                              onChange={(e) => setPasteTerminalDir(e.target.value)}
                              placeholder={tr("Same as the upload directory")}
                            />
                            <div className="nx-hint mt-1.5">
                              {tr("↳ Optional. For an SFTP account with chroot (for example, if the upload directory is /, enter /tmp here); the upload directory must also be set.")}
                            </div>
                          </div>
                          <div className="nx-form-row">
                            <label className="flex cursor-pointer items-start gap-3">
                              <div className="min-w-0 flex-1">
                                <div className="text-[12.5px] text-neutral-200">{tr("No random directory")}</div>
                                <p className="nx-hint mt-0.5">
                                  {tr("Files are placed directly in the upload directory (with a random suffix added to the file name), so other users who can list that directory can read them.")}
                                </p>
                              </div>
                              <input
                                type="checkbox"
                                className="mt-0.5 h-4 w-4 shrink-0"
                                aria-label={tr("No random directory")}
                                checked={pasteNoRandomDir}
                                onChange={(e) => setPasteNoRandomDir(e.target.checked)}
                              />
                            </label>
                          </div>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              )}
            </>
          )}
          {kind === "asset" && (
            <>
              <div className="nx-form-row">
                <label className="nx-label">{tr("Tags")}</label>
                <input
                  className="nx-input"
                  value={tags}
                  onChange={(e) => setTags(e.target.value)}
                  placeholder={tr("Separate with commas, e.g. production, europe")}
                />
                <div className="nx-hint mt-1.5">{tr("Leading and trailing spaces are removed and duplicate tags are merged on save.")}</div>
              </div>
              <div className="nx-form-row">
                <label className="nx-label">{tr("Notes")}</label>
                <textarea
                  className="nx-textarea"
                  rows={3}
                  value={note}
                  onChange={(e) => setNote(e.target.value)}
                  placeholder={tr("Notes (optional)")}
                />
              </div>
            </>
          )}
          {saveError && (
            <div className="mb-2 flex items-center gap-1.5 text-[12px] text-red-400">
              <IconXCircle size={13} /> {saveError}
            </div>
          )}
        </div>
        <div className="nx-modal-footer shrink-0">
          {kind === "asset" && !initial && (
            <button
              type="button"
              className="nx-btn nx-btn-ghost mr-auto"
              disabled={saving}
              onClick={() => void saveAsTemplate()}
            >
              {tr("Save as template")}
            </button>
          )}
          <button className="nx-btn nx-btn-ghost" onClick={() => void requestClose()} disabled={saving}>
            {tr("Cancel")}
          </button>
          <button
            className="nx-btn nx-btn-primary"
            disabled={
              saving ||
              !name.trim() ||
              !!hostError ||
              !!portError ||
              (keyAuth &&
                keyOrigin === "vault" &&
                vaultMode === "new" &&
                keyContentMode === "file" &&
                inlinePicker.pending)
            }
            onClick={() => void save()}
          >
            {saving ? tr("Saving…") : tr("Save")}
          </button>
        </div>
      </div>
    </div>
    {vaultInitGate}
    </>
  );
}
