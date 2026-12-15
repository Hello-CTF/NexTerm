package voice

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recordWaits replaces the backoff sleep with one that returns at once and records each wait.
func recordWaits(t *testing.T) func() []time.Duration {
	t.Helper()
	var mu sync.Mutex
	var waits []time.Duration
	original := sleepContext
	sleepContext = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	t.Cleanup(func() { sleepContext = original })
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Duration(nil), waits...)
	}
}

func transcribeWith(t *testing.T, ctx context.Context, url string, attempts int) (string, error) {
	t.Helper()
	stream, err := Open(ctx, Credentials{Provider: ProviderOpenAI, BaseURL: url, APIKey: "sk-secret"}, StreamOptions{RetryAttempts: attempts})
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Write(ctx, []byte{1, 0, 2, 0}); err != nil {
		t.Fatal(err)
	}
	return stream.Finish(ctx)
}

func TestOpenAIRetriesServerErrorsWithBackoff(t *testing.T) {
	waits := recordWaits(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every attempt carries the whole upload.
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("attempt %d: %v", calls.Load(), err)
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"text":"third time"}`))
	}))
	defer server.Close()
	text, err := transcribeWith(t, context.Background(), server.URL, 3)
	if err != nil || text != "third time" {
		t.Fatalf("Finish = %q, %v", text, err)
	}
	if got := waits(); len(got) != 2 || got[0] != time.Second || got[1] != 2*time.Second {
		t.Fatalf("waits = %v", got)
	}
}

func TestOpenAIRetryStopsAtAttemptLimit(t *testing.T) {
	recordWaits(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
	}))
	defer server.Close()
	_, err := transcribeWith(t, context.Background(), server.URL, 2)
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestOpenAIDoesNotRetryClientErrors(t *testing.T) {
	recordWaits(t)
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusRequestEntityTooLarge} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
		}))
		_, err := transcribeWith(t, context.Background(), server.URL, 5)
		server.Close()
		if err == nil || calls.Load() != 1 {
			t.Fatalf("status %d: calls = %d, err = %v", status, calls.Load(), err)
		}
	}
}

func TestOpenAIRetriesRateLimitHonouringRetryAfter(t *testing.T) {
	waits := recordWaits(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "4")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	defer server.Close()
	if text, err := transcribeWith(t, context.Background(), server.URL, 3); err != nil || text != "ok" {
		t.Fatalf("Finish = %q, %v", text, err)
	}
	if got := waits(); len(got) != 1 || got[0] != 4*time.Second {
		t.Fatalf("waits = %v", got)
	}
}

func TestOpenAIGivesUpOnLongRetryAfter(t *testing.T) {
	recordWaits(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	_, err := transcribeWith(t, context.Background(), server.URL, 3)
	if err == nil || !strings.Contains(err.Error(), "429") || calls.Load() != 1 {
		t.Fatalf("calls = %d, err = %v", calls.Load(), err)
	}
}

func TestOpenAIRetriesDroppedConnection(t *testing.T) {
	recordWaits(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte(`{"text":"reconnected"}`))
	}))
	defer server.Close()
	if text, err := transcribeWith(t, context.Background(), server.URL, 3); err != nil || text != "reconnected" {
		t.Fatalf("Finish = %q, %v", text, err)
	}
}

func TestOpenAIRetryEndsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	original := sleepContext
	sleepContext = func(ctx context.Context, _ time.Duration) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { sleepContext = original })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	_, err := transcribeWith(t, ctx, server.URL, 5)
	if err == nil || calls.Load() != 1 {
		t.Fatalf("calls = %d, err = %v", calls.Load(), err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		value string
		wait  time.Duration
		ok    bool
	}{
		{"", 0, true},
		{"2", 2 * time.Second, true},
		{"0", 0, true},
		{"-3", 0, true},
		{"11", 0, false},
		{"soon", 0, true},
		{now.Add(5 * time.Second).Format(http.TimeFormat), 5 * time.Second, true},
		{now.Add(time.Hour).Format(http.TimeFormat), 0, false},
	}
	for _, tc := range cases {
		wait, ok := parseRetryAfter(tc.value, now)
		if wait != tc.wait || ok != tc.ok {
			t.Errorf("parseRetryAfter(%q) = %v, %v; want %v, %v", tc.value, wait, ok, tc.wait, tc.ok)
		}
	}
}

func TestSleepContextHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleepContext = %v", err)
	}
}
