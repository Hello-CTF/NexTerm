package voice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type deepgramFake struct {
	query    chan url.Values
	auth     chan string
	audio    chan int
	controls chan string
}

// newDeepgramFake answers like Deepgram's live endpoint: an interim result after the first audio frame, a final
// segment after the second, and on Finalize the last segment, then a normal close after CloseStream.
func newDeepgramFake(t *testing.T, final string) (*httptest.Server, *deepgramFake) {
	t.Helper()
	fake := &deepgramFake{query: make(chan url.Values, 1), auth: make(chan string, 1), audio: make(chan int, 64), controls: make(chan string, 4)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.query <- r.URL.Query()
		fake.auth <- r.Header.Get("Authorization")
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		result := func(text string, final bool) {
			finalText := "false"
			if final {
				finalText = "true"
			}
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"Results","is_final":`+finalText+`,"channel":{"alternatives":[{"transcript":"`+text+`"}]}}`))
		}
		frames := 0
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageBinary {
				frames++
				fake.audio <- len(data)
				switch frames {
				case 1:
					result("run the", false)
				case 2:
					result("run the tests", true)
				}
				continue
			}
			fake.controls <- string(data)
			switch {
			case strings.Contains(string(data), "Finalize"):
				result(final, true)
			case strings.Contains(string(data), "CloseStream"):
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"Metadata","request_id":"r1"}`))
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	return server, fake
}

func TestDeepgramStreamsAndFinalizes(t *testing.T) {
	server, fake := newDeepgramFake(t, "then commit")
	defer server.Close()
	ctx := context.Background()
	stream, err := Open(ctx, Credentials{Provider: ProviderDeepgram, APIKey: "dg-key", Endpoint: wsURL(server)},
		StreamOptions{Hotwords: []string{"NexTerm", "kubectl"}, EndSilence: 1200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	query := <-fake.query
	if auth := <-fake.auth; auth != "Token dg-key" {
		t.Fatalf("Authorization = %q", auth)
	}
	for name, want := range map[string]string{"model": "nova-3", "encoding": "linear16", "sample_rate": "16000", "channels": "1", "interim_results": "true", "smart_format": "true", "endpointing": "1200", "language": "multi"} {
		if got := query.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if terms := query["keyterm"]; len(terms) != 2 || terms[0] != "NexTerm" || terms[1] != "kubectl" {
		t.Fatalf("keyterm = %q", terms)
	}
	if err := stream.Write(ctx, make([]byte, deepgramChunkBytes+100)); err != nil {
		t.Fatal(err)
	}
	if size := <-fake.audio; size != deepgramChunkBytes {
		t.Fatalf("first frame = %d bytes", size)
	}
	waitFor(t, func() bool { return stream.Partial() == "run the" })
	if err := stream.Write(ctx, make([]byte, deepgramChunkBytes)); err != nil {
		t.Fatal(err)
	}
	<-fake.audio
	waitFor(t, func() bool { return stream.Partial() == "run the tests" })
	text, err := stream.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if text != "run the tests then commit" {
		t.Fatalf("final = %q", text)
	}
	// The remaining 100 bytes went out before Finalize and CloseStream.
	if size := <-fake.audio; size != 100 {
		t.Fatalf("last frame = %d bytes", size)
	}
	if first, second := <-fake.controls, <-fake.controls; !strings.Contains(first, "Finalize") || !strings.Contains(second, "CloseStream") {
		t.Fatalf("controls = %q, %q", first, second)
	}
}

func TestDeepgramDropsAnEchoedSegment(t *testing.T) {
	server, fake := newDeepgramFake(t, "NexTerm kubectl")
	defer server.Close()
	ctx := context.Background()
	stream, err := Open(ctx, Credentials{Provider: ProviderDeepgram, APIKey: "k", Endpoint: wsURL(server)}, StreamOptions{Hotwords: []string{"NexTerm", "kubectl"}})
	if err != nil {
		t.Fatal(err)
	}
	<-fake.query
	text, err := stream.Finish(ctx)
	if err != nil || text != "" {
		t.Fatalf("final = %q, %v", text, err)
	}
}

func TestDeepgramQueryForOtherModelsAndLanguages(t *testing.T) {
	query := deepgramQuery(Credentials{Model: "nova-2"}, StreamOptions{Language: "zh", Hotwords: []string{"NexTerm"}})
	if query.Get("language") != "zh" || query.Get("keywords") != "NexTerm" || query.Has("keyterm") || query.Get("endpointing") != "800" {
		t.Fatalf("nova-2 query = %v", query)
	}
	if got := deepgramQuery(Credentials{}, StreamOptions{Language: "yue"}).Get("language"); got != "zh-HK" {
		t.Fatalf("Cantonese = %q", got)
	}
	var many []string
	for i := range MaxHotwords {
		many = append(many, strings.Repeat("词", 30)+string(rune('A'+i%26)))
	}
	terms := deepgramQuery(Credentials{}, StreamOptions{Hotwords: many})["keyterm"]
	total := 0
	for _, term := range terms {
		total += contextTokens(term) + 1
	}
	if len(terms) == 0 || len(terms) == len(many) || total > deepgramTermTokens {
		t.Fatalf("%d of %d terms kept, %d tokens", len(terms), len(many), total)
	}
	if deepgramQuery(Credentials{Model: "nova-2"}, StreamOptions{}).Has("language") {
		t.Fatal("nova-2 was sent the multilingual mode")
	}
}

func TestDeepgramRejectedKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	_, err := Open(context.Background(), Credentials{Provider: ProviderDeepgram, APIKey: "bad", Endpoint: wsURL(server)}, StreamOptions{})
	if err == nil || !strings.Contains(err.Error(), "rejected the key") {
		t.Fatalf("err = %v", err)
	}
}

func TestDeepgramReportsAnErrorMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_ = conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"Error","description":"bad audio for key k-secret"}`))
		_ = conn.Close(websocket.StatusPolicyViolation, "")
	}))
	defer server.Close()
	ctx := context.Background()
	stream, err := Open(ctx, Credentials{Provider: ProviderDeepgram, APIKey: "k-secret", Endpoint: wsURL(server)}, StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return stream.Err() != nil })
	if message := stream.Err().Error(); !strings.Contains(message, "bad audio") || strings.Contains(message, "k-secret") {
		t.Fatalf("err = %q", message)
	}
	if _, err := stream.Finish(ctx); err == nil {
		t.Fatal("finish hid the provider error")
	}
}

// waitFor polls a condition the stream's reader goroutine makes true; the state it reads is behind the stream's lock.
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(2 * time.Millisecond)
	}
}
