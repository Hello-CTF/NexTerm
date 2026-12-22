package kube

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// discoveryParallelism bounds the concurrent group-version requests of one discovery.
const discoveryParallelism = 8

// discover lists the listable resource kinds of the cluster from the legacy discovery documents, which every
// supported API server serves: /api, /api/v1, /apis and the preferred version of each group.
func (c *client) discover(ctx context.Context, refresh bool) (KubeClusterInfo, error) {
	c.mu.Lock()
	if !refresh && c.discovered != nil && time.Since(c.discoveryAt) < discoveryTTL {
		info := *c.discovered
		c.mu.Unlock()
		return info, nil
	}
	c.mu.Unlock()

	info := KubeClusterInfo{Server: c.base}
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := c.getJSON(ctx, "/version", nil, &version); err == nil {
		info.Version = version.GitVersion
	} else if _, ok := pluginFailure(err); ok {
		return KubeClusterInfo{}, err // the next request would only run the plugin again
	}
	var groups metav1.APIGroupList
	if err := c.getJSON(ctx, "/apis", nil, &groups); err != nil {
		return KubeClusterInfo{}, err
	}
	type groupVersion struct{ group, version string }
	targets := []groupVersion{{"", "v1"}}
	for _, group := range groups.Groups {
		version := group.PreferredVersion.Version
		if version == "" && len(group.Versions) > 0 {
			version = group.Versions[0].Version
		}
		if version != "" {
			targets = append(targets, groupVersion{group.Name, version})
		}
	}

	var (
		mu       sync.Mutex
		wait     sync.WaitGroup
		failures []string
		firstErr error
	)
	slots := make(chan struct{}, discoveryParallelism)
	for _, target := range targets {
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			path := "/apis/" + target.group + "/" + target.version
			if target.group == "" {
				path = "/api/v1"
			}
			var list metav1.APIResourceList
			err := c.getJSON(ctx, path, nil, &list)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if target.group == "" {
					firstErr = err
				}
				failures = append(failures, strings.TrimPrefix(target.group+"/"+target.version, "/"))
				return
			}
			for _, resource := range list.APIResources {
				if strings.Contains(resource.Name, "/") || !slices.Contains(resource.Verbs, "list") {
					continue
				}
				info.Resources = append(info.Resources, KubeResource{
					Group: target.group, Version: target.version, Resource: resource.Name, Kind: resource.Kind,
					Namespaced: resource.Namespaced, Verbs: resource.Verbs, ShortNames: resource.ShortNames,
				})
			}
		}()
	}
	wait.Wait()
	if firstErr != nil {
		return KubeClusterInfo{}, firstErr
	}
	sort.Strings(failures)
	info.PartialErrors = failures
	sort.Slice(info.Resources, func(i, j int) bool {
		left, right := info.Resources[i], info.Resources[j]
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Group < right.Group
	})
	c.mu.Lock()
	c.discovered, c.discoveryAt = &info, time.Now()
	c.mu.Unlock()
	return info, nil
}

// resolve finds a discovered resource kind.
func (c *client) resolve(ctx context.Context, ref KubeResourceRef) (KubeResource, error) {
	for attempt := 0; attempt < 2; attempt++ {
		info, err := c.discover(ctx, attempt > 0)
		if err != nil {
			return KubeResource{}, err
		}
		for _, resource := range info.Resources {
			if resource.Group == ref.Group && resource.Version == ref.Version && resource.Resource == ref.Resource {
				return resource, nil
			}
		}
	}
	return KubeResource{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The cluster does not serve the resource %s", ref.Resource))
}

func (r KubeResource) ref() KubeResourceRef {
	return KubeResourceRef{Group: r.Group, Version: r.Version, Resource: r.Resource}
}
