package kube

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// pageStream accepts every event, so only the replacement of its page can end what feeds it.
type pageStream struct {
	mu     sync.Mutex
	fns    []func()
	closed chan struct{}
	once   sync.Once
}

func (s *pageStream) SendJSON(context.Context, json.RawMessage) error { return nil }
func (s *pageStream) Close() error                                    { s.once.Do(func() { close(s.closed) }); return nil }
func (s *pageStream) PageReplaced() bool                              { return false }
func (s *pageStream) OnPageReplaced(fn func()) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fns = append(s.fns, fn)
	return func() {}
}

func (s *pageStream) replacePage() {
	s.mu.Lock()
	fns := s.fns
	s.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

func TestPageReloadEndsKubernetesStreams(t *testing.T) {
	for command, args := range map[string]string{
		"kube_watch": `{"assetId":"cluster-1","resource":{"group":"","version":"v1","resource":"pods"},"namespace":"default","resourceVersion":"100"}`,
		"kube_logs":  `{"assetId":"cluster-1","namespace":"default","pod":"web-1","container":"app","follow":true}`,
		"kube_exec":  `{"assetId":"cluster-1","namespace":"default","pod":"web-1","container":"app","command":["sh"],"cols":80,"rows":24}`,
	} {
		t.Run(command, func(t *testing.T) {
			service := NewService(newResolver(newFakeCluster(t).asset()))
			defer service.Close()
			dispatcher := ipc.NewDispatcher()
			if err := service.RegisterCommands(dispatcher); err != nil {
				t.Fatal(err)
			}
			page := &pageStream{closed: make(chan struct{})}
			// The stream belongs to a user, and the request is over long before the page is replaced.
			ctx, cancel := context.WithCancel(ipc.WithUserID(t.Context(), "user-a"))
			response := dispatcher.Dispatch(ctx, ipc.Request{Command: command, Channel: ipc.ChannelRef{ID: "channel"}, Args: json.RawMessage(args)},
				ipc.Environment{Streams: ipc.StreamFactoryFuncs{JSON: func(context.Context, ipc.ChannelRef) (ipc.JSONStream, error) { return page, nil }}})
			cancel()
			if !response.OK {
				t.Fatalf("%s = %+v", command, response.Error)
			}
			select {
			case <-page.closed:
				t.Fatal("the stream ended by itself")
			case <-time.After(50 * time.Millisecond):
			}
			page.replacePage()
			select {
			case <-page.closed:
			case <-time.After(3 * time.Second):
				t.Fatal("the stream of the replaced page is still open")
			}
			service.mu.Lock()
			defer service.mu.Unlock()
			if len(service.streams) != 0 {
				t.Fatalf("%d streams left", len(service.streams))
			}
		})
	}
}
