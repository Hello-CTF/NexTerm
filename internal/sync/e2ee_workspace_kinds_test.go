package sync

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/voice"
	"gorm.io/gorm/schema"
)

// Every table has exactly one fate. A new table fails here until somebody decides about it.
func TestE2EEWorkspaceNamesEveryTable(t *testing.T) {
	named := map[string]int{}
	for _, kind := range workspaceKinds {
		for _, table := range kind.tables {
			named[table]++
		}
	}
	named["setting"]++ // sorted key by key, see TestE2EEWorkspaceNamesSettings
	for _, table := range workspaceServerTables {
		named[table]++
	}
	for _, value := range model.AllModels {
		table := value.(schema.Tabler).TableName()
		if named[table] != 1 {
			t.Errorf("table %s is named %d times", table, named[table])
		}
		delete(named, table)
	}
	if len(named) != 0 {
		t.Errorf("no such tables: %v", named)
	}
}

// The approved list, line by line. A line may move to another fate only together with a decision of the user.
func TestE2EEWorkspaceFates(t *testing.T) {
	want := map[E2EEWorkspaceFate]string{
		E2EEWorkspaceTransfer: "hosts groups credentials snippets forwards recognition_rules known_hosts ai_profiles voice_profiles ai_skills ai_memory scheduled_jobs preferences",
		E2EEWorkspaceExport:   "conversations recordings command_history batch_history target_lists kept_files",
		E2EEWorkspaceLost: "web_layout ai_watches ai_runs " +
			"ai_action_records ai_action_results ai_checkpoints ai_waiting_runs unfinished_uploads unfinished_transfers inventory_watches old_recordings " +
			"ai_permissions ai_switches ai_privacy_settings voice_device_settings ai_memory_settings old_settings replaced_host_keys",
		E2EEWorkspaceKeep: "unassigned_files account devices device_monitoring audit_log shared_recordings access_links encrypted_sync " +
			"ai_evidence_keys ai_evidence_checksums sync_positions deletion_records server_restrictions " +
			"ai_run_settings known_hosts_copy connection_records",
	}
	undecided := "ai_run_settings known_hosts_copy connection_records"
	total := 0
	for fate, names := range want {
		for _, name := range strings.Fields(names) {
			total++
			index := slices.IndexFunc(workspaceKinds, func(kind workspaceKind) bool { return kind.name == name })
			if index < 0 || workspaceKinds[index].fate != fate || workspaceKinds[index].undecided != slices.Contains(strings.Fields(undecided), name) {
				t.Errorf("%s is not %s", name, fate)
			}
		}
	}
	if total != len(workspaceKinds) {
		t.Errorf("%d kinds are listed here, %d exist", total, len(workspaceKinds))
	}
}

func TestE2EEWorkspaceNamesSettings(t *testing.T) {
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	ctx := ipc.WithUserID(context.Background(), id)
	for key, want := range map[string]string{
		guard.PermissionSettingKeyForUser(ctx):             "ai_permissions",
		guard.DevicePermissionSettingKeyForUser(ctx):       "ai_permissions",
		guard.DeviceModeClockSettingKeyForUser(ctx):        "ai_permissions",
		guard.DeviceGrantsSettingKeyForUser(ctx):           "ai_permissions",
		guard.GrantRulesSettingKeyForUser(ctx):             "ai_permissions",
		guard.ProductionEnvironmentsSettingKeyForUser(ctx): "preferences",
		forwardRulesSharedKey(ctx):                         "forwards",
		store.AIProfilesSettingKeyForUser(id):              "ai_profiles",
		voice.ProfilesKeyForUser(id):                       "voice_profiles",
		voice.PreferencesKeyForUser(id):                    "preferences",
		voice.DeviceKeyForUser(id):                         "voice_device_settings",
		cursorSettingKey(id):                               "sync_positions",
		"prefs.user." + id + ".terminal.quickCommands":     "preferences",
		"user.layout." + id:                                "web_layout",
		"sync.optin.memory." + id:                          "sync_positions",
		knownHostTombstoneMetaPrefix + id + ".host":        "replaced_host_keys",
		knownHostSilentPrefix + id + ".host":               "deletion_records",
		restricted.Key(restricted.Permission, id):          "server_restrictions",
		restricted.Key(restricted.Privacy, id):             "server_restrictions",
		restricted.Key(restricted.Memory, id):              "server_restrictions",
		"from.a.later.version." + id:                       "",
		"prefs.user." + id + "X.terminal.quickCommands":    "",
	} {
		kind := matchWorkspaceSetting(key, id)
		if kind != nil {
			got := kind.name
			if got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		} else if want != "" {
			t.Errorf("%s is unknown, want %q", key, want)
		}
	}
}
