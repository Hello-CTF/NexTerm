package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTranscriptionURL(t *testing.T) {
	cases := map[string]string{
		"":                                "https://api.openai.com/v1/audio/transcriptions",
		"https://api.groq.com/openai/v1/": "https://api.groq.com/openai/v1/audio/transcriptions",
		"http://127.0.0.1:8000/v1":        "http://127.0.0.1:8000/v1/audio/transcriptions",
		"https://x.example/v1/audio/transcriptions": "https://x.example/v1/audio/transcriptions",
		"https://x.example/openai?api-version=1":    "https://x.example/openai/audio/transcriptions?api-version=1",
	}
	for input, want := range cases {
		got, err := transcriptionURL(input)
		if err != nil || got != want {
			t.Errorf("transcriptionURL(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, bad := range []string{"ftp://x.example", "https://user:secret@x.example/v1", "not a url"} {
		if _, err := transcriptionURL(bad); err == nil {
			t.Errorf("transcriptionURL(%q) accepted", bad)
		}
	}
}

func TestOpenAIStreamUploadsWAVAndReturnsText(t *testing.T) {
	type upload struct {
		auth, model, language, format string
		wav                           []byte
		path                          string
	}
	got := make(chan upload, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse form: %v", err)
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Errorf("file part: %v", err)
			return
		}
		data, _ := io.ReadAll(file)
		got <- upload{auth: r.Header.Get("Authorization"), model: r.FormValue("model"), language: r.FormValue("language"),
			format: r.FormValue("response_format"), wav: data, path: r.URL.Path}
		_, _ = w.Write([]byte(`{"text":"  hello world  "}`))
	}))
	defer server.Close()

	stream, err := Open(context.Background(), Credentials{Provider: ProviderOpenAI, BaseURL: server.URL + "/v1", APIKey: "sk-test", Model: "whisper-large-v3-turbo"}, StreamOptions{Language: "zh-CN"})
	if err != nil {
		t.Fatal(err)
	}
	pcm := bytes.Repeat([]byte{1, 0}, 1600)
	if err := stream.Write(context.Background(), pcm[:1000]); err != nil {
		t.Fatal(err)
	}
	if err := stream.Write(context.Background(), pcm[1000:]); err != nil {
		t.Fatal(err)
	}
	if stream.Partial() != "" {
		t.Fatalf("batch provider reported a partial")
	}
	text, err := stream.Finish(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if text != "hello world" {
		t.Fatalf("text = %q", text)
	}
	request := <-got
	if request.auth != "Bearer sk-test" || request.model != "whisper-large-v3-turbo" || request.language != "zh" || request.format != "json" {
		t.Fatalf("request = %+v", request)
	}
	if request.path != "/v1/audio/transcriptions" {
		t.Fatalf("path = %q", request.path)
	}
	if string(request.wav[:4]) != "RIFF" || string(request.wav[8:12]) != "WAVE" ||
		binary.LittleEndian.Uint32(request.wav[24:]) != SampleRate || !bytes.Equal(request.wav[44:], pcm) {
		t.Fatalf("upload is not the recorded audio as 16 kHz WAV")
	}
}

func TestOpenAIStreamReportsStatusWithoutLeakingKey(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusUnauthorized, `{"error":{"message":"bad key sk-secret"}}`, "rejected the key"},
		{http.StatusNotFound, `<html>not found</html>`, "/audio/transcriptions"},
		{http.StatusTooManyRequests, `{"message":"quota"}`, "rate limited"},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		stream, err := Open(context.Background(), Credentials{Provider: ProviderOpenAI, BaseURL: server.URL, APIKey: "sk-secret"}, StreamOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_ = stream.Write(context.Background(), []byte{0, 0})
		_, err = stream.Finish(context.Background())
		server.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d: err = %v, want %q", tc.status, err, tc.want)
		}
		if strings.Contains(err.Error(), "sk-secret") {
			t.Fatalf("status %d: error leaks the key: %v", tc.status, err)
		}
	}
}

func TestOpenAIStreamWithoutAudioSkipsRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request sent without audio")
	}))
	defer server.Close()
	stream, err := Open(context.Background(), Credentials{Provider: ProviderOpenAI, BaseURL: server.URL}, StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if text, err := stream.Finish(context.Background()); err != nil || text != "" {
		t.Fatalf("Finish = %q, %v", text, err)
	}
}
