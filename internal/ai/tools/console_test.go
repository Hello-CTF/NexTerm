package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

const seededSecret = "S3CR3T-do-not-leak-7f3a"

var consoleScope = Scope{Kind: ScopeKindConsole}

func TestScopeKindValidation(t *testing.T) {
	for name, scope := range map[string]Scope{
		"empty":         {},
		"host bound":    {SessionID: "s", TabID: "t", AssetID: "a", ConnID: "c"},
		"console":       {Kind: ScopeKindConsole},
		"console again": consoleScope,
	} {
		if err := scope.Validate(); err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}
	for name, scope := range map[string]Scope{
		"unknown kind":     {Kind: "global"},
		"console+session":  {Kind: ScopeKindConsole, SessionID: "s"},
		"console+tab":      {Kind: ScopeKindConsole, TabID: "t"},
		"console+asset":    {Kind: ScopeKindConsole, AssetID: "a"},
		"console+database": {Kind: ScopeKindConsole, ConnID: "c"},
	} {
		if err := scope.Validate(); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
	// The kind survives the persisted conversation scope encoding.
	encoded, err := json.Marshal(map[string]any{"scope": consoleScope})
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Scope Scope `json:"scope"`
	}
	if err := json.Unmarshal(encoded, &envelope); err != nil || !envelope.Scope.Console() {
		t.Fatalf("round trip = %+v err=%v", envelope.Scope, err)
	}
	if strings.Contains(string(encoded), "sessionId") {
		t.Fatalf("console scope must carry no target: %s", encoded)
	}
}

// fakeAssets is an in-memory AssetAdmin. The seeded secret lives in a field the
// model-visible views never read.
type fakeAssets struct {
	mu          sync.Mutex
	assets      map[string]*fakeAsset
	credentials map[string]bool
	updates     int
	next        int
	// beforeUpdate runs inside Update before the version check, to simulate a
	// concurrent edit landing between confirmation and execution.
	beforeUpdate func(*fakeAssets)
}

type fakeAsset struct {
	detail AssetDetail
	secret string
}

func newFakeAssets() *fakeAssets {
	return &fakeAssets{
		assets: map[string]*fakeAsset{
			"a1": {detail: AssetDetail{ID: "a1", Kind: "ssh", Name: "web", Host: "10.0.0.1", Port: 22, Username: "root", Tags: []string{"prod"}, CredentialSet: true, Version: 7}, secret: seededSecret},
		},
		credentials: map[string]bool{"cred-1": true},
	}
}

func (f *fakeAssets) Get(_ context.Context, id string) (AssetDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	asset, ok := f.assets[id]
	if !ok {
		return AssetDetail{}, errors.New("The asset does not exist")
	}
	return asset.detail, nil
}

func (f *fakeAssets) Create(_ context.Context, fields AssetFields) (AssetDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	detail := applyAssetFields(AssetDetail{ID: "new-" + string(rune('0'+f.next)), Version: 1}, fields)
	f.assets[detail.ID] = &fakeAsset{detail: detail}
	return detail, nil
}

func (f *fakeAssets) Update(_ context.Context, id string, expected int64, fields AssetFields) (AssetDetail, error) {
	if f.beforeUpdate != nil {
		f.beforeUpdate(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	asset, ok := f.assets[id]
	if !ok {
		return AssetDetail{}, errors.New("The asset does not exist")
	}
	if asset.detail.Version != expected {
		return AssetDetail{}, ErrAssetConflict
	}
	asset.detail = applyAssetFields(asset.detail, fields)
	asset.detail.Version++
	f.updates++
	return asset.detail, nil
}

func (f *fakeAssets) CredentialExists(_ context.Context, id string) (bool, error) {
	return f.credentials[id], nil
}

func (f *fakeAssets) bump(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assets[id].detail.Version++
}

type fakeDurable struct {
	mu        sync.Mutex
	cap       time.Duration
	readiness DurableReadiness
	waitErr   error
	spent     time.Duration // simulated time WaitDurable consumed
	clock     *fakeClock
	timeouts  []time.Duration
	creates   int
	createErr error
	// commands records every startup command written, per kind of terminal.
	durableCommands, regularCommands []string
	regularCreates                   int
	term                             *tabFakeTerminal
}

func (f *fakeDurable) CreateRegular(ctx context.Context, sessionID string, options CreateTerminalOptions) (CreatedTab, error) {
	f.mu.Lock()
	f.regularCreates++
	f.regularCommands = append(f.regularCommands, options.Command)
	f.mu.Unlock()
	return f.term.Create(ctx, sessionID, options)
}

func (f *fakeDurable) WaitCap(context.Context) time.Duration { return f.cap }

func (f *fakeDurable) WaitDurable(_ context.Context, _ string, timeout time.Duration) (DurableReadiness, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.timeouts = append(f.timeouts, timeout)
	f.clock.advance(f.spent)
	return f.readiness, f.waitErr
}

func (f *fakeDurable) CreateDurable(_ context.Context, _ string, options CreateTerminalOptions) (CreatedTab, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	if f.createErr != nil {
		// Like the session layer: nothing is written when durable creation fails.
		return CreatedTab{}, f.createErr
	}
	return CreatedTab{TabID: "tab-durable", Title: options.Title, Durable: true}, nil
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

type consoleHarness struct {
	terminal  *tabFakeTerminal
	assets    *fakeAssets
	durable   *fakeDurable
	clock     *fakeClock
	registry  *Registry
	execution *Execution
}

func newConsoleHarness(t *testing.T, mode guard.Mode) *consoleHarness {
	t.Helper()
	h := &consoleHarness{
		terminal: newTabFake(fakeTab("t1", "s1", "$ ", 1), fakeTab("t2", "s2", "$ ", 1)),
		assets:   newFakeAssets(),
		clock:    &fakeClock{now: time.Unix(1000, 0)},
	}
	h.durable = &fakeDurable{cap: 15 * time.Second, readiness: DurableReadiness{State: DurableStateReady}, clock: h.clock, term: h.terminal}
	h.registry = NewRegistry(Dependencies{
		Terminal: h.terminal, PollInterval: time.Millisecond, Now: h.clock.Now,
		Assets: h.assets, DurableTerminals: h.durable,
		ListAssets: func(context.Context) ([]Asset, error) {
			return []Asset{
				{ID: "a1", Name: "web-1", Kind: "ssh", Host: "10.0.0.1:22", Username: "root", Tags: "prod, eu"},
				{ID: "a2", Name: "db-1", Kind: "ssh", Host: "10.0.0.2", Username: "pg", Tags: "prod"},
				{ID: "a3", Name: "laptop", Kind: "local", Tags: ""},
			}, nil
		},
	})
	h.execution = &Execution{JobID: "job", Registry: h.registry, Scope: consoleScope, Permission: guard.Config{Mode: mode}, Memory: guard.NewMemory()}
	return h
}

func (h *consoleHarness) toolNames(t *testing.T) []string {
	t.Helper()
	return toolNamesOf(t, h.execution)
}

func toolNamesOf(t *testing.T, execution *Execution) []string {
	t.Helper()
	available, err := execution.Tools()
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(available))
	for _, current := range available {
		info, err := current.Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, info.Name)
	}
	return names
}

// invoke runs the call through the same tools node the chat agent uses.
func (h *consoleHarness) invoke(callID, name, args string) ([]*schema.Message, error) {
	return invokeExecution(h.execution, callID, name, args)
}

func invokeExecution(execution *Execution, callID, name, args string) ([]*schema.Message, error) {
	available, err := execution.Tools()
	if err != nil {
		return nil, err
	}
	node, err := compose.NewToolNode(context.Background(), &compose.ToolsNodeConfig{Tools: available, ExecuteSequentially: true})
	if err != nil {
		return nil, err
	}
	message := schema.AssistantMessage("", []schema.ToolCall{{ID: callID, Function: schema.FunctionCall{Name: name, Arguments: args}}})
	return node.Invoke(context.Background(), message)
}

func isInterrupt(err error) bool {
	if err == nil {
		return false
	}
	_, ok := compose.IsInterruptRerunError(err)
	return ok
}

func (h *consoleHarness) run(id, name, args string) Output {
	return h.registry.Execute(context.Background(), "job", consoleScope, p1Call(id, name, args), nil)
}

func TestConsoleScopeEnablesExplicitTargetTools(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	names := h.toolNames(t)
	for _, want := range []string{"list_assets", "asset_get", "asset_create", "asset_update", "terminal_create", "terminal_list", "read_screen", "send_keys", "wait_for"} {
		if !slices.Contains(names, want) {
			t.Errorf("console scope lacks %s (have %v)", want, names)
		}
	}
	// Tools that act on an implicit current host stay off.
	for _, banned := range []string{"exec_commands", "read_file", "write_file", "terminal_rename", "docker_ps"} {
		if slices.Contains(names, banned) {
			t.Errorf("console scope must not offer %s", banned)
		}
	}
}

func TestHostBoundScopesGainNothing(t *testing.T) {
	for name, scope := range map[string]Scope{
		"empty":      {},
		"session":    {SessionID: "s1"},
		"session+tb": {SessionID: "s1", TabID: "t1"},
	} {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.execution.Scope = scope
		names := toolNamesOf(t, h.execution)
		for _, banned := range []string{"asset_get", "asset_create", "asset_update"} {
			if slices.Contains(names, banned) {
				t.Errorf("%s: %s must be console only", name, banned)
			}
		}
		if scope.SessionID == "" && (slices.Contains(names, "terminal_create") || slices.Contains(names, "terminal_list") || slices.Contains(names, "read_screen")) {
			t.Errorf("%s: an empty host-bound scope must not gain terminal tools: %v", name, names)
		}
	}
	// Refused at execution too, not only hidden from the model.
	h := newConsoleHarness(t, guard.FullAccess)
	h.execution.Scope = Scope{SessionID: "s1"}
	for _, name := range []string{"asset_get", "asset_create", "asset_update"} {
		output, err := h.execution.initial(context.Background(), p1Call("x", name, `{"asset_id":"a1","expected_version":7,"kind":"ssh","name":"n"}`))
		if err != nil || output.OK {
			t.Errorf("%s outside the console = %+v err=%v", name, output, err)
		}
	}
	if h.assets.updates != 0 {
		t.Fatal("asset write executed outside the console")
	}
}

func TestConsoleToolsRequireExplicitTargets(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	for _, call := range []struct{ name, args string }{
		{"read_screen", `{}`},
		{"wait_for", `{"pattern":"x"}`},
		{"send_keys", `{"keys":"ls"}`},
		{"terminal_create", `{}`},
		{"terminal_create", `{"asset_id":"a1","session_id":"s1"}`},
	} {
		if output := h.run("c", call.name, call.args); output.OK {
			t.Errorf("%s %s succeeded without an explicit target: %+v", call.name, call.args, output)
		}
	}
	if len(h.terminal.created) != 0 {
		t.Fatal("a tab was created without a target")
	}
	// A handle, a bare tab id and terminal_list across sessions all work.
	if output := h.run("r1", "read_screen", `{"tab_id":"t/t1/s1"}`); !output.OK {
		t.Fatalf("read by handle = %+v", output)
	}
	if output := h.run("r2", "read_screen", `{"tab_id":"t2"}`); !output.OK {
		t.Fatalf("read by tab id = %+v", output)
	}
	list := h.run("l", "terminal_list", `{}`)
	if !list.OK || !strings.Contains(list.Text, "t/t1/s1") || !strings.Contains(list.Text, "t/t2/s2") || strings.Contains(list.Text, "outside_scope") {
		t.Fatalf("console terminal_list = %+v", list)
	}
	filtered := h.run("l2", "terminal_list", `{"session_id":"s2"}`)
	if !filtered.OK || strings.Contains(filtered.Text, "t/t1/s1") || !strings.Contains(filtered.Text, "t/t2/s2") {
		t.Fatalf("session filter = %+v", filtered)
	}
	// A stale or replaced handle is refused with its own error, never retargeted.
	if output := h.run("r3", "read_screen", `{"tab_id":"t/t1/s2"}`); output.OK || !strings.Contains(output.Text, ErrTerminalReplaced.Error()) {
		t.Fatalf("replaced handle = %+v", output)
	}
	if output := h.run("r4", "read_screen", `{"tab_id":"t/nope/s1"}`); output.OK {
		t.Fatalf("unknown handle = %+v", output)
	}
	// session_id is a console argument: a host-bound scope may only repeat its own.
	bound := h.registry.Execute(context.Background(), "job", Scope{SessionID: "s1", TabID: "t1"}, p1Call("b", "terminal_create", `{"session_id":"s2"}`), nil)
	if bound.OK {
		t.Fatalf("host-bound scope reached another session: %+v", bound)
	}
	same := h.registry.Execute(context.Background(), "job", Scope{SessionID: "s1", TabID: "t1"}, p1Call("b2", "terminal_create", `{"session_id":"s1"}`), nil)
	if !same.OK {
		t.Fatalf("repeating the own session = %+v", same)
	}
}

func TestConsoleExplicitTargetsAlwaysAsk(t *testing.T) {
	// Even with a remembered process approval and silent mode, a console call
	// is confirmed for its own target; read-only and unattended deny it.
	for _, mode := range []guard.Mode{guard.ReadWrite, guard.Silent, guard.FullAccess} {
		h := newConsoleHarness(t, mode)
		h.execution.Memory.Add(guard.KindProcess)
		_, err := h.invoke("c1", "terminal_create", `{"session_id":"s1"}`)
		if !isInterrupt(err) {
			t.Errorf("%s: terminal_create(session_id) did not ask: %v", mode, err)
		}
		_, err = h.invoke("c2", "terminal_create", `{"asset_id":"a1"}`)
		if !isInterrupt(err) {
			t.Errorf("%s: terminal_create(asset_id) did not ask: %v", mode, err)
		}
		_, err = h.invoke("c3", "send_keys", `{"keys":"touch x","enter":true,"tab_id":"t/t1/s1"}`)
		if !isInterrupt(err) {
			t.Errorf("%s: send_keys did not ask: %v", mode, err)
		}
		if len(h.terminal.created) != 0 || h.terminal.writeCount("t1") != 0 {
			t.Errorf("%s: side effect before confirmation", mode)
		}
	}
	for _, mode := range []guard.Mode{guard.ReadOnly, guard.Unattended} {
		h := newConsoleHarness(t, mode)
		for _, call := range []struct{ name, args string }{
			{"terminal_create", `{"session_id":"s1"}`},
			{"terminal_create", `{"asset_id":"a1"}`},
			{"send_keys", `{"keys":"touch x","enter":true,"tab_id":"t/t1/s1"}`},
		} {
			output, err := h.execution.initial(context.Background(), p1Call("d", call.name, call.args))
			if err != nil || output.OK || !strings.Contains(output.Text, "Denied by permission policy") {
				t.Errorf("%s: %s = %+v err=%v", mode, call.name, output, err)
			}
		}
	}
}

func TestListAssetsFilters(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	cases := map[string]struct {
		args string
		want []string
		not  []string
	}{
		"all":        {`{}`, []string{"web-1", "db-1", "laptop"}, nil},
		"query name": {`{"query":"WEB"}`, []string{"web-1"}, []string{"db-1", "laptop"}},
		"query host": {`{"query":"10.0.0.2"}`, []string{"db-1"}, []string{"web-1"}},
		"tags":       {`{"tags":["prod","EU"]}`, []string{"web-1"}, []string{"db-1"}},
		"kind":       {`{"kind":"local"}`, []string{"laptop"}, []string{"web-1"}},
		"limit":      {`{"limit":1}`, []string{"web-1", "3 matching assets in total"}, []string{"db-1"}},
	}
	for name, tc := range cases {
		output := h.run("la", "list_assets", tc.args)
		if !output.OK {
			t.Fatalf("%s: %+v", name, output)
		}
		for _, want := range tc.want {
			if !strings.Contains(output.Text, want) {
				t.Errorf("%s: missing %q in %q", name, want, output.Text)
			}
		}
		for _, not := range tc.not {
			if strings.Contains(output.Text, not) {
				t.Errorf("%s: unexpected %q in %q", name, not, output.Text)
			}
		}
	}
	if output := h.run("lb", "list_assets", `{"query":"zzz"}`); !output.OK || !strings.Contains(output.Text, "No matching assets") {
		t.Fatalf("no match = %+v", output)
	}
	if output := h.run("lc", "list_assets", `{"limit":501}`); output.OK {
		t.Fatalf("limit above the maximum accepted: %+v", output)
	}
}

func TestAssetToolsNeverLeakCredentials(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	var outputs []string
	get := h.run("g", "asset_get", `{"asset_id":"a1"}`)
	if !get.OK || !strings.Contains(get.Text, "credential: set") || !strings.Contains(get.Text, "version: 7") {
		t.Fatalf("asset_get = %+v", get)
	}
	outputs = append(outputs, get.Text)
	create := h.run("c", "asset_create", `{"kind":"ssh","name":"new","host":"h","credential_ref":"cred-1"}`)
	if !create.OK {
		t.Fatalf("asset_create = %+v", create)
	}
	outputs = append(outputs, create.Text)
	update := h.run("u", "asset_update", `{"asset_id":"a1","expected_version":7,"name":"web2","credential_ref":"cred-1"}`)
	if !update.OK {
		t.Fatalf("asset_update = %+v", update)
	}
	outputs = append(outputs, update.Text)
	for _, call := range []Call{p1Call("p1", "asset_update", `{"asset_id":"a1","expected_version":8,"tags":["x"]}`), p1Call("p2", "asset_create", `{"kind":"ssh","name":"n","credential_ref":"cred-1"}`)} {
		preparation, err := h.registry.Prepare(context.Background(), "job", consoleScope, call)
		if err != nil || preparation.Preview == nil {
			t.Fatalf("prepare %s: %+v %v", call.Name, preparation, err)
		}
		outputs = append(outputs, preparation.Preview.Before, preparation.Preview.After, preparation.Preview.Path)
	}
	outputs = append(outputs, h.run("l", "list_assets", `{}`).Text)
	for _, text := range outputs {
		if strings.Contains(text, seededSecret) {
			t.Fatalf("credential value leaked: %q", text)
		}
	}
	// Secret-looking arguments are rejected outright: the schema has no field for them.
	for _, args := range []string{
		`{"kind":"ssh","name":"n","password":"` + seededSecret + `"}`,
		`{"asset_id":"a1","expected_version":8,"private_key":"` + seededSecret + `"}`,
	} {
		name := "asset_create"
		if strings.Contains(args, "asset_id") {
			name = "asset_update"
		}
		output, err := h.execution.initial(context.Background(), p1Call("s", name, args))
		if err != nil || output.OK {
			t.Fatalf("%s accepted a secret argument: %+v err=%v", name, output, err)
		}
	}
	// credential_ref must name an existing vault credential.
	if output := h.run("bad", "asset_update", `{"asset_id":"a1","expected_version":8,"credential_ref":"someone-elses"}`); output.OK {
		t.Fatalf("unknown credential accepted: %+v", output)
	}
}

func TestAssetUpdateCompareAndSwap(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	// A stale token fails while preparing the confirmation, before the user is asked.
	output, err := h.execution.initial(context.Background(), p1Call("stale", "asset_update", `{"asset_id":"a1","expected_version":3,"name":"x"}`))
	if err != nil || output.OK || !strings.Contains(output.Text, ErrAssetConflict.Error()) {
		t.Fatalf("stale token = %+v err=%v", output, err)
	}
	// The asset changing after the confirmation was shown is a conflict at execution.
	h.assets.beforeUpdate = func(f *fakeAssets) {
		f.beforeUpdate = nil
		f.bump("a1")
	}
	conflict := h.run("race", "asset_update", `{"asset_id":"a1","expected_version":7,"name":"x"}`)
	if conflict.OK || !strings.Contains(conflict.Text, ErrAssetConflict.Error()) {
		t.Fatalf("raced update = %+v", conflict)
	}
	if h.assets.updates != 0 || h.assets.assets["a1"].detail.Name != "web" {
		t.Fatal("conflicting update wrote the asset")
	}
	if output := h.run("noop", "asset_update", `{"asset_id":"a1","expected_version":8}`); output.OK {
		// An empty patch is rejected while preparing; execution of an empty patch
		// would be a no-op, never a silent success claim.
		_, prepareErr := h.registry.Prepare(context.Background(), "job", consoleScope, p1Call("noop", "asset_update", `{"asset_id":"a1","expected_version":8}`))
		if prepareErr == nil {
			t.Fatal("empty patch passed preparation")
		}
	}
}

func TestAssetWritesAskInEveryInteractiveModeAndDenyOtherwise(t *testing.T) {
	calls := []struct{ name, args string }{
		{"asset_create", `{"kind":"ssh","name":"n","host":"h"}`},
		{"asset_update", `{"asset_id":"a1","expected_version":7,"name":"x"}`},
	}
	for _, mode := range []guard.Mode{guard.ReadWrite, guard.Silent, guard.FullAccess} {
		h := newConsoleHarness(t, mode)
		for _, call := range calls {
			if _, err := h.invoke("id-"+call.name, call.name, call.args); !isInterrupt(err) {
				t.Errorf("%s in %s did not ask: %v", call.name, mode, err)
			}
		}
		if h.assets.updates != 0 || len(h.assets.assets) != 1 {
			t.Errorf("%s: asset written without confirmation", mode)
		}
	}
	for _, mode := range []guard.Mode{guard.ReadOnly, guard.Unattended} {
		h := newConsoleHarness(t, mode)
		for _, call := range calls {
			output, err := h.execution.initial(context.Background(), p1Call("id-"+call.name, call.name, call.args))
			if err != nil || output.OK || !strings.Contains(output.Text, "Denied by permission policy") {
				t.Errorf("%s in %s = %+v err=%v", call.name, mode, output, err)
			}
		}
		if h.assets.updates != 0 || len(h.assets.assets) != 1 {
			t.Errorf("%s: asset written while denied", mode)
		}
	}
	// Plan mode is read-only: the write tools are neither offered nor runnable.
	if PlanAllowed("asset_create") || PlanAllowed("asset_update") || !PlanAllowed("asset_get") {
		t.Fatal("plan mode classification of the asset tools is wrong")
	}
}

func TestAssetUpdateConfirmationShowsDiffAndOffersNoRememberedApproval(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	preparation, err := h.registry.Prepare(context.Background(), "job", consoleScope, p1Call("p", "asset_update", `{"asset_id":"a1","expected_version":7,"name":"web2","tags":["prod","eu"],"credential_ref":"cred-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	before, after := preparation.Preview.Before, preparation.Preview.After
	for _, want := range []string{"name: web\n", "tags: prod\n"} {
		if !strings.Contains(before+"\n", want) {
			t.Errorf("before lacks %q:\n%s", want, before)
		}
	}
	for _, want := range []string{"name: web2\n", "tags: prod, eu\n", "vault credential cred-1"} {
		if !strings.Contains(after+"\n", want) {
			t.Errorf("after lacks %q:\n%s", want, after)
		}
	}
	ruling := guard.ClassifyTool("asset_update", json.RawMessage(`{"asset_id":"a1"}`), guard.Config{})
	if guard.Rememberable(ruling) || guard.SessionScope(ruling) != "" {
		t.Fatalf("asset writes must not be rememberable: %+v", ruling)
	}
	memory := guard.NewMemory()
	memory.Remember(ruling)
	if memory.Covers(ruling) || memory.Contains(guard.KindAssetWrite) {
		t.Fatal("a session approval covers asset writes")
	}
	if got := guard.Decide(guard.Config{Mode: guard.ReadWrite}, ruling, memory); got.Action != guard.ActionAsk {
		t.Fatalf("second asset write after a session approval = %v", got.Action)
	}
}

func TestTerminalCreateDurableModes(t *testing.T) {
	type expectation struct {
		ok         bool
		durable    bool
		fallback   string
		creates    int // durable creations
		regular    int // regular creations
		timeoutMS  int64
		timeoutSet bool
	}
	cases := map[string]struct {
		args      string
		readiness DurableReadiness
		spent     time.Duration
		want      expectation
	}{
		"ready prefer": {`{"session_id":"s1"}`, DurableReadiness{State: DurableStateReady}, 2 * time.Second,
			expectation{ok: true, durable: true, creates: 1, timeoutMS: 15000, timeoutSet: true}},
		"ready require": {`{"session_id":"s1","durable":"require"}`, DurableReadiness{State: DurableStateReady}, 0,
			expectation{ok: true, durable: true, creates: 1, timeoutMS: 15000, timeoutSet: true}},
		"disabled prefer falls back with reason": {`{"session_id":"s1"}`, DurableReadiness{State: DurableStateDisabled}, 0,
			expectation{ok: true, fallback: "uses a temporary terminal", regular: 1, timeoutMS: 15000, timeoutSet: true}},
		"unavailable prefer keeps the reason": {`{"session_id":"s1"}`, DurableReadiness{State: DurableStateUnavailable, Reason: "This environment has no persistent terminal component"}, 0,
			expectation{ok: true, fallback: "This environment has no persistent terminal component", regular: 1, timeoutMS: 15000, timeoutSet: true}},
		"unavailable require fails": {`{"session_id":"s1","durable":"require"}`, DurableReadiness{State: DurableStateUnavailable, Reason: "The session is not connected"}, 0,
			expectation{ok: false, timeoutMS: 15000, timeoutSet: true}},
		"timeout prefer falls back": {`{"session_id":"s1"}`, DurableReadiness{State: DurableStatePreparing}, 15 * time.Second,
			expectation{ok: true, fallback: "Timed out", regular: 1, timeoutMS: 15000, timeoutSet: true}},
		"timeout require fails": {`{"session_id":"s1","durable":"require"}`, DurableReadiness{State: DurableStatePreparing}, 15 * time.Second,
			expectation{ok: false, timeoutMS: 15000, timeoutSet: true}},
		"shorter wait honored": {`{"session_id":"s1","durable_wait_ms":5000}`, DurableReadiness{State: DurableStateReady}, 0,
			expectation{ok: true, durable: true, creates: 1, timeoutMS: 5000, timeoutSet: true}},
		"wait capped by the setting": {`{"session_id":"s1","durable_wait_ms":600000}`, DurableReadiness{State: DurableStateReady}, 0,
			expectation{ok: true, durable: true, creates: 1, timeoutMS: 15000, timeoutSet: true}},
		"zero does not wait": {`{"session_id":"s1","durable_wait_ms":0}`, DurableReadiness{State: DurableStatePreparing}, 0,
			expectation{ok: true, fallback: "Timed out", regular: 1, timeoutMS: 0, timeoutSet: true}},
		"off skips durable": {`{"session_id":"s1","durable":"off"}`, DurableReadiness{State: DurableStateReady}, 0,
			expectation{ok: true, regular: 1}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newConsoleHarness(t, guard.ReadWrite)
			h.durable.readiness, h.durable.spent = tc.readiness, tc.spent
			output := h.run("c", "terminal_create", tc.args)
			if output.OK != tc.want.ok {
				t.Fatalf("ok = %v, want %v: %+v", output.OK, tc.want.ok, output)
			}
			if got := h.durable.creates; got != tc.want.creates {
				t.Errorf("durable creates = %d, want %d", got, tc.want.creates)
			}
			if got := len(h.terminal.created); got != tc.want.regular {
				t.Errorf("regular creates = %d, want %d", got, tc.want.regular)
			}
			if tc.want.timeoutSet != (len(h.durable.timeouts) == 1) {
				t.Fatalf("wait calls = %v", h.durable.timeouts)
			}
			if tc.want.timeoutSet && h.durable.timeouts[0] != time.Duration(tc.want.timeoutMS)*time.Millisecond {
				t.Errorf("wait budget = %v, want %dms", h.durable.timeouts[0], tc.want.timeoutMS)
			}
			if !tc.want.ok {
				if h.durable.creates != 0 || len(h.terminal.created) != 0 {
					t.Error("a failed require created a tab")
				}
				return
			}
			if tc.want.durable {
				if !strings.Contains(output.Text, "durable=true (Persistent terminal)") || strings.Contains(output.Text, "fallback_reason") {
					t.Errorf("durable result text = %q", output.Text)
				}
			} else if tc.args != `{"session_id":"s1","durable":"off"}` {
				if !strings.Contains(output.Text, "durable=false (Temporary terminal)") || !strings.Contains(output.Text, "fallback_reason=") || !strings.Contains(output.Text, tc.want.fallback) {
					t.Errorf("fallback result text = %q", output.Text)
				}
			}
			wantWaited := tc.spent.Milliseconds()
			if tc.want.timeoutSet && !strings.Contains(output.Text, "waited_ms="+itoa(wantWaited)) {
				t.Errorf("waited_ms missing or wrong (want %d): %q", wantWaited, output.Text)
			}
		})
	}
}

type localKindTerminal struct{ *tabFakeTerminal }

func (localKindTerminal) SessionAssetKind(_ context.Context, sessionID string) (string, error) {
	if sessionID == "s1" {
		return session.KindLocal, nil
	}
	return session.KindSSH, nil
}

// A scheduled or subagent run must reach its work: the wait for the component of this computer takes a small part of its time.
func TestTerminalCreateLimitsTheWaitOfUnattendedRuns(t *testing.T) {
	const cap = 15 * time.Second
	cases := map[string]struct {
		unattended bool
		runLimit   time.Duration
		session    string
		mode       string
		want       time.Duration
	}{
		"attended":                  {session: "s1", want: cap},
		"scheduled":                 {unattended: true, runLimit: time.Minute, session: "s1", want: 3 * time.Second},
		"scheduled, short limit":    {unattended: true, runLimit: 10 * time.Second, session: "s1", want: time.Second},
		"event without a limit":     {unattended: true, session: "s1", want: 3 * time.Second},
		"subagent":                  {runLimit: 10 * time.Second, session: "s1", want: time.Second},
		"persistent required":       {unattended: true, runLimit: time.Minute, session: "s1", mode: DurableModeRequire, want: cap},
		"remote host keeps its own": {unattended: true, runLimit: time.Minute, session: "s2", want: cap},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newConsoleHarness(t, guard.ReadWrite)
			start := time.Now()
			h.clock.now = start
			h.registry.deps.Terminal = localKindTerminal{h.terminal}
			h.durable.readiness = DurableReadiness{State: DurableStatePreparing}
			h.durable.spent = tc.want
			ctx := t.Context()
			if tc.runLimit > 0 {
				limited, cancel := context.WithDeadline(ctx, start.Add(tc.runLimit))
				defer cancel()
				ctx = limited
			}
			if tc.unattended {
				// The runner detaches the job from the context that started it.
				ctx = context.WithoutCancel(guard.WithUnattended(ctx))
			}
			mode := tc.mode
			if mode == "" {
				mode = DurableModePrefer
			}
			result, err := h.registry.createWithDurable(ctx, h.terminal, tc.session, CreateTerminalOptions{}, mode, nil)
			if len(h.durable.timeouts) != 1 || h.durable.timeouts[0] != tc.want {
				t.Fatalf("wait = %v, want %v", h.durable.timeouts, tc.want)
			}
			if mode == DurableModeRequire {
				if err == nil {
					t.Fatal("a required persistent terminal fell back")
				}
				return
			}
			if err != nil || result.created.Durable || !strings.Contains(durableSummary(result), "fallback_reason=\"Timed out waiting") {
				t.Fatalf("result = %+v (%s), err = %v; want a temporary terminal with its reason", result, durableSummary(result), err)
			}
		})
	}
}

func itoa(value int64) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestTerminalCreateDurableEdgeCases(t *testing.T) {
	t.Run("require with no durable service never creates", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.registry.deps.DurableTerminals = nil
		if output := h.run("c", "terminal_create", `{"session_id":"s1","durable":"require"}`); output.OK || len(h.terminal.created) != 0 {
			t.Fatalf("require without a service = %+v created=%v", output, h.terminal.created)
		}
	})
	t.Run("prefer with no durable service keeps the plain create", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.registry.deps.DurableTerminals = nil
		output := h.run("c", "terminal_create", `{"session_id":"s1"}`)
		if !output.OK || len(h.terminal.created) != 1 || strings.Contains(output.Text, "durable=") {
			t.Fatalf("plain create = %+v", output)
		}
	})
	t.Run("a failed durable create is never silently regular under require", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.durable.createErr = fmt.Errorf("helper vanished: %w", session.ErrDurableUnavailable)
		if output := h.run("c", "terminal_create", `{"session_id":"s1","durable":"require"}`); output.OK || len(h.terminal.created) != 0 {
			t.Fatalf("require after a failed durable create = %+v", output)
		}
		output := h.run("c2", "terminal_create", `{"session_id":"s1"}`)
		if !output.OK || !strings.Contains(output.Text, "helper vanished") || !strings.Contains(output.Text, "durable=false") {
			t.Fatalf("prefer after a failed durable create must say why: %+v", output)
		}
	})
	t.Run("the real tab decides the reported kind", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.terminal.createResult = CreatedTab{TabID: "tab-x", Durable: true}
		output := h.run("c", "terminal_create", `{"session_id":"s1","durable":"off"}`)
		if !output.OK || !strings.Contains(output.Text, "durable=true") || !strings.Contains(output.Text, "durable=off") {
			t.Fatalf("off that still produced a durable tab must say so: %+v", output)
		}
	})
	t.Run("invalid arguments", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		for _, args := range []string{`{"session_id":"s1","durable":"sometimes"}`, `{"session_id":"s1","durable_wait_ms":-1}`} {
			if output := h.registry.Execute(context.Background(), "job", consoleScope, p1Call("c", "terminal_create", args), nil); output.OK {
				t.Errorf("%s accepted", args)
			}
		}
	})
	t.Run("a cancelled run does not fall back", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := h.registry.createWithDurable(ctx, h.terminal, "s1", CreateTerminalOptions{}, DurableModePrefer, nil)
		if err == nil || len(h.terminal.created) != 0 {
			t.Fatalf("cancelled create = %v created=%v", err, h.terminal.created)
		}
	})
}

func TestTerminalCreateWithCommandRunsItExactlyOnce(t *testing.T) {
	args := func(mode string) string {
		return `{"session_id":"s1","command":"deploy.sh","durable":"` + mode + `"}`
	}
	t.Run("prefer falls back and the command goes to the regular tab only", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.durable.createErr = fmt.Errorf("no helper: %w", session.ErrDurableUnavailable)
		output := h.run("c", "terminal_create", args("prefer"))
		if !output.OK || h.durable.regularCreates != 1 || len(h.durable.regularCommands) != 1 || h.durable.regularCommands[0] != "deploy.sh" || h.durable.durableCommands != nil {
			t.Fatalf("prefer = %+v regular=%v", output, h.durable.regularCommands)
		}
		if !strings.Contains(output.Text, "fallback_reason=") || !strings.Contains(output.Text, "waited_ms=") {
			t.Fatalf("result text = %q", output.Text)
		}
	})
	t.Run("require writes nothing and creates no tab", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.durable.createErr = fmt.Errorf("no helper: %w", session.ErrDurableUnavailable)
		output := h.run("c", "terminal_create", args("require"))
		if output.OK || h.durable.regularCreates != 0 || len(h.terminal.created) != 0 {
			t.Fatalf("require = %+v", output)
		}
	})
	t.Run("a create failure that is not unavailability is never retried", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		h.durable.createErr = errors.New("write to channel failed")
		if output := h.run("c", "terminal_create", args("prefer")); output.OK || h.durable.regularCreates != 0 {
			t.Fatalf("prefer retried a possibly-run command: %+v", output)
		}
	})
	t.Run("off uses the forced regular create", func(t *testing.T) {
		h := newConsoleHarness(t, guard.ReadWrite)
		if output := h.run("c", "terminal_create", args("off")); !output.OK || h.durable.regularCreates != 1 || h.durable.creates != 0 || len(h.durable.timeouts) != 0 {
			t.Fatalf("off = %+v", output)
		}
	})
}

func TestAssetUpdateRejectsBuiltinBeforeConfirmation(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	h.assets.assets["a1"].detail.Builtin = true
	output, err := h.execution.initial(context.Background(), p1Call("b", "asset_update", `{"asset_id":"a1","expected_version":7,"name":"x"}`))
	if err != nil || output.OK || !strings.Contains(output.Text, "Built-in assets") {
		t.Fatalf("builtin update = %+v err=%v", output, err)
	}
}
