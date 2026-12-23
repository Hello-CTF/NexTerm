package wscompress

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/coder/websocket"
)

// errConnectionEnded replaces the end-of-file errors of a websocket's connection. coder/websocket (v1.8.17) takes
// io.EOF and io.ErrUnexpectedEOF below a compressed message for the end of the message, so a connection that
// closes inside a frame yields a part of the message without an error. On the accepting side the last chunk of
// that part is still masked: bridges forwarded those bytes, and an rstream accepted them at their offsets.
var errConnectionEnded = errors.New("websocket connection ended")

func endError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		// %v, not %w: the websocket reader must not find the end-of-file error.
		return fmt.Errorf("%w: %v", errConnectionEnded, err)
	}
	return err
}

// Upgrade is websocket.Accept with the compression of purpose. Every endpoint that may negotiate compression
// upgrades through it, so a message cut by the end of the connection is an error and never delivered in part.
func Upgrade(w http.ResponseWriter, r *http.Request, p Purpose, options *websocket.AcceptOptions) (*websocket.Conn, error) {
	return websocket.Accept(upgradeWriter{w}, r, acceptOptions(p, options))
}

type upgradeWriter struct{ http.ResponseWriter }

func (w upgradeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return acceptedConn{conn}, rw, nil
}

type acceptedConn struct{ net.Conn }

func (c acceptedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	return n, endError(err)
}

// dialedClient is client with the same treatment of upgraded connections.
func dialedClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	wrapped := *client
	wrapped.Transport = upgradeTransport{client.Transport}
	return &wrapped
}

type upgradeTransport struct{ base http.RoundTripper }

func (t upgradeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	response, err := base.RoundTrip(request)
	if err != nil {
		return response, err
	}
	if conn, ok := response.Body.(io.ReadWriteCloser); ok && response.StatusCode == http.StatusSwitchingProtocols {
		response.Body = dialedConn{conn}
	}
	return response, nil
}

type dialedConn struct{ io.ReadWriteCloser }

func (c dialedConn) Read(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(p)
	return n, endError(err)
}
