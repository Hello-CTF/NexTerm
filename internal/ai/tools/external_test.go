package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
)

func externalNames(t *testing.T, execution *Execution) []string {
	t.Helper()
	schemas, err := execution.ExternalSchemas(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(schemas))
	for _, schema := range schemas {
		if schema.Parameters["type"] != "object" {
			t.Errorf("%s parameters are not an object schema: %v", schema.Name, schema.Parameters)
		}
		names = append(names, schema.Name)
	}
	return names
}

func TestExternalSchemasLeaveOutConversationTools(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	h.registry.deps.DurableOutcomes = nil
	names := externalNames(t, h.execution)
	for _, want := range []string{"list_assets", "asset_get", "asset_create", "terminal_create", "terminal_list", "read_screen", "send_keys", "wait_for"} {
		if !slices.Contains(names, want) {
			t.Errorf("external tools lack %s (have %v)", want, names)
		}
	}
	for _, banned := range []string{"ask_user", "todo_write", "exit_plan_mode", "operation_result", ReminderTool, ScheduleJobTool, ListScheduledJobsTool, CancelScheduledJobTool, SubscribeTool} {
		if slices.Contains(names, banned) {
			t.Errorf("external tools must not offer %s", banned)
		}
		if !ExternalToolExcluded(banned) {
			t.Errorf("%s is not marked conversation-only", banned)
		}
	}
	output, err := h.execution.InvokeExternal(context.Background(), "call-1", "ask_user", json.RawMessage(`{"question":"?"}`), nil)
	if err != nil || output.OK {
		t.Fatalf("ask_user over an external call = %+v, %v; want a failed result", output, err)
	}
}

func TestInvokeExternalAsksBeforeWritingAndHonorsTheAnswer(t *testing.T) {
	args := json.RawMessage(`{"kind":"ssh","name":"new","host":"10.0.0.9"}`)
	for _, test := range []struct {
		name     string
		decision string
		created  bool
	}{
		{name: "allow", decision: "allow", created: true},
		{name: "deny", decision: "deny"},
		{name: "session grant is treated as deny", decision: "allow_session"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newConsoleHarness(t, guard.ReadWrite)
			var asked []Interaction
			output, err := h.execution.InvokeExternal(context.Background(), "call-1", "asset_create", args, func(_ context.Context, info Interaction) (hitl.ResumeValue, error) {
				asked = append(asked, info)
				return hitl.ResumeValue{Decision: test.decision}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(asked) != 1 || asked[0].Tool != "asset_create" || asked[0].Kind != "confirm" {
				t.Fatalf("confirmations = %+v", asked)
			}
			h.assets.mu.Lock()
			created := len(h.assets.assets) == 2
			h.assets.mu.Unlock()
			if created != test.created || output.OK != test.created {
				t.Fatalf("output = %+v, created = %v; want created %v", output, created, test.created)
			}
		})
	}
}

func TestInvokeExternalDecideErrorRunsNothing(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	output, err := h.execution.InvokeExternal(context.Background(), "call-1", "asset_create", json.RawMessage(`{"kind":"ssh","name":"new","host":"10.0.0.9"}`), func(context.Context, Interaction) (hitl.ResumeValue, error) {
		return hitl.ResumeValue{}, errors.New("no answer")
	})
	if err != nil || output.OK {
		t.Fatalf("output = %+v, %v", output, err)
	}
	h.assets.mu.Lock()
	defer h.assets.mu.Unlock()
	if len(h.assets.assets) != 1 {
		t.Fatalf("an unanswered confirmation created an asset: %v", h.assets.assets)
	}
}

func TestInvokeExternalReadOnlyModeDeniesWithoutAsking(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadOnly)
	output, err := h.execution.InvokeExternal(context.Background(), "call-1", "asset_create", json.RawMessage(`{"kind":"ssh","name":"new","host":"10.0.0.9"}`), func(context.Context, Interaction) (hitl.ResumeValue, error) {
		t.Fatal("read-only mode asked for a confirmation")
		return hitl.ResumeValue{}, nil
	})
	if err != nil || output.OK {
		t.Fatalf("output = %+v, %v", output, err)
	}
	output, err = h.execution.InvokeExternal(context.Background(), "call-2", "list_assets", nil, nil)
	if err != nil || !output.OK {
		t.Fatalf("list_assets = %+v, %v", output, err)
	}
}

func TestExternalTargetScopeTakesTheTargetOutOfTheArguments(t *testing.T) {
	scope, args, err := ExternalTargetScope("read_file", json.RawMessage(`{"session_id":" s1 ","path":"/etc/hosts"}`))
	if err != nil || scope != (Scope{SessionID: "s1"}) || string(args) != `{"path":"/etc/hosts"}` {
		t.Fatalf("read_file = %+v %s %v", scope, args, err)
	}
	scope, args, err = ExternalTargetScope("db_query", json.RawMessage(`{"conn_id":"c1","sql":"select 1"}`))
	if err != nil || scope != (Scope{ConnID: "c1"}) || string(args) != `{"sql":"select 1"}` {
		t.Fatalf("db_query = %+v %s %v", scope, args, err)
	}
	// A tab target is also the tool's own argument.
	scope, args, err = ExternalTargetScope("terminal_rename", json.RawMessage(`{"tab_id":"tab-1","name":"x"}`))
	if err != nil || scope != (Scope{TabID: "tab-1"}) || !json.Valid(args) || !strings.Contains(string(args), `"tab_id":"tab-1"`) {
		t.Fatalf("terminal_rename = %+v %s %v", scope, args, err)
	}
	for _, bad := range []string{`{}`, `{"session_id":""}`, `{"session_id":5}`, `[]`} {
		if _, _, err := ExternalTargetScope("exec_commands", json.RawMessage(bad)); err == nil {
			t.Errorf("exec_commands accepted %s", bad)
		}
	}
	if _, ok := ExternalTargetOf("list_assets"); ok {
		t.Error("list_assets has no target")
	}
}

func TestExternalTargetedSchemasRequireTheTarget(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	h.registry.deps.DockerPS = func(context.Context, string) ([]Container, error) { return nil, nil }
	h.registry.deps.DockerAct = func(context.Context, string, string, string) error { return nil }
	execution := &Execution{Registry: h.registry, Scope: Scope{SessionID: "x", TabID: "x", ConnID: "x"}, Memory: guard.NewMemory()}
	schemas, err := execution.ExternalTargetedSchemas(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]Schema{}
	for _, schema := range schemas {
		found[schema.Name] = schema
		if _, ok := ExternalTargetOf(schema.Name); !ok {
			t.Errorf("%s is listed without a target", schema.Name)
		}
	}
	control, ok := found["docker_control"]
	if !ok {
		t.Fatalf("docker_control missing: %v", schemas)
	}
	required, _ := control.Parameters["required"].([]string)
	if !slices.Contains(required, "session_id") || !slices.Contains(required, "container_id") || !slices.Contains(required, "action") {
		t.Fatalf("docker_control required = %v", control.Parameters["required"])
	}
	if properties, _ := control.Parameters["properties"].(map[string]any); properties["session_id"] == nil || properties["container_id"] == nil {
		t.Fatalf("docker_control properties = %v", control.Parameters["properties"])
	}
}

// The kube_* tools name their cluster with asset_id, so external clients reach them as console tools.
func TestExternalSchemasOfferKubeReadToolsWithAReader(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	h.registry.deps.Kube = &fakeKube{}
	names := externalNames(t, h.execution)
	for _, want := range []string{"kube_list", "kube_get", "kube_describe", "kube_logs", "kube_events", "kube_helm_releases", "kube_helm_release"} {
		if !slices.Contains(names, want) {
			t.Errorf("external tools lack %s (have %v)", want, names)
		}
		if _, targeted := ExternalTargetOf(want); targeted {
			t.Errorf("%s needs no session or connection target", want)
		}
	}
}
