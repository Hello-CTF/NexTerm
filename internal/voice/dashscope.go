package voice

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/coder/websocket"
)

const (
	// DefaultDashScopeModel is the realtime Qwen3-ASR model.
	DefaultDashScopeModel = "qwen3-asr-flash-realtime"
	// DashScopeRegionIntl selects the Singapore endpoint; anything else uses the Beijing one.
	DashScopeRegionIntl = "intl"
	dashScopeChinaHost  = "dashscope.aliyuncs.com"
	dashScopeIntlHost   = "dashscope-intl.aliyuncs.com"
	// Audio goes out in 100 ms appends.
	dashScopeChunkBytes  = 3200
	handshakeTimeout     = 8 * time.Second
	finishTimeout        = 10 * time.Second
	writeTimeout         = 10 * time.Second
	providerMessageLimit = 1 << 20
)

// DashScopeRegion infers the region from an AI profile's base URL, so a profile created against the Singapore
// endpoint keeps working with a Singapore key.
func DashScopeRegion(baseURL string) string {
	if parsed, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && strings.EqualFold(parsed.Hostname(), dashScopeIntlHost) {
		return DashScopeRegionIntl
	}
	return ""
}

// IsDashScopeURL reports whether a base URL points at Alibaba Cloud Model Studio, whose key also opens realtime ASR.
func IsDashScopeURL(baseURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == dashScopeChinaHost || host == dashScopeIntlHost
}

func dashScopeURL(credentials Credentials) string {
	if credentials.Endpoint != "" {
		return credentials.Endpoint
	}
	host := dashScopeChinaHost
	if credentials.Region == DashScopeRegionIntl {
		host = dashScopeIntlHost
	}
	model := strings.TrimSpace(credentials.Model)
	if model == "" {
		model = DefaultDashScopeModel
	}
	return "wss://" + host + "/api-ws/v1/realtime?model=" + url.QueryEscape(model)
}

// dashScopeStream speaks the OpenAI-realtime-style protocol of qwen3-asr-flash-realtime: session.update, base64 PCM
// in input_audio_buffer.append, partial text in ...transcription.text and each finished utterance in
// ...transcription.completed (server VAD splits a long recording into several items).
type dashScopeStream struct {
	conn     *websocket.Conn
	secret   string
	pending  []byte
	writeMu  sync.Mutex
	mu       sync.Mutex
	items    []string
	seen     map[string]bool
	current  string
	err      error
	finished chan struct{}
	finish   sync.Once
	readDone chan struct{}
	closing  bool
	hotwords []string
}

func openDashScope(ctx context.Context, credentials Credentials, options StreamOptions) (*dashScopeStream, error) {
	key := strings.TrimSpace(credentials.APIKey)
	if key == "" {
		return nil, ErrNotConfigured
	}
	client, err := httpClient(credentials.Proxy)
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+key)
	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn, response, err := websocket.Dial(dialCtx, dashScopeURL(credentials), &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		if response != nil && (response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
			return nil, msg.New("Alibaba Cloud Model Studio rejected the key. Make sure the key matches the selected region (Beijing / Singapore) and real-time speech recognition is enabled.")
		}
		return nil, msg.Errorf("Failed to connect to Alibaba Cloud Model Studio speech recognition: %s", redactSecret(err.Error(), key))
	}
	conn.SetReadLimit(providerMessageLimit)
	stream := &dashScopeStream{
		conn: conn, secret: key, seen: map[string]bool{}, finished: make(chan struct{}), readDone: make(chan struct{}),
		hotwords: options.Hotwords,
	}
	if err := stream.handshake(ctx, options); err != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return nil, err
	}
	go stream.readLoop(ctx)
	return stream, nil
}

func (s *dashScopeStream) send(ctx context.Context, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageText, data)
}

func (s *dashScopeStream) handshake(ctx context.Context, options StreamOptions) error {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := s.await(ctx, "session.created"); err != nil {
		return err
	}
	session := map[string]any{
		"input_audio_format": "pcm",
		"sample_rate":        SampleRate,
		"turn_detection":     map[string]any{"type": "server_vad", "threshold": 0.0, "silence_duration_ms": options.endSilenceMs()},
	}
	transcription := map[string]any{}
	if language := normalizeLanguage(options.Language); language != "" {
		transcription["language"] = language
	}
	if len(options.Hotwords) > 0 {
		// Qwen3-ASR takes context text that biases recognition towards the terms in it.
		transcription["corpus"] = map[string]any{"text": hotwordPrompt(options.Hotwords, MaxHotwordRunes+MaxHotwords*2)}
	}
	if len(transcription) > 0 {
		session["input_audio_transcription"] = transcription
	}
	if err := s.send(ctx, map[string]any{"event_id": eventID(), "type": "session.update", "session": session}); err != nil {
		return msg.Errorf("Failed to configure the Alibaba Cloud Model Studio voice session: %w", err)
	}
	return s.await(ctx, "session.updated")
}

func (s *dashScopeStream) await(ctx context.Context, want string) error {
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			return msg.Errorf("The Alibaba Cloud Model Studio voice session is not ready: %s", redactSecret(err.Error(), s.secret))
		}
		event, err := parseDashScope(data)
		if err != nil {
			return err
		}
		if event.kind == "error" {
			return msg.Errorf("Alibaba Cloud Model Studio speech recognition: %s", redactSecret(event.text, s.secret))
		}
		if event.kind == want {
			return nil
		}
	}
}

type dashScopeEvent struct {
	kind   string
	itemID string
	text   string
}

func parseDashScope(data []byte) (dashScopeEvent, error) {
	var message struct {
		Type       string `json:"type"`
		ItemID     string `json:"item_id"`
		Text       string `json:"text"`
		Stash      string `json:"stash"`
		Transcript string `json:"transcript"`
		Message    string `json:"message"`
		Error      struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &message); err != nil {
		return dashScopeEvent{}, msg.New("Alibaba Cloud Model Studio returned a message that cannot be parsed")
	}
	switch message.Type {
	case "conversation.item.input_audio_transcription.text":
		return dashScopeEvent{kind: "partial", itemID: message.ItemID, text: message.Text + message.Stash}, nil
	case "conversation.item.input_audio_transcription.completed":
		return dashScopeEvent{kind: "completed", itemID: message.ItemID, text: message.Transcript}, nil
	case "conversation.item.input_audio_transcription.failed", "error":
		text := message.Error.Message
		if text == "" {
			text = message.Message
		}
		if text == "" {
			text = msg.T("Unknown error")
		}
		return dashScopeEvent{kind: "error", text: text}, nil
	}
	return dashScopeEvent{kind: message.Type}, nil
}

func (s *dashScopeStream) readLoop(ctx context.Context) {
	defer close(s.readDone)
	defer s.finish.Do(func() { close(s.finished) })
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.mu.Lock()
			if !s.closing && s.err == nil {
				s.err = msg.Errorf("The Alibaba Cloud Model Studio voice connection was interrupted: %s", redactSecret(err.Error(), s.secret))
			}
			s.mu.Unlock()
			return
		}
		event, err := parseDashScope(data)
		if err != nil {
			continue
		}
		s.mu.Lock()
		switch event.kind {
		case "partial":
			s.current = event.text
		case "completed":
			if event.itemID == "" || !s.seen[event.itemID] {
				if event.itemID != "" {
					s.seen[event.itemID] = true
				}
				// An utterance that is only the vocabulary read back is dropped, not inserted.
				if text := strings.TrimSpace(event.text); text != "" && !HotwordEcho(text, s.hotwords) {
					s.items = append(s.items, text)
				}
			}
			s.current = ""
		case "error":
			if s.err == nil {
				s.err = msg.Errorf("Alibaba Cloud Model Studio speech recognition: %s", redactSecret(event.text, s.secret))
			}
		}
		s.mu.Unlock()
		if event.kind == "session.finished" {
			s.finish.Do(func() { close(s.finished) })
			return
		}
	}
}

func (s *dashScopeStream) Write(ctx context.Context, pcm []byte) error {
	if err := s.Err(); err != nil {
		return err
	}
	s.pending = append(s.pending, pcm...)
	for len(s.pending) >= dashScopeChunkBytes {
		if err := s.appendAudio(ctx, s.pending[:dashScopeChunkBytes]); err != nil {
			return err
		}
		s.pending = s.pending[dashScopeChunkBytes:]
	}
	return nil
}

func (s *dashScopeStream) appendAudio(ctx context.Context, chunk []byte) error {
	err := s.send(ctx, map[string]any{"event_id": eventID(), "type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(chunk)})
	if err != nil {
		return msg.Errorf("Failed to send voice data: %s", redactSecret(err.Error(), s.secret))
	}
	return nil
}

func (s *dashScopeStream) Partial() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return joinSegments(append(append([]string(nil), s.items...), s.current)...)
}

func (s *dashScopeStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *dashScopeStream) Finish(ctx context.Context) (string, error) {
	if len(s.pending) > 0 {
		if err := s.appendAudio(ctx, s.pending); err != nil {
			_ = s.Close()
			return "", err
		}
		s.pending = nil
	}
	if err := s.send(ctx, map[string]any{"event_id": eventID(), "type": "session.finish"}); err != nil {
		_ = s.Close()
		return "", msg.Errorf("Failed to end the voice session: %s", redactSecret(err.Error(), s.secret))
	}
	timer := time.NewTimer(finishTimeout)
	defer timer.Stop()
	select {
	case <-s.finished:
	case <-timer.C:
	case <-ctx.Done():
	}
	s.mu.Lock()
	text := joinSegments(s.items...)
	if text == "" {
		// The server ended without completing the last item: keep what it heard.
		text = strings.TrimSpace(s.current)
	}
	err := s.err
	s.mu.Unlock()
	_ = s.Close()
	if text == "" && err != nil {
		return "", err
	}
	return text, nil
}

func (s *dashScopeStream) Close() error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	err := s.conn.Close(websocket.StatusNormalClosure, "")
	<-s.readDone
	return err
}

func eventID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "event_" + hex.EncodeToString(b[:])
}
