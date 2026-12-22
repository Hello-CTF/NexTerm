package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
)

// Android cannot deliver the headers or the body of a request the page makes to the asset server, which the Wails
// stream endpoints need. There the page wraps each stream request in a runtime call (src/ipc/androidStreams.ts), and
// the tunnel replays it on the handler behind runtimeRequestGuard. A runtime call only ever comes from the main frame
// of the app page, which is what the guard checks for on the other platforms.

type StreamRequest struct {
	Path    string            `json:"path"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
}

type StreamResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
}

type streamTunnel struct{ handler atomic.Pointer[http.Handler] }

// middleware keeps the handler the stream endpoints are served by and hands requests on through guard.
func (t *streamTunnel) middleware(guard func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		t.handler.Store(&next)
		return guard(next)
	}
}

func (t *streamTunnel) serve(ctx context.Context, request StreamRequest) StreamResponse {
	path := request.Path
	handler := t.handler.Load()
	if handler == nil || !strings.HasPrefix(path, wailsStreamPrefix) || strings.ContainsAny(path, "?#%") {
		return StreamResponse{Status: http.StatusNotFound}
	}
	req, err := http.NewRequestWithContext(ctx, request.Method, "https://wails.localhost"+path, bytes.NewReader(request.Body))
	if err != nil {
		return StreamResponse{Status: http.StatusBadRequest}
	}
	for name, value := range request.Headers {
		req.Header.Set(name, value)
	}
	if req.Header.Get(wailsStreamSessionHeader) == "" {
		return StreamResponse{Status: http.StatusForbidden}
	}
	recorder := &streamRecorder{header: http.Header{}, status: http.StatusOK}
	(*handler).ServeHTTP(recorder, req)
	response := StreamResponse{Status: recorder.status, Headers: map[string]string{}, Body: recorder.body.Bytes()}
	for name := range recorder.header {
		response.Headers[name] = recorder.header.Get(name)
	}
	return response
}

type streamRecorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *streamRecorder) Header() http.Header { return r.header }

func (r *streamRecorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
}

func (r *streamRecorder) Write(data []byte) (int, error) {
	r.wrote = true
	return r.body.Write(data)
}
