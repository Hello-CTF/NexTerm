package wscompress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// deflatedFrame is payload as the frame of one compressed message: one stored deflate block, which is what the
// deflate writer emits for data that does not compress. A masked frame is a client's, an unmasked one a server's.
func deflatedFrame(payload []byte, masked bool) []byte {
	block := []byte{0}
	block = binary.LittleEndian.AppendUint16(block, uint16(len(payload)))
	block = binary.LittleEndian.AppendUint16(block, ^uint16(len(payload)))
	block = append(append(block, payload...), 0) // The trailing byte opens the sync block whose tail is not sent.
	frame := []byte{0x80 | 0x40 | 0x02}
	if !masked {
		return append(binary.BigEndian.AppendUint16(append(frame, 126), uint16(len(block))), block...)
	}
	key := [4]byte{0x5a, 0xc3, 0x96, 0x2f}
	frame = append(binary.BigEndian.AppendUint16(append(frame, 0x80|126), uint16(len(block))), key[:]...)
	for i, b := range block {
		frame = append(frame, b^key[i%4])
	}
	return frame
}

func randomPayload(t *testing.T, size int) []byte {
	t.Helper()
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

// checkReads expects the whole message first and then an error instead of a part of the message that was cut.
func checkReads(t *testing.T, conn *websocket.Conn, whole []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn.SetReadLimit(1 << 20)
	if _, data, err := conn.Read(ctx); err != nil || !bytes.Equal(data, whole) {
		t.Fatalf("complete message = %d bytes, %v; want %d bytes", len(data), err, len(whole))
	}
	if _, data, err := conn.Read(ctx); err == nil {
		t.Fatalf("a message cut by the end of the connection was returned as a complete one of %d bytes", len(data))
	}
}

// A compressed client message whose connection ends inside its frame must fail. Taken for the end of the message,
// the read returns the last chunk still masked, and a bridge forwards those bytes as stream data.
func TestAcceptedConnRejectsTruncatedCompressedMessage(t *testing.T) {
	conn, raw := acceptRaw(t, Device)
	whole := randomPayload(t, 8000)
	if _, err := raw.Write(deflatedFrame(whole, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Write(deflatedFrame(randomPayload(t, 8000), true)[:6000]); err != nil {
		t.Fatal(err)
	}
	_ = raw.CloseWrite()
	checkReads(t, conn, whole)
}

// acceptRaw upgrades one connection with Upgrade and returns it with the client's TCP connection.
func acceptRaw(t *testing.T, purpose Purpose) (*websocket.Conn, *net.TCPConn) {
	t.Helper()
	conns := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrade(w, r, purpose, nil)
		if err != nil {
			t.Error(err)
			close(conns)
			return
		}
		conns <- conn
	}))
	t.Cleanup(server.Close)
	raw, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	request := "GET / HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Extensions: permessage-deflate\r\n\r\n"
	if _, err := io.WriteString(raw, request); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols || strings.Contains(response.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") != (purpose != Opaque) {
		t.Fatalf("upgrade = %d %v", response.StatusCode, response.Header)
	}
	conn, ok := <-conns
	if !ok {
		t.FailNow()
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn, raw.(*net.TCPConn)
}

// plainFrame is payload as one uncompressed client message.
func plainFrame(payload []byte) []byte {
	key := [4]byte{0x5a, 0xc3, 0x96, 0x2f}
	frame := append(binary.BigEndian.AppendUint16([]byte{0x82, 0x80 | 126}, uint16(len(payload))), key[:]...)
	for i, b := range payload {
		frame = append(frame, b^key[i%4])
	}
	return frame
}

// Without compression a connection that ends where the reader starts a new piece also passed for the end of the
// message.
func TestAcceptedConnRejectsTruncatedPlainMessage(t *testing.T) {
	for _, sent := range []int{0, 512, 700} {
		conn, raw := acceptRaw(t, Opaque)
		whole, frame := randomPayload(t, 2000), plainFrame(randomPayload(t, 2000))
		header := len(frame) - 2000
		if _, err := raw.Write(append(plainFrame(whole), frame[:header+sent]...)); err != nil {
			t.Fatal(err)
		}
		_ = raw.CloseWrite()
		checkReads(t, conn, whole)
	}
}

// A NetConn reads a message in pieces: the piece the connection ended in is still masked and must not be returned.
func TestNetConnDropsThePieceTheConnectionEndedIn(t *testing.T) {
	conn, raw := acceptRaw(t, Opaque)
	sent := randomPayload(t, 2000)
	frame := plainFrame(sent)
	if _, err := raw.Write(frame[:len(frame)-300]); err != nil {
		t.Fatal(err)
	}
	_ = raw.CloseWrite()
	stream := NetConn(context.Background(), conn)
	var got []byte
	buffer := make([]byte, 500)
	for {
		n, err := stream.Read(buffer)
		got = append(got, buffer[:n]...)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("end = %v, want io.EOF", err)
			}
			break
		}
	}
	if !bytes.Equal(got, sent[:1500]) {
		t.Fatalf("read %d bytes, want the 1500 of the complete pieces", len(got))
	}
}

// A connection that ends without a close frame is an end of file for stream code, but not a clean one: io.Copy
// must keep reporting it.
func TestNetConnEndsWithWrappedEOF(t *testing.T) {
	for _, purpose := range []Purpose{File, Opaque} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := Upgrade(w, r, purpose, nil)
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.CloseNow()
		}))
		conn, _, err := websocket.Dial(context.Background(), server.URL, Dial(purpose, nil))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, NetConn(context.Background(), conn)); !errors.Is(err, io.EOF) {
			t.Errorf("purpose %d: end = %v, want an error matching io.EOF", purpose, err)
		}
		_ = conn.CloseNow()
		server.Close()
	}
}

func TestUpgradeRefusesAWriterWithoutHijack(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	for key, value := range map[string]string{
		"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
	} {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	if _, err := Upgrade(recorder, request, Terminal, nil); err == nil || recorder.Code != http.StatusNotImplemented {
		t.Fatalf("Upgrade = %v, HTTP %d; want HTTP 501", err, recorder.Code)
	}
}

// The same cut in a server's message must fail on the dialing side too: a part of a message is not the message.
func TestDialedConnRejectsTruncatedCompressedMessage(t *testing.T) {
	whole, cut := randomPayload(t, 8000), randomPayload(t, 8000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Accept only negotiates; the frames are written to its connection directly.
		var raw net.Conn
		if _, err := websocket.Accept(hijackRecorder{w, &raw}, r, acceptOptions(Terminal, nil)); err != nil {
			t.Error(err)
			return
		}
		_, _ = raw.Write(deflatedFrame(whole, false))
		_, _ = raw.Write(deflatedFrame(cut, false)[:6000])
		_ = raw.Close()
	}))
	defer server.Close()
	conn, response, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(server.URL, "http"), Dial(Terminal, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if !strings.Contains(response.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		t.Fatalf("upgrade headers = %v", response.Header)
	}
	checkReads(t, conn, whole)
}

type hijackRecorder struct {
	http.ResponseWriter
	conn *net.Conn
}

func (h hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(h.ResponseWriter).Hijack()
	*h.conn = conn
	return conn, rw, err
}

// TLS reports a connection that ended without a close alert as io.ErrUnexpectedEOF, which the websocket reader
// mistakes for the end of a compressed message like io.EOF.
func TestEndErrorHidesEndOfFile(t *testing.T) {
	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF} {
		got := endError(err)
		if !errors.Is(got, errConnectionEnded) || errors.Is(got, io.EOF) || errors.Is(got, io.ErrUnexpectedEOF) {
			t.Errorf("endError(%v) = %v", err, got)
		}
	}
	if got := EndOfStream(endError(io.ErrUnexpectedEOF)); !errors.Is(got, io.EOF) {
		t.Errorf("EndOfStream = %v, want io.EOF", got)
	}
	if endError(nil) != nil || endError(net.ErrClosed) != net.ErrClosed {
		t.Error("endError changed another error")
	}
}
