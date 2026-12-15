package relaymux

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// maskedWSFrame is a final binary websocket frame as a client sends it, announcing length payload bytes and
// carrying the first len(payload) of them masked with key.
func maskedWSFrame(length int, payload []byte, key [4]byte) []byte {
	frame := []byte{0x82}
	switch {
	case length < 126:
		frame = append(frame, 0x80|byte(length))
	default:
		frame = append(frame, 0x80|126)
		frame = binary.BigEndian.AppendUint16(frame, uint16(length))
	}
	frame = append(frame, key[:]...)
	for i, b := range payload {
		frame = append(frame, b^key[i%4])
	}
	return frame
}

func yamuxFrameHeader(kind, flags uint8, stream, length uint32) []byte {
	header := []byte{0, kind, 0, flags}
	header = binary.BigEndian.AppendUint32(header, stream)
	return binary.BigEndian.AppendUint32(header, length)
}

// A websocket carrier that fails in the middle of a client's message must not hand the part it read to the
// session: the server unmasks a payload only after the read succeeded, so those bytes are still masked. yamux
// would deliver them on the stream, and an rstream above it accepts them as the bytes at their offsets.
func TestWSCarrierDropsTheMaskedTailOfAFailedRead(t *testing.T) {
	sessions := make(chan Session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := AcceptWS(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		sessions <- session
	}))
	defer server.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	request := "GET " + WSPath + " HTTP/1.1\r\nHost: relay\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade status = %d", response.StatusCode)
	}
	session := <-sessions
	defer func() { _ = session.Close() }()

	key := [4]byte{0x5a, 0xc3, 0x96, 0x2f}
	first := []byte("complete")
	// One whole message opens stream 1 and sends first on it.
	opened := append(yamuxFrameHeader(1, 1, 1, 0), yamuxFrameHeader(0, 0, 1, uint32(len(first)))...)
	opened = append(opened, first...)
	// The next message announces 8000 bytes of stream data, but the connection ends after 6000 of them: the
	// session reads the first 4096 bytes of the message whole and unmasked, the read after them fails.
	second := bytes.Repeat([]byte("0123456789"), 800)
	cut := append(yamuxFrameHeader(0, 0, 1, uint32(len(second))), second[:6000]...)
	if _, err := conn.Write(maskedWSFrame(len(opened), opened, key)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := session.AcceptStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(maskedWSFrame(len(cut)+2000, cut, key)); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.TCPConn).CloseWrite()
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	var got []byte
	buffer := make([]byte, 4096)
	for {
		n, err := stream.Read(buffer)
		got = append(got, buffer[:n]...)
		if err != nil {
			break
		}
	}
	sent := append(append([]byte(nil), first...), second...)
	if !bytes.HasPrefix(sent, got) {
		at := 0
		for at < len(got) && got[at] == sent[at] {
			at++
		}
		t.Fatalf("stream delivered %d bytes that differ from the bytes sent at %d", len(got), at)
	}
	if !bytes.HasPrefix(got, first) {
		t.Fatalf("stream delivered %q, want the complete message %q first", got, first)
	}
}
