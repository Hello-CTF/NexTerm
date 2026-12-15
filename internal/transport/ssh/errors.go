package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	gossh "golang.org/x/crypto/ssh"
)

type ErrorKind string

const (
	ErrorKindConfig         ErrorKind = "config"
	ErrorKindDNS            ErrorKind = "dns"
	ErrorKindRefused        ErrorKind = "refused"
	ErrorKindUnreachable    ErrorKind = "unreachable"
	ErrorKindTimeout        ErrorKind = "timeout"
	ErrorKindAuth           ErrorKind = "auth"
	ErrorKindHostKeyPending ErrorKind = "host_key_pending"
	ErrorKindHostKeyChanged ErrorKind = "host_key_changed"
	ErrorKindProxy          ErrorKind = "proxy"
	ErrorKindHandshake      ErrorKind = "handshake"
	ErrorKindNetwork        ErrorKind = "network"
	ErrorKindCanceled       ErrorKind = "canceled"
)

type ConnectError struct {
	Kind  ErrorKind
	Op    string
	Host  string
	Port  int
	Proxy string
	Jump  string
	Hint  string
	Err   error
}

func (e *ConnectError) Error() string {
	var message strings.Builder
	message.WriteString("SSH ")
	message.WriteString(e.Op)
	if e.Host != "" {
		message.WriteString(" ")
		message.WriteString(endpointString(e.Host, e.Port))
	}
	if e.Proxy != "" {
		message.WriteString(" via ")
		message.WriteString(e.Proxy)
	}
	if e.Jump != "" {
		message.WriteString(" through jump host ")
		message.WriteString(e.Jump)
	}
	message.WriteString(": ")
	message.WriteString(e.Err.Error())
	if e.Hint != "" {
		message.WriteString(". ")
		message.WriteString(e.Hint)
	}
	return message.String()
}

func (e *ConnectError) Unwrap() error {
	return e.Err
}

func (e *ConnectError) UserMessage() string {
	var keyErr *HostKeyError
	if errors.As(e, &keyErr) {
		return keyErr.UserMessage()
	}
	target := e.target()
	if e.Kind == ErrorKindCanceled {
		return msg.Sprintf("SSH connection to %s was canceled", target)
	}
	route := target
	if e.Jump != "" {
		route = msg.Sprintf("%s (via jump host %s)", route, e.Jump)
	}
	if e.Proxy != "" {
		route = msg.Sprintf("%s (via proxy %s)", route, e.Proxy)
	}
	var exitErr *proxyCommandExitError
	if errors.As(e, &exitErr) {
		return msg.Sprintf("SSH connection to %s failed: %s (%s)", route, userGuidanceForKind(e.Kind), exitErr.userDetail())
	}
	return msg.Sprintf("SSH connection to %s failed: %s", route, userGuidanceForKind(e.Kind))
}

// target names the host a connection error is about, or the target host in general when the error has none.
func (e *ConnectError) target() string {
	if e.Host == "" {
		return msg.T("the target host")
	}
	return endpointString(e.Host, e.Port)
}

func userGuidanceForKind(kind ErrorKind) string {
	switch kind {
	case ErrorKindConfig:
		return msg.T("The configuration is invalid. Check the host, port, username, and authentication method settings.")
	case ErrorKindDNS:
		return msg.T("Unable to resolve the host name. Check that the host address is spelled correctly and that DNS is available.")
	case ErrorKindRefused:
		return msg.T("The target host refused the connection. Make sure the host is online and the SSH port is open.")
	case ErrorKindUnreachable:
		return msg.T("The target host is unreachable. Check the network routing and firewall settings.")
	case ErrorKindTimeout:
		return msg.T("The connection timed out. Check the network connectivity and firewall settings.")
	case ErrorKindAuth:
		return msg.T("Authentication failed. Check the username, password, private key, or SSH Agent configuration.")
	case ErrorKindHostKeyPending:
		return msg.T("Verify the host fingerprint and then confirm whether to trust this host")
	case ErrorKindHostKeyChanged:
		return msg.T("The host fingerprint does not match the recorded one; check with the server administrator before confirming the replacement")
	case ErrorKindProxy:
		return msg.T("Proxy connection failed; check the proxy address, credentials, and whether the proxy allows connecting to the target")
	case ErrorKindHandshake:
		return msg.T("SSH handshake failed; check the server's SSH service status and logs")
	case ErrorKindNetwork:
		return msg.T("The network connection failed. Check the network connectivity to the target host.")
	}
	return msg.T("Connection failed. Check the network and the asset configuration.")
}

func (e *ConnectError) withJump(jump string) *ConnectError {
	e.Jump = jump
	return e
}

func newConnectError(kind ErrorKind, op, host string, port int, proxy string, err error) *ConnectError {
	return &ConnectError{Kind: kind, Op: op, Host: host, Port: port, Proxy: proxy, Hint: hintForKind(kind), Err: err}
}

func hintForKind(kind ErrorKind) string {
	switch kind {
	case ErrorKindConfig:
		return "Check the asset host, port, user, and authentication settings"
	case ErrorKindDNS:
		return "Check the hostname for typos and make sure DNS resolution works"
	case ErrorKindRefused:
		return "Check that the host is online and the SSH port is open"
	case ErrorKindUnreachable:
		return "Check network routes and firewall rules to the host"
	case ErrorKindTimeout:
		return "The host did not respond in time; check network connectivity and firewall rules"
	case ErrorKindAuth:
		return "Check the username, password, private key, or SSH agent configuration"
	case ErrorKindHostKeyPending:
		return "Verify the fingerprint with the server administrator, then accept the host key"
	case ErrorKindHostKeyChanged:
		return "The host key differs from the recorded one; verify the new fingerprint with the server administrator before accepting it"
	case ErrorKindProxy:
		return "Check the proxy URL, its credentials, and that the proxy allows connections to the target"
	case ErrorKindHandshake:
		return "The SSH handshake failed; check the server SSH service and its logs"
	case ErrorKindNetwork:
		return "Check network connectivity to the host"
	case ErrorKindCanceled:
		return "The connection attempt was canceled"
	}
	return ""
}

func classifyErrorKind(err error) (ErrorKind, bool) {
	if err == nil {
		return "", false
	}
	if errors.Is(err, context.Canceled) {
		return ErrorKindCanceled, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrorKindTimeout, true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if dnsErr.IsTimeout {
			return ErrorKindTimeout, true
		}
		return ErrorKindDNS, true
	}
	if kind, ok := classifySyscallKind(err); ok {
		return kind, true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrorKindTimeout, true
	}
	return "", false
}

func classifyDialError(host string, port int, err error) *ConnectError {
	op := "dial"
	proxy := ""
	var proxyErr *proxyError
	proxied := errors.As(err, &proxyErr)
	if proxied {
		op = "proxy connect"
		proxy = proxyErr.endpoint
	}
	kind, classified := classifyErrorKind(err)
	if !classified {
		if proxied {
			kind = ErrorKindProxy
		} else {
			kind = ErrorKindNetwork
		}
	}
	connectErr := newConnectError(kind, op, host, port, proxy, err)
	if proxied && (kind == ErrorKindDNS || kind == ErrorKindRefused || kind == ErrorKindUnreachable || kind == ErrorKindTimeout || kind == ErrorKindNetwork) {
		connectErr.Hint = "Check that the proxy is reachable and allows connections to the target"
	}
	return connectErr
}

func classifyHandshakeError(host string, port int, proxy, jump string, err error) *ConnectError {
	var keyErr *HostKeyError
	if errors.As(err, &keyErr) {
		kind := ErrorKindHostKeyChanged
		if keyErr.Pending {
			kind = ErrorKindHostKeyPending
		}
		return newConnectError(kind, "host key verification", host, port, proxy, keyErr).withJump(jump)
	}
	if strings.Contains(err.Error(), "unable to authenticate") {
		return newConnectError(ErrorKindAuth, "authentication", host, port, proxy, err).withJump(jump)
	}
	var exitErr *proxyCommandExitError
	if errors.As(err, &exitErr) && exitErr.failed() {
		connectErr := newConnectError(ErrorKindProxy, "proxy command", host, port, proxy, err).withJump(jump)
		connectErr.Hint = "Check the ProxyCommand and its error output"
		return connectErr
	}
	kind, classified := classifyErrorKind(err)
	if !classified {
		kind = ErrorKindHandshake
	}
	return newConnectError(kind, "handshake", host, port, proxy, err).withJump(jump)
}

func classifyJumpDialError(host string, port int, jump string, err error) *ConnectError {
	kind, classified := classifyErrorKind(err)
	if !classified {
		kind = ErrorKindNetwork
		var openErr *gossh.OpenChannelError
		if errors.As(err, &openErr) {
			kind = ClassifyChannelOpenMessage(openErr.Message)
		}
	}
	connectErr := newConnectError(kind, "jump dial", host, port, "", err).withJump(jump)
	switch kind {
	case ErrorKindRefused:
		connectErr.Hint = "The target refused the connection from the jump host; check that the target SSH port is open"
	case ErrorKindTimeout:
		connectErr.Hint = "The jump host could not reach the target in time; check connectivity between them"
	case ErrorKindDNS:
		connectErr.Hint = "The jump host could not resolve the target name; check the target hostname"
	case ErrorKindCanceled:
	default:
		connectErr.Hint = "Check that the target is reachable from the jump host and its SSH port is open"
	}
	return connectErr
}

// ClassifyChannelOpenMessage classifies the message of a rejected
// direct-tcpip channel. OpenSSH sends the strerror or getaddrinfo text of the
// failed connect as the message.
func ClassifyChannelOpenMessage(message string) ErrorKind {
	lowered := strings.ToLower(message)
	switch {
	case strings.Contains(lowered, "refused"):
		return ErrorKindRefused
	case strings.Contains(lowered, "timed out"), strings.Contains(lowered, "timeout"):
		return ErrorKindTimeout
	case strings.Contains(lowered, "no route"),
		strings.Contains(lowered, "unreachable"),
		strings.Contains(lowered, "host is down"):
		return ErrorKindUnreachable
	case strings.Contains(lowered, "name or service not known"),
		strings.Contains(lowered, "temporary failure in name resolution"),
		strings.Contains(lowered, "nodename nor servname"),
		strings.Contains(lowered, "no address associated"):
		return ErrorKindDNS
	}
	return ErrorKindNetwork
}

func dialHopLabels(cfg Config, viaJump bool) (proxy, jump string) {
	if viaJump {
		return "", endpointString(cfg.Jump.Host, cfg.Jump.Port)
	}
	if cfg.ProxyCommand != "" {
		return "proxy-command", ""
	}
	return sanitizedProxyEndpoint(cfg.ProxyURL), ""
}

func contextErrorKind(err error) ErrorKind {
	if errors.Is(err, context.Canceled) {
		return ErrorKindCanceled
	}
	return ErrorKindTimeout
}

type hopConfigError struct {
	host string
	port int
	err  error
}

func (e *hopConfigError) Error() string {
	return e.err.Error()
}

func (e *hopConfigError) Unwrap() error {
	return e.err
}

func wrapJumpConfigError(jump *Config, err error) error {
	var hopErr *hopConfigError
	if errors.As(err, &hopErr) {
		return err
	}
	host, port := jump.Host, jump.Port
	if port == 0 {
		port = 22
	}
	return &hopConfigError{host: host, port: port, err: err}
}

func configErrorEndpoint(cfg Config, err error) (string, int) {
	var hopErr *hopConfigError
	if errors.As(err, &hopErr) {
		return hopErr.host, hopErr.port
	}
	return cfg.Host, cfg.Port
}

type proxyError struct {
	endpoint string
	err      error
}

func (e *proxyError) Error() string {
	if e.endpoint == "" {
		return fmt.Sprintf("SSH proxy: %v", e.err)
	}
	return fmt.Sprintf("SSH proxy %s: %v", e.endpoint, e.err)
}

func (e *proxyError) Unwrap() error {
	return e.err
}

func proxyEndpoint(u *url.URL) string {
	if u == nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func sanitizedProxyEndpoint(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return proxyEndpoint(u)
}
