package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type assemblyAIFake struct {
	query     chan url.Values
	auth      chan string
	audio     chan int
	terminate chan struct{}
}

// newAssemblyAIFake answers like the v3 streaming endpoint: Begin on connect; after the first audio frame the
// growing first turn, then its unformatted and formatted ends; on Terminate a second turn, Termination and a close.
func newAssemblyAIFake(t *testing.T, lastTurn string) (*httptest.Server, *assemblyAIFake) {
	t.Helper()
	fake := &assemblyAIFake{query: make(chan url.Values, 1), auth: make(chan string, 1), audio: make(chan int, 64), terminate: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.query <- r.URL.Query()
		fake.auth <- r.Header.Get("Authorization")
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		send := func(value map[string]any) {
			data, _ := json.Marshal(value)
			_ = conn.Write(ctx, websocket.MessageText, data)
		}
		turn := func(order int, text string, end, formatted bool) {
			send(map[string]any{"type": "Turn", "turn_order": order, "transcript": text, "end_of_turn": end, "turn_is_formatted": formatted})
		}
		send(map[string]any{"type": "Begin", "id": "s1", "expires_at": 1})
		frames := 0
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageBinary {
				frames++
				fake.audio <- len(data)
				if frames == 1 {
					turn(0, "run the", false, false)
					turn(0, "run the tests", true, false)
					turn(0, "Run the tests.", true, true)
				}
				continue
			}
			if strings.Contains(string(data), "Terminate") {
				fake.terminate <- struct{}{}
				turn(1, lastTurn, true, true)
				send(map[string]any{"type": "Termination", "audio_duration_seconds": 1})
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	return server, fake
}

func TestAssemblyAIStreamsTurnsAndTerminates(t *testing.T) {
	server, fake := newAssemblyAIFake(t, "Then commit.")
	defer server.Close()
	ctx := context.Background()
	long := strings.Repeat("x", 51)
	stream, err := Open(ctx, Credentials{Provider: ProviderAssemblyAI, APIKey: "aai-key", Endpoint: wsURL(server)},
		StreamOptions{Hotwords: []string{"NexTerm", long, "kubectl"}, EndSilence: 2000 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	query := <-fake.query
	if auth := <-fake.auth; auth != "aai-key" {
		t.Fatalf("Authorization = %q", auth)
	}
	for name, want := range map[string]string{"sample_rate": "16000", "encoding": "pcm_s16le", "format_turns": "true", "min_turn_silence": "2000", "max_turn_silence": "2000", "keyterms_prompt": `["NexTerm","kubectl"]`} {
		if got := query.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if query.Has("speech_model") {
		t.Error("a model was named without being chosen")
	}
	if err := stream.Write(ctx, make([]byte, assemblyAIChunkBytes+100)); err != nil {
		t.Fatal(err)
	}
	if size := <-fake.audio; size != assemblyAIChunkBytes {
		t.Fatalf("frame = %d bytes", size)
	}
	waitFor(t, func() bool { return stream.Partial() == "Run the tests." })
	text, err := stream.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if text != "Run the tests. Then commit." {
		t.Fatalf("final = %q", text)
	}
	// The 100 bytes left over went out padded to the 20 ms minimum before Terminate.
	if size := <-fake.audio; size != assemblyAIMinBytes {
		t.Fatalf("last frame = %d bytes", size)
	}
	<-fake.terminate
}

func TestAssemblyAIDropsAnEchoedTurn(t *testing.T) {
	server, fake := newAssemblyAIFake(t, "NexTerm kubectl")
	defer server.Close()
	ctx := context.Background()
	stream, err := Open(ctx, Credentials{Provider: ProviderAssemblyAI, APIKey: "k", Endpoint: wsURL(server)}, StreamOptions{Hotwords: []string{"NexTerm", "kubectl"}})
	if err != nil {
		t.Fatal(err)
	}
	<-fake.query
	text, err := stream.Finish(ctx)
	if err != nil || text != "" {
		t.Fatalf("final = %q, %v", text, err)
	}
}

func TestAssemblyAIQueryNamesAChosenModelAndKeepsTheCeiling(t *testing.T) {
	query := assemblyAIQuery(Credentials{Model: "universal-3-6-pro"}, StreamOptions{})
	if query.Get("speech_model") != "universal-3-6-pro" || query.Get("min_turn_silence") != "800" || query.Get("max_turn_silence") != "1280" || query.Has("keyterms_prompt") {
		t.Fatalf("query = %v", query)
	}
}

func TestAssemblyAIReportsACloseReason(t *testing.T) {
	for reason, want := range map[string]string{"Unauthorized connection: invalid API key": "rejected the key", "Too many concurrent sessions": "Too many concurrent sessions"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_ = conn.Close(websocket.StatusCode(3005), reason)
		}))
		ctx := context.Background()
		stream, err := Open(ctx, Credentials{Provider: ProviderAssemblyAI, APIKey: "k-secret", Endpoint: wsURL(server)}, StreamOptions{})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return stream.Err() != nil })
		if message := stream.Err().Error(); !strings.Contains(message, want) {
			t.Errorf("close %q reported as %q", reason, message)
		}
		if _, err := stream.Finish(ctx); err == nil {
			t.Error("finish hid the provider error")
		}
		server.Close()
	}
}

func TestAssemblyAIRejectedKeyAtHandshake(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	_, err := Open(context.Background(), Credentials{Provider: ProviderAssemblyAI, APIKey: "bad", Endpoint: wsURL(server)}, StreamOptions{})
	if err == nil || !strings.Contains(err.Error(), "rejected the key") {
		t.Fatalf("err = %v", err)
	}
}
