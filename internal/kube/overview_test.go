package kube

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// multiResolver serves several assets and lists them.
type multiResolver struct {
	mu     sync.Mutex
	assets []Asset
}

func (r *multiResolver) ResolveKubeAsset(_ context.Context, id string) (Asset, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, asset := range r.assets {
		if asset.ID == id {
			return asset, nil
		}
	}
	return Asset{}, fmt.Errorf("asset %s not found", id)
}

func (r *multiResolver) ListKubeAssets(context.Context) ([]KubeAssetSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]KubeAssetSummary, 0, len(r.assets))
	for _, asset := range r.assets {
		result = append(result, KubeAssetSummary{ID: asset.ID, Name: asset.Name})
	}
	return result, nil
}

func clusterAsset(fake *fakeCluster, id, name string) Asset {
	asset := fake.asset()
	asset.ID, asset.Name = id, name
	return asset
}

// serveHealth answers the overview's node, pod and event reads.
func serveHealth(now time.Time) func(http.ResponseWriter, *http.Request, []byte) bool {
	return func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		switch r.URL.Path {
		case "/api/v1/nodes":
			ready := map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}}
			notReady := map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}}}
			writeJSON(w, map[string]any{"items": []any{ready, ready, notReady}})
		case "/api/v1/pods":
			if r.URL.Query().Get("fieldSelector") != "status.phase!=Running,status.phase!=Succeeded" {
				status(w, http.StatusBadRequest, "unexpected selector")
				return true
			}
			writeJSON(w, map[string]any{"metadata": map[string]any{"continue": "more"}, "items": []any{map[string]any{}, map[string]any{}}})
		case "/api/v1/events":
			recent := now.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
			old := now.Add(-3 * time.Hour).UTC().Format(time.RFC3339)
			writeJSON(w, map[string]any{"items": []any{
				map[string]any{"type": "Warning", "lastTimestamp": recent},
				map[string]any{"type": "Warning", "eventTime": recent},
				map[string]any{"type": "Warning", "lastTimestamp": old},
			}})
		default:
			return false
		}
		return true
	}
}

func setOverviewLimits(t *testing.T, parallelism int, timeout time.Duration) {
	t.Helper()
	previousParallelism, previousTimeout := overviewParallelism, overviewTimeout
	overviewParallelism, overviewTimeout = parallelism, timeout
	t.Cleanup(func() { overviewParallelism, overviewTimeout = previousParallelism, previousTimeout })
}

func TestOverviewReportsEachClusterAndTimesOutSlowOnes(t *testing.T) {
	setOverviewLimits(t, 4, 500*time.Millisecond)
	healthy := newFakeCluster(t)
	healthy.extra = serveHealth(time.Now())
	slow := newFakeCluster(t)
	slow.extra = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		<-r.Context().Done()
		return true
	}
	limited := newFakeCluster(t)
	base := serveHealth(time.Now())
	limited.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.URL.Path == "/api/v1/nodes" {
			status(w, http.StatusForbidden, `nodes is forbidden`)
			return true
		}
		return base(w, r, body)
	}
	resolver := &multiResolver{assets: []Asset{
		clusterAsset(healthy, "a", "healthy"), clusterAsset(slow, "b", "slow"), clusterAsset(limited, "c", "limited"),
	}}
	service := NewService(resolver)
	started := time.Now()
	rows, err := service.Overview(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the overview took %s", elapsed)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	a := rows[0]
	if a.AssetID != "a" || !a.Reachable || a.Version != "v1.35.0" || *a.NodesReady != 2 || *a.NodesTotal != 3 || *a.PodsNotRunning != 2 || !a.PodsMore || *a.WarningEvents != 2 || a.Error != "" || len(a.Problems) != 0 {
		t.Fatalf("healthy row = %+v", a)
	}
	if b := rows[1]; b.AssetID != "b" || b.Reachable || b.Error == "" || b.NodesTotal != nil {
		t.Fatalf("slow row = %+v", b)
	}
	c := rows[2]
	if !c.Reachable || c.NodesTotal != nil || c.PodsNotRunning == nil || len(c.Problems) != 1 || !strings.HasPrefix(c.Problems[0], "Nodes: ") {
		t.Fatalf("limited row = %+v", c)
	}

	rows, err = service.Overview(context.Background(), []string{"c", "missing", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].AssetID != "c" || rows[1].AssetID != "missing" || rows[1].Error == "" || rows[1].Reachable {
		t.Fatalf("selected rows = %+v", rows)
	}
}

func TestOverviewBoundsConcurrentClusters(t *testing.T) {
	const clusters = 9
	setOverviewLimits(t, 4, 10*time.Second)
	fake := newFakeCluster(t)
	var inFlight, peak atomic.Int32
	arrived := make(chan struct{}, clusters)
	release := make(chan struct{})
	fake.extra = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path != "/version" {
			return serveHealth(time.Now())(w, r, nil)
		}
		current := inFlight.Add(1)
		for {
			highest := peak.Load()
			if current <= highest || peak.CompareAndSwap(highest, current) {
				break
			}
		}
		arrived <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		inFlight.Add(-1)
		writeJSON(w, map[string]any{"gitVersion": "v1.35.0"})
		return true
	}
	resolver := &multiResolver{}
	for index := range clusters {
		resolver.assets = append(resolver.assets, clusterAsset(fake, fmt.Sprintf("c%d", index), fmt.Sprintf("cluster %d", index)))
	}
	service := NewService(resolver)
	done := make(chan []KubeClusterSummary, 1)
	go func() {
		rows, _ := service.Overview(context.Background(), nil)
		done <- rows
	}()
	for range 4 {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("the overview did not start four clusters")
		}
	}
	close(release)
	var rows []KubeClusterSummary
	select {
	case rows = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the overview did not finish")
	}
	if got := peak.Load(); got > 4 {
		t.Fatalf("%d clusters were read at once, want at most 4", got)
	}
	if len(rows) != clusters {
		t.Fatalf("rows = %d", len(rows))
	}
	for index, row := range rows {
		if row.AssetID != fmt.Sprintf("c%d", index) || !row.Reachable {
			t.Fatalf("row %d = %+v", index, row)
		}
	}
}

func TestSearchFindsNamesAcrossClustersWithBounds(t *testing.T) {
	setOverviewLimits(t, 4, 5*time.Second)
	serveNames := func(prefix string, pages int) func(http.ResponseWriter, *http.Request, []byte) bool {
		return func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
			if r.URL.Path != "/api/v1/pods" && r.URL.Path != "/api/v1/namespaces/default/pods" {
				return false
			}
			if !strings.Contains(r.Header.Get("Accept"), "PartialObjectMetadataList") {
				status(w, http.StatusNotAcceptable, "metadata expected")
				return true
			}
			page := 0
			fmt.Sscanf(r.URL.Query().Get("continue"), "page-%d", &page)
			items := []any{}
			for index := range 3 {
				items = append(items, map[string]any{"metadata": map[string]any{"name": fmt.Sprintf("%s-%d-%d", prefix, page, index), "namespace": "default"}})
			}
			next := ""
			if page+1 < pages {
				next = fmt.Sprintf("page-%d", page+1)
			}
			writeJSON(w, map[string]any{"metadata": map[string]any{"continue": next}, "items": items})
			return true
		}
	}
	first := newFakeCluster(t)
	first.extra = serveNames("web", 2)
	second := newFakeCluster(t)
	second.extra = serveNames("api", 1)
	resolver := &multiResolver{assets: []Asset{clusterAsset(first, "a", "first"), clusterAsset(second, "b", "second"), {ID: "c", Name: "other", Kind: "ssh"}}}
	service := NewService(resolver)
	result, err := service.Search(context.Background(), KubeSearchQuery{Kind: "po", Name: "WEB-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matches) != 3 || result.Matches[0].Name != "web-1-0" || result.Matches[0].Cluster != "first" || result.Truncated ||
		result.Matches[0].Resource != (KubeResourceRef{Version: "v1", Resource: "pods"}) {
		t.Fatalf("result = %+v", result)
	}
	if result.Clusters[0].Matches != 3 || result.Clusters[1].Matches != 0 || result.Clusters[1].Error != "" || result.Clusters[2].Error == "" {
		t.Fatalf("clusters = %+v", result.Clusters)
	}
	if _, err := service.Search(context.Background(), KubeSearchQuery{Kind: "pods", Name: " "}); err == nil {
		t.Fatal("an empty search ran")
	}

	many := newFakeCluster(t)
	many.extra = serveNames("job", 100)
	service = NewService(&multiResolver{assets: []Asset{clusterAsset(many, "m", "many")}})
	result, err = service.Search(context.Background(), KubeSearchQuery{Kind: "pods", Namespace: "default", Name: "job"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matches) != SearchClusterResults || !result.Truncated || !result.Clusters[0].Truncated {
		t.Fatalf("bounded result = %d matches, truncated %v", len(result.Matches), result.Truncated)
	}
}

func TestOverviewReadsAtMostAHundredClusters(t *testing.T) {
	fake := newFakeCluster(t)
	fake.extra = serveHealth(time.Now())
	resolver := &multiResolver{}
	for index := range OverviewMaxClusters + 2 {
		resolver.assets = append(resolver.assets, clusterAsset(fake, fmt.Sprintf("c-%03d", index), fmt.Sprintf("cluster %d", index)))
	}
	service := NewService(resolver)
	ctx := context.Background()
	rows, err := service.Overview(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != OverviewMaxClusters+2 || !rows[OverviewMaxClusters-1].Reachable {
		t.Fatalf("rows = %d", len(rows))
	}
	for _, row := range rows[OverviewMaxClusters:] {
		if row.Reachable || !strings.Contains(row.Error, "at most 100 clusters") {
			t.Fatalf("row past the limit = %+v", row)
		}
	}
	search, err := service.Search(ctx, KubeSearchQuery{Kind: "pods", Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if last := search.Clusters[len(search.Clusters)-1]; !strings.Contains(last.Error, "at most 100 clusters") {
		t.Fatalf("search cluster past the limit = %+v", last)
	}

	var ids []string
	for index := range OverviewMaxClusters {
		ids = append(ids, fmt.Sprintf("c-%03d", index), fmt.Sprintf("c-%03d", index))
	}
	if rows, err := service.Overview(ctx, ids); err != nil || len(rows) != OverviewMaxClusters {
		t.Fatalf("deduplicated ids: %d rows, %v", len(rows), err)
	}
	if _, err := service.Overview(ctx, append(ids, "c-100")); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("too many ids err = %v", err)
	}
	if _, err := service.Search(ctx, KubeSearchQuery{Kind: "pods", Name: "web", AssetIDs: append(ids, "c-100")}); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("too many search ids err = %v", err)
	}
}
