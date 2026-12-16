package guard

import (
	"encoding/json"
	"testing"
)

func classifyToolForTest(name, args string) Ruling {
	return ClassifyTool(name, json.RawMessage(args), Config{Mode: ReadWrite})
}

func TestSendKeysUsesActualSubmitBehavior(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args string
		risk Risk
	}{
		{`{"keys":"sudo reboot<enter>","enter":false}`, Danger},
		{`{"keys":"rm -rf -- /\n","enter":false}`, Forbidden},
		{`{"keys":"systemctl restart x<ctrl+m>"}`, NeedsConfirm},
		{`{"keys":"","enter":true}`, NeedsConfirm},
		{`{"keys":"y","enter":false}`, Safe},
		{`{"keys":"<ctrl+c>","enter":false}`, NeedsConfirm},
		{`{"keys":"ls","enter":true}`, Safe},
	}
	for _, test := range tests {
		if got := classifyToolForTest("send_keys", test.args); got.Risk != test.risk {
			t.Errorf("%s: got %v, want %s", test.args, got, test.risk)
		}
	}
}

func TestRegisteredToolGuardCoverage(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"read_file", "list_dir", "find_files", "grep_files", "read_screen", "wait_for", "list_assets", "docker_ps", "docker_logs", "db_list_tables", "db_describe", "redis_scan", "kube_list", "kube_get", "kube_describe", "kube_logs", "kube_events", "kube_helm_releases", "kube_helm_release", "ask_user", "todo_write", "exit_plan_mode", "notify", "terminal_rename"} {
		if got := classifyToolForTest(name, `{}`); got.Risk != Safe {
			t.Errorf("%s: got %v", name, got)
		}
	}
	if got := classifyToolForTest("docker_exec", `{"container_id":"c","cmd":"rm -rf /"}`); got.Risk != Forbidden {
		t.Fatalf("nested Docker command: %v", got)
	}
	if got := classifyToolForTest("db_query", `{"sql":"SELECT 1; DROP DATABASE x"}`); got.Risk != Forbidden {
		t.Fatalf("multi-statement SQL: %v", got)
	}
}

func TestTerminalCreateGuardCoverage(t *testing.T) {
	t.Parallel()
	ruling := classifyToolForTest("terminal_create", `{}`)
	if ruling.Risk != NeedsConfirm || ruling.Kind != KindProcess {
		t.Fatalf("bare create ruling = %+v", ruling)
	}
	if got := classifyToolForTest("terminal_create", `{"command":"ls -la"}`); got.Risk != NeedsConfirm {
		t.Fatalf("read-only startup command: got %v", got)
	}
	if got := classifyToolForTest("terminal_create", `{"command":"rm -rf -- /"}`); got.Risk != Forbidden {
		t.Fatalf("destructive startup command: got %v", got)
	}
}

func TestCustomDangerRuleCoversFixedToolsWithoutDowngradingForbidden(t *testing.T) {
	t.Parallel()
	config := Config{Mode: Silent, DangerRules: []string{"prod-secret"}}
	if got := ClassifyTool("docker_logs", json.RawMessage(`{"container_id":"prod-secret"}`), config); got.Risk != Danger {
		t.Fatalf("fixed tool custom danger: %v", got)
	}
	if got := ClassifyTool("docker_exec", json.RawMessage(`{"container_id":"c","cmd":"rm -rf / # prod-secret"}`), config); got.Risk != Forbidden {
		t.Fatalf("custom danger downgraded forbidden: %v", got)
	}
}

func TestSendReminderNeedsConfirmation(t *testing.T) {
	t.Parallel()
	ruling := classifyToolForTest("send_reminder", `{"message":"重启后检查服务","delay_minutes":30}`)
	if ruling.Risk != NeedsConfirm || ruling.Kind != KindSchedule {
		t.Fatalf("ruling = %+v", ruling)
	}
	if decision := Decide(Config{Mode: Unattended}, ruling, nil); decision.Action != ActionDeny {
		t.Fatalf("unattended decision = %+v, want deny", decision)
	}
	if decision := Decide(Config{Mode: ReadOnly}, ruling, nil); decision.Action != ActionDeny {
		t.Fatalf("read-only decision = %+v, want deny", decision)
	}
	if decision := Decide(Config{Mode: ReadWrite}, ruling, nil); decision.Action != ActionAsk {
		t.Fatalf("read-write decision = %+v, want ask", decision)
	}
	remembered := NewMemory()
	remembered.Add(KindSchedule)
	if decision := Decide(Config{Mode: ReadWrite}, ruling, remembered); decision.Action != ActionAllow {
		t.Fatalf("remembered decision = %+v, want allow", decision)
	}
	config := Config{Mode: Silent, DangerRules: []string{"密码"}}
	if got := ClassifyTool("send_reminder", json.RawMessage(`{"message":"密码是 hunter2","delay_minutes":5}`), config); got.Risk != Danger {
		t.Fatalf("danger rule over reminder content: %+v", got)
	}
}

func TestLoadSkillClassifiesReadOnlyWithoutLooseningUnknownTools(t *testing.T) {
	t.Parallel()
	ruling := classifyToolForTest("load_skill", `{"name":"ops-runbook"}`)
	if ruling.Risk != Safe {
		t.Fatalf("load_skill risk = %v, want Safe", ruling.Risk)
	}
	for _, mode := range []Mode{Unattended, ReadOnly, ReadWrite} {
		if decision := Decide(Config{Mode: mode}, ruling, nil); decision.Action != ActionAllow {
			t.Fatalf("load_skill in %s mode = %+v, want allow", mode, decision)
		}
	}
	// Unrecognized tools keep the fail-closed default in every mode.
	unknown := ClassifyTool("some_future_tool", json.RawMessage(`{}`), Config{Mode: ReadWrite})
	if unknown.Risk == Safe {
		t.Fatal("unknown tool must not classify as Safe")
	}
	if decision := Decide(Config{Mode: Unattended}, unknown, nil); decision.Action != ActionDeny {
		t.Fatalf("unknown tool in unattended mode = %+v, want deny", decision)
	}
	if decision := Decide(Config{Mode: ReadOnly}, unknown, nil); decision.Action != ActionDeny {
		t.Fatalf("unknown tool in read-only mode = %+v, want deny", decision)
	}
	// Write confirmations are not loosened by the read-only addition.
	if got := classifyToolForTest("write_file", `{"path":"/etc/hosts","content":"x"}`); got.Risk == Safe {
		t.Fatal("write_file must not become Safe")
	}
}
