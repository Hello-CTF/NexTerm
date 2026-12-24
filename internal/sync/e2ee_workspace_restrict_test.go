package sync

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// put writes settings of the encrypted account and removes those with an empty value. "<id>" stands for the account.
func (f *workspaceFixture) put(t *testing.T, settings map[string]string) {
	t.Helper()
	for key, value := range settings {
		key = strings.ReplaceAll(key, "<id>", f.userID)
		err := f.db.GORM().Where(clause.Eq{Column: workspaceColumn("key"), Value: key}).Delete(&store.Setting{}).Error
		if err == nil && value != "" {
			err = f.db.GORM().Create(&store.Setting{Key: key, Value: value, UpdatedAt: 1000}).Error
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// marks returns the areas that start strict, and checks that a mark says nothing else.
func (f *workspaceFixture) marks(t *testing.T) (areas string) {
	t.Helper()
	for _, area := range []restricted.Area{restricted.Permission, restricted.Privacy, restricted.Memory} {
		var rows []store.Setting
		if err := f.db.GORM().Where(clause.Eq{Column: workspaceColumn("key"), Value: restricted.Key(area, f.userID)}).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			suffix, known := map[string]string{restricted.Mark: "", restricted.RulesLost: "-rules", restricted.HostLost: "-host", restricted.RulesAndHostLost: "-rules-host"}[row.Value]
			if !known || suffix != "" && area != restricted.Permission || row.UpdatedAt != 1 {
				t.Errorf("the mark says %+v", row)
			}
			areas += string(area) + suffix + " "
		}
	}
	return strings.TrimSpace(areas)
}

// plain replaces the seeded settings by those of an account that never changed anything.
func (f *workspaceFixture) plain(t *testing.T) {
	t.Helper()
	settings := map[string]string{}
	for _, name := range []string{"ai_permissions", "ai_privacy_settings", "server_restrictions"} {
		for _, key := range workspaceKindNamed(name).settings {
			settings[key] = ""
		}
	}
	f.put(t, settings)
	f.memory(t, true, true)
}

func (f *workspaceFixture) memory(t *testing.T, injection, tools bool) {
	t.Helper()
	if err := f.db.GORM().Exec("UPDATE memory_settings SET injection_enabled = ?, tools_enabled = ? WHERE subject = ?", injection, tools, f.userID).Error; err != nil {
		t.Fatal(err)
	}
}

func (f *workspaceFixture) delete(t *testing.T) *store.UserE2EEWorkspace {
	t.Helper()
	f.begin(t)
	done, err := f.store.remove(context.Background(), f.userID)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

// A mark stays exactly where the user had something stricter than the default.
func TestDatabaseE2EEWorkspaceRestrictions(t *testing.T) {
	general, modes, privacy := "ai.permission.user.<id>", "ai.device_permission.user.<id>", "user.ai.privacy.<id>"
	for name, test := range map[string]struct {
		settings  map[string]string
		injection bool
		tools     bool
		want      string
	}{
		"nothing set":          {nil, true, true, ""},
		"the default itself":   {map[string]string{general: `{"mode":"read_write","dangerRules":[]}`, modes: `{"h":"read_write"}`, privacy: `{"enabled":false}`}, true, true, ""},
		"looser":               {map[string]string{general: `{"mode":"silent"}`, modes: `{"h":"full_access"}`}, true, true, ""},
		"looser, a host less":  {map[string]string{general: `{"mode":"full_access"}`, modes: `{"h":"silent"}`}, true, true, "permission-host"},
		"as strict as all":     {map[string]string{general: `{"mode":"read_only"}`, modes: `{"h":"read_only"}`}, true, true, "permission-host"},
		"rules, a looser host": {map[string]string{general: `{"dangerRules":["drop"]}`, modes: `{"h":"silent"}`}, true, true, "permission-rules"},
		"unreadable general":   {map[string]string{general: `{`, modes: `{"h":"silent"}`}, true, true, "permission-rules-host"},
		"grants alone":         {map[string]string{"ai.grant_rules.user.<id>": `[{"host":"prod"}]`}, true, true, ""},
		"read-only":            {map[string]string{general: `{"mode":"read_only"}`}, true, true, "permission"},
		"unattended":           {map[string]string{general: `{"mode":"unattended"}`}, true, true, "permission"},
		"an own rule":          {map[string]string{general: `{"mode":"silent","dangerRules":["drop"]}`}, true, true, "permission-rules"},
		"a rule and a host":    {map[string]string{general: `{"mode":"read_only","dangerRules":["drop"]}`, modes: `{"h":"read_only"}`}, true, true, "permission-rules-host"},
		"one host":             {map[string]string{general: `{"mode":"silent"}`, modes: `{"a":"silent","h":"read_only"}`}, true, true, "permission-host"},
		"unreadable":           {map[string]string{general: `{`, modes: "[]", privacy: "{"}, true, true, "permission-rules-host privacy"},
		"unreadable modes":     {map[string]string{modes: "[]"}, true, true, "permission-host"},
		"filter":               {map[string]string{privacy: `{"enabled":true,"precision":"fp32","revision":"r","seed":"s"}`}, true, true, "privacy"},
		"memory not used":      {nil, false, true, "memory"},
		"memory without tools": {nil, true, false, "memory"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			f.plain(t)
			f.put(t, test.settings)
			f.memory(t, test.injection, test.tools)
			if done := f.delete(t); done.Remaining != 0 {
				t.Fatalf("%d items are left", done.Remaining)
			}
			if got := f.marks(t); got != test.want {
				t.Fatalf("marks = %q, want %q", got, test.want)
			}
			// The inventory is at rest: the mark is named, and there is nothing to delete.
			view := f.view(t)
			index := slices.IndexFunc(view.entries, func(entry E2EEWorkspaceEntry) bool { return entry.Kind == "server_restrictions" })
			if view.deletable != 0 || view.open != 0 || (index >= 0) != (test.want != "") {
				t.Fatalf("view = %d deletable, %d open, marks at %d", view.deletable, view.open, index)
			}
			if index >= 0 && (view.entries[index].Fate != E2EEWorkspaceKeep || view.entries[index].Undecided) {
				t.Fatalf("entry = %+v", view.entries[index])
			}
		})
	}
}

// The programs that read the settings start strict from the mark, until the user has a setting again.
func TestDatabaseE2EEWorkspaceRestrictionsApply(t *testing.T) {
	f := newWorkspaceFixture(t)
	f.plain(t)
	f.put(t, map[string]string{"ai.device_permission.user.<id>": `{"h":"read_only"}`})
	f.memory(t, false, true)
	ctx := ipc.WithUserID(context.Background(), f.userID)
	notes := must(memory.NewStore(f.db.GORM()))
	scope := memory.Scope{Tenant: "user", Subject: f.userID}
	f.delete(t)
	mode := func(ctx context.Context) guard.Mode {
		t.Helper()
		return must(guard.GeneralConfig(ctx, f.db)).Mode
	}
	if got := mode(ctx); got != guard.ReadOnly {
		t.Fatalf("mode = %s", got)
	}
	if got := mode(ipc.WithUserID(context.Background(), ids.New())); got != guard.ReadWrite {
		t.Fatalf("another account has %s", got)
	}
	settings := must(notes.Settings(ctx, scope))
	if settings.InjectionEnabled || settings.ToolsEnabled {
		t.Fatalf("memory = %+v", settings)
	}
	if other := must(notes.Settings(ctx, memory.Scope{Tenant: "user", Subject: ids.New()})); !other.InjectionEnabled || !other.ToolsEnabled {
		t.Fatalf("memory of another account = %+v", other)
	}
	// The user changes one of the two, which leaves the other as it was shown.
	on := true
	settings, err := notes.UpdateSettings(ctx, scope, memory.SettingsInput{InjectionEnabled: &on}, settings.Version)
	if err != nil || !settings.InjectionEnabled || settings.ToolsEnabled {
		t.Fatalf("memory after a change = %+v, %v", settings, err)
	}
	if err := must(guard.NewManager(ctx, f.db)).Set(ctx, guard.Config{Mode: guard.Silent}); err != nil {
		t.Fatal(err)
	}
	if got := mode(ctx); got != guard.Silent {
		t.Fatalf("mode after a change = %s", got)
	}
	if got := f.marks(t); got != "memory" {
		t.Fatalf("marks after both have settings = %q", got)
	}
	f.memory(t, true, true)
	f.again(t)
	if got := f.marks(t); got != "" {
		t.Fatalf("marks after a deletion of looser settings = %q", got)
	}
}

// Another deletion never weakens what an earlier one left, unless the user had a general setting in between.
func TestDatabaseE2EEWorkspaceRestrictionIsNotWeakened(t *testing.T) {
	general, modes, mark := "ai.permission.user.<id>", "ai.device_permission.user.<id>", "ai.restricted.permission.user.<id>"
	for name, test := range map[string]struct {
		mark     string
		settings map[string]string
		want     string
	}{
		"a looser host":                    {"1", map[string]string{modes: `{"h":"silent"}`}, "permission"},
		"a looser general setting":         {"1", map[string]string{general: `{"mode":"silent"}`}, ""},
		"lost rules, a stricter host":      {"2", map[string]string{modes: `{"h":"read_only"}`}, "permission-rules-host"},
		"a lost host, a looser general":    {"3", map[string]string{general: `{"mode":"silent"}`}, "permission-host"},
		"a lost host, nothing new":         {"3", map[string]string{"ai.grant_rules.user.<id>": `[]`}, "permission-host"},
		"a lost host, then an own rule":    {"3", map[string]string{general: `{"dangerRules":["drop"]}`}, "permission-rules-host"},
		"both, a looser general":           {"4", map[string]string{general: `{"mode":"silent"}`}, "permission-rules-host"},
		"lost rules, an app without rules": {"2", map[string]string{general: `{"mode":"read_write","dangerRules":[]}`}, "permission-rules"},
		"read-only, then an own rule":      {"1", map[string]string{general: `{"mode":"read_write","dangerRules":["drop"]}`}, "permission-rules"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			f.plain(t)
			f.put(t, test.settings)
			f.put(t, map[string]string{mark: test.mark})
			if err := f.db.GORM().Model(&store.Setting{}).Where(clause.Eq{Column: workspaceColumn("key"), Value: restricted.Key(restricted.Permission, f.userID)}).
				Update("updated_at", 1).Error; err != nil {
				t.Fatal(err)
			}
			if done := f.delete(t); done.Remaining != 0 {
				t.Fatalf("%d items are left", done.Remaining)
			}
			if got := f.marks(t); got != test.want {
				t.Fatalf("marks = %q, want %q", got, test.want)
			}
		})
	}
}

// Lost block rules: every way they end, and what does not end them, as the running server sees it.
func TestDatabaseE2EEWorkspaceLostRules(t *testing.T) {
	f := newWorkspaceFixture(t)
	f.plain(t)
	ctx := ipc.WithUserID(context.Background(), f.userID)
	manager := must(guard.NewManager(ctx, f.db))
	service := New(f.db, nil, WithPermissionsReload(manager.Reload))
	on := true
	if _, err := service.KindOptInSet(ctx, KindOptInPatch{AIPermission: &on}); err != nil {
		t.Fatal(err)
	}
	lose := func() {
		t.Helper()
		f.put(t, map[string]string{"ai.permission.user.<id>": `{"mode":"read_write","dangerRules":["payroll"]}`})
		f.delete(t)
		if err := manager.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	read := func() guard.Action {
		t.Helper()
		config := must(manager.Snapshot(ctx))
		return guard.Decide(config, guard.ClassifyTool("exec_commands", []byte(`{"commands":["cat /srv/payroll.csv"]}`), config), nil).Action
	}
	arrive := func(rules ...string) {
		t.Helper()
		plaintext := must(marshalObject(aiPermissionObject{ID: "global", Mode: "read_write", DangerRules: rules, UpdatedAt: 2000}))
		result, err := service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{ID: "global", Kind: KindAIPermission, Payload: plaintext}}})
		if err != nil || result.Applied != 1 {
			t.Fatalf("applied = %+v, %v", result, err)
		}
	}
	lose()
	if got := read(); got != guard.ActionDeny {
		t.Fatalf("reading what a lost rule stopped = %s", got)
	}
	// Settings without any rule end nothing, and the inventory lists the mark beside them.
	arrive()
	if got, mode := read(), must(manager.Snapshot(ctx)).Mode; got != guard.ActionDeny || mode != guard.ReadWrite || f.marks(t) != "permission-rules" {
		t.Fatalf("after settings without rules = %s, %s, %q", got, mode, f.marks(t))
	}
	// A mode for one host is no general setting.
	if err := manager.SetDeviceMode(ctx, "h", guard.FullAccess); err != nil {
		t.Fatal(err)
	}
	if config := must(manager.WithDeviceMode(ctx, must(manager.Snapshot(ctx)), "h")); config.Mode != guard.FullAccess ||
		guard.ClassifyTool("read_file", []byte(`{"path":"/a"}`), config).Risk != guard.Forbidden {
		t.Fatalf("a host with a mode of its own is not refused: %+v", config)
	}
	f.put(t, map[string]string{"ai.permission.user.<id>": "", "ai.device_permission.user.<id>": ""})
	arrive("payroll")
	if got := read(); got != guard.ActionAsk || f.marks(t) != "" {
		t.Fatalf("after the rules of an app = %s, %q", got, f.marks(t))
	}
	lose()
	if err := manager.Set(ctx, guard.Config{Mode: guard.ReadOnly}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != guard.ActionAllow || f.marks(t) != "" {
		t.Fatalf("after the user saved = %s, %q", got, f.marks(t))
	}
	if err := manager.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != guard.ActionAllow {
		t.Fatalf("after a restart = %s", got)
	}
	// A value of a later version is as strict, also after the rules of an app.
	f.put(t, map[string]string{"ai.permission.user.<id>": "", "ai.restricted.permission.user.<id>": "9"})
	arrive("payroll")
	if got, mode := read(), must(manager.Snapshot(ctx)).Mode; got != guard.ActionDeny || mode != guard.ReadOnly {
		t.Fatalf("an unknown value = %s in %s", got, mode)
	}
	unchanged := func(after string) {
		t.Helper()
		if mark, _, err := f.db.SettingGet(ctx, restricted.Key(restricted.Permission, f.userID)); err != nil || mark != "9" {
			t.Fatalf("after %s the unknown value is %q, %v", after, mark, err)
		}
	}
	unchanged("rules of an app")
	f.again(t)
	unchanged("another deletion")
}

// One host was stricter than the others. Apps send the general setting without the modes of hosts, or that mode later,
// so what arrives opens no host, until the user saves the general setting on the server.
func TestDatabaseE2EEWorkspaceLostHostMode(t *testing.T) {
	for name, rules := range map[string]bool{"a host": false, "a host and own rules": true} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			f.plain(t)
			ctx := ipc.WithUserID(context.Background(), f.userID)
			prod, other := ids.New(), ids.New()
			general := `{"mode":"full_access","dangerRules":[]}`
			if rules {
				general = `{"mode":"full_access","dangerRules":["payroll"]}`
			}
			f.put(t, map[string]string{"ai.permission.user.<id>": general, "ai.device_permission.user.<id>": `{"` + prod + `":"read_only"}`})
			f.delete(t)
			manager := must(guard.NewManager(ctx, f.db))
			service := New(f.db, nil, WithPermissionsReload(manager.Reload))
			on := true
			if _, err := service.KindOptInSet(ctx, KindOptInPatch{AIPermission: &on, AIGrant: &on}); err != nil {
				t.Fatal(err)
			}
			action := func(host, command string) guard.Action {
				t.Helper()
				config := must(manager.WithDeviceMode(ctx, must(manager.Snapshot(ctx)), host))
				return guard.Decide(config, guard.ClassifyTool("exec_commands", []byte(`{"commands":["`+command+`"]}`), config), nil).Action
			}
			arrive := func(id, kind string, object any) {
				t.Helper()
				result := must(service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{ID: id, Kind: kind, Payload: must(marshalObject(object))}}}))
				if result.Applied != 1 {
					t.Fatalf("%s: %+v", id, result)
				}
			}
			const change, read = "systemctl restart nginx", "cat /srv/payroll.csv"
			closed := func(when, mark string) {
				t.Helper()
				if got := f.marks(t); got != mark || action(prod, change) != guard.ActionDeny || action(other, change) != guard.ActionDeny {
					t.Fatalf("%s: %q, %s, %s", when, got, action(prod, change), action(other, change))
				}
			}
			start := "permission-host"
			if rules {
				start = "permission-rules-host"
			}
			closed("after the deletion", start)
			// The round is interrupted after the general setting.
			arrive("global", KindAIPermission, aiPermissionObject{ID: "global", Mode: "full_access", DangerRules: []string{}, UpdatedAt: 2000})
			closed("after a general setting", start)
			if got := action(prod, read); (got == guard.ActionDeny) != rules {
				t.Fatalf("reading = %s", got)
			}
			arrive("global", KindAIPermission, aiPermissionObject{ID: "global", Mode: "full_access", DangerRules: []string{"payroll"}, UpdatedAt: 3000})
			closed("after rules", "permission-host")
			// A rule is compared again, and read-only refuses what it names.
			if got := action(prod, read); got != guard.ActionDeny {
				t.Fatalf("reading what the arrived rule names = %s", got)
			}
			f.again(t)
			if err := manager.Reload(ctx); err != nil {
				t.Fatal(err)
			}
			closed("after another deletion", "permission-rules-host")
			// The mode of one host counts for this host, and leaves the others closed.
			arrive(aiGrantModePrefix+other, KindAIGrant, aiGrantModeObject{ID: aiGrantModePrefix + other, DeviceID: other, Mode: "full_access", UpdatedAt: 3500})
			arrive("global", KindAIPermission, aiPermissionObject{ID: "global", Mode: "full_access", DangerRules: []string{"payroll"}, UpdatedAt: 4000})
			if action(other, change) != guard.ActionAllow || action(prod, change) != guard.ActionDeny {
				t.Fatalf("with a mode for one host = %s, %s", action(other, change), action(prod, change))
			}
			if err := manager.Set(ctx, guard.Config{Mode: guard.FullAccess}); err != nil {
				t.Fatal(err)
			}
			if got := f.marks(t); got != "" || action(prod, change) != guard.ActionAllow {
				t.Fatalf("after the user saved = %q, %s", got, action(prod, change))
			}
		})
	}
}

// A block rule added in the browser carries the read-only that it was shown. That is no choice of the general mode: it
// does not go to the apps, and a later setting of an app does not open the host.
func TestDatabaseE2EEWorkspaceRuleKeepsLostHostMode(t *testing.T) {
	for name, c := range map[string]struct{ rules, mark string }{
		"a host":               {`[]`, "permission-host"},
		"a host and own rules": {`["payroll"]`, "permission-rules-host"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			f.plain(t)
			ctx := ipc.WithUserID(context.Background(), f.userID)
			f.put(t, map[string]string{"ai.permission.user.<id>": `{"mode":"full_access","dangerRules":` + c.rules + `}`, "ai.device_permission.user.<id>": `{"prod":"read_only"}`})
			f.delete(t)
			manager := must(guard.NewManager(ctx, f.db))
			service := New(f.db, nil, WithPermissionsReload(manager.Reload))
			on := true
			must(service.KindOptInSet(ctx, KindOptInPatch{AIPermission: &on}))
			arrive := func(at int64) {
				t.Helper()
				result := must(service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{ID: "global", Kind: KindAIPermission,
					Payload: must(marshalObject(aiPermissionObject{ID: "global", Mode: "full_access", DangerRules: []string{}, UpdatedAt: at}))}}}))
				if result.Applied != 1 {
					t.Fatalf("applied = %+v", result)
				}
			}
			closed := func(when, mark string) {
				t.Helper()
				config := must(manager.WithDeviceMode(ctx, must(manager.Snapshot(ctx)), "prod"))
				action := guard.Decide(config, guard.ClassifyTool("exec_commands", []byte(`{"commands":["systemctl restart nginx"]}`), config), nil).Action
				if got := f.marks(t); got != mark || config.Mode != guard.ReadOnly || action != guard.ActionDeny {
					t.Fatalf("%s: %q, %s in %s", when, got, action, config.Mode)
				}
			}
			arrive(2000)
			closed("after an app", c.mark)
			config := must(manager.Get(ctx))
			config.DangerRules = append(config.DangerRules, "drop")
			if err := manager.Set(ctx, config); err != nil {
				t.Fatal(err)
			}
			closed("after the rule", "permission-host")
			if sent := must(service.CollectAIPermission(ctx)); sent.Mode != "full_access" || !slices.Equal(sent.DangerRules, []string{"drop"}) {
				t.Fatalf("sent to the apps: %+v", sent)
			}
			arrive(ids.NowMS() + 2000)
			closed("after the app again", "permission-host")
			if err := manager.Set(ctx, guard.Config{Mode: guard.ReadWrite}); err != nil {
				t.Fatal(err)
			}
			if got, mode := f.marks(t), must(manager.Snapshot(ctx)).Mode; got != "" || mode != guard.ReadWrite {
				t.Fatalf("after the user chose a mode: %q, %s", got, mode)
			}
		})
	}
}

// again runs another deletion of an account that already had one.
func (f *workspaceFixture) again(t *testing.T) {
	t.Helper()
	f.delete(t)
}

// The mark and the deletion are one step: whatever stops it, the content is there or the mark is.
func TestDatabaseE2EEWorkspaceRestrictionIsOneStep(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.plain(t)
	f.put(t, map[string]string{"ai.permission.user.<id>": `{"mode":"read_only"}`, "user.ai.privacy.<id>": `{"enabled":true}`})
	f.begin(t)
	broken := errors.New("the connection broke")
	const name = "test:break"
	for _, table := range []string{"setting", "user_e2ee_workspace_item"} {
		if err := f.db.GORM().Callback().Delete().After("gorm:delete").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table == table {
				tx.AddError(broken)
			}
		}); err != nil {
			t.Fatal(err)
		}
		err := f.store.removeItem(ctx, f.userID, "ai_permissions", workspaceWhole, false)
		if removed := f.db.GORM().Callback().Delete().Remove(name); removed != nil {
			t.Fatal(removed)
		}
		if err == nil || f.marks(t) != "" {
			t.Fatalf("err = %v, marks = %q", err, f.marks(t))
		}
		if value, _, _ := f.db.SettingGet(ctx, guard.PermissionSettingKeyForUser(ipc.WithUserID(ctx, f.userID))); value == "" {
			t.Fatal("the content is gone without its mark")
		}
	}
	// What the user sets after the confirmation stays, and a deletion that runs twice leaves the mark.
	f.put(t, map[string]string{"user.ai.privacy.<id>": `{"enabled":false}`})
	for range 2 {
		if err := f.store.removeItem(ctx, f.userID, "ai_permissions", workspaceWhole, false); err != nil {
			t.Fatal(err)
		}
	}
	done, err := f.store.remove(ctx, f.userID)
	if err != nil || done.Remaining != 1 || f.marks(t) != "permission" {
		t.Fatalf("done = %+v, %v, marks = %q", done, err, f.marks(t))
	}
	if value, found, err := f.db.SettingGet(ctx, "user.ai.privacy."+f.userID); err != nil || !found || value != `{"enabled":false}` {
		t.Fatalf("the later setting = %q, %v, %v", value, found, err)
	}
}

// A replaced host key loses its host name. Its deletion would now read as one by the user, so it is not sent, until
// the key is deleted once more.
func TestDatabaseE2EEWorkspaceReplacedHostKeyIsNotSent(t *testing.T) {
	f := newWorkspaceFixture(t)
	ctx := ipc.WithUserID(context.Background(), f.userID)
	service := New(f.db, nil)
	replaced, byUser := ids.New(), ids.New()
	record := func(id string, at int64, meta *knownHostTombstoneMeta) {
		t.Helper()
		if err := f.db.GORM().Transaction(func(tx *gorm.DB) error {
			return service.engine.knownHostTombstoneRecordTx(ctx, tx, id, at, meta)
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(replaced, 500, &knownHostTombstoneMeta{Host: "prod.example", Port: 22, KeyType: "ssh-ed25519"})
	record(byUser, 500, nil)
	sent := func() (ids []string) {
		t.Helper()
		for _, entry := range must(service.CollectTombstones(ctx, CollectTombstonesRequest{})).Tombstones {
			if entry.ID == replaced || entry.ID == byUser {
				ids = append(ids, entry.ID+entry.Host)
			}
		}
		collected := localCollection{objects: map[string]localObject{}, optIn: kindOptIn{optInKnownHost: true}}
		if err := service.engine.collectTombstoneObjects(ctx, &collected); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{replaced, byUser} {
			if _, found := collected.objects[id]; found != slices.ContainsFunc(ids, func(entry string) bool { return strings.HasPrefix(entry, id) }) {
				t.Errorf("the two collectors differ about %s", id)
			}
		}
		slices.Sort(ids)
		return ids
	}
	want := []string{replaced + "prod.example", byUser}
	slices.Sort(want)
	if got := sent(); !slices.Equal(got, want) {
		t.Fatalf("sent before = %v", got)
	}
	f.delete(t)
	if got := sent(); !slices.Equal(got, []string{byUser}) {
		t.Fatalf("sent after the deletion = %v", got)
	}
	for table, rows := range f.dump(t) {
		for _, row := range rows {
			if strings.Contains(row, "prod.example") {
				t.Errorf("%s still names the host: %s", table, row)
			}
		}
	}
	record(replaced, 400, nil) // older than what is known
	if got := sent(); !slices.Equal(got, []string{byUser}) {
		t.Fatalf("sent after an older deletion = %v", got)
	}
	record(replaced, 600, nil)
	if got := sent(); len(got) != 2 {
		t.Fatalf("sent after a new deletion = %v", got)
	}
	// The key comes back, which ends the mark as well.
	back := knownHostObject{ID: replaced, Host: "back.example", Port: 22, KeyType: "ssh-ed25519", Fingerprint: "SHA256:back", AddedAt: 700}
	if err := f.db.GORM().Create(&store.Setting{Key: knownHostSilentPrefixForUser(ctx) + replaced, Value: restricted.Mark, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	must(service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{ID: replaced, Kind: KindKnownHost, Payload: must(marshalObject(back))}}}))
	if _, found, err := service.engine.knownHostByID(ctx, replaced); err != nil || !found {
		t.Fatalf("the key did not come back: %v, %v", found, err)
	}
	if silent := must(service.engine.knownHostSilentTombstones(ctx)); silent[replaced] {
		t.Fatal("the mark outlived the return of the key")
	}
}

// Through the real sync after encryption was turned off: the marks reach no app, with the switch for AI permissions on
// and off, and the first rules of an app replace the mark.
func TestE2EEWorkspaceRestrictionsStayOnTheServer(t *testing.T) {
	for name, on := range map[string]bool{"switch on": true, "switch off": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w, a := newEncryptedSwitchWorld(t)
			userID := w.account.userID
			own := ipc.WithUserID(ctx, userID)
			enableAllKinds(t, a, userID)
			// What a deletion left on the server.
			for _, area := range []restricted.Area{restricted.Permission, restricted.Privacy, restricted.Memory} {
				value := restricted.Mark
				if area == restricted.Permission {
					value = restricted.RulesLost
				}
				if err := w.db.GORM().Create(&store.Setting{Key: restricted.Key(area, userID), Value: value, UpdatedAt: 1}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.service.KindOptInSet(ctx, KindOptInPatch{AIPermission: &on}); err != nil {
				t.Fatal(err)
			}
			requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
			a.round(t)
			w.ordinaryAgain(t)

			// The browser: what it can collect on the server, and what the server's own engine would.
			browser := New(w.db, nil)
			if _, err := browser.KindOptInSet(own, KindOptInPatch{AIPermission: &on}); err != nil {
				t.Fatal(err)
			}
			if collected := must(browser.CollectAIPermission(own)); collected.Found {
				t.Fatalf("the browser would send %+v", collected)
			}
			optIn := must(browser.engine.loadKindOptIn(own, userID))
			objects := must(browser.engine.collectLocalObjects(own, &SyncReport{}, optIn, userID))
			for id, object := range objects {
				if object.kind == KindAIPermission || object.kind == KindAIGrant || strings.Contains(string(object.plaintext), "restricted") {
					t.Errorf("collected %s %s %s", id, object.kind, object.plaintext)
				}
			}
			for id, object := range w.ordinary(t) {
				if strings.Contains(object, "restricted") || strings.HasPrefix(object, KindAIPermission) {
					t.Errorf("the account holds %s %s", id, object)
				}
			}
			if got := must(guard.GeneralConfig(ctx, a.db)).Mode; got != guard.ReadWrite {
				t.Fatalf("the app has %s", got)
			}

			// The round of the app ended nothing.
			refused := func() bool {
				t.Helper()
				config := must(guard.GeneralConfig(own, w.db))
				return guard.ClassifyTool("read_file", []byte(`{"path":"/a"}`), config).Risk == guard.Forbidden
			}
			if got := must(guard.GeneralConfig(own, w.db)).Mode; got != guard.ReadOnly || !refused() {
				t.Fatalf("the server has %s, refused %v", got, refused())
			}

			// An old and looser rule of an app counts at once: the mark has no date to beat it.
			again := true
			if _, err := a.service.KindOptInSet(ctx, KindOptInPatch{AIPermission: &again}); err != nil {
				t.Fatal(err)
			}
			putPreferenceSetting(t, a.testDevice, guard.PermissionSettingKey, `{"mode":"silent","dangerRules":["drop"]}`, 5)
			a.round(t)
			raw := w.ordinary(t)["global"]
			payload, found := strings.CutPrefix(raw, KindAIPermission+" ")
			if !found {
				t.Fatalf("the rules of the app did not arrive: %q", raw)
			}
			if applied, _ := browser.engine.applyAIPermissionObject(own, []byte(payload), &SyncReport{}); !applied {
				t.Fatal("the rules of the app were not applied")
			}
			config := must(guard.GeneralConfig(own, w.db))
			if refused() || config.Mode != guard.Silent || !slices.Equal(config.DangerRules, []string{"drop"}) {
				t.Fatalf("the server has %+v", config)
			}
			if w.mode(t) != account.E2EEOrdinary {
				t.Fatal("still encrypted")
			}
		})
	}
}

// An app holds a key under an id that another device's deletion replaced. After encryption was turned off the browser
// sends what the server knows: with the mark the app keeps its key, and no app ever sees the mark.
func TestE2EEWorkspaceReplacedHostKeyLeavesTheKeyOfAnApp(t *testing.T) {
	for name, marked := range map[string]bool{"marked": true, "without the mark": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w, a := newEncryptedSwitchWorld(t)
			own := ipc.WithUserID(ctx, w.account.userID)
			enableAllKinds(t, a, w.account.userID)
			on := true
			browser := New(w.db, nil)
			if _, err := browser.KindOptInSet(own, KindOptInPatch{KnownHost: &on}); err != nil {
				t.Fatal(err)
			}
			id := ids.New()
			putDeviceKnownHost(t, a.testDevice, id, "new.example", 22, "ssh-ed25519", "SHA256:new", 100)
			key := knownHostTombstoneMetaKeyForUser(own, id)
			if err := w.db.GORM().Transaction(func(tx *gorm.DB) error {
				if err := browser.engine.knownHostTombstoneRecordTx(own, tx, id, 200, &knownHostTombstoneMeta{Host: "old.example", Port: 22, KeyType: "ssh-ed25519"}); err != nil {
					return err
				}
				if marked {
					item := &workspaceItem{kind: workspaceKindNamed("replaced_host_keys"), settings: []string{key}}
					if err := keepRestriction(ctx, tx, w.account.userID, item); err != nil {
						return err
					}
				}
				return tx.Where(clause.Eq{Column: workspaceColumn("key"), Value: key}).Delete(&store.Setting{}).Error
			}); err != nil {
				t.Fatal(err)
			}
			requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
			a.round(t)
			w.ordinaryAgain(t)

			optIn := must(browser.engine.loadKindOptIn(own, w.account.userID))
			for objectID, object := range must(browser.engine.collectLocalObjects(own, &SyncReport{}, optIn, w.account.userID)) {
				if strings.Contains(string(object.plaintext), "kh_silent") {
					t.Errorf("collected %s %s", objectID, object.plaintext)
				}
				w.putOrdinary(t, WireObject{ID: objectID, Blob: must(sealObject(w.dek, object.plaintext, objectID, object.kind))})
			}
			a.round(t)
			row, found, err := a.engine.knownHostByID(ctx, id)
			if err != nil || found != marked || found && row.Fingerprint != "SHA256:new" {
				t.Fatalf("the app has %+v, %v, %v", row, found, err)
			}
			if marks := must(a.db.SettingListPrefix(ctx, knownHostSilentPrefix)); len(marks) != 0 {
				t.Fatalf("the app has marks: %v", marks)
			}
			raw := w.ordinary(t)[id]
			if live := strings.HasPrefix(raw, KindKnownHost+" "); live != marked {
				t.Fatalf("the account holds %q", raw)
			}
			if !marked {
				return
			}
			// The server itself: its older deletion still wins there, so it asks for this host again.
			payload := strings.TrimPrefix(raw, KindKnownHost+" ")
			must(browser.ApplyObjects(own, ApplyObjectsRequest{Objects: []ApplyObject{{ID: id, Kind: KindKnownHost, Payload: []byte(payload)}}}))
			if _, found, err := browser.engine.knownHostByID(own, id); err != nil || found {
				t.Fatalf("the server has the key: %v, %v", found, err)
			}
			if marks := must(w.db.SettingListPrefix(ctx, knownHostSilentPrefix)); len(marks) != 1 {
				t.Fatalf("marks on the server = %v", marks)
			}
		})
	}
}

// A deletion that was confirmed before the update knows nothing of the kinds that came with it, and goes on without them.
func TestDatabaseE2EEWorkspaceConfirmedBeforeTheUpdate(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	added := []string{"ai_action_records", "ai_action_results", "ai_checkpoints", "ai_waiting_runs", "unfinished_uploads", "unfinished_transfers", "inventory_watches",
		"old_recordings", "ai_permissions", "ai_switches", "ai_privacy_settings", "voice_device_settings", "ai_memory_settings", "old_settings", "replaced_host_keys"}
	f.decide(t)
	view := f.view(t)
	func() {
		// The version before kept these kinds.
		for _, name := range added {
			kind := workspaceKindNamed(name)
			previous := *kind
			defer func() { *kind = previous }()
			kind.fate, kind.undecided = E2EEWorkspaceKeep, true
		}
		before := f.view(t)
		if before.digest == view.digest || before.deletable+int64(len(added)) > view.deletable {
			t.Fatalf("the new kinds are not in the inventory: %d and %d", before.deletable, view.deletable)
		}
		if err := f.store.confirm(ctx, f.userID, f.request(before)); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := f.store.remove(ctx, f.userID); err != nil {
		t.Fatal(err)
	}
	after := f.view(t)
	for _, name := range added {
		index := slices.IndexFunc(after.entries, func(entry E2EEWorkspaceEntry) bool { return entry.Kind == name })
		if index < 0 || after.entries[index].Fate != E2EEWorkspaceLost {
			t.Errorf("%s went without a confirmation", name)
		}
	}
	if after.open != 0 || after.deletable != after.lost {
		t.Fatalf("view = %+v", after)
	}
}

// What cannot be read or is being used when its turn comes stays, and the rest goes.
func TestDatabaseE2EEWorkspaceLeftoverStays(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	view := f.begin(t)
	f.files.unreadable[E2EEWorkspaceInventoryWatches] = true
	f.files.busy[E2EEWorkspaceStagedFiles] = true
	f.files.left[f.userID][E2EEWorkspaceStagingTargets] = "changed later"
	done, err := f.store.remove(ctx, f.userID)
	if err != nil || done.Deleted != view.deletable-3 || done.Missing != 0 || len(f.files.left[f.userID]) != 3 {
		t.Fatalf("done = %+v of %d, %v, left %v", done, view.deletable, err, f.files.left[f.userID])
	}
	clear(f.files.unreadable)
	clear(f.files.busy)
	if done := f.delete(t); done.Deleted != 3 || done.Remaining != 0 || len(f.files.left[f.userID]) != 0 {
		t.Fatalf("again = %+v", done)
	}
}

// The programs that keep settings of the account in memory read them again, also when the deletion was called off.
func TestE2EEWorkspaceMemoryIsReadAgain(t *testing.T) {
	for _, halted := range []bool{false, true} {
		f := newWorkspaceFixture(t)
		f.begin(t)
		var reloaded []string
		reload := func(name string) func(context.Context) error {
			return func(ctx context.Context) error {
				// Only this one goroutine runs until wait returns.
				reloaded = append(reloaded, name+" "+strings.TrimPrefix(ipc.OwnerID(ctx), f.userID))
				return errors.New("does not stop the others")
			}
		}
		service := New(f.db, nil)
		service.profilesReload, service.permissionsReload, service.grantsReload = reload("profiles"), reload("permissions"), reload("grants")
		handler := service.ObjectHandler()
		handler.UseE2EEWorkspace(f.files, nil)
		if halted {
			if err := f.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", f.userID).Update("mode", string(account.E2EEDisabling)).Error; err != nil {
				t.Fatal(err)
			}
		}
		handler.run(f.userID)
		handler.workspace.done.Wait()
		if want := []string{"profiles ", "permissions ", "grants "}; !slices.Equal(reloaded, want) {
			t.Fatalf("halted %v: read again = %q", halted, reloaded)
		}
	}
}
