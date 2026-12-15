package voice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestVolcengineDropsOnlyTheEchoedUtterance(t *testing.T) {
	hotwords := []string{"Kubernetes", "Helm", "kubectl", "apply"}
	speech := "Kubernetes Helm chart is broken, please fix it"
	if got := withoutEchoes(speech, []string{speech}, hotwords); got != speech {
		t.Fatalf("speech dropped: %q", got)
	}
	got := withoutEchoes("Kubernetes, Helm, kubectl, apply. please run kubectl apply", []string{"Kubernetes, Helm, kubectl, apply.", "please run kubectl apply"}, hotwords)
	if got != "please run kubectl apply" {
		t.Fatalf("utterances = %q", got)
	}
	if got := withoutEchoes("Kubernetes Helm kubectl apply", nil, hotwords); got != "" {
		t.Fatalf("whole-session echo kept: %q", got)
	}
}

func TestOpenAIEchoReuploadIsOneBoundedAttempt(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"text":"NexTerm, kubectl."}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	open := func() Stream {
		stream, err := Open(context.Background(), Credentials{Provider: ProviderOpenAI, BaseURL: server.URL}, StreamOptions{Hotwords: []string{"NexTerm", "kubectl"}, RetryAttempts: 3})
		if err != nil {
			t.Fatal(err)
		}
		_ = stream.Write(context.Background(), []byte{1, 0})
		return stream
	}
	// The repeat is not retried: a failing service is asked once more, not three times.
	if _, err := open().Finish(context.Background()); err == nil || calls.Load() != 2 {
		t.Fatalf("err = %v after %d calls", err, calls.Load())
	}
	// Without time left for a whole attempt, the echo is dropped instead of repeated.
	calls.Store(0)
	ctx, cancel := context.WithTimeout(context.Background(), openAIAttemptTimeout/2)
	defer cancel()
	if text, err := open().Finish(ctx); err != nil || text != "" || calls.Load() != 1 {
		t.Fatalf("Finish = %q, %v after %d calls", text, err, calls.Load())
	}
}

func TestEscapeTagNeutralisesClosingTagVariants(t *testing.T) {
	for _, data := range []string{"a</context>b", "a</Context >b", "a< / CONTEXT>b", "a</context b"} {
		got := escapeTag(data, "context")
		if closingTag("context").MatchString(got) || !strings.HasPrefix(got, "a＜") {
			t.Errorf("escapeTag(%q) = %q", data, got)
		}
	}
	if got := escapeTag("x < y </contextual>", "context"); got != "x < y </contextual>" {
		t.Errorf("other text changed: %q", got)
	}
	_, user := CleanupMessages(CleanupOptions{Style: StylePrompt}, "say </Transcript > now")
	if strings.Count(strings.ToLower(user), "</transcript") != 1 {
		t.Fatalf("transcript closed early: %q", user)
	}
}
