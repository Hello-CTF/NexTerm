package kube

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestCheckNames(t *testing.T) {
	cases := []struct {
		resource, namespace, name string
		ok                        bool
	}{
		{"pods", "default", "web-1", true},
		{"deployments", "team-a", "web.v2", true},
		{"clusterroles", "", "system:controller:job-controller", true},
		{"pods", "default", "../secrets/db", false},
		{"pods", "default", "Web", false},
		{"services", "default", "web.v2", false},
		{"deployments", "default", "a/b", false},
		{"deployments", "default", "..", false},
		{"deployments", "default", "a%2Fb", false},
		{"deployments", "default", "a b", false},
		{"deployments", "default", "a\nb", false},
		{"deployments", "default", strings.Repeat("a", 254), false},
		{"deployments", "default", "", false},
		{"deployments", "kube/system", "web", false},
		{"deployments", "..", "web", false},
		{"deployments", "Team", "web", false},
	}
	for _, item := range cases {
		err := checkObject(item.resource, item.namespace, item.name)
		if (err == nil) != item.ok {
			t.Errorf("checkObject(%q, %q, %q) = %v", item.resource, item.namespace, item.name, err)
		}
		if err != nil && ipcCode(err) != ipc.CodeBadParam {
			t.Errorf("checkObject(%q, %q, %q) code = %s", item.resource, item.namespace, item.name, ipcCode(err))
		}
	}
	if checkContainer("app") != nil || checkContainer("") != nil || checkContainer("../x") == nil {
		t.Fatal("container names")
	}
}

// Every entry point refuses a name or namespace that could reach another path before it sends anything.
func TestEntryPointsRefuseUnsafeNames(t *testing.T) {
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	const bad = "../secrets/db"
	calls := map[string]func() error{
		"get":  func() error { _, err := service.Get(ctx, "cluster-1", podsRef, "default", bad); return err },
		"edit": func() error { _, err := service.EditYAML(ctx, "cluster-1", podsRef, "default", bad); return err },
		"apply": func() error {
			_, err := service.Apply(ctx, "cluster-1", podsRef, "default", bad, "", "kind: Pod", true, false, nil)
			return err
		},
		"create":  func() error { _, err := service.Create(ctx, "cluster-1", bad, "kind: Pod", true, nil); return err },
		"delete":  func() error { return service.Delete(ctx, "cluster-1", podsRef, "default", bad, nil) },
		"scale":   func() error { return service.Scale(ctx, "cluster-1", podsRef, bad, "web", 1, nil) },
		"restart": func() error { return service.Restart(ctx, "cluster-1", podsRef, "default", bad, nil) },
		"list":    func() error { _, err := service.List(ctx, "cluster-1", podsRef, bad, ""); return err },
		"events":  func() error { _, err := service.Events(ctx, "cluster-1", bad, "uid"); return err },
		"logs": func() error {
			_, err := service.Logs(ctx, "cluster-1", "default", bad, LogOptions{}, newSink())
			return err
		},
		"exec": func() error {
			_, err := service.Exec(ctx, "cluster-1", "default", "web-1", ExecOptions{Container: bad, Command: []string{"sh"}}, nil, newSink())
			return err
		},
		"containers": func() error { _, err := service.Containers(ctx, "cluster-1", bad, "web-1"); return err },
		"forward": func() error {
			_, err := service.ResolvePortForward(ctx, "cluster-1", PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: bad, Port: 80})
			return err
		},
		"dial": func() error {
			_, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: bad, Port: 80})
			return err
		},
		"ai get": func() error {
			_, err := service.AIGet(ctx, "cluster-1", AIObjectQuery{Kind: "pods", Name: bad})
			return err
		},
		"ai logs":   func() error { _, err := service.AILogs(ctx, "cluster-1", AILogQuery{Pod: bad}); return err },
		"ai events": func() error { _, err := service.AIEvents(ctx, "cluster-1", AIEventsQuery{Namespace: bad}); return err },
		"ai list": func() error {
			_, err := service.AIList(ctx, "cluster-1", AIListQuery{Kind: "pods", Namespace: bad})
			return err
		},
	}
	for name, call := range calls {
		if err := call(); ipcCode(err) != ipc.CodeBadParam {
			t.Errorf("%s with %q = %v", name, bad, err)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, request := range fake.requests {
		if strings.Contains(request, "secrets") {
			t.Fatalf("a request reached %s", request)
		}
	}
}
