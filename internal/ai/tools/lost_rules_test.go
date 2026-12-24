package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// lostRules is the permission of an account whose own block rules were deleted from the server, in a mode that a host has
// for itself.
func lostRules(t *testing.T, mode guard.Mode) guard.Config {
	t.Helper()
	ctx := ipc.WithUserID(context.Background(), "u")
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.SettingSet(ctx, restricted.Key(restricted.Permission, "u"), restricted.RulesLost); err != nil {
		t.Fatal(err)
	}
	manager, err := guard.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetDeviceMode(ctx, "h", mode); err != nil {
		t.Fatal(err)
	}
	config, err := manager.Snapshot(ctx)
	if err == nil {
		config, err = manager.WithDeviceMode(ctx, config, "h")
	}
	if err != nil || config.Mode != mode {
		t.Fatalf("%+v, %v", config, err)
	}
	return config
}

// The calls that get their ruling or their reason outside the classification are refused as well, and say why.
func TestLostRulesReachEveryCall(t *testing.T) {
	registry := NewRegistry(Dependencies{LocalHistory: true, Terminal: &fakeTerminal{assetKind: "local"}})
	for _, mode := range []guard.Mode{guard.ReadWrite, guard.FullAccess, guard.Unattended} {
		memory := guard.NewMemory()
		memory.Add(shellHistoryKind)
		execution := &Execution{Registry: registry, Scope: Scope{SessionID: "s", TabID: "t"}, Permission: lostRules(t, mode), Memory: memory}
		for _, call := range []Call{
			shellHistoryCall(0),
			p1Call("read", "read_file", `{"path":"/srv/payroll.csv"}`),
			p1Call("other-host", "exec_commands", `{"commands":["touch /a"],"asset_ids":["a1"]}`),
		} {
			result, err := execution.initial(context.Background(), call)
			if err != nil || result.OK || !strings.Contains(result.Text, "AI permission mode") {
				t.Errorf("%s in %s = %+v, %v", call.Name, mode, result, err)
			}
		}
	}
}
