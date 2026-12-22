package main

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// echoTunnel is shared by repeated runs: Wails keeps one application per process.
var echoTunnel = sync.OnceValue(func() *streamTunnel {
	tunnel := &streamTunnel{}
	app := application.New(application.Options{
		Logger: slog.New(slog.DiscardHandler),
		Assets: application.AssetOptions{Handler: http.NotFoundHandler(), Middleware: tunnel.middleware(runtimeRequestGuard)},
	})
	app.HandleStream("echo", func(conn *application.StreamConn) {
		for {
			data, err := conn.Receive()
			if err != nil {
				return
			}
			_ = conn.Send(append([]byte("echo "), data...))
		}
	})
	return tunnel
})

// An aborted poll must not stay parked for the 20 seconds Wails holds an idle one.
func TestStreamTunnelReleasesACancelledPoll(t *testing.T) {
	tunnel := echoTunnel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		tunnel.serve(ctx, StreamRequest{Path: wailsStreamPrefix + "poll", Method: http.MethodGet, Headers: map[string]string{
			wailsStreamSessionHeader: rand.Text(), "x-wails-stream-generation": "1",
		}})
	}()
	select {
	case <-done:
		t.Fatalf("an idle poll answered after %s", time.Since(started))
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled poll stayed parked")
	}
}

// The endpoints of the real Wails version: a stream opens, delivers and ends through the tunnel.
func TestStreamTunnelReachesTheWailsStreams(t *testing.T) {
	tunnel, session := echoTunnel(), rand.Text()
	request := func(endpoint, method string, extra map[string]string, body string) StreamResponse {
		headers := map[string]string{wailsStreamSessionHeader: session, "x-wails-stream-generation": "1"}
		for name, value := range extra {
			headers[name] = value
		}
		return tunnel.serve(t.Context(), StreamRequest{Path: wailsStreamPrefix + endpoint, Method: method, Headers: headers, Body: []byte(body)})
	}
	open := map[string]string{"x-wails-stream-conn": "1", "x-wails-stream-kind": "1", "x-wails-stream-name": "echo"}
	if got := request("send", http.MethodPost, open, ""); got.Status/100 != 2 {
		t.Fatalf("open: %d %s", got.Status, got.Body)
	}
	data := map[string]string{"x-wails-stream-conn": "1", "x-wails-stream-kind": "0"}
	if got := request("send", http.MethodPost, data, "abc"); got.Status/100 != 2 {
		t.Fatalf("data: %d %s", got.Status, got.Body)
	}
	var received strings.Builder
	for range 5 {
		got := request("poll", http.MethodGet, nil, "")
		if got.Status != http.StatusOK && got.Status != http.StatusNoContent {
			t.Fatalf("poll: %d %s", got.Status, got.Body)
		}
		received.Write(got.Body)
		if strings.Contains(received.String(), "echo abc") {
			return
		}
	}
	t.Fatalf("the echo never arrived: %q", received.String())
}

func TestStreamTunnelReplaysOnlyStreamRequests(t *testing.T) {
	var served []string
	var tunnel streamTunnel
	guarded := tunnel.middleware(runtimeRequestGuard)(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		served = append(served, req.Method+" "+req.URL.Path+" "+req.Header.Get("x-wails-stream-conn")+" "+string(body))
		if req.ContentLength != int64(len(body)) {
			t.Errorf("content length = %d for a body of %d bytes", req.ContentLength, len(body))
		}
		w.Header().Set("X-Wails-Stream-Batch", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte{0, 255})
	}))
	if guarded == nil {
		t.Fatal("no guarded handler")
	}
	headers := map[string]string{wailsStreamSessionHeader: "s", "x-wails-stream-conn": "7"}
	response := tunnel.serve(t.Context(), StreamRequest{Path: "/wails/stream/send", Method: http.MethodPost, Headers: headers, Body: []byte("abc")})
	if response.Status != http.StatusTooManyRequests || response.Headers["X-Wails-Stream-Batch"] != "2" || string(response.Body) != "\x00\xff" {
		t.Fatalf("response = %+v", response)
	}
	if len(served) != 1 || served[0] != "POST /wails/stream/send 7 abc" {
		t.Fatalf("served = %q", served)
	}

	for _, path := range []string{"/wails/runtime", "/", "/wails/stream/../runtime?x", "/wails/stream/%2e%2e/runtime"} {
		if got := tunnel.serve(t.Context(), StreamRequest{Path: path, Method: http.MethodGet, Headers: headers}); got.Status != http.StatusNotFound {
			t.Errorf("%s: status = %d", path, got.Status)
		}
	}
	if got := tunnel.serve(t.Context(), StreamRequest{Path: "/wails/stream/poll", Method: http.MethodGet}); got.Status != http.StatusForbidden {
		t.Errorf("without a session header: status = %d", got.Status)
	}
	if got := new(streamTunnel).serve(context.Background(), StreamRequest{Path: "/wails/stream/poll", Headers: headers}); got.Status != http.StatusNotFound {
		t.Errorf("without a handler: status = %d", got.Status)
	}
	if len(served) != 1 {
		t.Fatalf("served = %q", served)
	}
}
