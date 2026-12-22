package kube

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/coder/websocket"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/transport"
)

// LogOptions select the log lines of one container.
type LogOptions struct {
	Container  string
	TailLines  int64
	Follow     bool
	Timestamps bool
	Previous   bool
}

// logs copies a container's log to send until the log ends or the context does.
func (c *client) logs(ctx context.Context, namespace, pod string, options LogOptions, send func([]byte) error) error {
	query := url.Values{}
	if options.Container != "" {
		query.Set("container", options.Container)
	}
	if options.TailLines > 0 {
		query.Set("tailLines", strconv.FormatInt(options.TailLines, 10))
	}
	if options.Follow {
		query.Set("follow", "true")
	}
	if options.Timestamps {
		query.Set("timestamps", "true")
	}
	if options.Previous {
		query.Set("previous", "true")
	}
	response, err := c.open(ctx, request{method: http.MethodGet, path: resourcePath(podsRef, true, namespace, pod, "log"), query: query, accept: "*/*"})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	stop := context.AfterFunc(ctx, func() { _ = response.Body.Close() })
	defer stop()
	buffer := make([]byte, 32<<10)
	for {
		count, err := response.Body.Read(buffer)
		if count > 0 {
			if sendErr := send(append([]byte(nil), buffer[:count]...)); sendErr != nil {
				return sendErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}

// Channels of the Kubernetes streaming protocol (v4 and v5.channel.k8s.io).
const (
	channelStdin  = 0
	channelStdout = 1
	channelStderr = 2
	channelError  = 3
	channelResize = 4
	channelClose  = 255

	protocolV5 = "v5.channel.k8s.io"
	protocolV4 = "v4.channel.k8s.io"
	// execReadLimit allows the API server's 32 KiB frames plus the channel byte, with room to spare.
	execReadLimit = 1 << 20
)

// ExecOptions start a command in a container.
type ExecOptions struct {
	Container string
	Command   []string
	TTY       bool
	Cols      uint16
	Rows      uint16
}

// execSession is one exec stream. client-go's WebSocket executor dials without rest.Config.Dial, so it cannot
// pass a jump host; this speaks the same channel protocol over a transport built from the rest config.
type execSession struct {
	conn     *websocket.Conn
	protocol string
	writeMu  sync.Mutex
	pingErr  atomic.Pointer[error]
	live     liveness
}

// execTransport is an HTTP/1.1 transport (a WebSocket upgrade cannot use HTTP/2) with the rest config's TLS,
// dialer, proxy and authentication, for one dial. The caller calls release once the dial is done: an upgraded
// connection has left the transport by then, and a refused upgrade leaves an idle connection (through a jump host,
// an SSH channel) that would otherwise stay open.
func (c *client) execTransport() (http.RoundTripper, func(), error) {
	settings, err := c.transportConfig()
	if err != nil {
		return nil, nil, err
	}
	tlsConfig, err := transport.TLSConfigFor(settings)
	if err != nil {
		return nil, nil, err
	}
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tlsConfig = tlsConfig.Clone()
	}
	tlsConfig.NextProtos = []string{"http/1.1"}
	dial := c.config.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	base := &http.Transport{
		Proxy: c.config.Proxy, DialContext: dial, TLSClientConfig: tlsConfig,
		TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: false, IdleConnTimeout: 30 * time.Second,
	}
	wrapped, err := transport.HTTPWrappersForConfig(settings, base)
	if err != nil {
		base.CloseIdleConnections()
		return nil, nil, err
	}
	return wrapped, base.CloseIdleConnections, nil
}

func (c *client) exec(ctx context.Context, namespace, pod string, options ExecOptions) (*execSession, error) {
	if len(options.Command) == 0 {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The command to run is empty"))
	}
	roundTripper, release, err := c.execTransport()
	if err != nil {
		return nil, ipc.BadParam(msg.Errorf("The Kubernetes client configuration is invalid: %w", err))
	}
	defer release()
	query := url.Values{"stdin": {"true"}, "stdout": {"true"}, "command": options.Command}
	if options.Container != "" {
		query.Set("container", options.Container)
	}
	if options.TTY {
		query.Set("tty", "true")
	} else {
		query.Set("stderr", "true")
	}
	target := c.base + resourcePath(podsRef, true, namespace, pod, "exec") + "?" + query.Encode()
	conn, response, err := websocket.Dial(ctx, target, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: roundTripper},
		Subprotocols: []string{protocolV5, protocolV4},
	})
	if err != nil {
		if response != nil && response.StatusCode >= 300 {
			return nil, &APIError{Code: response.StatusCode, Message: response.Status}
		}
		return nil, err
	}
	protocol := conn.Subprotocol()
	if protocol != protocolV5 && protocol != protocolV4 {
		_ = conn.CloseNow()
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The API server does not support the v4 or v5 streaming protocol"))
	}
	conn.SetReadLimit(execReadLimit)
	session := &execSession{conn: conn, protocol: protocol}
	if options.TTY && options.Cols > 0 && options.Rows > 0 {
		if err := session.Resize(ctx, options.Cols, options.Rows); err != nil {
			_ = conn.CloseNow()
			return nil, err
		}
	}
	return session, nil
}

func (s *execSession) send(ctx context.Context, channel byte, data []byte) error {
	frame := make([]byte, 0, len(data)+1)
	frame = append(frame, channel)
	frame = append(frame, data...)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageBinary, frame)
}

func (s *execSession) Write(ctx context.Context, data []byte) error {
	return s.send(ctx, channelStdin, data)
}

func (s *execSession) Resize(ctx context.Context, cols, rows uint16) error {
	data, _ := json.Marshal(struct {
		Width  uint16 `json:"Width"`
		Height uint16 `json:"Height"`
	}{cols, rows})
	return s.send(ctx, channelResize, data)
}

// CloseInput ends the command's standard input (v5 only; v4 has no way to half-close).
func (s *execSession) CloseInput(ctx context.Context) error {
	if s.protocol != protocolV5 {
		return nil
	}
	return s.send(ctx, channelClose, []byte{channelStdin})
}

// Run copies output to send until the command ends and returns its exit code, or -1 when the server closed the
// stream without reporting one.
func (s *execSession) Run(ctx context.Context, send func([]byte) error) (int, error) {
	pingCtx, stopPing := context.WithCancel(ctx)
	defer stopPing()
	keepAlive(pingCtx, s.conn, &s.live, func(err error) {
		wrapped := msg.Errorf("The connection to the pod stopped answering: %w", err)
		s.pingErr.Store(&wrapped)
		_ = s.conn.CloseNow()
	})
	for {
		kind, frame, err := s.live.read(ctx, s.conn)
		if err != nil {
			if lost := s.pingErr.Load(); lost != nil {
				return -1, *lost
			}
			// A close without a status frame says nothing about how the command ended.
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return -1, nil
			}
			return -1, err
		}
		if kind != websocket.MessageBinary || len(frame) == 0 {
			continue
		}
		switch frame[0] {
		case channelStdout, channelStderr:
			if len(frame) > 1 {
				if err := send(frame[1:]); err != nil {
					return -1, err
				}
			}
		case channelError:
			return exitCode(frame[1:])
		}
	}
}

func (s *execSession) Close() {
	_ = s.conn.Close(websocket.StatusNormalClosure, "")
}

// exitCode reads the Status the API server sends on the error channel when the command ends.
func exitCode(data []byte) (int, error) {
	var status metav1.Status
	if err := json.Unmarshal(data, &status); err != nil {
		return -1, err
	}
	if status.Status == metav1.StatusSuccess {
		return 0, nil
	}
	if status.Details != nil {
		for _, cause := range status.Details.Causes {
			if cause.Type == "ExitCode" {
				code, err := strconv.Atoi(strings.TrimSpace(cause.Message))
				if err == nil {
					return code, nil
				}
			}
		}
	}
	return -1, &APIError{Code: int(status.Code), Reason: string(status.Reason), Message: status.Message}
}
