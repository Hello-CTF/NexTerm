package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/coder/websocket"
)

const (
	// DefaultDeepgramModel is Deepgram's current general model; it takes keyterm prompting and multilingual input.
	DefaultDeepgramModel = "nova-3"
	deepgramURL          = "wss://api.deepgram.com/v1/listen"
	// Audio goes out in 100 ms binary frames.
	deepgramChunkBytes = 3200
	// deepgramTermTokens keeps the hotwords within Deepgram's 500-token keyterm limit, by this package's estimate.
	deepgramTermTokens = 450
)

// deepgramStream speaks Deepgram's live transcription protocol: raw linear16 audio in binary frames, Results
// messages with interim text (is_final false) and finished segments (is_final true), and Finalize then CloseStream
// to flush the last words and end the session.
type deepgramStream struct {
	conn     *websocket.Conn
	secret   string
	pending  []byte
	writeMu  sync.Mutex
	mu       sync.Mutex
	items    []string
	current  string
	err      error
	readDone chan struct{}
	closing  bool
	hotwords []string
}

// deepgramQuery builds the listen parameters. nova-3 takes hotwords as keyterm prompts; older models take keywords.
func deepgramQuery(credentials Credentials, options StreamOptions) url.Values {
	model := strings.TrimSpace(credentials.Model)
	if model == "" {
		model = DefaultDeepgramModel
	}
	query := url.Values{}
	query.Set("model", model)
	query.Set("encoding", "linear16")
	query.Set("sample_rate", strconv.Itoa(SampleRate))
	query.Set("channels", "1")
	query.Set("interim_results", "true")
	query.Set("punctuate", "true")
	query.Set("smart_format", "true")
	query.Set("endpointing", strconv.Itoa(options.endSilenceMs()))
	switch language := normalizeLanguage(options.Language); {
	case language == "yue":
		query.Set("language", "zh-HK")
	case language != "":
		query.Set("language", language)
	case strings.HasPrefix(model, "nova-3"):
		// No language chosen: nova-3 transcribes and switches between its multilingual languages.
		query.Set("language", "multi")
	}
	field := "keywords"
	if strings.HasPrefix(model, "nova-3") {
		field = "keyterm"
	}
	// Terms past the token budget are left out rather than failing the connection.
	budget := deepgramTermTokens
	for _, term := range options.Hotwords {
		if cost := contextTokens(term) + 1; cost <= budget {
			query.Add(field, term)
			budget -= cost
		}
	}
	return query
}

func openDeepgram(ctx context.Context, credentials Credentials, options StreamOptions) (*deepgramStream, error) {
	key := strings.TrimSpace(credentials.APIKey)
	if key == "" {
		return nil, ErrNotConfigured
	}
	client, err := httpClient(credentials.Proxy)
	if err != nil {
		return nil, err
	}
	endpoint := deepgramURL
	if credentials.Endpoint != "" {
		endpoint = credentials.Endpoint
	}
	header := http.Header{}
	header.Set("Authorization", "Token "+key)
	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn, response, err := websocket.Dial(dialCtx, endpoint+"?"+deepgramQuery(credentials, options).Encode(), &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		if response != nil {
			switch response.StatusCode {
			case http.StatusUnauthorized, http.StatusForbidden:
				return nil, msg.New("Deepgram rejected the key: check that the API key is valid and has speech recognition permission")
			case http.StatusBadRequest:
				return nil, msg.New("Deepgram rejected the recognition parameters: check that the model name matches the recognition language")
			case http.StatusPaymentRequired:
				return nil, msg.New("Deepgram account balance is insufficient")
			}
		}
		return nil, msg.Errorf("Failed to connect to Deepgram speech recognition: %s", redactSecret(err.Error(), key))
	}
	conn.SetReadLimit(providerMessageLimit)
	stream := &deepgramStream{conn: conn, secret: key, readDone: make(chan struct{}), hotwords: options.Hotwords}
	go stream.readLoop(ctx)
	return stream, nil
}

type deepgramMessage struct {
	Type    string `json:"type"`
	IsFinal bool   `json:"is_final"`
	Channel struct {
		Alternatives []struct {
			Transcript string `json:"transcript"`
		} `json:"alternatives"`
	} `json:"channel"`
	Description string `json:"description"`
	Message     string `json:"message"`
}

func (s *deepgramStream) readLoop(ctx context.Context) {
	defer close(s.readDone)
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.mu.Lock()
			if !s.closing && s.err == nil && websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				s.err = msg.Errorf("Deepgram speech connection interrupted: %s", redactSecret(err.Error(), s.secret))
			}
			s.mu.Unlock()
			return
		}
		var message deepgramMessage
		if json.Unmarshal(data, &message) != nil {
			continue
		}
		s.mu.Lock()
		switch message.Type {
		case "Results":
			text := ""
			if len(message.Channel.Alternatives) > 0 {
				text = strings.TrimSpace(message.Channel.Alternatives[0].Transcript)
			}
			if message.IsFinal {
				// A segment that is only the vocabulary read back is dropped, not inserted.
				if text != "" && !HotwordEcho(text, s.hotwords) {
					s.items = append(s.items, text)
				}
				s.current = ""
			} else {
				s.current = text
			}
		case "Error":
			if s.err == nil {
				detail := message.Description
				if detail == "" {
					detail = message.Message
				}
				if detail == "" {
					detail = msg.T("Unknown error")
				}
				s.err = msg.Errorf("Deepgram speech recognition: %s", redactSecret(detail, s.secret))
			}
		}
		s.mu.Unlock()
	}
}

func (s *deepgramStream) send(ctx context.Context, kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, kind, data)
}

func (s *deepgramStream) Write(ctx context.Context, pcm []byte) error {
	if err := s.Err(); err != nil {
		return err
	}
	s.pending = append(s.pending, pcm...)
	for len(s.pending) >= deepgramChunkBytes {
		if err := s.send(ctx, websocket.MessageBinary, s.pending[:deepgramChunkBytes]); err != nil {
			return msg.Errorf("Failed to send voice data: %s", redactSecret(err.Error(), s.secret))
		}
		s.pending = s.pending[deepgramChunkBytes:]
	}
	return nil
}

func (s *deepgramStream) Partial() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return joinSegments(append(append([]string(nil), s.items...), s.current)...)
}

func (s *deepgramStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *deepgramStream) Finish(ctx context.Context) (string, error) {
	var err error
	if len(s.pending) > 0 {
		err = s.send(ctx, websocket.MessageBinary, s.pending)
		s.pending = nil
	}
	if err == nil {
		err = s.send(ctx, websocket.MessageText, []byte(`{"type":"Finalize"}`))
	}
	if err == nil {
		err = s.send(ctx, websocket.MessageText, []byte(`{"type":"CloseStream"}`))
	}
	if err != nil {
		_ = s.Close()
		return "", msg.Errorf("Failed to end the voice session: %s", redactSecret(err.Error(), s.secret))
	}
	// The server sends the last results and its metadata, then closes the connection.
	timer := time.NewTimer(finishTimeout)
	defer timer.Stop()
	select {
	case <-s.readDone:
	case <-timer.C:
	case <-ctx.Done():
	}
	s.mu.Lock()
	text := joinSegments(s.items...)
	if text == "" {
		text = strings.TrimSpace(s.current)
	}
	failure := s.err
	s.mu.Unlock()
	_ = s.Close()
	if text == "" && failure != nil {
		return "", failure
	}
	return text, nil
}

func (s *deepgramStream) Close() error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	err := s.conn.Close(websocket.StatusNormalClosure, "")
	<-s.readDone
	return err
}
