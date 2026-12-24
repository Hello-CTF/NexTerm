package kube

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"k8s.io/client-go/rest"
)

// Operation describes a mutating action for the production guard and the audit log.
type Operation struct {
	Kind      string          `json:"kind"`
	Resource  KubeResourceRef `json:"resource"`
	Namespace string          `json:"namespace,omitempty"`
	Name      string          `json:"name"`
	Replicas  *int32          `json:"replicas,omitempty"`
	Container string          `json:"container,omitempty"`
	Command   []string        `json:"command,omitempty"`
	// Manifest is the digest of the applied or created YAML: a confirmation answers only for that content, and
	// neither the guard nor the audit log keeps the content, which may hold Secret data.
	Manifest string   `json:"manifest,omitempty"`
	Force    bool     `json:"force,omitempty"`
	Objects  []string `json:"objects,omitempty"`
	// Port, Pod and Listen describe a port forward: the target port, the pod port it reached and the local address.
	Port   uint16 `json:"port,omitempty"`
	Pod    string `json:"pod,omitempty"`
	Listen string `json:"listen,omitempty"`
}

// Operation kinds, also the audit log kinds.
const (
	OperationDelete  = "kube_delete"
	OperationScale   = "kube_scale"
	OperationRestart = "kube_restart"
	OperationExec    = "kube_exec"
)

// MutationGuard decides whether a mutating action may run on an asset; it returns a confirmation challenge
// when the asset is a production environment and the confirmation does not answer it.
type MutationGuard func(ctx context.Context, asset Asset, operation Operation, confirmation json.RawMessage) error

type Auditor interface {
	AuditInsert(context.Context, store.AuditInput) error
}

// KubeStreamEvent is one message of a watch, log or exec stream.
type KubeStreamEvent struct {
	Type    string    `json:"type"`
	Rows    []KubeRow `json:"rows,omitempty"`
	Data    []byte    `json:"data,omitempty"`
	Code    *int      `json:"code,omitempty"`
	Message string    `json:"message,omitempty"`
}

// Stream event types besides the watch change types.
const (
	EventData   = "data"
	EventEnd    = "end"
	EventResync = "RESYNC"
)

type Sink interface {
	Send(context.Context, KubeStreamEvent) error
	Close() error
}

type Service struct {
	resolver AssetResolver
	dialer   DialerFactory
	egress   *netguard.Egress
	policy   Policy
	guard    MutationGuard
	auditor  Auditor
	now      func() time.Time

	mu      sync.Mutex
	clients map[string]*cachedClient
	// auths holds the exec plugin sign-ins by plugin; life ends their runs when the service closes.
	auths   map[string]*execAuth
	life    context.Context
	endLife context.CancelFunc
	streams map[string]*stream
	// reviews records the dry runs and the conflicts of apply calls, so a change is applied only after them.
	reviews map[applyReview]time.Time
	closed  bool
}

type cachedClient struct {
	version string
	client  *client
	// execUnresolved marks a client whose exec plugin command was not found in the user's PATH; it is rebuilt on
	// the next connection, once the PATH may have been resolved or the plugin installed.
	execUnresolved bool
}

type stream struct {
	id           string
	owner        string
	loginSession string
	cancel       context.CancelFunc
	exec         *execSession
	done         chan struct{}
}

type Option func(*Service)

func WithDialerFactory(factory DialerFactory) Option { return func(s *Service) { s.dialer = factory } }

// WithEgress applies the multi-user server's outbound connection policy to API servers reached without a jump host.
func WithEgress(egress *netguard.Egress) Option { return func(s *Service) { s.egress = egress } }
func WithPolicy(policy Policy) Option           { return func(s *Service) { s.policy = policy } }
func WithGuard(guard MutationGuard) Option      { return func(s *Service) { s.guard = guard } }
func WithAuditor(auditor Auditor) Option        { return func(s *Service) { s.auditor = auditor } }

func NewService(resolver AssetResolver, options ...Option) *Service {
	service := &Service{resolver: resolver, now: time.Now, clients: map[string]*cachedClient{}, auths: map[string]*execAuth{}, streams: map[string]*stream{}}
	service.life, service.endLife = context.WithCancel(context.Background())
	for _, option := range options {
		option(service)
	}
	return service
}

func (s *Service) Start(context.Context) error { return nil }

func (s *Service) Shutdown(context.Context) error { return s.Close() }

// Close ends every stream and running exec plugin.
func (s *Service) Close() error {
	s.endLife()
	s.mu.Lock()
	s.closed = true
	streams := make([]*stream, 0, len(s.streams))
	for _, item := range s.streams {
		streams = append(streams, item)
	}
	s.clients = map[string]*cachedClient{}
	s.mu.Unlock()
	for _, item := range streams {
		item.stop()
	}
	return nil
}

// CloseAccountSession ends the streams opened by a signed-out login session.
func (s *Service) CloseAccountSession(sessionID string) error {
	if sessionID == "" {
		return nil
	}
	s.closeWhere(func(item *stream) bool { return item.loginSession == sessionID })
	return nil
}

// CloseAccountUser ends a user's streams except those of one login session.
func (s *Service) CloseAccountUser(userID, exceptSession string) {
	s.closeWhere(func(item *stream) bool {
		return item.owner == userID && (exceptSession == "" || item.loginSession != exceptSession)
	})
}

func (s *Service) closeWhere(match func(*stream) bool) {
	s.mu.Lock()
	var matched []*stream
	for _, item := range s.streams {
		if match(item) {
			matched = append(matched, item)
		}
	}
	s.mu.Unlock()
	for _, item := range matched {
		item.stop()
	}
}

func (item *stream) stop() {
	item.cancel()
	<-item.done
}

func (s *Service) connectionGate() ConnectionGate {
	if gated, ok := s.resolver.(GatedResolver); ok {
		return gated.ConnectionGate()
	}
	return nil
}

// connect resolves an asset for the caller and returns a client for its current version. Every call that reaches a
// cluster comes through here, so nothing is sent to a cluster nobody has connected to here with its present settings.
func (s *Service) connect(ctx context.Context, assetID string) (Asset, *client, error) {
	return s.connectAs(ctx, assetID, accessKnown)
}

// clusterAccess says why a cluster is reached. The zero value is the strict one.
type clusterAccess int

const (
	// accessKnown reaches only a cluster a person connected to here with its present settings.
	accessKnown clusterAccess = iota
	// accessOnce is one call a person asked for in a conversation; it opens the cluster to nothing else.
	accessOnce
	// accessOpen is a person opening the cluster; the other calls may use it from then on.
	accessOpen
)

type personAskedKey struct{}

// AskedByPerson marks the AI calls of a conversation somebody is present in, as opposed to a scheduled or
// event-triggered run.
func AskedByPerson(ctx context.Context) context.Context {
	return context.WithValue(ctx, personAskedKey{}, true)
}

func personAsked(ctx context.Context) bool { return ctx.Value(personAskedKey{}) != nil }

func (s *Service) connectAs(ctx context.Context, assetID string, access clusterAccess) (Asset, *client, error) {
	if s.resolver == nil {
		return Asset{}, nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes clusters are not available here"))
	}
	asset, err := s.resolver.ResolveKubeAsset(ctx, assetID)
	if err != nil {
		return Asset{}, nil, err
	}
	return s.connectTo(ctx, asset, access)
}

func (s *Service) connectTo(ctx context.Context, asset Asset, access clusterAccess) (Asset, *client, error) {
	var err error
	if asset.Kind != AssetKind {
		return Asset{}, nil, ipc.NewError(ipc.CodeBadParam, msg.T("The asset is not a Kubernetes cluster"))
	}
	if gate := s.connectionGate(); gate != nil {
		switch access {
		case accessOpen:
			gate.Choose(asset.OwnerID, asset.ID, asset.Target)
		case accessOnce:
		default:
			if err := gate.Require(ctx, asset.OwnerID, asset.ID, asset.Name, asset.Target); err != nil {
				return Asset{}, nil, err
			}
		}
	}
	key := ipc.OwnerID(ctx) + "\x00" + asset.ID
	s.mu.Lock()
	cached := s.clients[key]
	s.mu.Unlock()
	if cached != nil && cached.version == asset.Version && !cached.execUnresolved {
		return asset, cached.client, nil
	}
	var dial DialContextFunc
	if via := strings.TrimSpace(asset.Options.ViaAssetID); via != "" {
		if s.dialer == nil {
			return Asset{}, nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Jump hosts are not available for Kubernetes clusters here"))
		}
		dial, err = s.dialer(ctx, via)
		if err != nil {
			return Asset{}, nil, err
		}
	}
	config, execUnresolved, err := restConfig(ctx, asset, s.policy, dial)
	if err != nil {
		return Asset{}, nil, err
	}
	if dial == nil && s.egress != nil {
		proxy, guarded := s.egress.OperatorProxy(ctx, config.Proxy, config.Dial)
		config.Proxy, config.Dial = proxy, guarded
	}
	var auth *execAuth
	if config.ExecProvider != nil {
		if auth, err = s.execAuth(config, asset.ID); err != nil {
			return Asset{}, nil, err
		}
	}
	created, err := newClient(config, auth)
	if err != nil {
		return Asset{}, nil, err
	}
	s.mu.Lock()
	if previous := s.clients[key]; previous != nil {
		previous.client.http.CloseIdleConnections()
	}
	s.clients[key] = &cachedClient{version: asset.Version, client: created, execUnresolved: execUnresolved}
	s.mu.Unlock()
	return asset, created, nil
}

// execAuth returns the sign-in of an exec plugin. Clusters whose kubeconfigs run the same plugin the same way share
// one, so a login page opens once for all of them, and a rebuilt client keeps the credential.
func (s *Service) execAuth(config *rest.Config, assetID string) (*execAuth, error) {
	auth, key, err := newExecAuth(s.life, config, s.policy)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if existing := s.auths[key]; existing != nil {
		auth = existing
	} else {
		s.auths[key] = auth
	}
	s.mu.Unlock()
	auth.use(assetID)
	return auth, nil
}

func (s *Service) resource(ctx context.Context, assetID string, ref KubeResourceRef) (Asset, *client, KubeResource, error) {
	asset, c, err := s.connect(ctx, assetID)
	if err != nil {
		return Asset{}, nil, KubeResource{}, err
	}
	resource, err := c.resolve(ctx, ref)
	if err != nil {
		return Asset{}, nil, KubeResource{}, IPCError(err)
	}
	return asset, c, resource, nil
}

func (s *Service) Info(ctx context.Context, assetID string, refresh bool) (KubeClusterInfo, error) {
	return s.info(ctx, assetID, refresh, false)
}

// Connect is Info for a cluster a person opens now; from then on the other calls may use it.
func (s *Service) Connect(ctx context.Context, assetID string, refresh bool) (KubeClusterInfo, error) {
	return s.info(ctx, assetID, refresh, true)
}

func (s *Service) info(ctx context.Context, assetID string, refresh, byHand bool) (KubeClusterInfo, error) {
	access := accessKnown
	if byHand {
		access = accessOpen
	}
	asset, c, err := s.connectAs(ctx, assetID, access)
	if err != nil {
		return KubeClusterInfo{}, err
	}
	info, err := c.discover(ctx, refresh)
	if err != nil {
		return KubeClusterInfo{}, IPCError(err)
	}
	if gate := s.connectionGate(); gate != nil && byHand {
		gate.Confirm(ctx, asset.OwnerID, asset.ID, asset.Target)
	}
	info.DefaultNamespace = asset.Options.Namespace
	if info.DefaultNamespace == "" {
		info.DefaultNamespace = "default"
	}
	return info, nil
}

func (s *Service) Namespaces(ctx context.Context, assetID string) ([]string, error) {
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return nil, err
	}
	names, err := c.namespaces(ctx)
	return names, IPCError(err)
}

func (s *Service) List(ctx context.Context, assetID string, ref KubeResourceRef, namespace, selector string) (KubeTable, error) {
	if err := checkNamespace(namespace); err != nil {
		return KubeTable{}, err
	}
	_, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return KubeTable{}, err
	}
	result, err := c.list(ctx, resource, namespace, selector)
	return result, IPCError(err)
}

func (s *Service) Get(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name string) (string, error) {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return "", err
	}
	_, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return "", err
	}
	text, err := c.getYAML(ctx, resource, namespace, name)
	return text, IPCError(err)
}

func (s *Service) Events(ctx context.Context, assetID, namespace, uid string) ([]KubeEvent, error) {
	if err := checkNamespace(namespace); err != nil {
		return nil, err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return nil, err
	}
	events, err := c.events(ctx, namespace, uid)
	return events, IPCError(err)
}

func (s *Service) Access(ctx context.Context, assetID string, ref KubeResourceRef, namespace string) (KubeAccess, error) {
	if err := checkNamespace(namespace); err != nil {
		return KubeAccess{}, err
	}
	_, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return KubeAccess{}, err
	}
	return c.access(ctx, resource, namespace), nil
}

func (s *Service) Containers(ctx context.Context, assetID, namespace, pod string) (KubePodContainers, error) {
	if err := checkObject("pods", namespace, pod); err != nil {
		return KubePodContainers{}, err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return KubePodContainers{}, err
	}
	containers, err := c.podContainers(ctx, namespace, pod)
	return containers, IPCError(err)
}

// AuditFailure is what an audit row keeps of a failure: the HTTP code and the Status reason, never the API
// server's message, which can echo field values; for a create, the documents that failed by kind and name.
type AuditFailure struct {
	Code      int                  `json:"code,omitempty"`
	Reason    string               `json:"reason"`
	Documents []AuditDocumentError `json:"documents,omitempty"`
}

// AuditDocumentError is one failed document of a create.
type AuditDocumentError struct {
	Index  int    `json:"index"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Code   int    `json:"code,omitempty"`
	Reason string `json:"reason"`
}

// createFailures are the failed documents of a create.
type createFailures []AuditDocumentError

func (f createFailures) Error() string { return fmt.Sprintf("%d documents failed", len(f)) }

func failureReason(err error) (int, string) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		reason := apiErr.Reason
		if reason == "" {
			reason = http.StatusText(apiErr.Code)
		}
		return apiErr.Code, reason
	}
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		return 0, string(ipcErr.Code)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, "Timeout"
	}
	return 0, "RequestFailed"
}

func auditFailure(err error) AuditFailure {
	var documents createFailures
	if errors.As(err, &documents) {
		return AuditFailure{Reason: "DocumentsFailed", Documents: documents}
	}
	code, reason := failureReason(err)
	return AuditFailure{Code: code, Reason: reason}
}

// documentFailure names a failed document for the audit row.
func documentFailure(index int, object map[string]any, err error) AuditDocumentError {
	code, reason := failureReason(err)
	name := stringField(object, "metadata", "name")
	if name == "" {
		name = stringField(object, "metadata", "generateName")
	}
	return AuditDocumentError{Index: index, Kind: stringField(object, "kind"), Name: name, Code: code, Reason: reason}
}

// mutate runs a guarded, audited action.
func (s *Service) mutate(ctx context.Context, asset Asset, operation Operation, confirmation json.RawMessage, run func() error) error {
	if s.guard != nil {
		if err := s.guard(ctx, asset, operation, confirmation); err != nil {
			return err
		}
	}
	err := run()
	s.audit(ctx, asset, operation, err)
	return IPCError(err)
}

func (s *Service) audit(ctx context.Context, asset Asset, operation Operation, failure error) {
	s.auditWith(ctx, asset, operation, failure, nil)
}

// auditWith records an operation with extra payload fields, which must not hold values.
func (s *Service) auditWith(ctx context.Context, asset Asset, operation Operation, failure error, extra map[string]any) {
	if s.auditor == nil {
		return
	}
	payload := map[string]any{"operation": operation, "cluster": asset.Name}
	for key, value := range extra {
		payload[key] = value
	}
	exitCode := int32(0)
	if failure != nil {
		payload["error"] = auditFailure(failure)
		exitCode = 1
	}
	auditCtx, cancel := context.WithTimeout(ipc.WithUserID(context.WithoutCancel(ctx), ipc.OwnerID(ctx)), 5*time.Second)
	defer cancel()
	assetID := asset.ID
	if err := s.auditor.AuditInsert(auditCtx, store.AuditInput{AssetID: &assetID, Source: "user", Kind: operation.Kind, Payload: payload, ExitCode: &exitCode}); err != nil {
		slog.Warn("kubernetes audit failed", "kind", operation.Kind, "error", err)
	}
}

func (s *Service) Delete(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name string, confirmation json.RawMessage) error {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return err
	}
	asset, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return err
	}
	operation := Operation{Kind: OperationDelete, Resource: ref, Namespace: namespace, Name: name}
	return s.mutate(ctx, asset, operation, confirmation, func() error { return c.delete(ctx, resource, namespace, name) })
}

func (s *Service) Scale(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name string, replicas int32, confirmation json.RawMessage) error {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return err
	}
	asset, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return err
	}
	operation := Operation{Kind: OperationScale, Resource: ref, Namespace: namespace, Name: name, Replicas: &replicas}
	return s.mutate(ctx, asset, operation, confirmation, func() error { return c.scale(ctx, resource, namespace, name, replicas) })
}

// Replicas is the desired replica count of a scalable object.
func (s *Service) Replicas(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name string) (int32, error) {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return 0, err
	}
	_, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return 0, err
	}
	replicas, err := c.replicas(ctx, resource, namespace, name)
	return replicas, IPCError(err)
}

func (s *Service) Restart(ctx context.Context, assetID string, ref KubeResourceRef, namespace, name string, confirmation json.RawMessage) error {
	if err := checkObject(ref.Resource, namespace, name); err != nil {
		return err
	}
	asset, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return err
	}
	operation := Operation{Kind: OperationRestart, Resource: ref, Namespace: namespace, Name: name}
	return s.mutate(ctx, asset, operation, confirmation, func() error { return c.restart(ctx, resource, namespace, name, s.now()) })
}

// register adds a stream owned by the caller; run runs in its own goroutine until it returns or the stream is
// closed, and the sink is closed afterwards.
func (s *Service) register(ctx context.Context, sink Sink, exec *execSession, run func(context.Context) KubeStreamEvent) (string, error) {
	if err := ipc.CheckAccountSession(ctx); err != nil {
		return "", err
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	item := &stream{id: hex.EncodeToString(raw[:]), owner: ipc.OwnerID(ctx), loginSession: ipc.AccountSessionID(ctx), cancel: cancel, exec: exec, done: make(chan struct{})}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return "", ipc.NewError(ipc.CodeDisconnected, msg.T("The Kubernetes service has stopped"))
	}
	s.streams[item.id] = item
	s.mu.Unlock()
	go func() {
		defer close(item.done)
		end := run(streamCtx)
		if exec != nil {
			exec.Close()
		}
		sendCtx, cancelSend := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sink.Send(sendCtx, end)
		cancelSend()
		_ = sink.Close()
		cancel()
		s.mu.Lock()
		delete(s.streams, item.id)
		s.mu.Unlock()
	}()
	return item.id, nil
}

func endEvent(err error, code *int) KubeStreamEvent {
	event := KubeStreamEvent{Type: EventEnd, Code: code}
	if err != nil && !errors.Is(err, context.Canceled) {
		if ipcErr := ipc.NormalizeError(IPCError(err)); ipcErr != nil {
			event.Message = ipcErr.Message
		}
	}
	return event
}

// Watch streams the changes of a listed kind from resourceVersion. The stream ends with a RESYNC event; the
// viewer lists again and opens a new watch.
func (s *Service) Watch(ctx context.Context, assetID string, ref KubeResourceRef, namespace, selector, resourceVersion string, sink Sink) (string, error) {
	if err := checkNamespace(namespace); err != nil {
		return "", err
	}
	_, c, resource, err := s.resource(ctx, assetID, ref)
	if err != nil {
		return "", err
	}
	return s.register(ctx, sink, nil, func(streamCtx context.Context) KubeStreamEvent {
		err := c.watch(streamCtx, resource, namespace, selector, resourceVersion, func(event KubeWatchEvent) error {
			return sink.Send(streamCtx, KubeStreamEvent{Type: event.Type, Rows: event.Rows})
		})
		end := KubeStreamEvent{Type: EventResync}
		if err != nil && streamCtx.Err() == nil {
			end.Message = endEvent(err, nil).Message
		}
		return end
	})
}

func (s *Service) Logs(ctx context.Context, assetID, namespace, pod string, options LogOptions, sink Sink) (string, error) {
	if err := checkObject("pods", namespace, pod); err != nil {
		return "", err
	}
	if err := checkContainer(options.Container); err != nil {
		return "", err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return "", err
	}
	return s.register(ctx, sink, nil, func(streamCtx context.Context) KubeStreamEvent {
		err := c.logs(streamCtx, namespace, pod, options, func(data []byte) error {
			return sink.Send(streamCtx, KubeStreamEvent{Type: EventData, Data: data})
		})
		return endEvent(err, nil)
	})
}

// Exec starts a command in a container after the production guard; the stream carries its output and its
// exit code.
func (s *Service) Exec(ctx context.Context, assetID, namespace, pod string, options ExecOptions, confirmation json.RawMessage, sink Sink) (string, error) {
	if err := checkObject("pods", namespace, pod); err != nil {
		return "", err
	}
	if err := checkContainer(options.Container); err != nil {
		return "", err
	}
	asset, c, err := s.connect(ctx, assetID)
	if err != nil {
		return "", err
	}
	operation := Operation{Kind: OperationExec, Resource: podsRef, Namespace: namespace, Name: pod, Container: options.Container, Command: options.Command}
	if s.guard != nil {
		if err := s.guard(ctx, asset, operation, confirmation); err != nil {
			return "", err
		}
	}
	// The stream outlives the call that opens it; only the handshake is bounded.
	var session *execSession
	if err = c.signIn(ctx); err == nil {
		dialCtx, cancelDial := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		session, err = c.exec(dialCtx, namespace, pod, options)
		cancelDial()
	}
	if err != nil {
		// A refused or failed exec is audited too, so the record shows the attempt.
		s.audit(ctx, asset, operation, err)
		return "", IPCError(err)
	}
	id, err := s.register(ctx, sink, session, func(streamCtx context.Context) KubeStreamEvent {
		code, err := session.Run(streamCtx, func(data []byte) error {
			return sink.Send(streamCtx, KubeStreamEvent{Type: EventData, Data: data})
		})
		if err != nil {
			return endEvent(err, nil)
		}
		return endEvent(nil, &code)
	})
	if err != nil {
		session.Close()
	}
	// The exec is audited once it either runs as a stream or fails to become one.
	s.audit(ctx, asset, operation, err)
	return id, err
}

func (s *Service) ownedStream(ctx context.Context, id string) (*stream, error) {
	s.mu.Lock()
	item := s.streams[id]
	s.mu.Unlock()
	if item == nil {
		return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The Kubernetes stream has ended"))
	}
	if item.owner != ipc.OwnerID(ctx) {
		return nil, ipc.NewError(ipc.CodeForbidden, msg.T("You do not have permission to use this Kubernetes stream"))
	}
	return item, nil
}

func (s *Service) ExecInput(ctx context.Context, id string, data []byte) error {
	item, err := s.ownedStream(ctx, id)
	if err != nil {
		return err
	}
	if item.exec == nil {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The stream does not accept input"))
	}
	return IPCError(item.exec.Write(ctx, data))
}

func (s *Service) ExecResize(ctx context.Context, id string, cols, rows uint16) error {
	item, err := s.ownedStream(ctx, id)
	if err != nil {
		return err
	}
	if item.exec == nil || cols == 0 || rows == 0 {
		return nil
	}
	return IPCError(item.exec.Resize(ctx, cols, rows))
}

// CloseStream ends a stream; an already ended stream is not an error.
func (s *Service) CloseStream(ctx context.Context, id string) error {
	item, err := s.ownedStream(ctx, id)
	if err != nil {
		var ipcErr *ipc.Error
		if errors.As(err, &ipcErr) && ipcErr.Code == ipc.CodeNotFound {
			return nil
		}
		return err
	}
	item.stop()
	return nil
}

func (s *Service) ParseKubeconfig(ctx context.Context, text string) ([]KubeconfigContext, error) {
	return ParseKubeconfig(ctx, text, s.policy)
}
