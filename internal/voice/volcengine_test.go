package voice

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type volcClientFrame struct {
	messageType byte
	flags       byte
	sequence    int32
	payload     []byte
}

func decodeVolcClientFrame(t *testing.T, frame []byte) volcClientFrame {
	t.Helper()
	if len(frame) < 12 {
		t.Fatalf("frame too short: %d", len(frame))
	}
	size := binary.BigEndian.Uint32(frame[8:])
	reader, err := gzip.NewReader(bytes.NewReader(frame[12 : 12+size]))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	payload, _ := io.ReadAll(reader)
	return volcClientFrame{messageType: frame[1] >> 4, flags: frame[1] & 0x0f, sequence: int32(binary.BigEndian.Uint32(frame[4:])), payload: payload}
}

func volcServerFrame(t *testing.T, sequence int32, body string) []byte {
	t.Helper()
	flags := byte(volcPositiveSequence)
	if sequence < 0 {
		flags = volcNegativeSequence
	}
	frame, err := volcFrame(volcFullServerResponse, flags, volcSerialJSON, []byte(body), sequence)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestVolcengineStreamPartialsAndFinal(t *testing.T) {
	headers := make(chan http.Header, 1)
	frames := make(chan volcClientFrame, 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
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
			frames <- frame
			switch {
			case frame.messageType == volcFullClientRequest:
				_ = conn.Write(ctx, websocket.MessageBinary, volcServerFrame(t, 1, `{"result":{"text":""}}`))
			case frame.sequence == 2:
				_ = conn.Write(ctx, websocket.MessageBinary, volcServerFrame(t, 2, `{"result":{"text":"git status"}}`))
			case frame.sequence < 0:
				_ = conn.Write(ctx, websocket.MessageBinary, volcServerFrame(t, frame.sequence, `{"result":{"text":"git status 然后提交"}}`))
				_, _, _ = conn.Read(ctx)
				return
			}
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream, err := Open(ctx, Credentials{Provider: ProviderVolcengine, APIKey: "vk", Endpoint: wsURL(server)}, StreamOptions{Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	header := <-headers
	if header.Get("X-Api-Key") != "vk" || header.Get("X-Api-Resource-Id") != DefaultVolcengineResourceID || header.Get("X-Api-Connect-Id") == "" {
		t.Fatalf("headers = %v", header)
	}
	request := <-frames
	var config map[string]any
	if err := json.Unmarshal(request.payload, &config); err != nil {
		t.Fatal(err)
	}
	audio := config["audio"].(map[string]any)
	if audio["rate"] != float64(SampleRate) || audio["format"] != "pcm" || audio["language"] != "en-US" {
		t.Fatalf("audio config = %v", audio)
	}

	if err := stream.Write(ctx, make([]byte, volcChunkBytes+100)); err != nil {
		t.Fatal(err)
	}
	if frame := <-frames; frame.messageType != volcAudioOnlyRequest || frame.sequence != 2 || len(frame.payload) != volcChunkBytes {
		t.Fatalf("audio frame = type %d seq %d len %d", frame.messageType, frame.sequence, len(frame.payload))
	}
	deadline := time.Now().Add(5 * time.Second)
	for stream.Partial() != "git status" {
		if time.Now().After(deadline) {
			t.Fatalf("partial = %q", stream.Partial())
		}
		time.Sleep(5 * time.Millisecond)
	}
	text, err := stream.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	last := <-frames
	if last.sequence != -3 || last.flags != volcNegativeSequence || len(last.payload) != 100 {
		t.Fatalf("last frame = seq %d flags %d len %d", last.sequence, last.flags, len(last.payload))
	}
	if text != "git status 然后提交" {
		t.Fatalf("final = %q", text)
	}
}

func TestVolcengineLegacyCredentialHeaders(t *testing.T) {
	headers := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	_, err := Open(context.Background(), Credentials{Provider: ProviderVolcengine, AppID: "app-1", APIKey: "token-1", ResourceID: "volc.bigasr.sauc.duration", Endpoint: wsURL(server)}, StreamOptions{})
	if err == nil || !strings.Contains(err.Error(), "rejected the key") {
		t.Fatalf("err = %v", err)
	}
	header := <-headers
	if header.Get("X-Api-App-Key") != "app-1" || header.Get("X-Api-Access-Key") != "token-1" || header.Get("X-Api-Key") != "" || header.Get("X-Api-Resource-Id") != "volc.bigasr.sauc.duration" {
		t.Fatalf("headers = %v", header)
	}
}

func TestParseVolcFrameErrors(t *testing.T) {
	frame, err := volcFrame(volcFullServerResponse, volcPositiveSequence, volcSerialJSON, []byte(`{"code":45000001,"message":"invalid audio"}`), 2)
	if err != nil {
		t.Fatal(err)
	}
	response, err := parseVolcFrame(frame)
	if err != nil || response.err != "invalid audio" {
		t.Fatalf("response = %+v, %v", response, err)
	}
	if _, err := parseVolcFrame([]byte{0x11, 0x90}); err == nil {
		t.Fatal("short frame accepted")
	}
}
