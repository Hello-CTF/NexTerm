package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

func TestOpenAISendsHotwordsAndRetriesAnEcho(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		mu.Lock()
		prompts = append(prompts, r.FormValue("prompt"))
		first := len(prompts) == 1
		mu.Unlock()
		if first {
			// The model read the vocabulary back.
			_, _ = w.Write([]byte(`{"text":"NexTerm, kubectl."}`))
			return
		}
		_, _ = w.Write([]byte(`{"text":"open the terminal"}`))
	}))
	defer server.Close()
	stream, err := Open(context.Background(), Credentials{Provider: ProviderOpenAI, BaseURL: server.URL}, StreamOptions{Hotwords: []string{"NexTerm", "kubectl"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Write(context.Background(), []byte{1, 0})
	text, err := stream.Finish(context.Background())
	if err != nil || text != "open the terminal" {
		t.Fatalf("Finish = %q, %v", text, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 2 || prompts[0] != "NexTerm, kubectl" || prompts[1] != "" {
		t.Fatalf("prompts = %q", prompts)
	}
}

func TestOpenAIKeepsAnswerThatUsesOneHotword(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"text":"open NexTerm"}`))
	}))
	defer server.Close()
	stream, _ := Open(context.Background(), Credentials{Provider: ProviderOpenAI, BaseURL: server.URL}, StreamOptions{Hotwords: []string{"NexTerm", "kubectl"}})
	_ = stream.Write(context.Background(), []byte{1, 0})
	if text, err := stream.Finish(context.Background()); err != nil || text != "open NexTerm" || calls.Load() != 1 {
		t.Fatalf("Finish = %q, %v after %d calls", text, err, calls.Load())
	}
}

func TestDashScopeSendsHotwordsAndDropsAnEchoedUtterance(t *testing.T) {
	server, fake := newDashScopeFake(t)
	defer server.Close()
	ctx := context.Background()
	stream, err := Open(ctx, Credentials{Provider: ProviderDashScope, APIKey: "sk", Endpoint: wsURL(server)}, StreamOptions{Hotwords: []string{"然后", "git push"}})
	if err != nil {
		t.Fatal(err)
	}
	session := <-fake.session
	transcription := session["input_audio_transcription"].(map[string]any)
	if corpus := transcription["corpus"].(map[string]any)["text"]; corpus != "然后, git push" {
		t.Fatalf("corpus = %v", corpus)
	}
	if err := stream.Write(ctx, make([]byte, dashScopeChunkBytes)); err != nil {
		t.Fatal(err)
	}
	<-fake.audio
	text, err := stream.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The fake completes "然后 git push", which is the vocabulary read back.
	if text != "先运行测试" {
		t.Fatalf("final = %q", text)
	}
}

func TestVolcengineSendsHotwordsAndDropsAnEcho(t *testing.T) {
	requests := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			frame := decodeVolcClientFrame(t, data)
			switch {
			case frame.messageType == volcFullClientRequest:
				var payload map[string]any
				_ = json.Unmarshal(frame.payload, &payload)
				requests <- payload
				_ = conn.Write(ctx, websocket.MessageBinary, volcServerFrame(t, 1, `{"result":{"text":""}}`))
			case frame.sequence < 0:
				_ = conn.Write(ctx, websocket.MessageBinary, volcServerFrame(t, frame.sequence, `{"result":{"text":"git status，然后提交"}}`))
				_, _, _ = conn.Read(ctx)
				return
			}
		}
	}))
	defer server.Close()
	ctx := context.Background()
	stream, err := Open(ctx, Credentials{Provider: ProviderVolcengine, APIKey: "vk", Endpoint: wsURL(server)}, StreamOptions{Hotwords: []string{"git status", "然后提交"}})
	if err != nil {
		t.Fatal(err)
	}
	payload := <-requests
	corpus := payload["request"].(map[string]any)["corpus"].(map[string]any)["context"].(string)
	var context struct {
		Hotwords []struct {
			Word string `json:"word"`
		} `json:"hotwords"`
	}
	if err := json.Unmarshal([]byte(corpus), &context); err != nil || len(context.Hotwords) != 2 || context.Hotwords[1].Word != "然后提交" {
		t.Fatalf("corpus.context = %s, %v", corpus, err)
	}
	if err := stream.Write(ctx, make([]byte, volcChunkBytes)); err != nil {
		t.Fatal(err)
	}
	if text, err := stream.Finish(ctx); err != nil || text != "" {
		t.Fatalf("Finish = %q, %v", text, err)
	}
}

func TestServiceFinalizesTheTranscript(t *testing.T) {
	service := NewService()
	defer service.Shutdown(context.Background())
	corrections := []Correction{{From: "cube cuttle", To: "kubectl"}}
	id, err := service.Start(context.Background(), "", SessionConfig{Finalize: func(text string) string { return ApplyCorrections(text, corrections) }}, opener(&fakeStream{final: "cube cuttle get pods"}))
	if err != nil {
		t.Fatal(err)
	}
	if text, err := service.Stop(context.Background(), "", id); err != nil || text != "kubectl get pods" {
		t.Fatalf("Stop = %q, %v", text, err)
	}
}

func TestVolcengineCorpusCarriesDialogContextNewestFirst(t *testing.T) {
	corpus := volcengineCorpus(StreamOptions{Hotwords: []string{"NexTerm"}, Context: []string{"old line", "new line"}})
	var parsed struct {
		Hotwords []struct {
			Word string `json:"word"`
		} `json:"hotwords"`
		ContextType string `json:"context_type"`
		ContextData []struct {
			Text string `json:"text"`
		} `json:"context_data"`
	}
	if err := json.Unmarshal([]byte(corpus), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.ContextType != "dialog_ctx" || len(parsed.ContextData) != 2 || parsed.ContextData[0].Text != "new line" || parsed.Hotwords[0].Word != "NexTerm" {
		t.Fatalf("corpus = %s", corpus)
	}
	if volcengineCorpus(StreamOptions{}) != "" {
		t.Fatal("empty corpus sent")
	}
}
