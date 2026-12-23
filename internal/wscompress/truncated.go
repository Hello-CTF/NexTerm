package wscompress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/coder/websocket"
)

// errConnectionEnded replaces the end-of-file errors of a websocket's connection. coder/websocket (v1.8.17) takes
// io.EOF below any message, and io.ErrUnexpectedEOF below a compressed one, for the end of the message, so a
// connection that closes inside a frame can yield a part of the message without an error. On an accepting side
// that compresses, the last chunk of that part is still masked: bridges forwarded those bytes, and an rstream
// accepted them at their offsets. Only the websocket reader sees this error as it is; code above the reader gets
// it back as an end of file from EndOfStream.
var errConnectionEnded = errors.New("websocket connection ended")

func endError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		// %v, not %w: the websocket reader must not find the end-of-file error.
		return fmt.Errorf("%w: %v", errConnectionEnded, err)
	}
	return err
}

// EndOfStream returns the error of a read on an upgraded or dialed websocket for code that treats the end of the
// connection as the end of a byte stream: such an end matches io.EOF again. It wraps io.EOF, as the library's own
// errors do, so io.Copy still reports a connection that ended without a close frame. Other errors are unchanged.
func EndOfStream(err error) error {
	if errors.Is(err, errConnectionEnded) {
		return fmt.Errorf("websocket connection ended: %w", io.EOF)
	}
	return err
}

// NetConn is websocket.NetConn for the binary messages of a conn from Upgrade or Dial, with the end of the
// connection as EndOfStream gives it. A read that fails returns no bytes, as they may belong to a cut message.
// It reads a message in pieces, so earlier pieces of a cut message may already have been returned.
func NetConn(ctx context.Context, conn *websocket.Conn) net.Conn {
	return streamConn{websocket.NetConn(ctx, conn, websocket.MessageBinary)}
}

type streamConn struct{ net.Conn }

func (c streamConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		return 0, EndOfStream(err)
	}
	return n, nil
}

// Upgrade is websocket.Accept with the compression of purpose (none for Opaque). Conn.Read on the result returns
// a whole message or an error, also when the connection ends inside a message. A caller that reads in pieces,
// through Conn.Reader or a net.Conn, can get the first pieces of a cut message before the error; with compression
// some of those bytes may still be masked, so such a caller must not use an accepted connection that compresses.
func Upgrade(w http.ResponseWriter, r *http.Request, p Purpose, options *websocket.AcceptOptions) (*websocket.Conn, error) {
	if hijacker, ok := findHijacker(w); ok {
		w = upgradeWriter{ResponseWriter: w, hijacker: hijacker}
	}
	return websocket.Accept(w, r, acceptOptions(p, options))
}

// findHijacker looks through wrapped writers as websocket.Accept does, so a writer that cannot be hijacked gets
// the library's own refusal.
func findHijacker(w http.ResponseWriter) (http.Hijacker, bool) {
	for {
		switch t := w.(type) {
		case http.Hijacker:
			return t, true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return nil, false
		}
	}
}

type upgradeWriter struct {
	http.ResponseWriter
	hijacker http.Hijacker
}

func (w upgradeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := w.hijacker.Hijack()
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
