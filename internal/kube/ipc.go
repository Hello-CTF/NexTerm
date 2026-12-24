package kube

import (
	"context"
	"encoding/json"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

type kubeExecPluginApproveRequest struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// Env is the plugin's NAME=value environment as the approval dialog showed it.
	Env []string `json:"env,omitempty"`
}

type kubeKubeconfigParseRequest struct {
	Kubeconfig string `json:"kubeconfig"`
}

type kubeAssetRequest struct {
	AssetID string `json:"assetId"`
	Refresh bool   `json:"refresh,omitempty"`
}

type kubeInfoRequest struct {
	AssetID string `json:"assetId"`
	Refresh bool   `json:"refresh,omitempty"`
	// Connect says that a person opened the cluster now.
	Connect bool `json:"connect,omitempty"`
}

type kubeListRequest struct {
	AssetID       string          `json:"assetId"`
	Resource      KubeResourceRef `json:"resource"`
	Namespace     string          `json:"namespace,omitempty"`
	LabelSelector string          `json:"labelSelector,omitempty"`
}

type kubeWatchRequest struct {
	AssetID         string          `json:"assetId"`
	Resource        KubeResourceRef `json:"resource"`
	Namespace       string          `json:"namespace,omitempty"`
	LabelSelector   string          `json:"labelSelector,omitempty"`
	ResourceVersion string          `json:"resourceVersion"`
}

type kubeObjectRequest struct {
	AssetID   string          `json:"assetId"`
	Resource  KubeResourceRef `json:"resource"`
	Namespace string          `json:"namespace,omitempty"`
	Name      string          `json:"name"`
	// ProductionConfirmation answers the production challenge of a previous attempt.
	ProductionConfirmation json.RawMessage `json:"productionConfirmation,omitempty"`
}

type kubeScaleRequest struct {
	AssetID                string          `json:"assetId"`
	Resource               KubeResourceRef `json:"resource"`
	Namespace              string          `json:"namespace,omitempty"`
	Name                   string          `json:"name"`
	Replicas               int32           `json:"replicas"`
	ProductionConfirmation json.RawMessage `json:"productionConfirmation,omitempty"`
}

type kubeEventsRequest struct {
	AssetID   string `json:"assetId"`
	Namespace string `json:"namespace,omitempty"`
	UID       string `json:"uid"`
}

type kubePodRequest struct {
	AssetID   string `json:"assetId"`
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
}

type kubeLogsRequest struct {
	AssetID    string `json:"assetId"`
	Namespace  string `json:"namespace"`
	Pod        string `json:"pod"`
	Container  string `json:"container,omitempty"`
	TailLines  int64  `json:"tailLines,omitempty"`
	Follow     bool   `json:"follow,omitempty"`
	Timestamps bool   `json:"timestamps,omitempty"`
	Previous   bool   `json:"previous,omitempty"`
}

type kubeExecRequest struct {
	AssetID                string          `json:"assetId"`
	Namespace              string          `json:"namespace"`
	Pod                    string          `json:"pod"`
	Container              string          `json:"container,omitempty"`
	Command                []string        `json:"command"`
	Cols                   uint16          `json:"cols"`
	Rows                   uint16          `json:"rows"`
	ProductionConfirmation json.RawMessage `json:"productionConfirmation,omitempty"`
}

type kubeApplyRequest struct {
	AssetID   string          `json:"assetId"`
	Resource  KubeResourceRef `json:"resource"`
	Namespace string          `json:"namespace,omitempty"`
	Name      string          `json:"name"`
	// Original is the YAML the editor opened; the merge patch fallback sends its difference to YAML.
	Original               string          `json:"original"`
	YAML                   string          `json:"yaml"`
	DryRun                 bool            `json:"dryRun,omitempty"`
	Force                  bool            `json:"force,omitempty"`
	ProductionConfirmation json.RawMessage `json:"productionConfirmation,omitempty"`
}

type kubeCreateRequest struct {
	AssetID                string          `json:"assetId"`
	Namespace              string          `json:"namespace,omitempty"`
	YAML                   string          `json:"yaml"`
	DryRun                 bool            `json:"dryRun,omitempty"`
	ProductionConfirmation json.RawMessage `json:"productionConfirmation,omitempty"`
}

type kubeOverviewRequest struct {
	// AssetIDs selects clusters; empty reads every cluster asset of the caller.
	AssetIDs []string `json:"assetIds,omitempty"`
}

type kubeHelmListRequest struct {
	AssetID   string `json:"assetId"`
	Namespace string `json:"namespace,omitempty"`
}

type kubeHelmReleaseRequest struct {
	AssetID   string `json:"assetId"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Revision 0 reads the newest revision.
	Revision int `json:"revision,omitempty"`
}

type kubeHelmUninstallRequest struct {
	AssetID   string `json:"assetId"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Digest is the digest of the reviewed uninstall plan.
	Digest string `json:"digest"`
	// ConfirmWide confirms deleting the cluster-scoped objects and those outside the release namespace.
	ConfirmWide            bool            `json:"confirmWide,omitempty"`
	ProductionConfirmation json.RawMessage `json:"productionConfirmation,omitempty"`
}

type kubeStreamRequest struct {
	StreamID string `json:"streamId"`
}

type kubeExecInputRequest struct {
	StreamID string `json:"streamId"`
	// Data is the input, base64-encoded.
	Data []byte `json:"data"`
}

type kubeExecResizeRequest struct {
	StreamID string `json:"streamId"`
	Cols     uint16 `json:"cols"`
	Rows     uint16 `json:"rows"`
}

type kubeStreamResult struct {
	StreamID string `json:"streamId"`
}

// jsonSink sends stream events on the call's channel.
type jsonSink struct {
	stream *ipc.TypedJSONStream[KubeStreamEvent]
}

func (s jsonSink) Send(ctx context.Context, event KubeStreamEvent) error {
	return s.stream.Send(ctx, event)
}
func (s jsonSink) Close() error      { return s.stream.Close() }
func (s jsonSink) UnwrapStream() any { return s.stream }

func openSink(ctx context.Context, call *ipc.Call) (Sink, error) {
	if call == nil || call.Streams == nil || call.Channel.ID == "" {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The request has no stream channel"))
	}
	stream, err := ipc.OpenTypedJSONStream[KubeStreamEvent](ctx, call.Streams, call.Channel)
	if err != nil {
		return nil, err
	}
	return jsonSink{stream: stream}, nil
}

// streamWith opens the call's channel and starts a stream on it; the channel closes again when starting fails. The
// stream ends with its page: a quiet one would not notice by itself.
func (s *Service) streamWith(ctx context.Context, call *ipc.Call, start func(Sink) (string, error)) (kubeStreamResult, error) {
	sink, err := openSink(ctx, call)
	if err != nil {
		return kubeStreamResult{}, err
	}
	id, err := start(sink)
	if err != nil {
		_ = sink.Close()
		return kubeStreamResult{}, err
	}
	closeCtx := context.WithoutCancel(ctx)
	ipc.OnPageReplaced(sink, func() { _ = s.CloseStream(closeCtx, id) })
	return kubeStreamResult{StreamID: id}, nil
}

func (s *Service) RegisterCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "kube_kubeconfig_parse", func(ctx context.Context, _ *ipc.Call, input kubeKubeconfigParseRequest) ([]KubeconfigContext, error) {
				return s.ParseKubeconfig(ctx, input.Kubeconfig)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_exec_plugin_approve", func(ctx context.Context, _ *ipc.Call, input kubeExecPluginApproveRequest) (KubeExecPlugin, error) {
				return s.ApproveExecPlugin(ctx, input.Command, input.Args, input.Env)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_info", func(ctx context.Context, _ *ipc.Call, input kubeInfoRequest) (KubeClusterInfo, error) {
				if input.Connect {
					return s.Connect(ctx, input.AssetID, input.Refresh)
				}
				return s.Info(ctx, input.AssetID, input.Refresh)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_overview", func(ctx context.Context, _ *ipc.Call, input kubeOverviewRequest) ([]KubeClusterSummary, error) {
				return s.Overview(ctx, input.AssetIDs)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_search", func(ctx context.Context, _ *ipc.Call, input KubeSearchQuery) (KubeSearchResult, error) {
				return s.Search(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_helm_releases", func(ctx context.Context, _ *ipc.Call, input kubeHelmListRequest) (HelmReleaseList, error) {
				return s.HelmReleases(ctx, input.AssetID, input.Namespace)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_helm_history", func(ctx context.Context, _ *ipc.Call, input kubeHelmReleaseRequest) ([]HelmRelease, error) {
				return s.HelmHistory(ctx, input.AssetID, input.Namespace, input.Name)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_helm_release", func(ctx context.Context, _ *ipc.Call, input kubeHelmReleaseRequest) (HelmReleaseDetail, error) {
				return s.HelmRelease(ctx, input.AssetID, input.Namespace, input.Name, input.Revision)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_helm_uninstall_plan", func(ctx context.Context, _ *ipc.Call, input kubeHelmReleaseRequest) (HelmUninstallPlan, error) {
				return s.HelmUninstallPlan(ctx, input.AssetID, input.Namespace, input.Name)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_helm_uninstall", func(ctx context.Context, _ *ipc.Call, input kubeHelmUninstallRequest) (HelmUninstallResult, error) {
				return s.HelmUninstall(ctx, input.AssetID, input.Namespace, input.Name, input.Digest, input.ConfirmWide, input.ProductionConfirmation)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_namespaces", func(ctx context.Context, _ *ipc.Call, input kubeAssetRequest) ([]string, error) {
				return s.Namespaces(ctx, input.AssetID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_list", func(ctx context.Context, _ *ipc.Call, input kubeListRequest) (KubeTable, error) {
				return s.List(ctx, input.AssetID, input.Resource, input.Namespace, input.LabelSelector)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_watch", func(ctx context.Context, call *ipc.Call, input kubeWatchRequest) (kubeStreamResult, error) {
				return s.streamWith(ctx, call, func(sink Sink) (string, error) {
					return s.Watch(ctx, input.AssetID, input.Resource, input.Namespace, input.LabelSelector, input.ResourceVersion, sink)
				})
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_get", func(ctx context.Context, _ *ipc.Call, input kubeObjectRequest) (string, error) {
				return s.Get(ctx, input.AssetID, input.Resource, input.Namespace, input.Name)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_edit_yaml", func(ctx context.Context, _ *ipc.Call, input kubeObjectRequest) (string, error) {
				return s.EditYAML(ctx, input.AssetID, input.Resource, input.Namespace, input.Name)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_apply", func(ctx context.Context, _ *ipc.Call, input kubeApplyRequest) (KubeApplyResult, error) {
				return s.Apply(ctx, input.AssetID, input.Resource, input.Namespace, input.Name, input.Original, input.YAML, input.DryRun, input.Force, input.ProductionConfirmation)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_create", func(ctx context.Context, _ *ipc.Call, input kubeCreateRequest) (KubeCreateResult, error) {
				return s.Create(ctx, input.AssetID, input.Namespace, input.YAML, input.DryRun, input.ProductionConfirmation)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_events", func(ctx context.Context, _ *ipc.Call, input kubeEventsRequest) ([]KubeEvent, error) {
				return s.Events(ctx, input.AssetID, input.Namespace, input.UID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_access", func(ctx context.Context, _ *ipc.Call, input kubeListRequest) (KubeAccess, error) {
				return s.Access(ctx, input.AssetID, input.Resource, input.Namespace)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_containers", func(ctx context.Context, _ *ipc.Call, input kubePodRequest) (KubePodContainers, error) {
				return s.Containers(ctx, input.AssetID, input.Namespace, input.Pod)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_delete", func(ctx context.Context, _ *ipc.Call, input kubeObjectRequest) (any, error) {
				return nil, s.Delete(ctx, input.AssetID, input.Resource, input.Namespace, input.Name, input.ProductionConfirmation)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_scale", func(ctx context.Context, _ *ipc.Call, input kubeScaleRequest) (any, error) {
				return nil, s.Scale(ctx, input.AssetID, input.Resource, input.Namespace, input.Name, input.Replicas, input.ProductionConfirmation)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_replicas", func(ctx context.Context, _ *ipc.Call, input kubeObjectRequest) (int32, error) {
				return s.Replicas(ctx, input.AssetID, input.Resource, input.Namespace, input.Name)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_restart", func(ctx context.Context, _ *ipc.Call, input kubeObjectRequest) (any, error) {
				return nil, s.Restart(ctx, input.AssetID, input.Resource, input.Namespace, input.Name, input.ProductionConfirmation)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_logs", func(ctx context.Context, call *ipc.Call, input kubeLogsRequest) (kubeStreamResult, error) {
				return s.streamWith(ctx, call, func(sink Sink) (string, error) {
					return s.Logs(ctx, input.AssetID, input.Namespace, input.Pod, LogOptions{
						Container: input.Container, TailLines: input.TailLines, Follow: input.Follow, Timestamps: input.Timestamps, Previous: input.Previous,
					}, sink)
				})
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_exec", func(ctx context.Context, call *ipc.Call, input kubeExecRequest) (kubeStreamResult, error) {
				return s.streamWith(ctx, call, func(sink Sink) (string, error) {
					return s.Exec(ctx, input.AssetID, input.Namespace, input.Pod, ExecOptions{
						Container: input.Container, Command: input.Command, TTY: true, Cols: input.Cols, Rows: input.Rows,
					}, input.ProductionConfirmation, sink)
				})
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_exec_input", func(ctx context.Context, _ *ipc.Call, input kubeExecInputRequest) (any, error) {
				return nil, s.ExecInput(ctx, input.StreamID, input.Data)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_exec_resize", func(ctx context.Context, _ *ipc.Call, input kubeExecResizeRequest) (any, error) {
				return nil, s.ExecResize(ctx, input.StreamID, input.Cols, input.Rows)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "kube_stream_close", func(ctx context.Context, _ *ipc.Call, input kubeStreamRequest) (any, error) {
				return nil, s.CloseStream(ctx, input.StreamID)
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}
