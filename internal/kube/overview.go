package kube

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

const (
	acceptMetadataList = "application/json;as=PartialObjectMetadataList;v=v1;g=meta.k8s.io,application/json"
	// overviewItemLimit bounds the objects one overview count reads; a larger count is reported as a lower bound.
	overviewItemLimit = 500
	// overviewEventWindow is how far back a warning event counts as recent.
	overviewEventWindow = time.Hour
	// SearchMaxResults bounds the matches of one cross-cluster search, SearchClusterResults those of one cluster.
	SearchMaxResults     = 200
	SearchClusterResults = 50
	// searchScanLimit bounds the objects one cluster's search reads.
	searchScanLimit = 2000
	searchPageSize  = 500
)

var (
	// overviewParallelism bounds the clusters read at once; overviewTimeout bounds each, connection included.
	overviewParallelism = 4
	overviewTimeout     = 10 * time.Second
)

// KubeAssetSummary names a cluster asset of the caller.
type KubeAssetSummary struct {
	ID   string
	Name string
}

// AssetLister lists the caller's cluster assets; a resolver without it gives the overview only the ids it is asked
// for.
type AssetLister interface {
	ListKubeAssets(context.Context) ([]KubeAssetSummary, error)
}

// KubeClusterSummary is one row of the multi-cluster overview. A count is nil when it could not be read; Problems
// says why. The More flags mark a count that stopped at its read limit.
type KubeClusterSummary struct {
	AssetID           string `json:"assetId"`
	Name              string `json:"name"`
	Reachable         bool   `json:"reachable"`
	Version           string `json:"version,omitempty"`
	NodesReady        *int   `json:"nodesReady,omitempty"`
	NodesTotal        *int   `json:"nodesTotal,omitempty"`
	NodesMore         bool   `json:"nodesMore,omitempty"`
	PodsNotRunning    *int   `json:"podsNotRunning,omitempty"`
	PodsMore          bool   `json:"podsMore,omitempty"`
	WarningEvents     *int   `json:"warningEvents,omitempty"`
	WarningEventsMore bool   `json:"warningEventsMore,omitempty"`
	Error             string `json:"error,omitempty"`
	// Unconfirmed marks a cluster that was left out because nobody has connected to it here with its present settings.
	Unconfirmed bool     `json:"unconfirmed,omitempty"`
	Problems    []string `json:"problems,omitempty"`
}

// KubeSearchMatch is one object a cross-cluster search found.
type KubeSearchMatch struct {
	AssetID   string `json:"assetId"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// Resource is the kind the search resolved in this cluster, so the cluster tab can open the object.
	Resource KubeResourceRef `json:"resource"`
}

// KubeSearchCluster reports one searched cluster: the resolved kind, or the error that stopped it.
type KubeSearchCluster struct {
	AssetID   string `json:"assetId"`
	Name      string `json:"name"`
	Matches   int    `json:"matches"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
	// Unconfirmed marks a cluster that was left out, as in KubeClusterSummary.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

type KubeSearchResult struct {
	Matches   []KubeSearchMatch   `json:"matches"`
	Clusters  []KubeSearchCluster `json:"clusters"`
	Truncated bool                `json:"truncated"`
}

// OverviewMaxClusters bounds the clusters one overview or search reads.
const OverviewMaxClusters = 100

// overviewTargets lists the clusters to read: the given ids, at most OverviewMaxClusters once duplicates are
// dropped, or every cluster asset of the caller. Listed clusters past the limit are returned too; the caller
// reports them as not read.
func (s *Service) overviewTargets(ctx context.Context, assetIDs []string) ([]KubeAssetSummary, error) {
	if len(assetIDs) > 0 {
		seen := map[string]bool{}
		targets := make([]KubeAssetSummary, 0, min(len(assetIDs), OverviewMaxClusters))
		for _, id := range assetIDs {
			if id = strings.TrimSpace(id); id != "" && !seen[id] {
				if len(targets) == OverviewMaxClusters {
					return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("At most %d clusters can be read at once", OverviewMaxClusters))
				}
				seen[id] = true
				targets = append(targets, KubeAssetSummary{ID: id})
			}
		}
		return targets, nil
	}
	lister, ok := s.resolver.(AssetLister)
	if !ok {
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes clusters are not available here"))
	}
	return lister.ListKubeAssets(ctx)
}

func notReadText() string {
	return msg.Sprintf("Not read: at most %d clusters are read at once", OverviewMaxClusters)
}

// fanOut runs read for every target with at most overviewParallelism at once, each under its own timeout.
func fanOut(ctx context.Context, count int, read func(context.Context, int)) {
	slots := make(chan struct{}, overviewParallelism)
	var wait sync.WaitGroup
	for index := range count {
		slots <- struct{}{}
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer func() { <-slots }()
			readCtx, cancel := context.WithTimeout(ctx, overviewTimeout)
			defer cancel()
			read(readCtx, index)
		}()
	}
	wait.Wait()
}

func errorText(err error) string {
	if failure, ok := pluginFailure(err); ok {
		return failure.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return msg.T("The cluster did not answer in time")
	}
	if ipcErr := ipc.NormalizeError(IPCError(err)); ipcErr != nil {
		return ipcErr.Message
	}
	return err.Error()
}

// Overview reads the health summary of several clusters. A cluster that fails, does not answer in time or needs a
// step the overview cannot take (an exec plugin approval, a jump host session) reports it in its own row.
func (s *Service) Overview(ctx context.Context, assetIDs []string) ([]KubeClusterSummary, error) {
	if s.resolver == nil {
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes clusters are not available here"))
	}
	targets, err := s.overviewTargets(ctx, assetIDs)
	if err != nil {
		return nil, err
	}
	rows := make([]KubeClusterSummary, len(targets))
	read := min(len(targets), OverviewMaxClusters)
	fanOut(ctx, read, func(readCtx context.Context, index int) {
		rows[index] = s.summarize(readCtx, targets[index])
	})
	for index, target := range targets[read:] {
		rows[read+index] = KubeClusterSummary{AssetID: target.ID, Name: target.Name, Error: notReadText()}
	}
	return rows, nil
}

func (s *Service) summarize(ctx context.Context, target KubeAssetSummary) KubeClusterSummary {
	row := KubeClusterSummary{AssetID: target.ID, Name: target.Name}
	asset, c, err := s.connect(ctx, target.ID)
	if err != nil {
		row.Error = errorText(err)
		_, row.Unconfirmed = store.ConnectionUnconfirmedOf(err)
		return row
	}
	row.Name = asset.Name
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := c.getJSON(ctx, "/version", nil, &version); err != nil {
		row.Error = errorText(err)
		return row
	}
	row.Reachable, row.Version = true, version.GitVersion
	if ready, total, more, err := c.nodeCounts(ctx); err != nil {
		row.Problems = append(row.Problems, msg.Sprintf("Nodes: %s", errorText(err)))
	} else {
		row.NodesReady, row.NodesTotal, row.NodesMore = &ready, &total, more
	}
	if count, more, err := c.podsNotRunning(ctx); err != nil {
		row.Problems = append(row.Problems, msg.Sprintf("Pods: %s", errorText(err)))
	} else {
		row.PodsNotRunning, row.PodsMore = &count, more
	}
	if count, more, err := c.recentWarnings(ctx, time.Now()); err != nil {
		row.Problems = append(row.Problems, msg.Sprintf("Events: %s", errorText(err)))
	} else {
		row.WarningEvents, row.WarningEventsMore = &count, more
	}
	return row
}

type listContinue struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
}

func (c *client) nodeCounts(ctx context.Context) (int, int, bool, error) {
	var list struct {
		listContinue
		Items []struct {
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, "/api/v1/nodes", url.Values{"limit": {strconv.Itoa(overviewItemLimit)}}, &list); err != nil {
		return 0, 0, false, err
	}
	ready := 0
	for _, node := range list.Items {
		for _, condition := range node.Status.Conditions {
			if condition.Type == "Ready" && condition.Status == "True" {
				ready++
			}
		}
	}
	return ready, len(list.Items), list.Metadata.Continue != "", nil
}

// podsNotRunning counts the pods of every namespace that are neither running nor completed.
func (c *client) podsNotRunning(ctx context.Context) (int, bool, error) {
	query := url.Values{"fieldSelector": {"status.phase!=Running,status.phase!=Succeeded"}, "limit": {strconv.Itoa(overviewItemLimit)}}
	data, err := c.do(ctx, request{method: http.MethodGet, path: "/api/v1/pods", query: query, accept: acceptMetadataList})
	if err != nil {
		return 0, false, err
	}
	var list struct {
		listContinue
		Items []struct{} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return 0, false, err
	}
	return len(list.Items), list.Metadata.Continue != "", nil
}

// recentWarnings counts the Warning events of every namespace last seen within overviewEventWindow.
func (c *client) recentWarnings(ctx context.Context, now time.Time) (int, bool, error) {
	var list struct {
		listContinue
		aiEventList
	}
	query := url.Values{"fieldSelector": {"type=Warning"}, "limit": {strconv.Itoa(overviewItemLimit)}}
	if err := c.getJSON(ctx, "/api/v1/events", query, &list); err != nil {
		return 0, false, err
	}
	count := 0
	for _, item := range list.Items {
		last := item.LastTimestamp
		for _, candidate := range []string{item.EventTime, item.FirstTimestamp} {
			if last == "" {
				last = candidate
			}
		}
		at, err := time.Parse(time.RFC3339, last)
		if err != nil {
			at, err = time.Parse(time.RFC3339Nano, last)
		}
		if err == nil && now.Sub(at) <= overviewEventWindow {
			count++
		}
	}
	return count, list.Metadata.Continue != "", nil
}

// KubeSearchQuery finds objects of one kind by a part of their name across clusters.
type KubeSearchQuery struct {
	AssetIDs  []string `json:"assetIds,omitempty"`
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace,omitempty"`
	Name      string   `json:"name"`
}

// Search finds the objects of a kind whose name contains the given text, in one namespace or all of them, across
// clusters. Each cluster reads at most searchScanLimit objects and keeps SearchClusterResults matches.
func (s *Service) Search(ctx context.Context, query KubeSearchQuery) (KubeSearchResult, error) {
	needle := strings.ToLower(strings.TrimSpace(query.Name))
	if needle == "" {
		return KubeSearchResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("Enter a part of the name to search for"))
	}
	if strings.TrimSpace(query.Kind) == "" {
		return KubeSearchResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("The Kubernetes kind cannot be empty"))
	}
	namespace := strings.TrimSpace(query.Namespace)
	if err := checkNamespace(namespace); err != nil {
		return KubeSearchResult{}, err
	}
	if s.resolver == nil {
		return KubeSearchResult{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes clusters are not available here"))
	}
	targets, err := s.overviewTargets(ctx, query.AssetIDs)
	if err != nil {
		return KubeSearchResult{}, err
	}
	clusters := make([]KubeSearchCluster, len(targets))
	found := make([][]KubeSearchMatch, len(targets))
	read := min(len(targets), OverviewMaxClusters)
	fanOut(ctx, read, func(readCtx context.Context, index int) {
		clusters[index], found[index] = s.searchCluster(readCtx, targets[index], query.Kind, namespace, needle)
	})
	for index, target := range targets[read:] {
		clusters[read+index] = KubeSearchCluster{AssetID: target.ID, Name: target.Name, Error: notReadText()}
	}
	result := KubeSearchResult{Matches: []KubeSearchMatch{}, Clusters: clusters}
	for index, matches := range found {
		if clusters[index].Truncated {
			result.Truncated = true
		}
		for _, match := range matches {
			if len(result.Matches) >= SearchMaxResults {
				result.Truncated = true
				break
			}
			result.Matches = append(result.Matches, match)
		}
	}
	return result, nil
}

func (s *Service) searchCluster(ctx context.Context, target KubeAssetSummary, kind, namespace, needle string) (KubeSearchCluster, []KubeSearchMatch) {
	report := KubeSearchCluster{AssetID: target.ID, Name: target.Name}
	asset, c, err := s.connect(ctx, target.ID)
	if err != nil {
		report.Error = errorText(err)
		_, report.Unconfirmed = store.ConnectionUnconfirmedOf(err)
		return report, nil
	}
	report.Name = asset.Name
	resource, err := c.resolveKind(ctx, kind)
	if err != nil {
		report.Error = errorText(err)
		return report, nil
	}
	if !resource.Namespaced {
		namespace = ""
	}
	var matches []KubeSearchMatch
	query := url.Values{"limit": {strconv.Itoa(searchPageSize)}}
	for scanned := 0; scanned < searchScanLimit; {
		data, err := c.do(ctx, request{method: http.MethodGet, path: resourcePath(resource.ref(), resource.Namespaced, namespace, "", ""), query: query, accept: acceptMetadataList})
		if err != nil {
			report.Error = errorText(err)
			return report, matches
		}
		var page struct {
			listContinue
			Items []struct {
				Metadata struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			report.Error = errorText(err)
			return report, matches
		}
		scanned += len(page.Items)
		for _, item := range page.Items {
			if !strings.Contains(strings.ToLower(item.Metadata.Name), needle) {
				continue
			}
			if len(matches) >= SearchClusterResults {
				report.Truncated = true
				break
			}
			matches = append(matches, KubeSearchMatch{AssetID: asset.ID, Cluster: asset.Name, Namespace: item.Metadata.Namespace, Name: item.Metadata.Name, Resource: resource.ref()})
		}
		if report.Truncated || page.Metadata.Continue == "" || len(page.Items) == 0 {
			break
		}
		if scanned >= searchScanLimit {
			report.Truncated = true
			break
		}
		query.Set("continue", page.Metadata.Continue)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Namespace != matches[j].Namespace {
			return matches[i].Namespace < matches[j].Namespace
		}
		return matches[i].Name < matches[j].Name
	})
	report.Matches = len(matches)
	return report, matches
}
