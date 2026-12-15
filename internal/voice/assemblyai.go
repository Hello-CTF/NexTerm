package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/coder/websocket"
)

const (
	assemblyAIURL = "wss://streaming.assemblyai.com/v3/ws"
	// Audio goes out in 100 ms frames; the service accepts 20 ms to 1000 ms per frame.
	assemblyAIChunkBytes = 3200
	assemblyAIMinBytes   = SampleRate * 2 / 50
	// keyterms_prompt takes at most 100 terms of 50 characters each.
	assemblyAIMaxTerms     = 100
	assemblyAIMaxTermRunes = 50
	// assemblyAIMaxTurnSilence is the lowest ceiling sent for the silence that forces the end of a turn.
	assemblyAIMaxTurnSilence = 1280
)

// assemblyAIStream speaks AssemblyAI's v3 streaming protocol: raw PCM in binary frames, Turn messages that carry the
// growing transcript of a turn by turn_order (end_of_turn marks it done, turn_is_formatted its formatted version),
// and Terminate to end the session.
type assemblyAIStream struct {
	conn     *websocket.Conn
	secret   string
	pending  []byte
	writeMu  sync.Mutex
	mu       sync.Mutex
	turns    map[int]assemblyAITurn
	err      error
	readDone chan struct{}
	closing  bool
	hotwords []string
}

type assemblyAITurn struct {
	text  string
	ended bool
}

// assemblyAIQuery builds the connection parameters. The model is the service's default unless one is named.
func assemblyAIQuery(credentials Credentials, options StreamOptions) url.Values {
	query := url.Values{}
	query.Set("sample_rate", strconv.Itoa(SampleRate))
	query.Set("encoding", "pcm_s16le")
	query.Set("format_turns", "true")
	if model := strings.TrimSpace(credentials.Model); model != "" {
		query.Set("speech_model", model)
	}
	pause := options.endSilenceMs()
	query.Set("min_turn_silence", strconv.Itoa(pause))
	// The ceiling must not fall below the pause the user chose.
	query.Set("max_turn_silence", strconv.Itoa(max(pause, assemblyAIMaxTurnSilence)))
	var terms []string
	for _, term := range options.Hotwords {
		if utf8.RuneCountInString(term) <= assemblyAIMaxTermRunes && len(terms) < assemblyAIMaxTerms {
			terms = append(terms, term)
		}
	}
	if len(terms) > 0 {
		encoded, _ := json.Marshal(terms)
		query.Set("keyterms_prompt", string(encoded))
	}
	return query
}

func openAssemblyAI(ctx context.Context, credentials Credentials, options StreamOptions) (*assemblyAIStream, error) {
	key := strings.TrimSpace(credentials.APIKey)
	if key == "" {
		return nil, ErrNotConfigured
	}
	client, err := httpClient(credentials.Proxy)
	if err != nil {
		return nil, err
	}
	endpoint := assemblyAIURL
	if credentials.Endpoint != "" {
		endpoint = credentials.Endpoint
	}
	header := http.Header{}
	header.Set("Authorization", key)
	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn, response, err := websocket.Dial(dialCtx, endpoint+"?"+assemblyAIQuery(credentials, options).Encode(), &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		if response != nil && (response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
			return nil, msg.New("AssemblyAI rejected the key: check that the API key is valid and the account has real-time recognition enabled")
		}
		return nil, msg.Errorf("Failed to connect to AssemblyAI speech recognition: %s", redactSecret(err.Error(), key))
	}
	conn.SetReadLimit(providerMessageLimit)
	stream := &assemblyAIStream{conn: conn, secret: key, turns: map[int]assemblyAITurn{}, readDone: make(chan struct{}), hotwords: options.Hotwords}
	go stream.readLoop(ctx)
	return stream, nil
}

type assemblyAIMessage struct {
	Type       string `json:"type"`
	Transcript string `json:"transcript"`
	TurnOrder  int    `json:"turn_order"`
	EndOfTurn  bool   `json:"end_of_turn"`
	Error      string `json:"error"`
}

func (s *assemblyAIStream) readLoop(ctx context.Context) {
	defer close(s.readDone)
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.mu.Lock()
			if !s.closing && s.err == nil {
				s.err = assemblyAICloseError(err, s.secret)
			}
			s.mu.Unlock()
			return
		}
		var message assemblyAIMessage
		if json.Unmarshal(data, &message) != nil {
			continue
		}
		s.mu.Lock()
		switch {
		case message.Type == "Turn":
			// A later message of the same turn (more words, or its formatted version) replaces the earlier one.
			text := strings.TrimSpace(message.Transcript)
			if message.EndOfTurn && HotwordEcho(text, s.hotwords) {
				text = ""
			}
			s.turns[message.TurnOrder] = assemblyAITurn{text: text, ended: message.EndOfTurn}
		case message.Error != "" && s.err == nil:
			s.err = msg.Errorf("AssemblyAI speech recognition: %s", redactSecret(message.Error, s.secret))
		}
		s.mu.Unlock()
	}
}

// assemblyAICloseError explains how the connection ended; the service reports failures as a close code and reason.
func assemblyAICloseError(err error, secret string) error {
	var closeErr websocket.CloseError
	if errors.As(err, &closeErr) {
		if closeErr.Code == websocket.StatusNormalClosure {
			return nil
		}
		reason := strings.TrimSpace(closeErr.Reason)
		if strings.Contains(strings.ToLower(reason), "auth") {
			return msg.New("AssemblyAI rejected the key: check that the API key is valid and the account has real-time recognition enabled")
		}
		if reason == "" {
			reason = strconv.Itoa(int(closeErr.Code))
		}
		return msg.Errorf("AssemblyAI speech recognition: %s", redactSecret(reason, secret))
	}
	return msg.Errorf("AssemblyAI speech connection interrupted: %s", redactSecret(err.Error(), secret))
}

func (s *assemblyAIStream) send(ctx context.Context, kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, kind, data)
}

func (s *assemblyAIStream) Write(ctx context.Context, pcm []byte) error {
	if err := s.Err(); err != nil {
		return err
	}
	s.pending = append(s.pending, pcm...)
	for len(s.pending) >= assemblyAIChunkBytes {
		if err := s.send(ctx, websocket.MessageBinary, s.pending[:assemblyAIChunkBytes]); err != nil {
			return msg.Errorf("Failed to send voice data: %s", redactSecret(err.Error(), s.secret))
		}
		s.pending = s.pending[assemblyAIChunkBytes:]
	}
	return nil
}

// transcript joins the turns in order; final keeps only the text, partial also the turn in progress.
func (s *assemblyAIStream) transcript() string {
	orders := make([]int, 0, len(s.turns))
	for order := range s.turns {
		orders = append(orders, order)
	}
	sort.Ints(orders)
	segments := make([]string, 0, len(orders))
	for _, order := range orders {
		segments = append(segments, s.turns[order].text)
	}
	return joinSegments(segments...)
}

func (s *assemblyAIStream) Partial() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transcript()
}

func (s *assemblyAIStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *assemblyAIStream) Finish(ctx context.Context) (string, error) {
	var err error
	if len(s.pending) > 0 {
		// The last frame is padded with silence to the shortest duration the service accepts.
		if len(s.pending) < assemblyAIMinBytes {
			s.pending = append(s.pending, make([]byte, assemblyAIMinBytes-len(s.pending))...)
		}
		err = s.send(ctx, websocket.MessageBinary, s.pending)
		s.pending = nil
	}
	if err == nil {
		err = s.send(ctx, websocket.MessageText, []byte(`{"type":"Terminate"}`))
	}
	if err != nil {
		_ = s.Close()
		return "", msg.Errorf("Failed to end the voice session: %s", redactSecret(err.Error(), s.secret))
	}
	// The service finishes the last turn, sends Termination and closes the connection.
	timer := time.NewTimer(finishTimeout)
	defer timer.Stop()
	select {
	case <-s.readDone:
	case <-timer.C:
	case <-ctx.Done():
	}
	s.mu.Lock()
	text := s.transcript()
	failure := s.err
	s.mu.Unlock()
	_ = s.Close()
	if text == "" && failure != nil {
		return "", failure
	}
	return text, nil
}

func (s *assemblyAIStream) Close() error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	err := s.conn.Close(websocket.StatusNormalClosure, "")
	<-s.readDone
	return err
}
