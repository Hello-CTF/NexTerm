package diagcapture

// longCalls normally last until a transfer, a remote job, a model or a person is done. While one runs it is logged
// with its age and marked as such, but it does not cause a dump of all goroutines, which would point at a hang that
// is none.
var longCalls = commandSet(
	// Transfers and work on whole files or trees.
	"fs_upload", "fs_upload_chunk", "fs_upload_commit", "fs_download", "fs_pack_download", "fs_extract", "fs_checksum", "fs_delete",
	"local_file_save_settle", "log_tail_save", "terminal_export_log", "transcript_export_archive", "transcript_export_cast",
	"transcript_export_text", "transcript_purge", "transcript_search", "remote_share_transcript_create",
	"diagnostics_pack", "diagnostics_save_archive",
	// Commands on other hosts.
	"exec_batch_execute", "exec_batch_rerun", "exec_batch_deploy_public_key", "exec_batch_test_login", "exec_batch_health_probe",
	"asset_probe_batch", "inventory_sync", "inventory_target_exec", "session_line_exec", "db_query",
	"docker_image_pull", "docker_image_remove", "docker_compose_action", "docker_prune", "docker_action",
	"kube_helm_uninstall", "services_action",
	// Models and downloads.
	"ai_conversation_compact", "ai_command_generate", "ai_test_provider", "ai_takeover_run", "ai_privacy_download",
	"voice_finalize", "voice_cleanup", "app_update_install",
	// The system asks the user.
	"biometric_enable", "biometric_unlock", "local_folder_authorize", "system_notification_request",
)

func commandSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}
