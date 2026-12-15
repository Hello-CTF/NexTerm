package kube

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

var (
	podsResource        = KubeResourceRef{Version: "v1", Resource: "pods"}
	deploymentsResource = KubeResourceRef{Group: "apps", Version: "v1", Resource: "deployments"}
)

type recordingAuditor struct {
	mu      sync.Mutex
	entries []store.AuditInput
}

func (a *recordingAuditor) AuditInsert(_ context.Context, input store.AuditInput) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, input)
	return nil
}

func (a *recordingAuditor) kinds() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	kinds := make([]string, 0, len(a.entries))
	for _, entry := range a.entries {
		kinds = append(kinds, entry.Kind)
	}
	return kinds
}

func ipcCode(err error) ipc.Code {
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		return ipcErr.Code
	}
	return ""
}

func TestDiscoveryListsListableKindsAndReportsFailedGroups(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	info, err := service.Info(context.Background(), "cluster-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.Version != "v1.35.0" || info.DefaultNamespace != "default" {
		t.Fatalf("info = %+v", info)
	}
	var names []string
	for _, resource := range info.Resources {
		names = append(names, resource.Group+"/"+resource.Resource)
	}
	got := strings.Join(names, ",")
	for _, want := range []string{"apps/deployments", "/namespaces", "/pods", "example.com/widgets"} {
		if !strings.Contains(got, want) {
			t.Fatalf("resources %s miss %s", got, want)
		}
	}
	if strings.Contains(got, "pods/log") || strings.Contains(got, "bindings") || strings.Contains(got, "scale") {
		t.Fatalf("resources include subresources or unlistable kinds: %s", got)
	}
	if len(info.PartialErrors) != 1 || info.PartialErrors[0] != "broken.io/v1" {
		t.Fatalf("partial errors = %v", info.PartialErrors)
	}
}

func TestListReturnsServerSideTable(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	table, err := service.List(context.Background(), "cluster-1", podsResource, "default", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Columns) != 5 || table.Columns[2].Name != "Status" || table.ResourceVersion != "100" {
		t.Fatalf("table = %+v", table)
	}
	if len(table.Rows) != 1 || table.Rows[0].UID != "uid-1" || table.Rows[0].Name != "web-1" || table.Rows[0].Cells[2] != "Running" {
		t.Fatalf("rows = %+v", table.Rows)
	}
}

func TestWrongTokenIsForbidden(t *testing.T) {
	fake := newFakeCluster(t)
	asset := fake.asset()
	asset.Secret = "wrong"
	service := NewService(newResolver(asset))
	_, err := service.List(context.Background(), "cluster-1", podsResource, "default", "")
	if ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownCertificateAuthorityFails(t *testing.T) {
	fake := newFakeCluster(t)
	asset := fake.asset()
	asset.Options.CAData = ""
	service := NewService(newResolver(asset))
	if _, err := service.Namespaces(context.Background(), "cluster-1"); err == nil {
		t.Fatal("expected a certificate verification failure")
	}
}

func TestWatchStreamsTableChangesAndEndsWithResync(t *testing.T) {
	fake := newFakeCluster(t)
	added, _ := json.Marshal(map[string]any{"type": "ADDED", "object": podTable(podRow("web-2", "uid-2", "Pending"))})
	modified, _ := json.Marshal(map[string]any{"type": "MODIFIED", "object": podTable(podRow("web-2", "uid-2", "Running"))})
	bookmark := `{"type":"BOOKMARK","object":{"kind":"Table","rows":[]}}`
	fake.watchEvents = []string{string(added), bookmark, string(modified)}
	service := NewService(newResolver(fake.asset()))
	sink := newSink()
	id, err := service.Watch(context.Background(), "cluster-1", podsResource, "default", "", "100", sink)
	if err != nil {
		t.Fatal(err)
	}
	first := sink.next(t)
	if first.Type != "ADDED" || first.Rows[0].UID != "uid-2" || first.Rows[0].Cells[2] != "Pending" {
		t.Fatalf("first = %+v", first)
	}
	second := sink.next(t)
	if second.Type != "MODIFIED" || second.Rows[0].Cells[2] != "Running" {
		t.Fatalf("second = %+v", second)
	}
	if err := service.CloseStream(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if end := sink.next(t); end.Type != EventResync {
		t.Fatalf("end = %+v", end)
	}
	sink.waitClosed(t)
	select {
	case <-fake.watchClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch request stayed open")
	}
}

func TestWatchEndedByServerAsksForResync(t *testing.T) {
	fake := newFakeCluster(t)
	expired, _ := json.Marshal(map[string]any{"type": "ERROR", "object": map[string]any{"kind": "Status", "code": 410, "reason": "Expired", "message": "too old resource version"}})
	fake.watchEvents = []string{string(expired)}
	service := NewService(newResolver(fake.asset()))
	sink := newSink()
	if _, err := service.Watch(context.Background(), "cluster-1", podsResource, "default", "", "expired", sink); err != nil {
		t.Fatal(err)
	}
	end := sink.next(t)
	if end.Type != EventResync || !strings.Contains(end.Message, "too old") {
		t.Fatalf("end = %+v", end)
	}
	sink.waitClosed(t)
}

func TestGetYAMLStripsManagedFieldsAndEventsAreNewestFirst(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	text, err := service.Get(context.Background(), "cluster-1", podsResource, "default", "web-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "name: web-1") || strings.Contains(text, "managedFields") {
		t.Fatalf("yaml = %s", text)
	}
	_, err = service.Get(context.Background(), "cluster-1", podsResource, "default", "missing")
	if ipcCode(err) != ipc.CodeNotFound {
		t.Fatalf("missing err = %v", err)
	}
	events, err := service.Events(context.Background(), "cluster-1", "default", "uid-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Reason != "BackOff" || events[0].Count != 1 || events[1].Source != "kubelet" {
		t.Fatalf("events = %+v", events)
	}
	containers, err := service.Containers(context.Background(), "cluster-1", "default", "web-1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(containers.Containers, ",") != "app,sidecar" || strings.Join(containers.InitContainers, ",") != "init" {
		t.Fatalf("containers = %+v", containers)
	}
}

func TestMutationsAreGuardedAndAudited(t *testing.T) {
	fake := newFakeCluster(t)
	auditor := &recordingAuditor{}
	var guarded []string
	var guardMu sync.Mutex
	guard := func(_ context.Context, asset Asset, operation Operation, confirmation json.RawMessage) error {
		guardMu.Lock()
		defer guardMu.Unlock()
		guarded = append(guarded, operation.Kind)
		if string(confirmation) != `"ok"` {
			return ipc.NewError(ipc.CodeNeedsConfirm, "confirm")
		}
		return nil
	}
	service := NewService(newResolver(fake.asset()), WithGuard(guard), WithAuditor(auditor))
	service.now = func() time.Time { return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC) }
	ctx := context.Background()

	if err := service.Delete(ctx, "cluster-1", podsResource, "default", "web-1", nil); ipcCode(err) != ipc.CodeNeedsConfirm {
		t.Fatalf("unconfirmed delete err = %v", err)
	}
	if len(auditor.kinds()) != 0 {
		t.Fatalf("a refused action was audited: %v", auditor.kinds())
	}
	confirmed := json.RawMessage(`"ok"`)
	if err := service.Delete(ctx, "cluster-1", podsResource, "default", "web-1", confirmed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.body("DELETE /api/v1/namespaces/default/pods/web-1"), `"propagationPolicy":"Background"`) {
		t.Fatalf("delete body = %s", fake.body("DELETE /api/v1/namespaces/default/pods/web-1"))
	}
	if err := service.Scale(ctx, "cluster-1", deploymentsResource, "default", "web", 3, confirmed); err != nil {
		t.Fatal(err)
	}
	if body := fake.body("PATCH /apis/apps/v1/namespaces/default/deployments/web/scale"); body != `{"spec":{"replicas":3}}` {
		t.Fatalf("scale body = %s", body)
	}
	if err := service.Restart(ctx, "cluster-1", deploymentsResource, "default", "web", confirmed); err != nil {
		t.Fatal(err)
	}
	if body := fake.body("PATCH /apis/apps/v1/namespaces/default/deployments/web"); !strings.Contains(body, `"kubectl.kubernetes.io/restartedAt":"2026-03-04T05:06:07Z"`) {
		t.Fatalf("restart body = %s", body)
	}
	if err := service.Scale(ctx, "cluster-1", podsResource, "default", "web-1", 1, confirmed); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("scaling pods err = %v", err)
	}
	if got := strings.Join(auditor.kinds(), ","); got != "kube_delete,kube_scale,kube_restart,kube_scale" {
		t.Fatalf("audit kinds = %s", got)
	}
	last := auditor.entries[len(auditor.entries)-1]
	if last.ExitCode == nil || *last.ExitCode != 1 || last.AssetID == nil || *last.AssetID != "cluster-1" {
		t.Fatalf("failed action audit = %+v", last)
	}
}

func TestAccessReflectsSelfSubjectAccessReview(t *testing.T) {
	fake := newFakeCluster(t)
	fake.denied["delete pods/"] = true
	fake.denied["create pods/exec"] = true
	service := NewService(newResolver(fake.asset()))
	access, err := service.Access(context.Background(), "cluster-1", podsResource, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !access.Checked || access.Delete || access.Exec || !access.Logs || !access.Patch || access.Scale {
		t.Fatalf("access = %+v", access)
	}
}

func TestLogsFollowUntilClosed(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	sink := newSink()
	id, err := service.Logs(context.Background(), "cluster-1", "default", "web-1", LogOptions{Container: "app", TailLines: 50, Follow: true}, sink)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for !strings.Contains(text.String(), "line 1") {
		event := sink.next(t)
		if event.Type != EventData {
			t.Fatalf("event = %+v", event)
		}
		text.Write(event.Data)
	}
	if !strings.HasPrefix(text.String(), "container=app tail=50\n") {
		t.Fatalf("log = %q", text.String())
	}
	if err := service.CloseStream(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	for {
		event := sink.next(t)
		if event.Type == EventEnd {
			if event.Message != "" {
				t.Fatalf("closed log reported %q", event.Message)
			}
			break
		}
	}
	sink.waitClosed(t)
}

func TestExecThroughJumpDialer(t *testing.T) {
	fake := newFakeCluster(t)
	asset := fake.asset()
	asset.Options.ViaAssetID = "jump-1"
	var dials atomic.Int32
	factory := func(_ context.Context, via string) (DialContextFunc, error) {
		if via != "jump-1" {
			t.Errorf("via = %s", via)
		}
		return func(ctx context.Context, network, address string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}, nil
	}
	auditor := &recordingAuditor{}
	service := NewService(newResolver(asset), WithDialerFactory(factory), WithAuditor(auditor))
	sink := newSink()
	ctx := context.Background()
	id, err := service.Exec(ctx, "cluster-1", "default", "web-1", ExecOptions{Container: "app", Command: []string{"/bin/sh", "-i"}, TTY: true, Cols: 80, Rows: 24}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	if dials.Load() == 0 {
		t.Fatal("exec did not dial through the jump host")
	}
	read := func(want string) string {
		var text strings.Builder
		for !strings.Contains(text.String(), want) {
			event := sink.next(t)
			if event.Type != EventData {
				t.Fatalf("event = %+v while waiting for %q", event, want)
			}
			text.Write(event.Data)
		}
		return text.String()
	}
	read("command=/bin/sh -i container=app")
	if err := service.ExecInput(ctx, id, []byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	read("hello")
	if err := service.ExecResize(ctx, id, 120, 40); err != nil {
		t.Fatal(err)
	}
	if err := service.ExecInput(ctx, id, []byte("big\n")); err != nil {
		t.Fatal(err)
	}
	if got := read(strings.Repeat("x", 40<<10)); len(got) < 40<<10 {
		t.Fatalf("big frame = %d bytes", len(got))
	}
	if err := service.ExecInput(ctx, id, []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	end := sink.next(t)
	if end.Type != EventEnd || end.Code == nil || *end.Code != 3 {
		t.Fatalf("end = %+v", end)
	}
	sink.waitClosed(t)
	fake.mu.Lock()
	resizes := strings.Join(fake.resizes, ";")
	fake.mu.Unlock()
	if resizes != `{"Width":80,"Height":24};{"Width":120,"Height":40}` {
		t.Fatalf("resizes = %s", resizes)
	}
	if kinds := strings.Join(auditor.kinds(), ","); kinds != "kube_exec" {
		t.Fatalf("audit = %s", kinds)
	}
}

func TestStreamsBelongToTheirOwnerAndLoginSession(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	owner := ipc.WithAccountSessionID(ipc.WithUserID(context.Background(), "alice"), "login-a")
	sink := newSink()
	id, err := service.Logs(owner, "cluster-1", "default", "web-1", LogOptions{Follow: true}, sink)
	if err != nil {
		t.Fatal(err)
	}
	other := ipc.WithUserID(context.Background(), "bob")
	if err := service.CloseStream(other, id); ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("foreign close err = %v", err)
	}
	if err := service.ExecInput(other, id, []byte("x")); ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("foreign input err = %v", err)
	}
	if err := service.CloseAccountSession("login-a"); err != nil {
		t.Fatal(err)
	}
	sink.waitClosed(t)
	if err := service.CloseStream(owner, id); err != nil {
		t.Fatalf("closing an ended stream: %v", err)
	}
}

func TestClientIsRebuiltWhenTheAssetChanges(t *testing.T) {
	fake := newFakeCluster(t)
	asset := fake.asset()
	resolver := newResolver(asset)
	service := NewService(resolver)
	if _, err := service.Namespaces(context.Background(), "cluster-1"); err != nil {
		t.Fatal(err)
	}
	changed := asset
	changed.Secret, changed.Version = "revoked", "2"
	resolver.asset.Store(&changed)
	if _, err := service.Namespaces(context.Background(), "cluster-1"); ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("stale client kept the old token: %v", err)
	}
}
