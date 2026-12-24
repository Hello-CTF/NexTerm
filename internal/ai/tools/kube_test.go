package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/kube"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// fakeKube records the queries the kube_* tools send and answers with fixed text.
type fakeKube struct {
	mu      sync.Mutex
	asset   string
	list    kube.AIListQuery
	object  kube.AIObjectQuery
	logs    kube.AILogQuery
	events  kube.AIEventsQuery
	helms   kube.AIHelmReleasesQuery
	helm    kube.AIHelmReleaseQuery
	text    string
	failure error
}

func (f *fakeKube) answer(assetID string) (string, error) {
	f.asset = assetID
	return f.text, f.failure
}

func (f *fakeKube) AIList(_ context.Context, assetID string, query kube.AIListQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = query
	return f.answer(assetID)
}

func (f *fakeKube) AIGet(_ context.Context, assetID string, query kube.AIObjectQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.object = query
	return f.answer(assetID)
}

func (f *fakeKube) AIDescribe(_ context.Context, assetID string, query kube.AIObjectQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.object = query
	return "describe:" + query.Name, f.failure
}

func (f *fakeKube) AILogs(_ context.Context, assetID string, query kube.AILogQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = query
	return f.answer(assetID)
}

func (f *fakeKube) AIEvents(_ context.Context, assetID string, query kube.AIEventsQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = query
	return f.answer(assetID)
}

func (f *fakeKube) AIHelmReleases(_ context.Context, assetID string, query kube.AIHelmReleasesQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.helms = query
	return f.answer(assetID)
}

func (f *fakeKube) AIHelmRelease(_ context.Context, assetID string, query kube.AIHelmReleaseQuery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.helm = query
	return f.answer(assetID)
}

func runKube(registry *Registry, name, args string) Output {
	return registry.Execute(context.Background(), "j", Scope{Kind: ScopeKindConsole}, Call{ID: "k", Name: name, Args: json.RawMessage(args)}, nil)
}

func TestKubeToolsPassTheirArguments(t *testing.T) {
	fake := &fakeKube{text: "NAME\nweb-0\n"}
	registry := NewRegistry(Dependencies{Kube: fake})

	output := runKube(registry, "kube_list", `{"asset_id":"c1","kind":"po","namespace":"team","label_selector":"app=web","limit":5}`)
	if !output.OK || output.Text != "NAME\nweb-0\n" || fake.asset != "c1" {
		t.Fatalf("list: %+v asset=%s", output, fake.asset)
	}
	if fake.list != (kube.AIListQuery{Kind: "po", Namespace: "team", LabelSelector: "app=web", Limit: 5}) {
		t.Fatalf("list query: %+v", fake.list)
	}
	if output := runKube(registry, "kube_get", `{"asset_id":"c1","kind":"secret","name":"db"}`); !output.OK || fake.object.Name != "db" || fake.object.Kind != "secret" {
		t.Fatalf("get: %+v %+v", output, fake.object)
	}
	if output := runKube(registry, "kube_describe", `{"asset_id":"c1","kind":"pod","name":"web-0","namespace":"team"}`); output.Text != "describe:web-0" || fake.object.Namespace != "team" {
		t.Fatalf("describe: %+v %+v", output, fake.object)
	}
	runKube(registry, "kube_logs", `{"asset_id":"c1","pod":"web-0","container":"app","tail_lines":20,"since_seconds":60,"previous":true}`)
	if fake.logs != (kube.AILogQuery{Pod: "web-0", Container: "app", TailLines: 20, SinceSeconds: 60, Previous: true}) {
		t.Fatalf("logs query: %+v", fake.logs)
	}
	runKube(registry, "kube_events", `{"asset_id":"c1","all_namespaces":true,"warnings_only":true,"limit":3}`)
	if fake.events != (kube.AIEventsQuery{AllNamespaces: true, WarningsOnly: true, Limit: 3}) {
		t.Fatalf("events query: %+v", fake.events)
	}
	runKube(registry, "kube_helm_releases", `{"asset_id":"c1","all_namespaces":true}`)
	if fake.helms != (kube.AIHelmReleasesQuery{AllNamespaces: true}) {
		t.Fatalf("helm releases query: %+v", fake.helms)
	}
	runKube(registry, "kube_helm_release", `{"asset_id":"c1","name":"web","namespace":"apps","revision":3,"include_manifest":true}`)
	if fake.helm != (kube.AIHelmReleaseQuery{Name: "web", Namespace: "apps", Revision: 3, Manifest: true}) {
		t.Fatalf("helm release query: %+v", fake.helm)
	}
}

func TestKubeToolsRejectBadArguments(t *testing.T) {
	registry := NewRegistry(Dependencies{Kube: &fakeKube{}})
	for name, args := range map[string]string{
		"kube_list":         `{"kind":"pods"}`,
		"kube_get":          `{"asset_id":"c1","kind":"pods","name":"x","verbose":true}`,
		"kube_events":       `{"asset_id":"c1","name":"web-0"}`,
		"kube_helm_release": `{"asset_id":"c1"}`,
	} {
		if output := runKube(registry, name, args); output.OK {
			t.Errorf("%s %s accepted: %+v", name, args, output)
		}
	}
	if output := runKube(NewRegistry(Dependencies{}), "kube_list", `{"asset_id":"c1","kind":"pods"}`); output.OK || !strings.Contains(output.Text, "not available") {
		t.Fatalf("without a reader: %+v", output)
	}
}

func TestKubeToolOutputIsRedactedAndCapped(t *testing.T) {
	fake := &fakeKube{text: "env:\n  API_TOKEN=abc123\nAuthorization: Bearer xyz.789\n"}
	registry := NewRegistry(Dependencies{Kube: fake})
	output := runKube(registry, "kube_get", `{"asset_id":"c1","kind":"pod","name":"web-0"}`)
	if strings.Contains(output.Text, "abc123") || strings.Contains(output.Text, "xyz.789") {
		t.Fatalf("credentials in free text not redacted: %q", output.Text)
	}
	// A token that nothing names, as programs print them.
	token := "gh" + "p_" + strings.Repeat("FAKEfake0123", 3)
	fake.text = "cloning https://x-access:fake-pw@github.com/a/b.git\nremote: " + token + " expired\n"
	if output := runKube(registry, "kube_logs", `{"asset_id":"c1","pod":"web-0"}`); output.Text != "cloning https://x-access:<redacted>@github.com/a/b.git\nremote: <redacted> expired\n" {
		t.Fatalf("bare credentials not redacted: %q", output.Text)
	}
	fake.text = strings.Repeat("row\n", MaxOutputLines*2)
	if output := runKube(registry, "kube_list", `{"asset_id":"c1","kind":"pods"}`); !output.Truncated || strings.Count(output.Text, "\n") > MaxOutputLines {
		t.Fatalf("list not capped: truncated=%v lines=%d", output.Truncated, strings.Count(output.Text, "\n"))
	}
	fake.text = strings.Repeat("log line\n", MaxOutputLines*2)
	if output := runKube(registry, "kube_logs", `{"asset_id":"c1","pod":"web-0"}`); !output.Truncated || output.ModelText == "" {
		t.Fatalf("logs not capped: %+v", output.Truncated)
	}
	fake.text = ""
	if output := runKube(registry, "kube_logs", `{"asset_id":"c1","pod":"web-0"}`); !output.OK || output.Text != "The log is empty" || output.ModelText != "no logs" {
		t.Fatalf("empty logs: %+v", output)
	}
}

func TestKubeToolsReportClusterRefusals(t *testing.T) {
	fake := &fakeKube{failure: ipc.NewError(ipc.CodeForbidden, `The cluster does not allow this: pods is forbidden`)}
	output := runKube(NewRegistry(Dependencies{Kube: fake}), "kube_list", `{"asset_id":"c1","kind":"pods"}`)
	if output.OK || output.ExitCode == 0 || !strings.Contains(output.Text, "pods is forbidden") {
		t.Fatalf("refusal: %+v", output)
	}
}

func TestKubeToolsAreReadOnlyAndAvailableOnlyWithAReader(t *testing.T) {
	for _, name := range []string{"kube_list", "kube_get", "kube_describe", "kube_logs", "kube_events", "kube_helm_releases", "kube_helm_release"} {
		if !KubeTool(name) || !PlanAllowed(name) {
			t.Errorf("%s is not a plan-mode read tool", name)
		}
		if got := guard.ClassifyTool(name, json.RawMessage(`{"asset_id":"c1","kind":"pods"}`), guard.Config{Mode: guard.ReadWrite}); got.Risk != guard.Safe {
			t.Errorf("%s classified %v", name, got)
		}
		without := &Execution{Registry: NewRegistry(Dependencies{}), Scope: Scope{Kind: ScopeKindConsole}}
		with := &Execution{Registry: NewRegistry(Dependencies{Kube: &fakeKube{}}), Scope: Scope{SessionID: "s"}, PlanMode: true}
		if without.enabled(name) || !with.enabled(name) {
			t.Errorf("%s availability: without=%v with=%v", name, without.enabled(name), with.enabled(name))
		}
	}
	if KubeTool("docker_logs") {
		t.Fatal("docker_logs is not a kube tool")
	}
	danger := guard.Config{Mode: guard.ReadWrite, DangerRules: []string{"prod-payments"}}
	if got := guard.ClassifyTool("kube_get", json.RawMessage(`{"asset_id":"c1","kind":"secret","name":"x","namespace":"prod-payments"}`), danger); got.Risk != guard.Danger {
		t.Fatalf("danger rule on a kube read: %v", got)
	}
	if got := guard.ClassifyTool("kube_helm_release", json.RawMessage(`{"asset_id":"c1","name":"pay","namespace":"prod-payments"}`), danger); got.Risk != guard.Danger {
		t.Fatalf("danger rule on a helm read: %v", got)
	}
}

func TestKubeCallDisplayNamesTheTarget(t *testing.T) {
	for args, want := range map[string]string{
		`{"asset_id":"c1","kind":"pods","all_namespaces":true,"label_selector":"app=web"}`: "kube_list pods -A -l app=web",
		`{"asset_id":"c1","kind":"pods","namespace":"team"}`:                               "kube_list pods -n team",
	} {
		if got := DisplayCall(Call{Name: "kube_list", Args: json.RawMessage(args)}); got != want {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
	if got := DisplayCall(Call{Name: "kube_logs", Args: json.RawMessage(`{"asset_id":"c1","pod":"web-0"}`)}); got != "kube_logs web-0" {
		t.Errorf("logs display %q", got)
	}
}

func TestKubeToolDescriptionsSayTheyNeverReturnSecretValues(t *testing.T) {
	for _, name := range []string{"kube_list", "kube_get", "kube_describe", "kube_logs", "kube_events", "kube_helm_releases", "kube_helm_release"} {
		if !strings.Contains(einoDescriptions[name], "Secret values are never returned") || !strings.Contains(einoDescriptions[name], "Allow the AI assistant to read this cluster") {
			t.Errorf("%s description: %s", name, einoDescriptions[name])
		}
	}
}

// A person in the conversation did not choose the address of a cluster that arrived with its switch on.
func TestKubeToolsReachOnlyAConfirmedCluster(t *testing.T) {
	database, err := store.OpenInMemory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	requests := make(chan struct{}, 64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, number := address.Hostname(), address.Port()
	port, err := strconv.ParseInt(number, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	listen := int32(port)
	credential, err := database.CredentialPut(t.Context(), store.CredentialInput{Name: "c", Kind: "kube_token", Nonce: []byte{1}, Blob: []byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	auth := kube.AuthToken
	row, err := database.AssetCreate(t.Context(), store.AssetInput{
		Kind: kube.AssetKind, Name: "k", Host: &host, Port: &listen, AuthKind: &auth, CredID: &credential, OptionsJSON: `{"insecureSkipVerify":true,"aiRead":true}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	service := kube.NewService(kube.NewStoreResolver(database, plainDecryptor{}))
	t.Cleanup(func() { _ = service.Close() })
	registry := NewRegistry(Dependencies{Kube: service})
	for _, test := range []struct {
		name    string
		ctx     context.Context
		reaches bool
	}{
		{"scheduled", guard.WithUnattended(t.Context()), false},
		{"conversation", t.Context(), false},
		{"event", guard.WithEventTriggered(t.Context()), false},
	} {
		registry.kubeRead(test.ctx, "kube_list", []byte(`{"asset_id":"`+row.ID+`","kind":"pods"}`))
		if reached := len(requests) > 0; reached != test.reaches {
			t.Errorf("%s: reached the cluster = %v, want %v", test.name, reached, test.reaches)
		}
		for len(requests) > 0 {
			<-requests
		}
	}
}

type plainDecryptor struct{}

func (plainDecryptor) DecryptCredentialString(context.Context, store.CredentialRow) (string, error) {
	return "token", nil
}
