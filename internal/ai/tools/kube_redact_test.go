package tools

import (
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/kube"
	"sigs.k8s.io/yaml"
)

// kube_get renders an object redacted structurally, then the usual text redaction runs over it; no secret value
// may survive, and the YAML around a redacted value stays intact.
func TestKubeObjectRedaction(t *testing.T) {
	container := func(field string) map[string]any {
		return map[string]any{field: []any{map[string]any{"name": "app", "env": []any{
			map[string]any{"name": "DB_PASSWORD", "value": "hunter2-pod-env"},
			map[string]any{"name": "AWS_SECRET_ACCESS_KEY", "value": "AKIAsecretvalue123"},
			map[string]any{"name": "DATABASE_DSN", "value": "postgres://u:dsn-secret@db/app"},
			map[string]any{"name": "LOG_LEVEL", "value": "debug-visible"},
			map[string]any{"name": "DATABASE_URL", "value": "postgres://app:url-pw@db:5432/app"},
			map[string]any{"name": "UPSTREAM_URL", "value": "https://api.example.com/v1"},
			map[string]any{"name": "API_TOKEN", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "api", "key": "token"}}},
		}}}}
	}
	podTemplate := func() map[string]any { return map[string]any{"spec": container("containers")} }
	cases := []struct {
		name    string
		object  map[string]any
		hidden  []string
		visible []string
	}{
		{"pod env", map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "p"}, "spec": container("containers")},
			[]string{"hunter2-pod-env", "AKIAsecretvalue123", "dsn-secret", "url-pw"},
			[]string{"debug-visible", "secretKeyRef", "DB_PASSWORD", "postgres://app:<redacted>@db:5432/app", "https://api.example.com/v1"}},
		{"init container env", map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "p"}, "spec": container("initContainers")},
			[]string{"hunter2-pod-env", "AKIAsecretvalue123"}, []string{"debug-visible"}},
		{"deployment template", map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "d"}, "spec": map[string]any{"template": podTemplate()}},
			[]string{"hunter2-pod-env", "AKIAsecretvalue123"}, []string{"debug-visible"}},
		{"cronjob job template", map[string]any{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": map[string]any{"name": "c"},
			"spec": map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{"template": podTemplate()}}}},
			[]string{"hunter2-pod-env", "AKIAsecretvalue123"}, []string{"debug-visible"}},
		{"pod template", map[string]any{"apiVersion": "v1", "kind": "PodTemplate", "metadata": map[string]any{"name": "t"}, "template": podTemplate()},
			[]string{"hunter2-pod-env"}, []string{"debug-visible"}},
		{"configmap", map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c"},
			"data":       map[string]any{"application.yaml": "db:\n  password: cm-secret-1\n", "token": "cm-token-raw", "color": "blue-visible"},
			"binaryData": map[string]any{"key.p12": "YmluYXJ5LXNlY3JldA=="}},
			[]string{"cm-secret-1", "cm-token-raw", "YmluYXJ5LXNlY3JldA=="}, []string{"blue-visible", "key.p12"}},
		{"secret", map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "s", "annotations": map[string]any{
			"meta.helm.sh/values": `{"password":"helm-annot-secret"}`}}, "data": map[string]any{"k": "c2VjcmV0"}, "stringData": map[string]any{"plain": "plain-secret"}},
			[]string{"helm-annot-secret", "c2VjcmV0", "plain-secret", "meta.helm.sh"}, []string{"kind: Secret\nmetadata:", "name: s"}},
		{"custom resource", map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "h"},
			"spec": map[string]any{"values": map[string]any{"postgresql": map[string]any{"auth": map[string]any{"postgresPassword": "crd-inline-secret"}}}}},
			[]string{"crd-inline-secret"}, []string{"postgresPassword"}},
		{"urls in string fields", map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c"},
			"data": map[string]any{"app.properties": "db=mysql://root:cm-url-pw@mysql/app\nplain=redis://cache:6379\n", "list": "amqp://guest:mq-pw@mq,amqp://mq2"}},
			[]string{"cm-url-pw", "mq-pw"}, []string{"mysql://root:<redacted>@mysql/app", "redis://cache:6379", "amqp://guest:<redacted>@mq", "amqp://mq2"}},
		{"last applied", map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "svc", "annotations": map[string]any{
			kube.LastAppliedAnnotation: `{"spec":{"secret":"last-applied-copy"}}`, "team": "visible-annotation"}}},
			[]string{"last-applied-copy"}, []string{"visible-annotation"}},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			kube.RedactObject(kube.KubeResourceRef{}, item.object)
			data, err := yaml.Marshal(item.object)
			if err != nil {
				t.Fatal(err)
			}
			text := RedactText(string(data))
			for _, hidden := range item.hidden {
				if strings.Contains(text, hidden) {
					t.Errorf("%q leaked:\n%s", hidden, text)
				}
			}
			for _, visible := range item.visible {
				if !strings.Contains(text, visible) {
					t.Errorf("%q is missing:\n%s", visible, text)
				}
			}
		})
	}
}

// Text redaction stops at the end of a line: a key on one line never redacts the next line's text.
func TestRedactTextStaysOnItsLine(t *testing.T) {
	for input, want := range map[string]string{
		"- name: DB_PASSWORD\n  value: shown-elsewhere": "- name: DB_PASSWORD\n  value: shown-elsewhere",
		"kind: Secret\nmetadata:\n  name: s":            "kind: Secret\nmetadata:\n  name: s",
		"password: hunter2\nnext: line":                 "password: <redacted>\nnext: line",
		"token\tabc":                                    "token\t<redacted>",
	} {
		if got := RedactText(input); got != want {
			t.Errorf("RedactText(%q) = %q; want %q", input, got, want)
		}
	}
}
