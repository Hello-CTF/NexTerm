export type JsonValue =
  | string
  | number
  | boolean
  | null
  | JsonValue[]
  | { [key: string]: JsonValue };

export type AiScopeDto = { sessionId: string | null, tabId: string | null, connId: string | null, assetId: string | null, };

export type AiHitlEventDto = { runId: string, checkpointId: string, requestId?: string, 
kind: string, 
reason: string, message?: string, attempt: number, seq: number, };

export type AiHitlInterruptDto = { id: string, runId: string, checkpointId: string, checkpointHash: string, targetId: string, callId: string, tool: string, 
kind: string, parameters: JsonValue, parameterHash: string, question?: AiHitlQuestionDto, nonce: string, 
createdAt: string, expiresAt: string, attempt: number, seq: number,
requiredEnvironmentNames?: Array<string>, };

export type AiHitlQuestionDto = { id: string, text: string, options?: Array<string>, };

export type AiHitlSnapshotDto = { runId: string, checkpointId: string, 
status: string, attempt: number, seq: number, pending: Array<AiHitlInterruptDto>, terminal?: AiHitlEventDto, };

export type AiRunDto = { id: string, conversationId: string, status: string, attempt: number, seq: number,
planMode: boolean, source: string, profileId?: string, answer: string, turns: number, tokensIn: number, tokensOut: number,
cacheCreationTokens: number, latencyMs: number, retries: number, failures: number, error?: string,
createdAt: number, updatedAt: number, finishedAt?: number, };

export type AiRunEventDto = Record<string, unknown>;

export type AppErrorDto = { code: string, message: string, detail: JsonValue | null, };

export type AssetDto = import("./generated/types").AssetDTO;

export type AssetGroupDto = import("./generated/types").AssetGroupDTO;

export type AuditEntryDto = { id: number, ts: number, sessionId: string | null, assetId: string | null, 
source: string, kind: string, payload: JsonValue, exitCode: number | null, durationMs: number | null, };

export type CommandEntryDto = { id: number, sessionId: string, tabId: string, assetId: string,
userId: string | null, command: string, source: string, exitCode: number | null,
startedAt: number, finishedAt: number, };

export type ContainerSummaryDto = import("./generated/types").ContainerSummary;

export type ConversationDto = { id: string, title: string, scope: JsonValue, createdAt: number, updatedAt: number, };

// AI workbench: conversation states derived from the conversation's chat runs.
export type AiConversationStatus = "running" | "interrupted" | "completed" | "failed" | "idle";

export type AiConversationFilter = { ids?: string[], assetId?: string, unlinked?: boolean, status?: AiConversationStatus,
query?: string, updatedFrom?: number, updatedBefore?: number, };

export type AiConversationSummaryDto = { id: string, title: string, assetId: string, status: AiConversationStatus,
runCount: number, lastRunAt: number, createdAt: number, updatedAt: number, };

export type AiConversationOverviewDto = { items: AiConversationSummaryDto[], total: number,
hosts: { assetId: string, count: number }[], };

export type AiConversationApprovalDto = { runId: string, callId: string, kind: "confirm" | "question", tool?: string,
rendered?: string, risk?: string, question?: string, decision: string, requestedAt: number, resolvedAt: number | null, };

export type AiConversationExportRequest = AiConversationFilter & { path?: string, format?: "zip" | "tar.gz" | "md",
includeJson?: boolean, labels?: Record<string, string>, hostNames?: Record<string, string>, timeZone?: string,
utcOffsetMinutes?: number, dryRun?: boolean, };

export type AiConversationExportResult = { path: string, matched: number, exported: number,
skipped: { running: number }, files: number, bytes: number, };

export type CredentialMetaDto = { id: string, name: string, kind: string, cipher: string, kekHint: string, createdAt: number, updatedAt: number, };

export type DigestEntry = { id: string, name: string, kind: string, host: string | null, username: string | null, updatedAt: number, deletedAt: number | null, 
hasCred: boolean, groupId: string | null, };

export type FileEntryDto = import("./generated/types").FSEntryDTO;

export type ForwardEnvDto = { 
listenHost: string, };

export type ForwardSpecDto = { id: string, sessionId: string, hostId?: string, status: "active" | "reconnecting" | "failed", error?: string, listenPort: number,
targetHost: string | null, targetPort: number | null, 
kind: string, createdAt: number, kube?: import("./generated/types").KubeForward, };

export type ImageSummaryDto = import("./generated/types").ImageSummary;

export type SkippedNewerEntry = { kind: string, id: string, name: string, 
localRevision: number, remoteRevision: number, equalRevision: boolean, };

export type ImportReport = { groupsCreated: number, groupsUpdated: number, assetsCreated: number, assetsUpdated: number, credsCreated: number, credsUpdated: number,
credsDeleted: number,
snippetsCreated: number, snippetsUpdated: number,
skippedNewer: number,
skippedNewerDetails?: Array<SkippedNewerEntry>,
refused: number,
warnings: Array<string>, };

export type KnownHostDto = { id: string, host: string, port: number, keyType: string, fingerprint: string, addedAt: number, };

export type SshHostKeyProbeDto = { host: string, port: number, keyType: string, fingerprint: string, key?: string, state: "known" | "changed" | "pending", known?: Array<{ keyType: string, fingerprint: string }>, };

export type AssetProbeResultDto = import("./generated/types").AssetProbeResultDTO;

export type AssetProbeBatchDto = import("./generated/types").AssetProbeBatchDTO;

export type MessageDto = { id: string, conversationId: string, role: string, content: JsonValue, tokensIn: number | null, tokensOut: number | null, createdAt: number, };

export type ModelProfile = { 
id: string, 
// When temperature is not set explicitly, the server omits the key and the runtime value is undefined; same for reasoningEffort.
name: string, baseUrl: string, apiKey: string, model: string, temperature: number, 
reasoningEffort?: string,
contextWindow: number, 
proxy: string | null, stream: boolean,
fallbackModel?: string | null,
maxTokens?: number | null,
requestTimeoutSeconds?: number | null, idleTimeoutSeconds?: number | null,
circuitFailureThreshold?: number | null, circuitCooldownSeconds?: number | null,
// Overrides the global AI redaction switch for this profile; absent or "" follows it.
privacy?: ModelPrivacyOverride,
// Wire protocol; absent or "" is OpenAI-compatible chat completions.
provider?: ModelProviderKind,
// Anthropic only: absent or "" is adaptive thinking.
thinking?: ModelThinkingMode, thinkingBudget?: number | null,
// Arrived from an encrypted account and not chosen on this device yet: the backend uses it for nothing but a test.
received?: boolean, };

export type ModelProviderKind = "" | "anthropic";

export type ModelThinkingMode = "" | "budget" | "off";

export type ModelPrivacyOverride = "" | "on" | "off";

export type ModelListDto = { models: Array<string>, malformed: number, };

export type ProviderTestResult = { modelsOk: boolean, modelsError: string | null, chatOk: boolean, chatError: string | null, };

export type ModelProfilesView = { profiles: Array<ModelProfile>, activeId: string | null, };

export type AiUsageSummaryRow = { source: string, profileId: string, runs: number, tokensIn: number, tokensOut: number, cacheCreationTokens: number, averageLatencyMs: number, };

export type AiCircuitStatusDto = { consecutiveFailures: number, openUntil: number | null, };

export type MountEntryDto = import("./generated/types").MountEntryDTO;

export type ProviderConfigDto = { baseUrl: string, apiKey: string, model: string, temperature?: number, reasoningEffort?: string, contextWindow: number, proxy: string | null, stream: boolean,
fallbackModel?: string | null,
maxTokens?: number | null, };

export type QueryResultDto = { columns: Array<string>, rows: Array<Array<unknown>>, rowsAffected: number, durationMs: number, truncated: boolean, error: string | null, };

export type RedisKeyViewDto = { key: string, keyType: string, ttl: number, value: unknown, };

// Recorded output of a durable tab in [start, end), in the helper's absolute
// offsets; truncated means the helper dropped the output before start.
export interface TerminalHistoryChunk {
  start: number;
  end: number;
  historyBase: number;
  historyNext: number;
  truncated: boolean;
  dataBase64: string;
}

export type ScreenSnapshotDto = { text: string, lines: Array<string>, cursorRow: number, cursorCol: number, cols: number, rows: number, altScreen: boolean, lastOutputMsAgo: number, };

export type SessionInfoDto = { id: string, assetId: string | null, name: string, kind: string, 
status: string, tabs: Array<string>, createdAt: number, };

export type SessionStatusEvent = { sessionId: string, status: string, error: string | null, version: number, };

export type SnippetStep = { id: string, name: string, description?: string, command: string, confirm?: boolean, interactive?: boolean, waitFor?: string, waitForRegex?: boolean, timeoutMs?: number, };

export type SnippetDto = { id: string, groupId: string | null, name: string, body: string, sort: number, createdAt: number, updatedAt: number, description: string, steps: Array<SnippetStep>, pendingGroupId?: string, };

export type SyncDigest = { origin: string, protocol: number, appVersion: string, 
desktop: boolean, assets: Array<DigestEntry>, };

export type SyncBundleGroup = { id: string, parentId: string | null, name: string, sort: number, createdAt: number, updatedAt: number, };

export type SyncBundleAsset = { id: string, groupId: string | null, kind: string, name: string, host: string | null, port: number | null, username: string | null, authKind: string | null, keyPath: string | null, credId: string | null, optionsJson: string, tags: string, note: string, sort: number, createdAt: number, updatedAt: number, deletedAt: number | null, };

export type SyncBundleCredential = { id: string, name: string, kind: string, secret: string, updatedAt?: number, };

export type SyncCredentialTombstone = { id: string, deletedAt: number, };

export type SyncBundleSnippet = { id: string, groupId: string | null, name: string, body: string, sort: number, createdAt: number, updatedAt: number, };

export type SyncBundle = { protocol: number, origin: string, exportedAt: number, groups: Array<SyncBundleGroup>, assets: Array<SyncBundleAsset>, creds: Array<SyncBundleCredential>, credTombstones?: Array<SyncCredentialTombstone>, snippets?: Array<SyncBundleSnippet>, warnings?: Array<string>, };

export type AccountLinkProxyType = "" | "http" | "socks4" | "socks5";

// AccountLinkProxy is the manual proxy of the account connection without its password; an empty type means none.
export type AccountLinkProxy = { type: AccountLinkProxyType, host: string, port: number, username: string, hasPassword: boolean, };

// AccountLinkProxyPatch replaces the manual proxy; an omitted password keeps the saved one.
export type AccountLinkProxyPatch = { type: AccountLinkProxyType, host: string, port: number, username: string, password?: string, };

export type AccountLinkPatch = { url?: string, username?: string, password?: string, insecure?: boolean, proxy?: AccountLinkProxyPatch, };

export type AccountLink = { url: string, username: string, insecure: boolean, proxy?: AccountLinkProxy, hasPassword: boolean,
verifiedAt: number, lastError: string, };

export type SyncTokenDto = { id: string, clientId: string, purpose: string, createdAt: number, expiresAt: number, revokedAt: number | null, lastUsedAt: number | null, };

export type SyncTokenIssueResult = { token: SyncTokenDto, secret: string, };

export type SyncBundleWriteResult = { encrypted: boolean, warning?: string, };

export type SyncStatus = {
  configured: boolean,
  loggedIn: boolean,
  username?: string,
  userId?: string,
  head?: string,
  seq: number,
  verifiedAt: number,
  lastError: string,
  // The server refused the saved password. Nothing signs in or syncs until the user does; loggedIn is false.
  signInAgain?: boolean,
  lastAttemptAt?: string,
  lastSuccessAt?: string,
  // What the last round could not do as asked, and AI modes of hosts that this device keeps although they were removed.
  warnings?: string[],
  // Sync waits for the credential vault to be unlocked; the kind of the account is not known then.
  paused?: boolean,
  // Objects of the account this device skips because their sync switch is off, by switch.
  ignored?: Partial<Record<keyof SyncKindOptIn, number>>,
  // Set for an account this device knows as end-to-end encrypted; every value but "active" stops sync.
  encryption?: SyncEncryptionState,
  // Set while a device is turning encryption off: the account is still encrypted, and the server refuses changes.
  encryptionEnding?: boolean,
  // Set while encryption is "restored": what the server shows, for the question to the user.
  encryptionServer?: SyncEncryptionServer,
  // Changes with the verified list of member devices, for example when one joins with the account key elsewhere.
  encryptionMembers?: string,
  // Other addresses of this account whose keys this device keeps without using them for the linked one.
  encryptionElsewhere?: { url: string, username: string }[],
};

export type SyncEncryptionState =
  | "active" | "needs_approval" | "removed" | "rollback" | "restored" | "downgraded" | "switching" | "switched_elsewhere" | "other_account"
  | "unconfirmed_ordinary" | "disabled" | "unreadable_keys";

export type SyncEncryptionServer = {
  // Names exactly this state; accepting takes it back.
  token: string,
  logLength: number,
  manifestVersion: number,
  knownLogLength: number,
  knownManifestVersion: number,
  // The server lost the removal of a device or account key, so a removed device may have written to it.
  removalLost: boolean,
};

export type SyncReport = {
  pulled: number,
  applied: number,
  pullSkipped: number,
  decryptFailed: number,
  pushed: number,
  conflicts: number,
  head: string,
  seq: number,
  warnings?: string[],
};

export type SyncApplyObjectKind = "group" | "asset" | "credential" | "snippet" | "tombstone" | "transcript" | "known_host" | "ai_profile" | "ai_permission" | "ai_grant" | "preference"
  | "state_rule" | "skill" | "memory" | "cron" | "snippet_steps" | "voice_profile" | "voice_preferences";

export type SyncApplyObject = { id: string, kind: SyncApplyObjectKind, payload: JsonValue, blobHash?: string, };

export type SyncApplyObjectResult = { id: string, kind: string, result: "applied" | "identical" | "skipped", warning?: string, };

export type SyncApplyResult = { applied: number, identical: number, skipped: number, objects: SyncApplyObjectResult[], };

export type SyncRecordBasesResult = { recorded: number, };

export type SyncCollectAsset = { id: string, groupId?: string, kind: string, name: string, host?: string,
port?: number, username?: string, authKind?: string, keyPath?: string, credId?: string, optionsJson: string,
tags: string, note: string, sort: number, createdAt: number, updatedAt: number, deletedAt?: number, };

// known_host conflict tombstones carry the original loser triple; tombstones from user-initiated deletes do not.
export type SyncCollectTombstone = { id: string, targetKind: string, deletedAt: number,
host?: string, port?: number, keyType?: string, };

export type SyncCollectSecretState = "withheld" | "revealed" | "locked" | "unavailable" | "error";

export type SyncCollectCredential = { id: string, name: string, kind: string, updatedAt: number,
secret?: string, secretState: SyncCollectSecretState, };

export type SyncCollectKnownHost = { id: string, host: string, port: number, keyType: string,
fingerprint: string, addedAt: number, };

// apiKey is given only when revealed and the profile actually holds a key; apiKeySet distinguishes "no key" from "key withheld".
// proxy has no omitempty, the server passes null through as-is; temperature/reasoningEffort default when not set explicitly.
export type SyncCollectAIProfile = { id: string, name: string, baseUrl: string, model: string,
fallbackModel?: string, temperature?: number, reasoningEffort?: string, contextWindow: number, maxTokens?: number,
proxy: string | null, stream: boolean, requestTimeoutSeconds?: number, idleTimeoutSeconds?: number,
circuitFailureThreshold?: number, circuitCooldownSeconds?: number, privacy?: string,
provider?: string, thinking?: string, thinkingBudget?: number,
updatedAt: number, apiKey?: string, apiKeySet: boolean, apiKeyState: SyncCollectSecretState, };

export type SyncCollectAssetsResult = { assets: SyncCollectAsset[], hasMore: boolean, nextAfterId?: string, };

export type SyncCollectTombstonesResult = { tombstones: SyncCollectTombstone[], hasMore: boolean, nextAfterId?: string, };

export type SyncCollectCredentialsResult = { credentials: SyncCollectCredential[], hasMore: boolean, nextAfterId?: string, };

export type SyncCollectKnownHostsResult = { knownHosts: SyncCollectKnownHost[], hasMore: boolean, nextAfterId?: string, };

export type SyncCollectAIProfilesResult = { profiles: SyncCollectAIProfile[], hasMore: boolean, nextAfterId?: string, };

// Per-account-user sync opt-in (default on); user identity is injected by the server session, not reported by the client.
export type SyncKindOptIn = { knownHost: boolean, aiProfile: boolean, aiPermission: boolean, aiGrant: boolean, preferences: boolean,
stateRules: boolean, skills: boolean, memory: boolean, cron: boolean, voice: boolean, };

// A synced scheduled job bound to another device: shown here, run only there.
/** The enabled synced jobs that run on this device, or on the server for a browser. */
export type SyncCronBoundJobs = { count: number, };

export type SyncForeignCronJob = { id: string, name: string, prompt: string, schedule: string, timezone: string, enabled: boolean, deviceId: string, deviceName: string, needsTarget?: boolean, };

// One object collected through sync_collect_kind_objects; payload is the canonical JSON the Go engine seals.
export type SyncCollectKindObject = { id: string, kind: string, name: string, updatedAt: number, payload: string, secretSet?: boolean, secretState?: string, };
export type SyncCollectKindObjectsResult = { objects: SyncCollectKindObject[], warnings: string[], };

export type SyncCollectAIPermission = { id: string, mode: string, dangerRules: string[], updatedAt: number, found: boolean, };
export type SyncCollectAIGrantDevice = { id: string, deviceId: string, kinds: string[], updatedAt: number, };
export type SyncCollectAIGrantRule = { id: string, deviceId: string, action: string, path?: string, kinds?: string[], programs?: string[], unattended?: boolean, expiresAt?: number, createdAt: number, updatedAt: number, };
export type SyncCollectAIGrantMode = { id: string, deviceId: string, mode: string, updatedAt: number, };
export type SyncCollectAIGrants = { grants: SyncCollectAIGrantDevice[], rules: SyncCollectAIGrantRule[], modes: SyncCollectAIGrantMode[], };
export type SyncCollectPreference = { id: string, key: string, value: unknown, updatedAt: number,
/**
 * Why content is missing from the result; such an entry carries nothing else.
 */
warning?: string, };
export type PreferenceScopeView = { defaults: Record<string, unknown>, overrides: Record<string, unknown>, effective: Record<string, unknown>, };

export type AuditCountDto = { total: number, };

export type TerminalExitEvent = { tabId: string, exitCode: number | null, version: number, };

export type VaultStatusDto = import("./generated/types").VaultStatus;

export type SshImportAction = "add" | "skip-duplicate" | "conflict-alias" | "conflict-endpoint" | "blocked-jump";

export type SshImportHostDto = { id: string, alias: string, hostname: string, port: number, username: string,
identityFiles: string[], keyName: string, keyFingerprint: string, proxyJump: string, authMethod: string, group?: string,
source: string, action: SshImportAction, warnings: string[], };

export type SshImportKeyDto = { id: string, aliases: string[], fingerprint: string, keyType: string,
path: string, source: string, action: SshImportAction, warnings: string[], encrypted?: boolean, };

export type SshImportKeyResultDto = { id: string, name: string, outcome: "copied" | "referenced", reason: string, };

export type SshImportDiagnosticDto = { code: string, source: string, message: string, };

export type SshImportPreviewDto = { source: string, path: string,
hosts: SshImportHostDto[], keys: SshImportKeyDto[], diagnostics: SshImportDiagnosticDto[], truncated: boolean, };

export type SshImportApplyDto = { assetsCreated: number, assetsUpdated: number,
credentialsCreated: number, credentialsUpdated: number, groupsCreated?: number, skipped: number, warnings: string[],
keys?: SshImportKeyResultDto[], };

export type GeneratedKeyDto = import("./generated/types").GeneratedKeyDTO;

export type UpdateStatusDto = { available: boolean, currentVersion: string, version: string,
notes: string, prerelease: boolean, assetName: string, assetSize: number, canInstall: boolean,
unavailableReason: string, channel?: string, releaseChannel?: string,
runningPrerelease?: boolean, releaseUrl?: string, downloadUrl?: string, pendingVersion?: string,
incompleteVersion?: string, };

// UpdateInstallStateDto is the running or last in-app install; phase is idle, download, verify, ready, install
// (applying at restart), installed (applied, relaunch failed) or failed. readyVersion names the downloaded and
// verified package that the next restart installs.
export type UpdateInstallStateDto = { phase: string, version: string, taskId: string, transferred: number,
total: number, error: string, readyVersion: string, };

export type UpdateReleaseChannel = "stable" | "rc";

export type UpdateChannelDto = { channel: string, };

// failure tells a failed restart apart: "apply" installed nothing, "relaunch" means the update (if any) is installed
// and only the relaunch failed.
export type UpdateResultDto = { ready?: boolean, failure?: string, installed: boolean, restarted: boolean, version: string,
unavailableReason: string, };
