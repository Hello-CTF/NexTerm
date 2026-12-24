import { useEffect, useId, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { assetApi, vaultApi, type Asset, type AssetGroup, type AssetInheritance, type AssetInheritanceRequest, type GroupDefaults } from "../../ipc/commands";
import { Select } from "../../ui/Select";
import { useServerAccountRestrictions } from "../auth/useServerAccountRestrictions";
import { HOST_APP_LIMIT_TEXT, hostAppLimits } from "./hostAppLimits";
import { ServerRestrictionNote } from "../auth/ServerRestrictionNote";
import { t, translateMessage } from "../../i18n";
import { joinClauses, withNote } from "../../ui/listText";

// Kinds that read group connection defaults. The backend decides what each kind really inherits; this only
// avoids asking for a preview that can never show anything.
const INHERITING_KINDS = new Set(["ssh", "docker", "winrm", "rdp", "vnc"]);

export interface InheritanceInput {
  assetId?: string;
  kind: string;
  groupId: string | null;
  username: string;
  authKind: string;
  keyPath: string;
  credId: string;
  jumpAssetId: string;
  hasSecret: boolean;
  promptPassword?: boolean;
  enabled?: boolean;
}

export interface InheritanceView {
  data: AssetInheritance | undefined;
  // The default that would apply to an empty field, with its source group.
  applied: (field: "username" | "auth" | "jump") => { value: string; groupName: string } | null;
  // A default the group has but this asset cannot use, with the reason.
  skipped: (field: "username" | "auth" | "jump") => { reason: string; groupName: string } | null;
  error: string;
}

// Inheritance is resolved by the backend from the stored groups; the editor only displays the answer.
export function useAssetInheritance(input: InheritanceInput): InheritanceView {
  const active = input.enabled !== false && !!input.groupId && INHERITING_KINDS.has(input.kind);
  const query = useQuery({
    queryKey: [
      "asset-inheritance", input.assetId ?? "", input.kind, input.groupId, input.username.trim(), input.authKind,
      input.keyPath.trim(), input.credId, input.jumpAssetId, input.hasSecret, input.promptPassword ?? false,
    ],
    queryFn: () =>
      assetApi.inheritancePreview({
        assetId: input.assetId,
        kind: input.kind,
        groupId: input.groupId,
        username: input.username,
        authKind: input.authKind,
        keyPath: input.keyPath,
        credId: input.credId,
        jumpAssetId: input.jumpAssetId,
        hasSecret: input.hasSecret,
        promptPassword: input.promptPassword,
      }),
    enabled: active,
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const data = active ? query.data : undefined;
  return {
    data,
    applied: (field) => {
      const item = data?.fields.find((entry) => entry.field === field && entry.applied);
      return item ? { value: item.value, groupName: item.groupName } : null;
    },
    skipped: (field) => {
      const item = data?.fields.find((entry) => (entry.field === field || entry.field === "all") && !entry.applied && entry.reason);
      return item ? { reason: item.reason, groupName: item.groupName } : null;
    },
    error: data?.error ?? "",
  };
}

// useInheritsJump is true when a stored asset without a jump host of its own gets one from its group.
export function useInheritsJump(asset: Asset): boolean {
  const { assetId, kind, groupId, username, authKind, keyPath, credId, jumpAssetId, hasSecret, promptPassword } = previewRequest(asset, asset.groupId);
  const view = useAssetInheritance({
    assetId: assetId ?? undefined, kind, groupId: groupId ?? null, username: username ?? "", authKind: authKind ?? "", keyPath: keyPath ?? "", credId: credId ?? "",
    jumpAssetId: jumpAssetId ?? "", hasSecret: hasSecret ?? false, promptPassword,
  });
  return view.applied("jump") !== null;
}

// The line shown under an empty field: where the value would come from, or why the group's default is skipped.
export function InheritanceHint({ view, field, empty }: { view: InheritanceView; field: "username" | "auth" | "jump"; empty: boolean }) {
  if (!empty) return null;
  const applied = view.applied(field);
  const skipped = view.skipped(field);
  if (!applied && !skipped && !view.error) return null;
  return (
    <>
      {applied && (
        <div className="nx-hint mt-1.5" data-testid={`inherit-${field}`}>
          {applied.value
            ? t("↳ Leave empty to inherit from {groupName}: {value}", { groupName: applied.groupName, value: applied.value })
            : t("↳ Leave empty to inherit from {groupName}", { groupName: applied.groupName })}
        </div>
      )}
      {!applied && skipped && (
        <div className="nx-hint mt-1.5 text-amber-300" data-testid={`inherit-skipped-${field}`}>
          {t("↳ Skipped the default from {groupName}: {reason}", { groupName: skipped.groupName, reason: translateMessage(skipped.reason) })}
        </div>
      )}
      {!applied && !skipped && view.error && (
        <div className="mt-1.5 text-[11px] text-red-400" role="alert">↳ {translateMessage(view.error)}</div>
      )}
    </>
  );
}

export function inheritedPlaceholder(view: InheritanceView, field: "username" | "auth" | "jump", fallback?: string): string | undefined {
  const applied = view.applied(field);
  if (applied) return t("{value} (inherited from {groupName})", { value: applied.value, groupName: applied.groupName });
  return fallback;
}

export interface GroupDefaultsState {
  username: string;
  authKind: string;
  keyPath: string;
  credId: string;
  jumpAssetId: string;
}

export function groupDefaultsFrom(group?: AssetGroup | null): GroupDefaultsState {
  return {
    username: group?.defaultUsername ?? "",
    authKind: group?.defaultAuthKind ?? "",
    keyPath: group?.defaultKeyPath ?? "",
    credId: group?.defaultCredId ?? "",
    jumpAssetId: group?.defaultJumpAssetId ?? "",
  };
}

export function groupDefaultsRequest(state: GroupDefaultsState): GroupDefaults {
  return {
    username: state.username.trim(),
    authKind: state.authKind,
    keyPath: state.authKind === "key" ? state.keyPath.trim() : "",
    credId: state.authKind === "agent" ? "" : state.credId,
    jumpAssetId: state.jumpAssetId,
  };
}

// Saving replaces all defaults of a group, and sync may have filled one in since the editor opened. So a default that
// was not changed in the editor is taken from the group as it is now.
export function editedGroupDefaults(opened: GroupDefaults, edited: GroupDefaults, now: GroupDefaults): GroupDefaults {
  const pick = (field: keyof GroupDefaults) => ((edited[field] ?? "") === (opened[field] ?? "") ? now[field] : edited[field]);
  const authKind = pick("authKind");
  return {
    username: pick("username"),
    authKind,
    // Without an authentication method there is no key and no credential.
    keyPath: authKind ? pick("keyPath") : "",
    credId: authKind ? pick("credId") : "",
    jumpAssetId: pick("jumpAssetId"),
  };
}

// The Connection defaults section of the group editor. Assets in the group (and its subgroups) that leave a field empty use it.
export function GroupDefaultsFields({
  value,
  onChange,
  groupId,
}: {
  value: GroupDefaultsState;
  onChange: (next: GroupDefaultsState) => void;
  groupId: string | null;
}) {
  const ids = useId();
  const { restricted: serverLimited, text: serverText } = useServerAccountRestrictions();
  const agentUnavailable = hostAppLimits().agent;
  const credentials = useQuery({ queryKey: ["credentials"], queryFn: () => vaultApi.listCredentials(), refetchOnWindowFocus: false });
  const assets = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list(), refetchOnWindowFocus: false });
  const patch = (partial: Partial<GroupDefaultsState>) => onChange({ ...value, ...partial });
  const credList = credentials.data ?? [];
  const wantsKey = value.authKind === "key";
  const credOptions = credList.filter((c) => (wantsKey ? c.kind === "private_key" || c.kind === "passphrase" : c.kind !== "private_key" && !c.kind.startsWith("kube_")));
  const jumpCandidates = (assets.data ?? []).filter((a: Asset) => a.kind === "ssh" || a.kind === "docker");
  const [open, setOpen] = useState(
    !!(value.username || value.authKind || value.credId || value.jumpAssetId),
  );
  useEffect(() => {
    if (value.username || value.authKind || value.credId || value.jumpAssetId) setOpen(true);
  }, [value.username, value.authKind, value.credId, value.jumpAssetId]);
  const missingCred = !!value.credId && credentials.isSuccess && !credList.some((c) => c.id === value.credId);
  const missingJump = !!value.jumpAssetId && assets.isSuccess && !jumpCandidates.some((a) => a.id === value.jumpAssetId);
  void groupId;
  return (
    <fieldset className="mt-3 border-t border-neutral-800/60 pt-2.5">
      <legend className="sr-only">{t("Connection defaults")}</legend>
      <button
        type="button"
        className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
        aria-expanded={open}
        aria-controls={`${ids}-panel`}
        onClick={() => setOpen((v) => !v)}
      >
        {t("Connection defaults")}
      </button>
      <div className="nx-hint mt-1">
        {t("↳ Empty asset fields inherit the value from the nearest group; port, host and protocol options are not inherited.")}
      </div>
      {open && (
        <div id={`${ids}-panel`} className="mt-2.5">
          <div className="nx-form-row">
            <label className="nx-label" htmlFor={`${ids}-user`}>{t("Default username")}</label>
            <input
              id={`${ids}-user`}
              className="nx-input"
              value={value.username}
              onChange={(e) => patch({ username: e.target.value })}
              placeholder={t("Leave empty to leave unset")}
            />
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{t("Default authentication")}</label>
            <Select
              ariaLabel={t("Default authentication")}
              value={value.authKind}
              onChange={(next) => patch({ authKind: next, credId: next === "agent" ? "" : value.credId, keyPath: next === "key" ? value.keyPath : "" })}
              options={[
                { value: "", label: t("(don't set)") },
                { value: "password", label: t("Password") },
                { value: "keyboard-interactive", label: t("Keyboard-interactive (password)") },
                { value: "key", label: t("Private key") },
                { value: "agent", label: serverLimited ? t("SSH Agent (not available on a multi-user server)") : agentUnavailable ? HOST_APP_LIMIT_TEXT.agentOption : "SSH Agent", disabled: serverLimited || agentUnavailable },
              ]}
            />
            {value.authKind === "key" && (
              <input
                className="nx-input mt-1.5 font-mono text-[12px]"
                aria-label={t("Default private key path")}
                disabled={serverLimited}
                value={value.keyPath}
                onChange={(e) => patch({ keyPath: e.target.value })}
                placeholder={t("Private key file path (or choose a private key credential below)")}
              />
            )}
            {serverLimited && value.authKind === "agent" && <ServerRestrictionNote text={serverText.agentAuth} />}
            {agentUnavailable && value.authKind === "agent" && <ServerRestrictionNote text={HOST_APP_LIMIT_TEXT.agentAuth} />}
            {serverLimited && value.authKind === "key" && (
              <ServerRestrictionNote
                text={serverText.keyPath}
                onClear={value.keyPath ? () => patch({ keyPath: "" }) : undefined}
              />
            )}
            {value.authKind !== "" && value.authKind !== "agent" && (
              <Select
                className="mt-1.5"
                ariaLabel={t("Default credential")}
                value={value.credId}
                onChange={(next) => patch({ credId: next })}
                options={[
                  { value: "", label: wantsKey ? t("(no credential)") : t("Choose password credential…") },
                  ...(missingCred ? [{ value: value.credId, label: t("Current credential (not in the selectable list)") }] : []),
                  ...credOptions.map((c) => ({ value: c.id, label: c.name })),
                ]}
              />
            )}
            {value.authKind !== "" && (
              <div className="nx-hint mt-1.5">
                {t("↳ Authentication is treated as a whole: if the asset sets any authentication item itself, it does not inherit authentication from here. RDP, VNC and WinRM use only password credentials and skip private keys and Agent by default.")}
              </div>
            )}
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{t("Default jump host")}</label>
            <Select
              ariaLabel={t("Default jump host")}
              value={value.jumpAssetId}
              onChange={(next) => patch({ jumpAssetId: next })}
              options={[
                { value: "", label: t("(don't set)") },
                ...(missingJump ? [{ value: value.jumpAssetId, label: t("Current jump host (deleted or unavailable)") }] : []),
                ...jumpCandidates.map((a) => ({ value: a.id, label: withNote(a.name, `${a.host}:${a.port}`) })),
              ]}
            />
            <div className="nx-hint mt-1.5">
              {t("↳ SSH and Docker assets serve as jump hosts, and RDP and VNC assets are forwarded through them; the asset that hosts the jump host is never routed through itself.")}
            </div>
            {missingJump && <div className="mt-1.5 text-[11px] text-red-400" role="alert">{t("↳ This jump host has been deleted and the connection will fail. Choose another one.")}</div>}
            {missingCred && <div className="mt-1.5 text-[11px] text-red-400" role="alert">{t("↳ The default credential does not exist and the connection will fail. Choose another one.")}</div>}
          </div>
        </div>
      )}
    </fieldset>
  );
}

const FIELD_LABEL: Record<string, string> = { auth: t("Authentication method"), jump: t("Jump host") };

function previewRequest(asset: Asset, groupId: string | null): AssetInheritanceRequest {
  const options = asset.options ?? {};
  const text = (key: string) => (typeof options[key] === "string" ? (options[key] as string) : "");
  const remote = asset.kind === "rdp" || asset.kind === "vnc";
  return {
    assetId: asset.id,
    kind: asset.kind,
    groupId,
    username: asset.username ?? "",
    authKind: asset.authKind ?? "",
    keyPath: asset.keyPath ?? "",
    credId: asset.credId ?? "",
    jumpAssetId: remote ? text("viaAssetId") : text("jumpAssetId"),
    hasSecret: text("password") !== "",
    promptPassword: remote && options.promptPassword === true,
  };
}

// The credential, authentication or jump route an asset would newly inherit, or inherit differently, when it moves
// to another group, as the backend resolves them. Empty when the move changes nothing about its identity.
export async function inheritanceChangesOnMove(asset: Asset, targetGroupId: string | null): Promise<string[]> {
  if (asset.groupId === targetGroupId) return [];
  try {
    const [before, after] = await Promise.all([
      asset.groupId ? assetApi.inheritancePreview(previewRequest(asset, asset.groupId)) : Promise.resolve(null),
      targetGroupId ? assetApi.inheritancePreview(previewRequest(asset, targetGroupId)) : Promise.resolve(null),
    ]);
    const changes: string[] = [];
    for (const field of ["auth", "jump"] as const) {
      const next = after?.fields.find((item) => item.field === field && item.applied);
      const previous = before?.fields.find((item) => item.field === field && item.applied);
      if (next && (!previous || previous.groupId !== next.groupId || previous.value !== next.value)) {
        changes.push(t("Change {value} to \"{value2}\" (from {groupName})", { value: FIELD_LABEL[field], value2: next.value || t("Inherited value"), groupName: next.groupName }));
      } else if (!next && previous) {
        changes.push(t("{value} is no longer inherited from {groupName}", { value: FIELD_LABEL[field], groupName: previous.groupName }));
      }
    }
    return changes;
  } catch {
    // A preview that cannot be had must not block the move; the connect reports any real problem.
    return [];
  }
}

export function moveConfirmationText(lines: { name: string; targetName: string; changes: string[] }[]): string {
  const body = lines.map((line) => t("After moving \"{name}\" into {targetName}: {join}", { name: line.name, targetName: line.targetName, join: joinClauses(line.changes) })).join("\n");
  return t("Moving will change the connection settings these assets actually use:\n\n{body}\n\nMove anyway?", { body });
}
