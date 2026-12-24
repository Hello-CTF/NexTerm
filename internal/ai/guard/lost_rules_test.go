package guard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// While the rules are lost, nothing runs that one of them could have stopped, whatever else allows it.
func TestLostRulesRefuseBeforeEveryAllowance(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "u")
	settings := &memorySettings{values: map[string]string{}}
	grants, err := NewGrants(ctx, settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grants.AddRule(ctx, "h", "exec_commands", "", RuleScope{Kinds: []Kind{KindService}, Unattended: true}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	memory := NewMemory()
	memory.Remember(Confirm(KindService, ""))
	allowed := 0
	for _, mode := range []Mode{ReadOnly, ReadWrite, Silent, FullAccess, Unattended} {
		for _, call := range []struct{ name, args string }{
			{"exec_commands", `{"commands":["cat /srv/payroll.csv"]}`},
			{"exec_commands", `{"commands":["systemctl restart nginx"]}`},
			{"read_file", `{"path":"/a"}`},
			{"docker_ps", `{"all":false}`},
			{"list_dir", `{"path`},
			{"mcp__x__y", `{"n":1}`},
			{"send_keys", `{}`},
		} {
			for _, lost := range []bool{false, true} {
				config := Config{Mode: mode, rulesLost: lost}
				ruling := ClassifyTool(call.name, json.RawMessage(call.args), config)
				for way, decision := range map[string]Decision{
					"plain":  Decide(config, ruling, memory),
					"grants": grants.EvaluateResource(ctx, config, ruling, memory, "h", call.name, "", Resource{Action: call.name}),
				} {
					if !lost {
						if decision.Action == ActionAllow {
							allowed++
						}
						continue
					}
					if decision.Action != ActionDeny || !strings.Contains(decision.Ruling.Reason, "AI permission mode") {
						t.Errorf("%s %s in %s, %s: %+v", call.name, call.args, mode, way, decision)
					}
				}
			}
		}
		// What no rule is compared with goes on.
		config := Config{Mode: mode, rulesLost: true}
		for _, call := range []struct{ name, args string }{{"ask_user", `{"question":"x"}`}, {"todo_write", `{"items":["x"]}`}, {"terminal_list", `{}`}, {"docker_ps", `{"host":""}`}} {
			if got := Decide(config, ClassifyTool(call.name, json.RawMessage(call.args), config), nil).Action; got != ActionAllow {
				t.Errorf("%s %s in %s = %s", call.name, call.args, mode, got)
			}
		}
	}
	if allowed == 0 {
		t.Fatal("nothing is allowed without the mark, so this shows nothing")
	}
}

// The mark is no setting: neither what the interface gets nor what is stored tells it.
func TestLostRulesAreNotStored(t *testing.T) {
	encoded, err := json.Marshal(Config{Mode: ReadOnly, DangerRules: []string{}, rulesLost: true})
	if err != nil || string(encoded) != `{"mode":"read_only","dangerRules":[]}` {
		t.Fatalf("%s, %v", encoded, err)
	}
	if !(Config{rulesLost: true}).Normalized().rulesLost {
		t.Fatal("lost on the way")
	}
	if got := Restriction(`{"mode":"silent","dangerRules":[" "]}`, ""); got != "" {
		t.Fatalf("a blank rule leaves %q", got)
	}
	if got := Restriction("", `{"h":"read_only"}`); got != restricted.HostLost {
		t.Fatalf("a strict host leaves %q", got)
	}
}

// markedSettings is a store that changes a setting together with its mark. before runs ahead of every write, like a sync
// that ends just then.
type markedSettings struct {
	*memorySettings
	before func(values map[string]string)
}

func (s *markedSettings) SettingSet(ctx context.Context, key, value string) error {
	s.before(s.values)
	return s.memorySettings.SettingSet(ctx, key, value)
}

func (s *markedSettings) SettingUpdateMarked(_ context.Context, key, markKey string, change func(value, mark string, marked bool) (string, string, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before(s.values)
	mark, marked := s.values[markKey]
	next, nextMark, err := change(s.values[key], mark, marked)
	if err != nil {
		return err
	}
	s.values[key] = next
	if nextMark == "" {
		delete(s.values, markKey)
	} else if marked {
		s.values[markKey] = nextMark
	}
	return nil
}

// A mode that arrives while a rule is saved is the one that stays.
func TestSavingRulesDuringASyncKeepsTheNewMode(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "u")
	general := PermissionSettingKeyForUser(ctx)
	settings := &markedSettings{&memorySettings{values: map[string]string{
		general: `{"mode":"full_access","dangerRules":[]}`, restricted.Key(restricted.Permission, "u"): restricted.HostLost,
	}}, func(values map[string]string) { values[general] = `{"mode":"read_write","dangerRules":[]}` }}
	manager, err := NewManager(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Set(ctx, Config{Mode: ReadOnly, DangerRules: []string{"drop"}}); err != nil {
		t.Fatal(err)
	}
	if got := settings.values[general]; got != `{"mode":"read_write","dangerRules":["drop"]}` {
		t.Fatalf("stored %s", got)
	}
}

// The interface sends the read-only it was shown along with a new block rule. While the mode of a host is lost, that is
// no choice of a mode.
func TestSavingRulesKeepsTheLostHostMode(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "u")
	general, markKey := PermissionSettingKeyForUser(ctx), restricted.Key(restricted.Permission, "u")
	const full = `{"mode":"full_access","dangerRules":[]}`
	for name, c := range map[string]struct {
		stored, mark string
		save         Mode
		wantStored   Mode
		wantMark     string
		wantShown    Mode
	}{
		"host":                      {full, restricted.HostLost, ReadOnly, FullAccess, restricted.HostLost, ReadOnly},
		"rules and host":            {full, restricted.RulesAndHostLost, ReadOnly, FullAccess, restricted.HostLost, ReadOnly},
		"nothing stored":            {"", restricted.RulesAndHostLost, ReadOnly, ReadOnly, restricted.HostLost, ReadOnly},
		"a mark of a later version": {full, "9", ReadOnly, FullAccess, "9", ReadOnly},
		"another mode":              {full, restricted.RulesAndHostLost, ReadWrite, ReadWrite, "", ReadWrite},
		"only rules":                {full, restricted.RulesLost, ReadOnly, ReadOnly, "", ReadOnly},
		"only the start":            {"", restricted.Mark, ReadOnly, ReadOnly, "", ReadOnly},
		"no mark":                   {full, "", ReadOnly, ReadOnly, "", ReadOnly},
	} {
		t.Run(name, func(t *testing.T) {
			settings := &markedSettings{&memorySettings{values: map[string]string{}}, func(map[string]string) {}}
			if c.stored != "" {
				settings.values[general] = c.stored
			}
			if c.mark != "" {
				settings.values[markKey] = c.mark
			}
			manager, err := NewManager(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.Set(ctx, Config{Mode: c.save, DangerRules: []string{"drop"}}); err != nil {
				t.Fatal(err)
			}
			if want := `{"mode":"` + string(c.wantStored) + `","dangerRules":["drop"]}`; settings.values[general] != want || settings.values[markKey] != c.wantMark {
				t.Fatalf("stored %s with mark %q", settings.values[general], settings.values[markKey])
			}
			for _, when := range []string{"at once", "after a restart"} {
				shown, err := manager.Snapshot(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if shown.Mode != c.wantShown || len(shown.DangerRules) != 1 || shown.rulesLost != (c.wantMark == "9") {
					t.Fatalf("%s: %+v", when, shown)
				}
				if err := manager.Reload(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
