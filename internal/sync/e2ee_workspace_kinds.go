package sync

import (
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

// E2EEWorkspaceFate is what happens to one kind of readable data that a server holds for an encrypted account.
type E2EEWorkspaceFate string

const (
	// E2EEWorkspaceTransfer: an app copies the items into the encrypted account and compares them, then they are deleted.
	E2EEWorkspaceTransfer E2EEWorkspaceFate = "transfer"
	// E2EEWorkspaceExport: the user saves the items to a file, then they are deleted.
	E2EEWorkspaceExport E2EEWorkspaceFate = "export"
	// E2EEWorkspaceLost: the items are deleted without a copy, and the user is told so.
	E2EEWorkspaceLost E2EEWorkspaceFate = "lost"
	// E2EEWorkspaceKeep: the items stay on the server.
	E2EEWorkspaceKeep E2EEWorkspaceFate = "keep"
	// E2EEWorkspaceUnknown: this version does not know the data. It stays, and it blocks the deletion.
	E2EEWorkspaceUnknown E2EEWorkspaceFate = "unknown"
)

// workspaceKind is one line of the list of server data. The deletion can reach only what a line with the fate transfer,
// export or lost names.
type workspaceKind struct {
	name string
	fate E2EEWorkspaceFate
	// undecided marks data the user has not decided about. It stays on the server and the inventory names it. Changing the
	// fate of such a line needs the user's decision, and the change in TestE2EEWorkspaceFates that goes with it.
	undecided bool
	// whole makes the kind one item for the deletion. When it is a list of entries, the user still decides about each one.
	whole bool
	// tables are named with their content. The first one holds the items, the others are parts of them.
	tables []string
	// settings are complete keys with "<id>" for the account, or a prefix when they end with "*".
	settings []string
	// files are entries of the data directory.
	files []string
}

var workspaceKinds = []workspaceKind{
	// Copied into the encrypted account. The order is the one of the deletion: what refers to something else goes first.
	{name: "hosts", fate: E2EEWorkspaceTransfer, tables: []string{"asset"}},
	{name: "groups", fate: E2EEWorkspaceTransfer, tables: []string{"asset_group"}},
	{name: "credentials", fate: E2EEWorkspaceTransfer, tables: []string{"credential"}},
	{name: "snippets", fate: E2EEWorkspaceTransfer, tables: []string{"snippet"}},
	{name: "forwards", fate: E2EEWorkspaceTransfer, whole: true, tables: []string{"forward_rule"}, settings: []string{"forward.rules_shared.user.<id>"}},
	{name: "recognition_rules", fate: E2EEWorkspaceTransfer, tables: []string{"state_rule"}},
	{name: "known_hosts", fate: E2EEWorkspaceTransfer, tables: []string{"known_host"}},
	{name: "ai_profiles", fate: E2EEWorkspaceTransfer, whole: true, settings: []string{"user.ai.models.<id>"}},
	{name: "voice_profiles", fate: E2EEWorkspaceTransfer, whole: true, settings: []string{"user.voice_profiles.<id>", "user.voice.<id>"}},
	{name: "ai_skills", fate: E2EEWorkspaceTransfer, whole: true, settings: []string{"user.ai.skills.<id>"}},
	{name: "ai_memory", fate: E2EEWorkspaceTransfer, tables: []string{"memory_entry"}},
	{name: "scheduled_jobs", fate: E2EEWorkspaceTransfer, tables: []string{"cron_job"}},
	{name: "preferences", fate: E2EEWorkspaceTransfer, settings: []string{"prefs.user.<id>.*", "user.voice_prefs.<id>", "ai.production_environments.user.<id>",
		"ai.production_environments_shared.user.<id>", "ai.max_turns.user.<id>", "ai.record_evidence.user.<id>"}},

	// Deleted without a copy. The runs go before the conversations they belong to.
	{name: "web_layout", fate: E2EEWorkspaceLost, settings: []string{"user.layout.<id>"}},
	{name: "ai_watches", fate: E2EEWorkspaceLost, whole: true, tables: []string{"agent_watch", "agent_watch_target", "agent_watch_outbox"}},
	{name: "ai_waiting_runs", fate: E2EEWorkspaceLost, whole: true, tables: []string{"ai_hitl_run"}},
	{name: "ai_checkpoints", fate: E2EEWorkspaceLost, whole: true, tables: []string{"ai_checkpoint"}},
	{name: "ai_action_results", fate: E2EEWorkspaceLost, whole: true, tables: []string{"ai_agent_outcome"}},
	{name: "ai_action_records", fate: E2EEWorkspaceLost, whole: true, tables: []string{"outcome_record"}},
	{name: "ai_runs", fate: E2EEWorkspaceLost, whole: true, tables: []string{"ai_run", "ai_run_event"}},

	// Saved to a file first.
	{name: "conversations", fate: E2EEWorkspaceExport, tables: []string{"ai_conversation", "ai_message"}},
	{name: "recordings", fate: E2EEWorkspaceExport, tables: []string{"transcript", "transcript_chunk", "transcript_chunk_ts", "transcript_ts_index", "transcript_keyframe"}},
	{name: "command_history", fate: E2EEWorkspaceExport, whole: true, tables: []string{"command_log"}},
	{name: "batch_history", fate: E2EEWorkspaceExport, whole: true, tables: []string{"exec_batch", "exec_batch_result"}},
	{name: "target_lists", fate: E2EEWorkspaceExport, whole: true, tables: []string{"exec_target_set", "exec_target_set_item"}},
	{name: "kept_files", fate: E2EEWorkspaceExport, files: []string{"files"}},

	// Deleted without a copy as well. The first three can leave a server_restrictions behind, see keepRestriction.
	{name: "ai_permissions", fate: E2EEWorkspaceLost, whole: true, settings: []string{"ai.permission.user.<id>", "ai.device_permission.user.<id>",
		"ai.device_permission.user.<id>.clocks", "ai.device_grants.user.<id>", "ai.grant_rules.user.<id>"}},
	{name: "ai_privacy_settings", fate: E2EEWorkspaceLost, whole: true, settings: []string{"user.ai.privacy.<id>"}},
	{name: "ai_memory_settings", fate: E2EEWorkspaceLost, whole: true, tables: []string{"memory_settings"}},
	{name: "ai_switches", fate: E2EEWorkspaceLost, whole: true, settings: []string{"ai.durable_wait_seconds.user.<id>",
		"ai.cron_connect_opt_in.user.<id>", "ai.cron_connect_production.user.<id>", "ai.terminal_connect_opt_in.user.<id>", "ai.terminal_connect_production.user.<id>",
		"ai.broadcast_connect_opt_in.user.<id>", "ai.broadcast_connect_production.user.<id>", "ai.target_set_connect_opt_in.user.<id>", "ai.target_set_connect_production.user.<id>"}},
	{name: "voice_device_settings", fate: E2EEWorkspaceLost, whole: true, settings: []string{"user.voice_device.<id>"}},
	{name: "old_settings", fate: E2EEWorkspaceLost, whole: true, tables: []string{"user_setting"}},
	// Only the rows. They name a file by a path that the user chose, which nothing here opens or deletes.
	{name: "old_recordings", fate: E2EEWorkspaceLost, whole: true, tables: []string{"terminal_recording"}},
	// The host, port and key type of keys that another device replaced. The deletion itself stays in sync_tombstone, and
	// keepRestriction marks it, so that it is never sent as a deletion by the user.
	{name: "replaced_host_keys", fate: E2EEWorkspaceLost, whole: true, settings: []string{"sync.kh_tombstone.<id>.*"}},
	{name: "inventory_watches", fate: E2EEWorkspaceLost, whole: true, files: []string{E2EEWorkspaceInventoryWatches}},
	{name: "unfinished_uploads", fate: E2EEWorkspaceLost, files: []string{E2EEWorkspaceStagedFiles}},
	{name: "unfinished_transfers", fate: E2EEWorkspaceLost, whole: true, files: []string{E2EEWorkspaceStagingTargets}},

	// Readable, and the user has not decided about it. One line each, so that one decision changes one line.
	// What the program notes for itself about the two run settings among the preferences: that an old row was carried over,
	// and the last values the account confirmed.
	{name: "ai_run_settings", fate: E2EEWorkspaceKeep, undecided: true, settings: []string{"ai.max_turns.user.<id>.migrated",
		"ai.record_evidence.user.<id>.migrated", "ai.run_settings.confirmed.user.<id>"}},
	// Ids and a checksum of the settings a person connected with, no readable content.
	{name: "connection_records", fate: E2EEWorkspaceKeep, undecided: true, tables: []string{"connection_trust"}},
	// The server keeps the trusted host keys a second time, in a file that goes with the known hosts. This is what is in it
	// without such a row, see removeHostKeyCopy.
	{name: "known_hosts_copy", fate: E2EEWorkspaceKeep, undecided: true, files: []string{platform.HostKeyDir}},

	// Not known to belong to the account. No decision of one account may reach it.
	{name: "unassigned_files", fate: E2EEWorkspaceKeep, files: []string{E2EEWorkspaceUnassigned}},

	// The user agreed that this stays.
	{name: "ai_evidence_keys", fate: E2EEWorkspaceKeep, tables: []string{"ai_evidence_signer_key"}},
	{name: "ai_evidence_checksums", fate: E2EEWorkspaceKeep, tables: []string{"ai_evidence_anchor"}},
	{name: "sync_positions", fate: E2EEWorkspaceKeep, settings: []string{"sync.cursor.<id>", "sync.optin.*", "upgrade.*"}, tables: []string{"sync_state"}}, // merge bases in sync_state are cleared by the switch itself
	{name: "deletion_records", fate: E2EEWorkspaceKeep, tables: []string{"sync_tombstone", "credential_tombstone"},
		settings: []string{"sync.kh_silent.<id>.*"}},
	// Marks without content: the server starts strict once encryption is off again, see keepRestriction.
	{name: "server_restrictions", fate: E2EEWorkspaceKeep, settings: []string{"ai.restricted.permission.user.<id>", "ai.restricted.privacy.user.<id>",
		"ai.restricted.memory.user.<id>"}},
	{name: "account", fate: E2EEWorkspaceKeep, tables: []string{"app_user", "user_session", "user_totp", "user_totp_recovery_code", "sync_credential"}},
	{name: "devices", fate: E2EEWorkspaceKeep, tables: []string{"user_device", "device_enroll_code", "device_agent", "device_p2p_key", "host_share"}},
	{name: "device_monitoring", fate: E2EEWorkspaceKeep, tables: []string{"device_metrics", "device_metrics_hourly", "device_alert_settings", "device_alert_state", "device_alert_event"}},
	{name: "audit_log", fate: E2EEWorkspaceKeep, tables: []string{"audit_log"}},
	{name: "shared_recordings", fate: E2EEWorkspaceKeep, tables: []string{"share_transcript_link"}, files: []string{"transcript-shares"}},
	{name: "access_links", fate: E2EEWorkspaceKeep, tables: []string{"mcp_token", "share_preview_link"}}, // revoked by the switch itself
	{name: "encrypted_sync", fate: E2EEWorkspaceKeep, tables: []string{"user_e2ee", "user_e2ee_log", "user_e2ee_manifest", "user_e2ee_object", "user_e2ee_request",
		"user_e2ee_workspace", "user_e2ee_workspace_item",
		"user_sync_object", "user_sync_head", "user_dek"}}, // the switch replaced the old objects and the key
}

// workspaceServerTables belong to the server and hold nothing of one account.
var workspaceServerTables = []string{"alert_evaluator_state", "p2p_signing_key"}

// matchWorkspaceSetting returns the kind of a setting that names the account, or nil for one this version does not know.
func matchWorkspaceSetting(key, userID string) *workspaceKind {
	for index := range workspaceKinds {
		for _, pattern := range workspaceKinds[index].settings {
			pattern, open := strings.CutSuffix(strings.ReplaceAll(pattern, "<id>", userID), "*")
			if key == pattern || open && strings.HasPrefix(key, pattern) {
				return &workspaceKinds[index]
			}
		}
	}
	return nil
}

// workspaceOwns reports whether a setting belongs to the account at all.
func workspaceOwns(key, userID string) bool { return account.SettingKeyNamesUser(key, userID) }
