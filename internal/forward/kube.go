package forward

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// KindKube forwards a local port to a Kubernetes pod or service port through the cluster's API server. It needs no
// terminal session: the cluster asset's own connection (and jump host) carries it.
const KindKube = "kube"

// Kubernetes port forward targets.
const (
	KubeTargetPod     = "pod"
	KubeTargetService = "service"
)

// KubeTarget is the pod or service port a kube forward reaches.
type KubeTarget struct {
	AssetID   string `json:"assetId"`
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Port      uint16 `json:"port"`
}

// KubeEndpoint is the pod port a target resolved to; a service resolves to one of its ready pods.
type KubeEndpoint struct {
	Pod  string `json:"pod"`
	Port uint16 `json:"port"`
}

// KubeForward is the Kubernetes side of a kube forward's spec.
type KubeForward struct {
	Target   KubeTarget   `json:"target"`
	Endpoint KubeEndpoint `json:"endpoint"`
}

// KubeForwarder resolves and dials Kubernetes port forwards for the requesting owner.
type KubeForwarder interface {
	// GuardKubeForward asks for the production confirmation before a forward to a production cluster starts or
	// restarts; it returns the challenge while the confirmation does not answer it.
	GuardKubeForward(ctx context.Context, target KubeTarget, confirmation json.RawMessage) error
	ResolveKubeForward(context.Context, KubeTarget) (KubeEndpoint, error)
	DialKubeForward(context.Context, KubeTarget, KubeEndpoint) (net.Conn, error)
	AuditKubeForward(ctx context.Context, target KubeTarget, endpoint KubeEndpoint, listen string)
}

type CreateKubeArgs struct {
	Target KubeTarget `json:"target"`
	// ListenHost is the local bind address; empty means 127.0.0.1.
	ListenHost string `json:"listenHost,omitempty"`
	// ListenPort 0 lets the system choose a free port.
	ListenPort      uint16 `json:"listenPort"`
	AcknowledgeRisk bool   `json:"acknowledgeRisk,omitempty"`
	// Confirmation answers the production challenge of a production cluster.
	Confirmation json.RawMessage `json:"confirmation,omitempty"`
}

type kubeRoute struct {
	target   KubeTarget
	endpoint KubeEndpoint
}

func (s *Service) kubeForwarder() (KubeForwarder, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	if s.kube == nil {
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes port forwarding is not available here"))
	}
	if !s.desktop {
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubernetes port forwarding is only available in the desktop app: in the browser its port would open on the NexTerm host, where other users could reach the cluster with your credentials"))
	}
	return s.kube, nil
}

func validKubeTarget(target KubeTarget) error {
	if strings.TrimSpace(target.AssetID) == "" || strings.TrimSpace(target.Namespace) == "" || strings.TrimSpace(target.Name) == "" {
		return ipc.BadParam(msg.New("Choose the cluster, namespace and object to forward to"))
	}
	if target.Kind != KubeTargetPod && target.Kind != KubeTargetService {
		return ipc.BadParam(msg.New("Port forwards go to a pod or a service"))
	}
	if target.Port == 0 {
		return ipc.BadParam(msg.New("The target port must be between 1 and 65535"))
	}
	return nil
}

// CreateKube listens on a local port and forwards each connection to the target through the cluster's API server.
// A non-loopback bind address exposes the pod without authentication and needs the risk acknowledged.
func (s *Service) CreateKube(ctx context.Context, args CreateKubeArgs) (Spec, error) {
	kube, err := s.kubeForwarder()
	if err != nil {
		return Spec{}, err
	}
	if err := validKubeTarget(args.Target); err != nil {
		return Spec{}, err
	}
	host := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(args.ListenHost), "]"), "[")
	if host == "" {
		host = "127.0.0.1"
	}
	if !isLoopbackHost(host) && net.ParseIP(host) == nil {
		return Spec{}, ipc.BadParam(msg.New("The bind address must be an IP address or localhost"))
	}
	if !isLoopbackHost(host) && !args.AcknowledgeRisk {
		return Spec{}, ipc.NewError(ipc.CodeNeedsConfirm, msg.T("A port forward on a non-loopback address lets anyone who can reach it into the pod without authentication. You must confirm the exposure risk.")).WithDetail(ExposureRisk{
			Risk:           "unauthenticated_exposed_kube_forward",
			ListenHost:     host,
			Authentication: "none",
		})
	}
	if err := kube.GuardKubeForward(ctx, args.Target, args.Confirmation); err != nil {
		return Spec{}, err
	}
	endpoint, err := kube.ResolveKubeForward(ctx, args.Target)
	if err != nil {
		return Spec{}, err
	}
	listener, err := s.listen("tcp", net.JoinHostPort(host, strconv.Itoa(int(args.ListenPort))))
	if err != nil {
		return Spec{}, ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Failed to listen on the forwarding port: %s", err.Error()), err)
	}
	spec, err := s.startKube(ctx, ids.New(), host, listener, kubeRoute{target: args.Target, endpoint: endpoint})
	if err != nil {
		return Spec{}, err
	}
	kube.AuditKubeForward(ctx, args.Target, endpoint, net.JoinHostPort(host, strconv.Itoa(int(spec.ListenPort))))
	return spec, nil
}

func kubeSpec(id, host string, port uint16, route kubeRoute, createdAt int64) Spec {
	label := route.target.Kind + "/" + route.target.Name
	targetPort := route.target.Port
	return Spec{
		ID: id, HostID: route.target.AssetID, Status: StatusActive, ListenHost: host, ListenPort: port,
		TargetHost: &label, TargetPort: &targetPort, Kind: KindKube, CreatedAt: createdAt,
		Kube: &KubeForward{Target: route.target, Endpoint: route.endpoint},
	}
}

func listenerPort(listener net.Listener) (uint16, error) {
	_, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return 0, err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return 0, errors.New("invalid listen port")
	}
	return uint16(port), nil
}

func (s *Service) startKube(ctx context.Context, id, host string, listener net.Listener, route kubeRoute) (Spec, error) {
	port, err := listenerPort(listener)
	if err != nil {
		_ = listener.Close()
		return Spec{}, ipc.WrapError(ipc.CodeInternal, msg.T("The forwarding listen port is invalid"), err)
	}
	spec := kubeSpec(id, host, port, route, s.now().UnixMilli())
	f := s.newForwarder(ctx, spec, ipc.OwnerID(ctx), "", listener)
	f.kube = &route
	f.loginSession = ipc.AccountSessionID(ctx)
	f.wg.Add(1)
	s.mu.Lock()
	if s.closed || s.forwards[id] != nil {
		s.mu.Unlock()
		f.wg.Done()
		f.initiateStop()
		return Spec{}, ipc.NewError(ipc.CodeInternal, msg.T("The forward ID conflicts or the service is closed"))
	}
	s.forwards[id] = f
	s.mu.Unlock()
	go f.acceptLoop()
	return spec, nil
}

// handleKube relays one connection to the pod. Each connection stands alone: a failed dial or a broken stream ends
// that connection, its error shows on the forward, and the listener stays up. After a break, or when the dial
// fails, the target is resolved again, so a service moves on to a ready pod; only a target left without a pod (the
// pod is gone or not running, the service has no ready pod) stops the forward, and the user restarts it.
func (f *forwarder) handleKube(client net.Conn) error {
	kube := f.service.kube
	route, stale := f.kubeState()
	var upstream net.Conn
	var err error
	if !stale {
		upstream, err = kube.DialKubeForward(f.ctx, route.target, route.endpoint)
	}
	if f.ctx.Err() != nil {
		closeConn(upstream)
		return f.ctx.Err()
	}
	if stale || err != nil {
		endpoint, resolveErr := kube.ResolveKubeForward(f.ctx, route.target)
		if f.ctx.Err() != nil {
			return f.ctx.Err()
		}
		if resolveErr != nil {
			if podGone(resolveErr) {
				// The listener closes before the forward reads as failed, so a failed forward never accepts.
				f.initiateStop()
				f.service.setFailed(f, msg.Sprintf("The port forward stopped: %s", errorMessage(resolveErr)))
			} else {
				f.service.setError(f, msg.Sprintf("A connection failed: %s", errorMessage(resolveErr)))
			}
			return resolveErr
		}
		moved := endpoint != route.endpoint
		route = f.setKubeEndpoint(endpoint)
		if stale || moved {
			upstream, err = kube.DialKubeForward(f.ctx, route.target, route.endpoint)
		}
	}
	if err != nil {
		if f.ctx.Err() == nil {
			f.service.setError(f, msg.Sprintf("A connection failed: %s", errorMessage(err)))
		}
		return err
	}
	if err := f.relayTracked(client, upstream); err != nil {
		return err
	}
	streamed, ok := upstream.(interface{ StreamError() error })
	if !ok || f.ctx.Err() != nil {
		return nil
	}
	streamErr := streamed.StreamError()
	if streamErr == nil {
		return nil
	}
	var reported interface{ PortForwardFailure() bool }
	if errors.As(streamErr, &reported) && reported.PortForwardFailure() {
		// The pod refused this connection; the pod itself is still there.
		f.service.setError(f, streamErr.Error())
		return nil
	}
	f.service.setError(f, msg.Sprintf("A connection broke: %s", errorMessage(streamErr)))
	f.service.mu.Lock()
	f.kubeStale = true
	f.service.mu.Unlock()
	return nil
}

// maxKubeConnections caps the connections one kube forward relays at once.
const maxKubeConnections = 64

func (f *forwarder) admitKube() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kubeActive >= maxKubeConnections {
		return false
	}
	f.kubeActive++
	return true
}

func (f *forwarder) releaseKube() {
	f.mu.Lock()
	f.kubeActive--
	f.mu.Unlock()
}

func closeConn(conn net.Conn) {
	if conn != nil {
		_ = conn.Close()
	}
}

// podGone reports whether resolving found no pod to forward to, as opposed to failing to ask the cluster.
func podGone(err error) bool {
	var ipcErr *ipc.Error
	return errors.As(err, &ipcErr) && ipcErr.Code == ipc.CodeNotFound
}

func (f *forwarder) kubeState() (kubeRoute, bool) {
	f.service.mu.Lock()
	defer f.service.mu.Unlock()
	return *f.kube, f.kubeStale
}

// setKubeEndpoint records the pod the target now resolves to; a move to another pod is audited like a start.
func (f *forwarder) setKubeEndpoint(endpoint KubeEndpoint) kubeRoute {
	s := f.service
	s.mu.Lock()
	moved := f.kube.endpoint != endpoint
	f.kube.endpoint = endpoint
	f.kubeStale = false
	if f.spec.Kube != nil {
		updated := *f.spec.Kube
		updated.Endpoint = endpoint
		f.spec.Kube = &updated
	}
	route := *f.kube
	listen := net.JoinHostPort(f.spec.ListenHost, strconv.Itoa(int(f.spec.ListenPort)))
	s.mu.Unlock()
	if moved {
		s.kube.AuditKubeForward(f.ctx, route.target, endpoint, listen)
	}
	return route
}

func errorMessage(err error) string {
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) && ipcErr.Message != "" {
		return ipcErr.Message
	}
	return err.Error()
}

// setError records a connection error on a forward that keeps running.
func (s *Service) setError(f *forwarder, message string) {
	s.mu.Lock()
	if s.forwards[f.id] == f {
		f.spec.Error = message
	}
	s.mu.Unlock()
}

// retryKube restarts a kube forward on its address: the target is resolved again, so a service moves to a ready
// pod after a restart.
func (s *Service) retryKube(ctx context.Context, previous *forwarder, confirmation json.RawMessage) (Spec, error) {
	kube, err := s.kubeForwarder()
	if err != nil {
		return Spec{}, err
	}
	s.mu.Lock()
	target := previous.kube.target
	s.mu.Unlock()
	// A production cluster asks again on every restart; the challenge leaves the forward as it is.
	if err := kube.GuardKubeForward(ctx, target, confirmation); err != nil {
		return Spec{}, err
	}
	s.mu.Lock()
	if s.forwards[previous.id] != previous || previous.retrying {
		s.mu.Unlock()
		return Spec{}, ipc.NewError(ipc.CodeBadParam, msg.T("The forward is reconnecting. Please wait."))
	}
	previous.retrying = true
	previous.spec.Status = StatusReconnecting
	previous.spec.Error = ""
	oldSpec := previous.spec
	route := *previous.kube
	s.mu.Unlock()
	if err := previous.stopAndWait(); err != nil {
		s.report(msg.Errorf("Failed to close the old listener of forward %s: %w", previous.id, err))
	}
	endpoint, err := kube.ResolveKubeForward(ctx, route.target)
	if err != nil {
		s.setFailed(previous, msg.Sprintf("Forward reconnection failed: %s", errorMessage(err)))
		return Spec{}, err
	}
	route.endpoint = endpoint
	listener, err := s.listen("tcp", net.JoinHostPort(oldSpec.ListenHost, strconv.Itoa(int(oldSpec.ListenPort))))
	if err != nil {
		s.setFailed(previous, msg.Sprintf("Failed to re-listen on the forwarding port: %s", err.Error()))
		return Spec{}, ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Failed to re-listen on the forwarding port: %s", err.Error()), err)
	}
	spec := kubeSpec(oldSpec.ID, oldSpec.ListenHost, oldSpec.ListenPort, route, oldSpec.CreatedAt)
	replacement := s.newForwarder(ctx, spec, previous.owner, "", listener)
	replacement.kube = &route
	replacement.loginSession = previous.loginSession
	replacement.wg.Add(1)
	s.mu.Lock()
	if s.closed || s.forwards[previous.id] != previous {
		s.mu.Unlock()
		replacement.wg.Done()
		replacement.initiateStop()
		return Spec{}, ipc.NewError(ipc.CodeNotFound, msg.T("The forward has changed. Refresh and try again."))
	}
	s.forwards[previous.id] = replacement
	s.mu.Unlock()
	go replacement.acceptLoop()
	kube.AuditKubeForward(ctx, route.target, endpoint, net.JoinHostPort(spec.ListenHost, strconv.Itoa(int(spec.ListenPort))))
	return spec, nil
}

// CloseAccountSession stops the kube forwards a signed-out login session started. SSH forwards end with their
// terminal sessions.
func (s *Service) CloseAccountSession(sessionID string) error {
	if sessionID == "" {
		return nil
	}
	s.removeKubeWhere(func(f *forwarder) bool { return f.loginSession == sessionID })
	return nil
}

// CloseAccountUser stops a user's kube forwards except those of one login session.
func (s *Service) CloseAccountUser(userID, exceptSession string) {
	s.removeKubeWhere(func(f *forwarder) bool {
		return f.owner == userID && (exceptSession == "" || f.loginSession != exceptSession)
	})
}

func (s *Service) removeKubeWhere(match func(*forwarder) bool) {
	s.mu.Lock()
	var matched []*forwarder
	for id, f := range s.forwards {
		if f.kind == KindKube && match(f) {
			matched = append(matched, f)
			delete(s.forwards, id)
		}
	}
	s.mu.Unlock()
	for _, f := range matched {
		if err := f.stopAndWait(); err != nil {
			s.report(msg.Errorf("Failed to close the listener of forward %s: %w", f.id, err))
		}
	}
}
