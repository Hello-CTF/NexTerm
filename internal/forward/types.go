package forward

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const (
	KindLocal          = "local"
	KindSOCKS          = "socks"
	KindRemote         = "remote"
	StatusActive       = "active"
	StatusReconnecting = "reconnecting"
	StatusFailed       = "failed"
)

var ErrClosed = errors.New("forward service closed")

var errListenerCloseTimeout = errors.New("timed out waiting for the forward listener to close")

type DialerProvider interface {
	CurrentDialer(context.Context, string) (base.Dialer, error)
}

type DialerProviderFunc func(context.Context, string) (base.Dialer, error)

func (f DialerProviderFunc) CurrentDialer(ctx context.Context, sessionID string) (base.Dialer, error) {
	return f(ctx, sessionID)
}

type Policy struct {
	Desktop bool
}

type Environment struct {
	ListenHost string `json:"listenHost"`
}

func (p Policy) Environment() Environment {
	if p.Desktop {
		return Environment{ListenHost: "127.0.0.1"}
	}
	return Environment{ListenHost: "0.0.0.0"}
}

func (e Environment) exposed() bool {
	ip := net.ParseIP(e.ListenHost)
	return e.ListenHost != "localhost" && (ip == nil || !ip.IsLoopback())
}

type ReconnectPolicy struct {
	Attempts int
	Backoff  time.Duration
}

type Config struct {
	Provider    DialerProvider
	SessionHost func(context.Context, string) (string, error)
	Rules       RuleStore
	// IsProduction classifies recovery targets for the requesting
	// owner. Nil keeps the built-in production environment classification.
	IsProduction func(context.Context, string) (bool, error)
	// Kube opens Kubernetes port forwards; nil disables them.
	Kube   KubeForwarder
	Policy Policy
	// TargetSettings reads the administrator's settings for remote forward targets on the server: whether private
	// networks are allowed and which further addresses are refused. Nil allows no private network and denies nothing
	// further. Desktop does not check targets.
	TargetSettings   func(context.Context) (netguard.Settings, error)
	Reconnect        ReconnectPolicy
	DialTimeout      time.Duration
	HandshakeTimeout time.Duration
	CloseTimeout     time.Duration
	Now              func() time.Time
	OnError          func(error)
}

type Spec struct {
	ID         string  `json:"id"`
	SessionID  string  `json:"sessionId"`
	HostID     string  `json:"hostId,omitempty"`
	Status     string  `json:"status"`
	Error      string  `json:"error,omitempty"`
	ListenHost string  `json:"listenHost"`
	ListenPort uint16  `json:"listenPort"`
	TargetHost *string `json:"targetHost"`
	TargetPort *uint16 `json:"targetPort"`
	Kind       string  `json:"kind"`
	CreatedAt  int64   `json:"createdAt"`
	// Temporary forwards are loopback-only, never persisted and removed when their session fails.
	Temporary bool `json:"temporary,omitempty"`
	// Kube is the target of a kube forward, which has no session.
	Kube *KubeForward `json:"kube,omitempty"`
}

type CreateLocalArgs struct {
	SessionID  string `json:"sessionId"`
	ListenPort uint16 `json:"listenPort"`
	TargetHost string `json:"targetHost"`
	TargetPort uint16 `json:"targetPort"`
	Temporary  bool   `json:"temporary,omitempty"`
}

type CreateSocksArgs struct {
	SessionID       string `json:"sessionId"`
	ListenPort      uint16 `json:"listenPort"`
	AcknowledgeRisk bool   `json:"acknowledgeRisk,omitempty"`
}

type CreateRemoteArgs struct {
	SessionID       string `json:"sessionId"`
	BindHost        string `json:"bindHost"`
	BindPort        uint16 `json:"bindPort"`
	TargetHost      string `json:"targetHost"`
	TargetPort      uint16 `json:"targetPort"`
	AcknowledgeRisk bool   `json:"acknowledgeRisk,omitempty"`
}

type RemoteListener interface {
	ListenRemote(ctx context.Context, network, address string) (net.Listener, error)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type ExposureRisk struct {
	Risk           string `json:"risk"`
	ListenHost     string `json:"listenHost"`
	Authentication string `json:"authentication"`
}
