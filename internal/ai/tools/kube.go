package tools

import (
	"context"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/kube"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// KubeReader is the read-only cluster view behind the kube_* tools. It resolves the cluster asset for the request
// owner, uses the asset's own credentials (so the cluster's RBAC applies) and never returns Secret values.
type KubeReader interface {
	AIList(context.Context, string, kube.AIListQuery) (string, error)
	AIGet(context.Context, string, kube.AIObjectQuery) (string, error)
	AIDescribe(context.Context, string, kube.AIObjectQuery) (string, error)
	AILogs(context.Context, string, kube.AILogQuery) (string, error)
	AIEvents(context.Context, string, kube.AIEventsQuery) (string, error)
	AIHelmReleases(context.Context, string, kube.AIHelmReleasesQuery) (string, error)
	AIHelmRelease(context.Context, string, kube.AIHelmReleaseQuery) (string, error)
}

// KubeTool reports whether a tool reads a Kubernetes cluster.
func KubeTool(name string) bool {
	switch name {
	case "kube_list", "kube_get", "kube_describe", "kube_logs", "kube_events", "kube_helm_releases", "kube_helm_release":
		return true
	default:
		return false
	}
}

type KubeListArgs struct {
	AssetID       string `json:"asset_id" jsonschema:"required" jsonschema_description:"Kubernetes cluster asset id (kind k8s) from list_assets"`
	Kind          string `json:"kind" jsonschema:"required" jsonschema_description:"Resource kind, plural or short name (pods, deploy, svc, Ingress); qualify with the API group when ambiguous (deployments.apps)"`
	Namespace     string `json:"namespace,omitempty" jsonschema_description:"Namespace (default the cluster asset's default namespace); ignored for cluster-scoped kinds"`
	AllNamespaces bool   `json:"all_namespaces,omitempty" jsonschema_description:"List across all namespaces"`
	LabelSelector string `json:"label_selector,omitempty" jsonschema_description:"Label selector such as app=web,tier!=cache"`
	Limit         int    `json:"limit,omitempty" jsonschema_description:"Maximum rows to show (1-500; default 100)"`
}

type KubeObjectArgs struct {
	AssetID   string `json:"asset_id" jsonschema:"required" jsonschema_description:"Kubernetes cluster asset id (kind k8s) from list_assets"`
	Kind      string `json:"kind" jsonschema:"required" jsonschema_description:"Resource kind, plural or short name; qualify with the API group when ambiguous (deployments.apps)"`
	Name      string `json:"name" jsonschema:"required" jsonschema_description:"Object name"`
	Namespace string `json:"namespace,omitempty" jsonschema_description:"Namespace (default the cluster asset's default namespace); ignored for cluster-scoped kinds"`
}

type KubeLogsArgs struct {
	AssetID      string `json:"asset_id" jsonschema:"required" jsonschema_description:"Kubernetes cluster asset id (kind k8s) from list_assets"`
	Pod          string `json:"pod" jsonschema:"required" jsonschema_description:"Pod name"`
	Namespace    string `json:"namespace,omitempty" jsonschema_description:"Namespace (default the cluster asset's default namespace)"`
	Container    string `json:"container,omitempty" jsonschema_description:"Container name; required when the pod has several containers"`
	TailLines    int64  `json:"tail_lines,omitempty" jsonschema_description:"Number of most recent lines (1-5000; default 200)"`
	SinceSeconds int64  `json:"since_seconds,omitempty" jsonschema_description:"Only lines newer than this many seconds"`
	Previous     bool   `json:"previous,omitempty" jsonschema_description:"Read the previous, terminated instance of the container (after a crash or restart)"`
}

type KubeEventsArgs struct {
	AssetID       string `json:"asset_id" jsonschema:"required" jsonschema_description:"Kubernetes cluster asset id (kind k8s) from list_assets"`
	Kind          string `json:"kind,omitempty" jsonschema_description:"Kind of the object named by name; required with name"`
	Name          string `json:"name,omitempty" jsonschema_description:"Object name; without it the events of the whole namespace are listed"`
	Namespace     string `json:"namespace,omitempty" jsonschema_description:"Namespace (default the cluster asset's default namespace)"`
	AllNamespaces bool   `json:"all_namespaces,omitempty" jsonschema_description:"Without name, list the events of all namespaces"`
	WarningsOnly  bool   `json:"warnings_only,omitempty" jsonschema_description:"Keep only Warning events"`
	Limit         int    `json:"limit,omitempty" jsonschema_description:"Maximum events to show, newest first (1-200; default 50)"`
}

type KubeHelmReleasesArgs struct {
	AssetID       string `json:"asset_id" jsonschema:"required" jsonschema_description:"Kubernetes cluster asset id (kind k8s) from list_assets"`
	Namespace     string `json:"namespace,omitempty" jsonschema_description:"Namespace (default the cluster asset's default namespace)"`
	AllNamespaces bool   `json:"all_namespaces,omitempty" jsonschema_description:"List the releases of all namespaces"`
}

type KubeHelmReleaseArgs struct {
	AssetID         string `json:"asset_id" jsonschema:"required" jsonschema_description:"Kubernetes cluster asset id (kind k8s) from list_assets"`
	Name            string `json:"name" jsonschema:"required" jsonschema_description:"Helm release name"`
	Namespace       string `json:"namespace,omitempty" jsonschema_description:"Namespace of the release (default the cluster asset's default namespace)"`
	Revision        int    `json:"revision,omitempty" jsonschema_description:"Revision to read (default the newest)"`
	IncludeManifest bool   `json:"include_manifest,omitempty" jsonschema_description:"Also return the rendered manifest, redacted and cut at 64 KiB"`
}

func (r *Registry) kubeReader(assetID string) (KubeReader, error) {
	if r.deps.Kube == nil {
		return nil, msg.New("Kubernetes clusters are not available here")
	}
	if strings.TrimSpace(assetID) == "" {
		return nil, invalid("%s", msg.T("asset_id cannot be empty"))
	}
	return r.deps.Kube, nil
}

// kubeOutput redacts credentials that slipped into free text and bounds the result; Secret values are already
// removed structurally by the reader.
func kubeOutput(text string, err error) Output {
	if err != nil {
		return Fail(kube.WithoutPluginOutput(err))
	}
	text, truncated := capText(RedactText(text))
	return Output{OK: true, Text: text, Truncated: truncated}
}

func (r *Registry) kubeRead(ctx context.Context, name string, raw []byte) Output {
	if !guard.UnattendedFrom(ctx) {
		ctx = kube.AskedByPerson(ctx)
	}
	switch name {
	case "kube_list":
		var args KubeListArgs
		if err := decode(raw, &args); err != nil {
			return Fail(err)
		}
		reader, err := r.kubeReader(args.AssetID)
		if err != nil {
			return Fail(err)
		}
		return kubeOutput(reader.AIList(ctx, args.AssetID, kube.AIListQuery{
			Kind: args.Kind, Namespace: args.Namespace, AllNamespaces: args.AllNamespaces, LabelSelector: args.LabelSelector, Limit: args.Limit,
		}))
	case "kube_get", "kube_describe":
		var args KubeObjectArgs
		if err := decode(raw, &args); err != nil {
			return Fail(err)
		}
		reader, err := r.kubeReader(args.AssetID)
		if err != nil {
			return Fail(err)
		}
		query := kube.AIObjectQuery{Kind: args.Kind, Namespace: args.Namespace, Name: args.Name}
		if name == "kube_get" {
			return kubeOutput(reader.AIGet(ctx, args.AssetID, query))
		}
		return kubeOutput(reader.AIDescribe(ctx, args.AssetID, query))
	case "kube_logs":
		var args KubeLogsArgs
		if err := decode(raw, &args); err != nil {
			return Fail(err)
		}
		reader, err := r.kubeReader(args.AssetID)
		if err != nil {
			return Fail(err)
		}
		logs, err := reader.AILogs(ctx, args.AssetID, kube.AILogQuery{
			Namespace: args.Namespace, Pod: args.Pod, Container: args.Container, TailLines: args.TailLines, SinceSeconds: args.SinceSeconds, Previous: args.Previous,
		})
		if err != nil {
			return Fail(err)
		}
		if logs == "" {
			return Output{OK: true, Text: msg.T("The log is empty"), ModelText: "no logs"}
		}
		text, cappedModel, truncated := capHeadTail(RedactText(logs))
		output := Output{OK: true, Text: text, Truncated: truncated}
		if truncated {
			output.ModelText = cappedModel
		}
		return output
	case "kube_events":
		var args KubeEventsArgs
		if err := decode(raw, &args); err != nil {
			return Fail(err)
		}
		reader, err := r.kubeReader(args.AssetID)
		if err != nil {
			return Fail(err)
		}
		if args.Name != "" && strings.TrimSpace(args.Kind) == "" {
			return Fail(invalid("%s", msg.T("kind is required together with name")))
		}
		return kubeOutput(reader.AIEvents(ctx, args.AssetID, kube.AIEventsQuery{
			Kind: args.Kind, Name: args.Name, Namespace: args.Namespace, AllNamespaces: args.AllNamespaces, WarningsOnly: args.WarningsOnly, Limit: args.Limit,
		}))
	case "kube_helm_releases":
		var args KubeHelmReleasesArgs
		if err := decode(raw, &args); err != nil {
			return Fail(err)
		}
		reader, err := r.kubeReader(args.AssetID)
		if err != nil {
			return Fail(err)
		}
		return kubeOutput(reader.AIHelmReleases(ctx, args.AssetID, kube.AIHelmReleasesQuery{Namespace: args.Namespace, AllNamespaces: args.AllNamespaces}))
	case "kube_helm_release":
		var args KubeHelmReleaseArgs
		if err := decode(raw, &args); err != nil {
			return Fail(err)
		}
		reader, err := r.kubeReader(args.AssetID)
		if err != nil {
			return Fail(err)
		}
		return kubeOutput(reader.AIHelmRelease(ctx, args.AssetID, kube.AIHelmReleaseQuery{
			Namespace: args.Namespace, Name: args.Name, Revision: args.Revision, Manifest: args.IncludeManifest,
		}))
	default:
		return Fail(invalid(msg.T("Unknown tool %s"), name))
	}
}
