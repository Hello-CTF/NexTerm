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
