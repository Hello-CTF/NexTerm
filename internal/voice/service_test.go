package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeStream struct {
	mu      sync.Mutex
	written []byte
	partial string
	final   string
	err     error
	closed  bool
}

func (f *fakeStream) Write(_ context.Context, pcm []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written = append(f.written, pcm...)
	f.partial = "heard " + string(rune('0'+len(f.written)/2%10))
	return nil
}

func (f *fakeStream) Partial() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.partial
}

func (f *fakeStream) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeStream) Finish(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.final, nil
}

func (f *fakeStream) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeStream) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func opener(stream *fakeStream) Opener {
	return func(context.Context) (Stream, error) { return stream, nil }
}

func TestServiceAppendStopAndOwnership(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{final: "hello\x1b[31m world\u202e"}
	ctx := context.Background()
	id, err := service.Start(ctx, "alice", SessionConfig{}, opener(stream))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Append(ctx, "bob", id, 0, []byte{1, 0}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("another owner fed the session: %v", err)
	}
	partial, err := service.Append(ctx, "alice", id, 0, []byte{1, 0})
	if err != nil || partial != "heard 1" {
		t.Fatalf("append = %q, %v", partial, err)
	}
	if _, err := service.Append(ctx, "alice", id, 0, []byte{1}); !errors.Is(err, ErrBadAudio) {
		t.Fatalf("odd-length audio: %v", err)
	}
	if _, err := service.Stop(ctx, "bob", id); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("another owner stopped the session: %v", err)
	}
	text, err := service.Stop(ctx, "alice", id)
	if err != nil {
		t.Fatal(err)
	}
	// Control and bidi characters a provider returns never reach the caller.
	if text != "hello[31m world" {
		t.Fatalf("text = %q", text)
	}
	if !stream.isClosed() || service.Active() != 0 {
		t.Fatal("stopped session not released")
	}
}

func TestServiceRejectsOutOfOrderAppend(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{}
	id, err := service.Start(context.Background(), "", SessionConfig{}, opener(stream))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Append(context.Background(), "", id, 1, []byte{0, 0}); !errors.Is(err, ErrSequence) {
		t.Fatalf("err = %v", err)
	}
	if !stream.isClosed() || service.Active() != 0 {
		t.Fatal("a session with lost audio must end")
	}
}

func TestServicePerOwnerLimit(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	for range maxPerOwner {
		if _, err := service.Start(context.Background(), "alice", SessionConfig{}, opener(&fakeStream{})); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.Start(context.Background(), "alice", SessionConfig{}, opener(&fakeStream{})); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("err = %v", err)
	}
	if _, err := service.Start(context.Background(), "bob", SessionConfig{}, opener(&fakeStream{})); err != nil {
		t.Fatalf("one owner's sessions limited another: %v", err)
	}
}

func TestServiceFailedOpenReleasesSlot(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	boom := errors.New("dial failed")
	if _, err := service.Start(context.Background(), "", SessionConfig{}, func(context.Context) (Stream, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if service.Active() != 0 {
		t.Fatal("failed open left a session")
	}
}

func TestServiceProviderErrorEndsSession(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{err: errors.New("provider closed")}
	id, _ := service.Start(context.Background(), "", SessionConfig{}, opener(stream))
	if _, err := service.Append(context.Background(), "", id, 0, []byte{0, 0}); err == nil || err.Error() != "provider closed" {
		t.Fatalf("err = %v", err)
	}
	if service.Active() != 0 {
		t.Fatal("failed session kept")
	}
}

func TestServiceLimitKeepsSessionForStop(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{final: "done"}
	id, _ := service.Start(context.Background(), "", SessionConfig{}, opener(stream))
	chunk := make([]byte, MaxAppendBytes)
	seq := int64(0)
	var err error
	for ; err == nil; seq++ {
		_, err = service.Append(context.Background(), "", id, seq, chunk)
	}
	if !errors.Is(err, ErrTooLong) {
		t.Fatalf("err = %v", err)
	}
	if text, err := service.Stop(context.Background(), "", id); err != nil || text != "done" {
		t.Fatalf("stop after limit = %q, %v", text, err)
	}
}

func TestServiceReapsIdleSessions(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	service := newService(clock, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{}
	id, _ := service.Start(context.Background(), "", SessionConfig{}, opener(stream))
	mu.Lock()
	now = now.Add(idleTimeout - time.Second)
	mu.Unlock()
	service.reapOnce()
	if service.Active() != 1 {
		t.Fatal("reaped a live session")
	}
	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()
	service.reapOnce()
	if service.Active() != 0 || !stream.isClosed() {
		t.Fatal("idle session kept")
	}
	if _, err := service.Append(context.Background(), "", id, 0, nil); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("append after reap: %v", err)
	}
}

func TestServiceCancelRacesAppend(t *testing.T) {
	service := newService(time.Now, time.Millisecond)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{}
	id, _ := service.Start(context.Background(), "", SessionConfig{}, opener(stream))
	errs := make(chan error, 1)
	go func() {
		var err error
		for seq := int64(0); err == nil && seq < 1000; seq++ {
			_, err = service.Append(context.Background(), "", id, seq, []byte{0, 0})
		}
		errs <- err
	}()
	if err := service.Cancel("", id); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err != nil && !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("append after cancel: %v", err)
	}
	if !stream.isClosed() || service.Active() != 0 {
		t.Fatal("cancelled session kept")
	}
	if err := service.Cancel("", id); err != nil {
		t.Fatalf("second cancel: %v", err)
	}
}

func TestServiceShutdownClosesSessions(t *testing.T) {
	service := newService(time.Now, time.Hour)
	stream := &fakeStream{}
	if _, err := service.Start(context.Background(), "", SessionConfig{}, opener(stream)); err != nil {
		t.Fatal(err)
	}
	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !stream.isClosed() || service.Active() != 0 {
		t.Fatal("shutdown left a session open")
	}
	if _, err := service.Start(context.Background(), "", SessionConfig{}, opener(&fakeStream{})); err == nil {
		t.Fatal("started a session after shutdown")
	}
}
