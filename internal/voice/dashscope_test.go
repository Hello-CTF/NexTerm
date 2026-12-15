package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type dashScopeFake struct {
	auth     chan string
	session  chan map[string]any
	audio    chan []byte
	finished chan struct{}
}

// newDashScopeFake answers like qwen3-asr-flash-realtime: it reports partial text after the first audio append and
// completes two items (one sent twice) when the session finishes.
func newDashScopeFake(t *testing.T) (*httptest.Server, *dashScopeFake) {
	t.Helper()
	fake := &dashScopeFake{auth: make(chan string, 1), session: make(chan map[string]any, 1), audio: make(chan []byte, 64), finished: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.auth <- r.Header.Get("Authorization")
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		send := func(value map[string]any) {
			data, _ := json.Marshal(value)
			_ = conn.Write(ctx, websocket.MessageText, data)
		}
		send(map[string]any{"type": "session.created"})
		partialSent := false
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var message map[string]any
			_ = json.Unmarshal(data, &message)
			switch message["type"] {
			case "session.update":
				fake.session <- message["session"].(map[string]any)
				send(map[string]any{"type": "session.updated"})
			case "input_audio_buffer.append":
				chunk, _ := base64.StdEncoding.DecodeString(message["audio"].(string))
				fake.audio <- chunk
				if !partialSent {
					partialSent = true
					send(map[string]any{"type": "conversation.item.input_audio_transcription.completed", "item_id": "a", "transcript": "先运行测试"})
					send(map[string]any{"type": "conversation.item.input_audio_transcription.text", "item_id": "b", "text": "然后", "stash": "提交"})
				}
			case "session.finish":
				send(map[string]any{"type": "conversation.item.input_audio_transcription.completed", "item_id": "b", "transcript": "然后 git push"})
				send(map[string]any{"type": "conversation.item.input_audio_transcription.completed", "item_id": "b", "transcript": "然后 git push"})
				send(map[string]any{"type": "session.finished"})
				close(fake.finished)
				_, _, _ = conn.Read(ctx)
				return
			}
		}
	}))
	return server, fake
}

func wsURL(server *httptest.Server) string {
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func TestDashScopeStreamPartialsAndFinal(t *testing.T) {
	server, fake := newDashScopeFake(t)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream, err := Open(ctx, Credentials{Provider: ProviderDashScope, APIKey: "sk-ds", Endpoint: wsURL(server)}, StreamOptions{Language: "zh-CN"})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-fake.auth; got != "Bearer sk-ds" {
		t.Fatalf("auth = %q", got)
	}
	session := <-fake.session
	if session["sample_rate"] != float64(SampleRate) || session["input_audio_format"] != "pcm" {
		t.Fatalf("session = %v", session)
	}
	if language := session["input_audio_transcription"].(map[string]any)["language"]; language != "zh" {
		t.Fatalf("language = %v", language)
	}

	// 1.5 chunks: one full chunk goes out now, the rest when the stream finishes.
	pcm := make([]byte, dashScopeChunkBytes+dashScopeChunkBytes/2)
	if err := stream.Write(ctx, pcm); err != nil {
		t.Fatal(err)
	}
	if chunk := <-fake.audio; len(chunk) != dashScopeChunkBytes {
		t.Fatalf("chunk = %d bytes", len(chunk))
	}
	deadline := time.Now().Add(5 * time.Second)
	for stream.Partial() != "先运行测试然后提交" {
		if time.Now().After(deadline) {
			t.Fatalf("partial = %q", stream.Partial())
		}
		time.Sleep(5 * time.Millisecond)
	}

	text, err := stream.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if chunk := <-fake.audio; len(chunk) != dashScopeChunkBytes/2 {
		t.Fatalf("tail chunk = %d bytes", len(chunk))
	}
	<-fake.finished
	// The duplicated completion of item b is counted once.
	if text != "先运行测试然后 git push" {
		t.Fatalf("final = %q", text)
	}
}

func TestDashScopeHandshakeError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_ = conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"error","error":{"message":"Access denied for sk-bad"}}`))
		_, _, _ = conn.Read(context.Background())
	}))
	defer server.Close()
	_, err := Open(context.Background(), Credentials{Provider: ProviderDashScope, APIKey: "sk-bad", Endpoint: wsURL(server)}, StreamOptions{})
	if err == nil || !strings.Contains(err.Error(), "Access denied") || strings.Contains(err.Error(), "sk-bad") {
		t.Fatalf("err = %v", err)
	}
}

func TestDashScopeRegionFromProfile(t *testing.T) {
	if DashScopeRegion("https://dashscope-intl.aliyuncs.com/compatible-mode/v1") != DashScopeRegionIntl {
		t.Fatal("international profile not recognised")
	}
	if DashScopeRegion("https://dashscope.aliyuncs.com/compatible-mode/v1") != "" {
		t.Fatal("Beijing profile treated as international")
	}
	if !IsDashScopeURL("https://dashscope.aliyuncs.com/compatible-mode/v1") || IsDashScopeURL("https://api.openai.com/v1") {
		t.Fatal("IsDashScopeURL")
	}
	if got := dashScopeURL(Credentials{Region: DashScopeRegionIntl}); got != "wss://dashscope-intl.aliyuncs.com/api-ws/v1/realtime?model=qwen3-asr-flash-realtime" {
		t.Fatalf("url = %q", got)
	}
}
