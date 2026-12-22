package kube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/coder/websocket"
)

// Port forward targets.
const (
	ForwardPod     = "pod"
	ForwardService = "service"
	// OperationPortForward is the audit kind of a started port forward.
	OperationPortForward = "kube_port_forward"
)

// portForwardProtocol is the WebSocket port forward protocol of the kubelet streaming server, which the API server
// proxies: each port has a data channel (2n) and an error channel (2n+1), the server first writes the port as a
// little-endian uint16 on both, and one WebSocket carries one TCP connection. The SPDY protocols are not used, so
// the dial goes through the same transport (and jump host) as exec.
const portForwardProtocol = "v4.channel.k8s.io"

// PortForwardTarget names what a local port forwards to: a pod port, or a service port that resolves to a ready
// pod of the service.
type PortForwardTarget struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Port      uint16 `json:"port"`
}

// PortForwardEndpoint is the pod port a target resolved to.
type PortForwardEndpoint struct {
	Pod  string `json:"pod"`
	Port uint16 `json:"port"`
}

type podSummary struct {
	Metadata struct {
		Name              string `json:"name"`
		DeletionTimestamp string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Ports []struct {
				Name          string `json:"name"`
				ContainerPort int32  `json:"containerPort"`
				Protocol      string `json:"protocol"`
			} `json:"ports"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

func (p podSummary) ready() bool {
	if p.Status.Phase != "Running" || p.Metadata.DeletionTimestamp != "" {
		return false
	}
	for _, condition := range p.Status.Conditions {
		if condition.Type == "Ready" {
			return condition.Status == "True"
		}
	}
	return false
}

// namedPort finds a container port by name.
func (p podSummary) namedPort(name string) (uint16, bool) {
	for _, container := range p.Spec.Containers {
		for _, port := range container.Ports {
			if port.Name == name && port.ContainerPort > 0 && port.ContainerPort <= 65535 {
				return uint16(port.ContainerPort), true
			}
		}
	}
	return 0, false
}

// resolveForward finds the pod and port of a target. A service resolves like kubectl port-forward: its port's
// targetPort (a number or a container port name) on the first ready pod its selector matches.
func (c *client) resolveForward(ctx context.Context, target PortForwardTarget) (PortForwardEndpoint, error) {
	if target.Namespace == "" || target.Name == "" || target.Port == 0 {
		return PortForwardEndpoint{}, ipc.NewError(ipc.CodeBadParam, msg.T("Choose the namespace, object and port to forward to"))
	}
	if err := checkObject(target.Kind+"s", target.Namespace, target.Name); err != nil {
		return PortForwardEndpoint{}, err
	}
	switch target.Kind {
	case ForwardPod:
		var pod podSummary
		if err := c.getJSON(ctx, resourcePath(podsRef, true, target.Namespace, target.Name, ""), nil, &pod); err != nil {
			return PortForwardEndpoint{}, err
		}
		if pod.Status.Phase != "Running" {
			return PortForwardEndpoint{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The pod %s is not running", target.Name))
		}
		return PortForwardEndpoint{Pod: target.Name, Port: target.Port}, nil
	case ForwardService:
		return c.resolveService(ctx, target)
	}
	return PortForwardEndpoint{}, ipc.NewError(ipc.CodeBadParam, msg.T("Port forwards go to a pod or a service"))
}

func (c *client) resolveService(ctx context.Context, target PortForwardTarget) (PortForwardEndpoint, error) {
	var service struct {
		Spec struct {
			Selector map[string]string `json:"selector"`
			Ports    []struct {
				Port       int32 `json:"port"`
				TargetPort any   `json:"targetPort"`
			} `json:"ports"`
		} `json:"spec"`
	}
	if err := c.getJSON(ctx, resourcePath(servicesRef, true, target.Namespace, target.Name, ""), nil, &service); err != nil {
		return PortForwardEndpoint{}, err
	}
	if len(service.Spec.Selector) == 0 {
		return PortForwardEndpoint{}, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The service %s has no pod selector", target.Name))
	}
	var targetPort any
	found := false
	for _, port := range service.Spec.Ports {
		if port.Port == int32(target.Port) {
			targetPort, found = port.TargetPort, true
			break
		}
	}
	if !found {
		return PortForwardEndpoint{}, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The service %s has no port %d", target.Name, target.Port))
	}
	keys := make([]string, 0, len(service.Spec.Selector))
	for key := range service.Spec.Selector {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	selector := make([]string, 0, len(keys))
	for _, key := range keys {
		selector = append(selector, key+"="+service.Spec.Selector[key])
	}
	var pods struct {
		Items []podSummary `json:"items"`
	}
	query := url.Values{"labelSelector": {strings.Join(selector, ",")}}
	if err := c.getJSON(ctx, "/api/v1/namespaces/"+url.PathEscape(target.Namespace)+"/pods", query, &pods); err != nil {
		return PortForwardEndpoint{}, err
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Metadata.Name < pods.Items[j].Metadata.Name })
	for _, pod := range pods.Items {
		if !pod.ready() {
			continue
		}
		port := target.Port
		switch value := targetPort.(type) {
		case float64:
			if value > 0 && value <= 65535 {
				port = uint16(value)
			}
		case string:
			if number, err := strconv.ParseUint(value, 10, 16); err == nil && number > 0 {
				port = uint16(number)
			} else if named, ok := pod.namedPort(value); ok {
				port = named
			} else {
				continue
			}
		}
		return PortForwardEndpoint{Pod: pod.Metadata.Name, Port: port}, nil
	}
	return PortForwardEndpoint{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The service %s has no ready pod", target.Name))
}

// PortForwardError is a failure the API server reported on a port's error channel, such as a refused connection
// inside the pod.
type PortForwardError struct{ Message string }

func (e *PortForwardError) Error() string { return e.Message }

// PortForwardFailure marks the error as one connection's failure, after which the forward keeps listening.
func (e *PortForwardError) PortForwardFailure() bool { return true }

// dialForward opens one forwarded connection to a pod port.
func (c *client) dialForward(ctx context.Context, namespace string, endpoint PortForwardEndpoint) (*forwardConn, error) {
	transport, release, err := c.execTransport()
	if err != nil {
		return nil, ipc.BadParam(msg.Errorf("The Kubernetes client configuration is invalid: %w", err))
	}
	defer release()
	query := url.Values{"ports": {strconv.Itoa(int(endpoint.Port))}}
	target := c.base + resourcePath(podsRef, true, namespace, endpoint.Pod, "portforward") + "?" + query.Encode()
	conn, response, err := websocket.Dial(ctx, target, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: transport},
		Subprotocols: []string{portForwardProtocol},
	})
	if err != nil {
		if response != nil && response.StatusCode >= 300 {
			return nil, &APIError{Code: response.StatusCode, Message: response.Status}
		}
		return nil, err
	}
	if conn.Subprotocol() != portForwardProtocol {
		_ = conn.CloseNow()
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The API server does not support WebSocket port forwarding"))
	}
	conn.SetReadLimit(execReadLimit)
	readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	forwarded := &forwardConn{conn: conn, ctx: readCtx, cancel: cancel}
	keepAlive(readCtx, conn, &forwarded.live, forwarded.lost)
	return forwarded, nil
}

// forwardConn is one forwarded TCP connection over the WebSocket port forward protocol. The protocol cannot pass a
// half-close on, so it has no CloseWrite: when the local side ends, the relay closes the stream.
type forwardConn struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	readMu     sync.Mutex
	pending    []byte
	dataHeader bool
	errHeader  bool
	readErr    error

	writeMu   sync.Mutex
	closeOnce sync.Once
	// pingErr is set when the pod side stopped answering pings; it is kept apart from readMu, which a blocked Read
	// holds.
	pingErr atomic.Pointer[error]
	live    liveness
}

// lost closes a connection whose keepalive ping went unanswered; StreamError then reports it.
func (f *forwardConn) lost(err error) {
	wrapped := msg.Errorf("The connection to the pod stopped answering: %w", err)
	f.pingErr.Store(&wrapped)
	_ = f.Close()
}

// Read returns the pod's bytes; the port header the server writes first on each channel is dropped. An error
// channel message ends the connection with a PortForwardError.
func (f *forwardConn) Read(buffer []byte) (int, error) {
	f.readMu.Lock()
	defer f.readMu.Unlock()
	for len(f.pending) == 0 {
		if f.readErr != nil {
			return 0, f.readErr
		}
		kind, frame, err := f.live.read(f.ctx, f.conn)
		if err != nil {
			status := websocket.CloseStatus(err)
			if status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway || errors.Is(err, io.EOF) || f.ctx.Err() != nil {
				f.readErr = io.EOF
			} else {
				f.readErr = err
			}
			continue
		}
		if kind != websocket.MessageBinary || len(frame) == 0 {
			continue
		}
		payload := frame[1:]
		switch frame[0] {
		case 0:
			if !f.dataHeader {
				if len(payload) < 2 {
					continue
				}
				f.dataHeader = true
				payload = payload[2:]
			}
			f.pending = payload
		case 1:
			if !f.errHeader {
				if len(payload) < 2 {
					continue
				}
				f.errHeader = true
				payload = payload[2:]
			}
			if text := strings.TrimSpace(string(payload)); text != "" {
				f.readErr = &PortForwardError{Message: text}
			}
		}
	}
	count := copy(buffer, f.pending)
	f.pending = f.pending[count:]
	return count, nil
}

// maxForwardFrame keeps written frames well below the read limits of WebSocket servers (32 KiB is common).
const maxForwardFrame = 16 << 10

func (f *forwardConn) Write(data []byte) (int, error) {
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	written := 0
	for written < len(data) {
		chunk := data[written:]
		if len(chunk) > maxForwardFrame {
			chunk = chunk[:maxForwardFrame]
		}
		frame := make([]byte, 0, len(chunk)+1)
		frame = append(frame, 0)
		frame = append(frame, chunk...)
		if err := f.conn.Write(f.ctx, websocket.MessageBinary, frame); err != nil {
			return written, err
		}
		written += len(chunk)
	}
	return written, nil
}

// StreamError is the error that ended the pod side, if it was not a normal end.
func (f *forwardConn) StreamError() error {
	if lost := f.pingErr.Load(); lost != nil {
		return *lost
	}
	f.readMu.Lock()
	defer f.readMu.Unlock()
	if errors.Is(f.readErr, io.EOF) {
		return nil
	}
	return f.readErr
}

func (f *forwardConn) Close() error {
	f.closeOnce.Do(func() {
		f.cancel()
		_ = f.conn.CloseNow()
	})
	return nil
}

type forwardAddr string

func (a forwardAddr) Network() string { return "kube-portforward" }
func (a forwardAddr) String() string  { return string(a) }

func (f *forwardConn) LocalAddr() net.Addr              { return forwardAddr("local") }
func (f *forwardConn) RemoteAddr() net.Addr             { return forwardAddr("pod") }
func (f *forwardConn) SetDeadline(time.Time) error      { return nil }
func (f *forwardConn) SetReadDeadline(time.Time) error  { return nil }
func (f *forwardConn) SetWriteDeadline(time.Time) error { return nil }

// ResolvePortForward checks a port forward target for the caller and resolves it to a pod port.
func (s *Service) ResolvePortForward(ctx context.Context, assetID string, target PortForwardTarget) (PortForwardEndpoint, error) {
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return PortForwardEndpoint{}, err
	}
	endpoint, err := c.resolveForward(ctx, target)
	return endpoint, IPCError(err)
}

// DialPortForward opens one forwarded connection; the connection ends with the context only through Close.
func (s *Service) DialPortForward(ctx context.Context, assetID, namespace string, endpoint PortForwardEndpoint) (net.Conn, error) {
	if err := checkObject("pods", namespace, endpoint.Pod); err != nil {
		return nil, err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel, err := c.requestContext(ctx)
	if err != nil {
		return nil, IPCError(err)
	}
	defer cancel()
	conn, err := c.dialForward(dialCtx, namespace, endpoint)
	if err != nil {
		return nil, IPCError(err)
	}
	return conn, nil
}

func portForwardOperation(target PortForwardTarget) Operation {
	resource := podsRef
	if target.Kind == ForwardService {
		resource = servicesRef
	}
	return Operation{Kind: OperationPortForward, Resource: resource, Namespace: target.Namespace, Name: target.Name, Port: target.Port}
}

// GuardPortForward asks for the production confirmation before a port forward to a production cluster starts or
// restarts, as exec does: a forward reaches into a pod as exec does.
func (s *Service) GuardPortForward(ctx context.Context, assetID string, target PortForwardTarget, confirmation json.RawMessage) error {
	if err := checkObject(target.Kind+"s", target.Namespace, target.Name); err != nil {
		return err
	}
	if s.guard == nil {
		return nil
	}
	asset, _, err := s.connect(ctx, assetID)
	if err != nil {
		return err
	}
	return s.guard(ctx, asset, portForwardOperation(target), confirmation)
}

// AuditPortForward records a started port forward.
func (s *Service) AuditPortForward(ctx context.Context, assetID string, target PortForwardTarget, endpoint PortForwardEndpoint, listen string) {
	asset, err := s.resolver.ResolveKubeAsset(ctx, assetID)
	if err != nil {
		return
	}
	operation := portForwardOperation(target)
	operation.Pod = endpoint.Pod + ":" + strconv.Itoa(int(endpoint.Port))
	operation.Listen = listen
	s.audit(ctx, asset, operation, nil)
}
