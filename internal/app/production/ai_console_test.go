package production

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
)

func TestConsoleScopePersistsAndRestores(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "owner-a")
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	// No session manager or asset store is needed: the console is bound to nothing.
	resolver := productionScopeValidatorWith(nil, nil, nil, false)
	console := tools.Scope{Kind: tools.ScopeKindConsole}
	resolved, err := resolver.ResolveScope(ctx, "", console)
	if err != nil || !resolved.Console() {
		t.Fatalf("console scope = %+v err=%v", resolved, err)
	}
	if err := resolver.ValidateScope(ctx, console); err != nil {
		t.Fatalf("ValidateScope = %v", err)
	}
	// The conversation stores the scope at creation; resolving it again on a
	// later turn keeps the kind and rewrites nothing.
	row, err := database.ConvCreate(ctx, "console", map[string]any{"scope": resolved})
	if err != nil {
		t.Fatal(err)
	}
	var persisted struct {
		Scope tools.Scope `json:"scope"`
	}
	if err := json.Unmarshal([]byte(row.ScopeJSON), &persisted); err != nil || !persisted.Scope.Console() {
		t.Fatalf("persisted scope = %q err=%v", row.ScopeJSON, err)
	}
	again, err := productionScopeValidatorWith(nil, database, nil, false).ResolveScope(ctx, row.ID, persisted.Scope)
	if err != nil || !again.Console() {
		t.Fatalf("restored scope = %+v err=%v", again, err)
	}
	stored, err := database.ConvGet(ctx, row.ID)
	if err != nil || stored.ScopeJSON != row.ScopeJSON {
		t.Fatalf("resolving rewrote the stored scope: %q (was %q) err=%v", stored.ScopeJSON, row.ScopeJSON, err)
	}
}

func TestConsoleScopeRejectsTargetsAndUnknownKinds(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "owner-a")
	resolver := productionScopeValidatorWith(nil, nil, nil, false)
	for name, scope := range map[string]tools.Scope{
		"unknown kind":    {Kind: "global"},
		"console+session": {Kind: tools.ScopeKindConsole, SessionID: "s"},
		"console+tab":     {Kind: tools.ScopeKindConsole, TabID: "t"},
		"console+asset":   {Kind: tools.ScopeKindConsole, AssetID: "a"},
		"console+conn":    {Kind: tools.ScopeKindConsole, ConnID: "c"},
	} {
		if _, err := resolver.ResolveScope(ctx, "", scope); err == nil {
			t.Errorf("%s: scope accepted", name)
		}
		if err := resolver.ValidateScope(ctx, scope); err == nil {
			t.Errorf("%s: ValidateScope accepted", name)
		}
	}
	// A request with no account identity is still refused in server mode.
	if _, err := resolver.ResolveScope(context.Background(), "", tools.Scope{Kind: tools.ScopeKindConsole}); err == nil {
		t.Fatal("an anonymous server request resolved a console scope")
	}
}

func TestConsoleTerminalCreateConfirmationBindsTheSessionAsset(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "owner-a")
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	sessions := session.NewManager(session.Config{
		Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
			return local.NewWithConfig(local.Config{}), nil
		}),
		Terminals: session.TerminalFactoryFunc(func(session.TerminalConfig) (session.TerminalState, error) {
			return scopeForeignTabTerminal{}, nil
		}),
	})
	t.Cleanup(func() { _ = sessions.Close() })
	asset, err := createLocalFixtureAsset(ctx, database, store.AssetInput{Kind: "local", Name: "A"})
	if err != nil {
		t.Fatal(err)
	}
	connected, err := sessions.Connect(ctx, session.Asset{ID: asset.ID, Kind: session.KindLocal})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := database.ConvCreate(ctx, "console", map[string]any{"scope": tools.Scope{Kind: tools.ScopeKindConsole}})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RunInsert(ctx, store.RunRow{ID: "run-1", ConversationID: conversation.ID, Status: "running", Source: "chat"}); err != nil {
		t.Fatal(err)
	}
	services := &ProductionServices{Store: database, Sessions: sessions}
	resolve := aiRunRequestAssetResolver(services)
	got, err := resolve(ctx, "run-1", "terminal_create", json.RawMessage(`{"session_id":"`+connected.ID+`"}`))
	if err != nil || got != asset.ID {
		t.Fatalf("session evidence = %q err=%v, want %q", got, err, asset.ID)
	}
	// Another account cannot bind evidence from a session it does not own.
	other := ipc.WithUserID(context.Background(), "owner-b")
	if got, err := resolve(other, "run-1", "terminal_create", json.RawMessage(`{"session_id":"`+connected.ID+`"}`)); err == nil && got != "" {
		t.Fatalf("a foreign session resolved evidence %q", got)
	}
}

type durableSettingsFake struct {
	values map[string]string
	err    error
	keys   []string
}

func (f *durableSettingsFake) SettingGet(_ context.Context, key string) (string, bool, error) {
	f.keys = append(f.keys, key)
	value, ok := f.values[key]
	return value, ok, f.err
}

type durableSessionsFake struct {
	readiness session.DurableReadiness
	waitErr   error
	timeouts  []time.Duration
	creates   []session.CreateTabOptions
	createErr error
	tab       session.TabInfo
}

func (f *durableSessionsFake) WaitDurable(_ context.Context, _ string, timeout time.Duration) (session.DurableReadiness, error) {
	f.timeouts = append(f.timeouts, timeout)
	return f.readiness, f.waitErr
}

func (f *durableSessionsFake) CreateTabFor(_ context.Context, options session.CreateTabOptions) (session.TabInfo, error) {
	f.creates = append(f.creates, options)
	return f.tab, f.createErr
}

func TestAIDurableWaitCapSetting(t *testing.T) {
	ctx := context.Background()
	user := ipc.WithUserID(ctx, "u1")
	settings := &durableSettingsFake{values: map[string]string{}}
	adapter := &aiDurableTerminals{settings: settings}
	if got := adapter.WaitCap(ctx); got != 15*time.Second {
		t.Fatalf("default = %v", got)
	}
	settings.values[aiDurableWaitSettingKey] = "5"
	if got := adapter.WaitCap(ctx); got != 5*time.Second {
		t.Fatalf("configured = %v", got)
	}
	// The setting is per user: another account's value never applies.
	if got := adapter.WaitCap(user); got != 15*time.Second {
		t.Fatalf("per-user key fell back to the shared one: %v", got)
	}
	settings.values[aiDurableWaitSettingKey+".user.u1"] = "0"
	if got := adapter.WaitCap(user); got != 0 {
		t.Fatalf("explicit zero = %v", got)
	}
	settings.values[aiDurableWaitSettingKey+".user.u1"] = "99999"
	if got := adapter.WaitCap(user); got != aiDurableWaitMax {
		t.Fatalf("huge value = %v, want the hard maximum", got)
	}
	for _, bad := range []string{"abc", "-3", ""} {
		settings.values[aiDurableWaitSettingKey+".user.u1"] = bad
		if got := adapter.WaitCap(user); got != 15*time.Second {
			t.Errorf("%q = %v, want the default", bad, got)
		}
	}
	settings.err = errors.New("db down")
	if got := adapter.WaitCap(user); got != 15*time.Second {
		t.Fatalf("unreadable setting = %v", got)
	}
}

func TestAIDurableAdapterUsesTheSessionAPI(t *testing.T) {
	ctx := context.Background()
	sessions := &durableSessionsFake{readiness: session.DurableReadiness{State: session.DurablePreparing, Reason: "r"}, tab: session.TabInfo{ID: "tab-1", Title: "T", Durable: true}}
	adapter := &aiDurableTerminals{sessions: sessions}
	got, err := adapter.WaitDurable(ctx, "s", 3*time.Second)
	if err != nil || got.State != tools.DurableStatePreparing || got.Reason != "r" || sessions.timeouts[0] != 3*time.Second {
		t.Fatalf("wait = %+v err=%v timeouts=%v", got, err, sessions.timeouts)
	}
	sessions.waitErr = errors.New("gone")
	if _, err := adapter.WaitDurable(ctx, "s", 0); err == nil {
		t.Fatal("wait error swallowed")
	}
	created, err := adapter.CreateDurable(ctx, "s", tools.CreateTerminalOptions{Title: "T", Command: "echo hi"})
	if err != nil || !created.Durable || created.TabID != "tab-1" {
		t.Fatalf("durable create = %+v err=%v", created, err)
	}
	if o := sessions.creates[0]; !o.RequireDurable || o.ForceRegular || o.Command != "echo hi" {
		t.Fatalf("durable options = %+v", o)
	}
	sessions.tab.Durable = false
	if _, err := adapter.CreateRegular(ctx, "s", tools.CreateTerminalOptions{}); err != nil {
		t.Fatal(err)
	}
	if o := sessions.creates[1]; !o.ForceRegular || o.RequireDurable {
		t.Fatalf("regular options = %+v", o)
	}
	sessions.createErr = session.ErrDurableUnavailable
	if _, err := adapter.CreateDurable(ctx, "s", tools.CreateTerminalOptions{}); !errors.Is(err, session.ErrDurableUnavailable) {
		t.Fatalf("unavailable error not preserved: %v", err)
	}
}
