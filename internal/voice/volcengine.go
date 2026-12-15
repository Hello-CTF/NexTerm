package voice

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/coder/websocket"
)

const (
	volcengineURL = "wss://openspeech.bytedance.com/api/v3/sauc/bigmodel_async"
	// DefaultVolcengineResourceID is the Doubao streaming ASR 2.0 hourly resource.
	DefaultVolcengineResourceID = "volc.seedasr.sauc.duration"

	volcFullClientRequest  = 0x1
	volcAudioOnlyRequest   = 0x2
	volcFullServerResponse = 0x9
	volcErrorResponse      = 0xf
	volcPositiveSequence   = 0x1
	volcLastPacket         = 0x2
	volcNegativeSequence   = 0x3
	volcEventFlag          = 0x4
	volcSerialJSON         = 0x1
	volcSerialNone         = 0x0
	volcGzip               = 0x1
	volcSuccessCode        = 20000000
	// Audio goes out in 200 ms packets, the size the service recommends for the async model.
	volcChunkBytes = 6400
)

// VolcengineResourceIDs are the resources a Doubao streaming ASR key can be granted.
var VolcengineResourceIDs = []string{
	"volc.seedasr.sauc.duration",
	"volc.seedasr.sauc.concurrent",
	"volc.bigasr.sauc.duration",
	"volc.bigasr.sauc.concurrent",
}

// volcengineStream speaks the binary protocol of Volcengine's bigmodel_async endpoint: a 4-byte header, a sequence
// number, a payload size and a gzip payload. The server's result.text is the whole transcript so far.
type volcengineStream struct {
	conn       *websocket.Conn
	secret     string
	writeMu    sync.Mutex
	sequence   int32
	pending    []byte
	sent       bool
	mu         sync.Mutex
	text       string
	err        error
	closing    bool
	final      chan struct{}
	finalize   sync.Once
	readDone   chan struct{}
	hotwords   []string
	utterances []string
}

func openVolcengine(ctx context.Context, credentials Credentials, options StreamOptions) (*volcengineStream, error) {
	key := strings.TrimSpace(credentials.APIKey)
	if key == "" {
		return nil, ErrNotConfigured
	}
	client, err := httpClient(credentials.Proxy)
	if err != nil {
		return nil, err
	}
	resource := strings.TrimSpace(credentials.ResourceID)
	if resource == "" {
		resource = DefaultVolcengineResourceID
	}
	header := http.Header{}
	header.Set("X-Api-Resource-Id", resource)
	header.Set("X-Api-Connect-Id", strings.TrimPrefix(eventID(), "event_"))
	if appID := strings.TrimSpace(credentials.AppID); appID != "" {
		// Keys from the legacy console are an App ID plus an Access Token.
		header.Set("X-Api-App-Key", appID)
		header.Set("X-Api-Access-Key", key)
	} else {
		header.Set("X-Api-Key", key)
	}
	endpoint := credentials.Endpoint
	if endpoint == "" {
		endpoint = volcengineURL
	}
	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn, response, err := websocket.Dial(dialCtx, endpoint, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		if response != nil && (response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
			return nil, msg.New("Volcano Engine rejected the key. Make sure the API Key (or App ID and Access Token) is valid and the selected speech recognition resource is enabled.")
		}
		return nil, msg.Errorf("Failed to connect to Volcano Engine speech recognition: %s", redactSecret(err.Error(), key))
	}
	conn.SetReadLimit(providerMessageLimit)
	stream := &volcengineStream{
		conn: conn, secret: key, sequence: 1, final: make(chan struct{}), readDone: make(chan struct{}),
		hotwords: options.Hotwords,
	}
	if err := stream.handshake(ctx, options); err != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return nil, err
	}
	go stream.readLoop(ctx)
	return stream, nil
}

func volcengineLanguage(language string) string {
	switch normalizeLanguage(language) {
	case "zh":
		return "zh-CN"
	case "en":
		return "en-US"
	case "ja":
		return "ja-JP"
	case "ko":
		return "ko-KR"
	}
	return ""
}

func (s *volcengineStream) handshake(ctx context.Context, options StreamOptions) error {
	audio := map[string]any{"format": "pcm", "codec": "raw", "rate": SampleRate, "bits": 16, "channel": 1}
	if language := volcengineLanguage(options.Language); language != "" {
		audio["language"] = language
	}
	request := map[string]any{"model_name": "bigmodel", "enable_itn": true, "enable_punc": true, "enable_ddc": true, "show_utterances": true,
		"end_window_size": options.endSilenceMs()}
	if corpus := volcengineCorpus(options); corpus != "" {
		request["corpus"] = map[string]any{"context": corpus}
	}
	payload := map[string]any{
		"user":    map[string]any{"uid": "nexterm"},
		"audio":   audio,
		"request": request,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	frame, err := volcFrame(volcFullClientRequest, volcPositiveSequence, volcSerialJSON, body, s.sequence)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := s.conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
		return msg.Errorf("Failed to configure the Volcano Engine voice session: %s", redactSecret(err.Error(), s.secret))
	}
	_, data, err := s.conn.Read(ctx)
	if err != nil {
		return msg.Errorf("The Volcano Engine voice session is not ready: %s", redactSecret(err.Error(), s.secret))
	}
	response, err := parseVolcFrame(data)
	if err != nil {
		return err
	}
	if response.err != "" {
		return msg.Errorf("Volcano Engine speech recognition: %s", redactSecret(response.err, s.secret))
	}
	return nil
}

// volcengineHotwordTokens is Volcengine's limit on hotwords passed in the request, by this package's estimate.
const volcengineHotwordTokens = 100

// volcengineCorpus is request.corpus.context: a JSON string with the hotwords and, as dialog context, the recent
// lines newest first.
func volcengineCorpus(options StreamOptions) string {
	if len(options.Hotwords) == 0 && len(options.Context) == 0 {
		return ""
	}
	type word struct {
		Word string `json:"word"`
	}
	type turn struct {
		Text string `json:"text"`
	}
	context := struct {
		Hotwords    []word `json:"hotwords,omitempty"`
		ContextType string `json:"context_type,omitempty"`
		ContextData []turn `json:"context_data,omitempty"`
	}{}
	// Hotwords sent directly are limited to about 100 tokens; the rest still reach the cleanup prompt.
	budget := volcengineHotwordTokens
	for _, term := range options.Hotwords {
		if cost := contextTokens(term); cost <= budget {
			context.Hotwords = append(context.Hotwords, word{Word: term})
			budget -= cost
		}
	}
	if len(options.Context) > 0 {
		context.ContextType = "dialog_ctx"
		for i := len(options.Context) - 1; i >= 0; i-- {
			context.ContextData = append(context.ContextData, turn{Text: options.Context[i]})
		}
	}
	encoded, err := json.Marshal(context)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func (s *volcengineStream) readLoop(ctx context.Context) {
	defer close(s.readDone)
	defer s.finalize.Do(func() { close(s.final) })
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.mu.Lock()
			if !s.closing && s.err == nil {
				s.err = msg.Errorf("The Volcano Engine voice connection was interrupted: %s", redactSecret(err.Error(), s.secret))
			}
			s.mu.Unlock()
			return
		}
		response, err := parseVolcFrame(data)
		if err != nil {
			continue
		}
		s.mu.Lock()
		if response.err != "" {
			if s.err == nil {
				s.err = msg.Errorf("Volcano Engine speech recognition: %s", redactSecret(response.err, s.secret))
			}
		} else if response.hasText {
			s.text = response.text
			s.utterances = response.utterances
		}
		s.mu.Unlock()
		if response.last || response.err != "" {
			s.finalize.Do(func() { close(s.final) })
		}
	}
}

func (s *volcengineStream) Write(ctx context.Context, pcm []byte) error {
	if err := s.Err(); err != nil {
		return err
	}
	s.pending = append(s.pending, pcm...)
	for len(s.pending) >= volcChunkBytes {
		if err := s.sendAudio(ctx, s.pending[:volcChunkBytes], false); err != nil {
			return err
		}
		s.pending = s.pending[volcChunkBytes:]
	}
	return nil
}

func (s *volcengineStream) sendAudio(ctx context.Context, chunk []byte, last bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.sequence++
	flags, sequence := byte(volcPositiveSequence), s.sequence
	if last {
		flags, sequence = volcNegativeSequence, -s.sequence
	}
	frame, err := volcFrame(volcAudioOnlyRequest, flags, volcSerialNone, chunk, sequence)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := s.conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
		return msg.Errorf("Failed to send voice data: %s", redactSecret(err.Error(), s.secret))
	}
	s.sent = true
	return nil
}

func (s *volcengineStream) Partial() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.text)
}

func (s *volcengineStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *volcengineStream) Finish(ctx context.Context) (string, error) {
	sentBefore := s.sent || len(s.pending) > 0
	if sentBefore {
		if err := s.sendAudio(ctx, s.pending, true); err != nil {
			_ = s.Close()
			return "", err
		}
		s.pending = nil
		timer := time.NewTimer(finishTimeout)
		defer timer.Stop()
		select {
		case <-s.final:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	s.mu.Lock()
	text, utterances, err := strings.TrimSpace(s.text), s.utterances, s.err
	s.mu.Unlock()
	_ = s.Close()
	text = withoutEchoes(text, utterances, s.hotwords)
	if text == "" && err != nil {
		return "", err
	}
	return text, nil
}

// withoutEchoes drops utterances in which the recognizer read the vocabulary back instead of hearing speech; the
// session text stays as it came when none did.
func withoutEchoes(text string, utterances, hotwords []string) string {
	if len(utterances) == 0 {
		if HotwordEcho(text, hotwords) {
			return ""
		}
		return text
	}
	kept := make([]string, 0, len(utterances))
	for _, utterance := range utterances {
		if !HotwordEcho(utterance, hotwords) {
			kept = append(kept, utterance)
		}
	}
	if len(kept) == len(utterances) {
		return text
	}
	return joinSegments(kept...)
}

func (s *volcengineStream) Close() error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	err := s.conn.Close(websocket.StatusNormalClosure, "")
	<-s.readDone
	return err
}

func volcFrame(messageType, flags, serialization byte, payload []byte, sequence int32) ([]byte, error) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(payload); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	frame := make([]byte, 0, 12+compressed.Len())
	frame = append(frame, 0x11, messageType<<4|flags, serialization<<4|volcGzip, 0x00)
	frame = binary.BigEndian.AppendUint32(frame, uint32(sequence))
	frame = binary.BigEndian.AppendUint32(frame, uint32(compressed.Len()))
	return append(frame, compressed.Bytes()...), nil
}

type volcResponse struct {
	text       string
	hasText    bool
	utterances []string
	last       bool
	err        string
}

func parseVolcFrame(frame []byte) (volcResponse, error) {
	malformed := msg.New("Volcano Engine returned a message that cannot be parsed")
	if len(frame) < 4 {
		return volcResponse{}, malformed
	}
	headerSize := int(frame[0]&0x0f) * 4
	messageType := frame[1] >> 4
	flags := frame[1] & 0x0f
	serialization := frame[2] >> 4
	compression := frame[2] & 0x0f
	offset := headerSize
	if len(frame) < offset {
		return volcResponse{}, malformed
	}
	var response volcResponse
	if flags&volcPositiveSequence != 0 {
		if len(frame) < offset+4 {
			return volcResponse{}, malformed
		}
		if int32(binary.BigEndian.Uint32(frame[offset:])) < 0 {
			response.last = true
		}
		offset += 4
	}
	if flags&volcLastPacket != 0 {
		response.last = true
	}
	if flags&volcEventFlag != 0 {
		offset += 4
	}
	var code uint32
	if messageType == volcErrorResponse {
		if len(frame) < offset+4 {
			return volcResponse{}, malformed
		}
		code = binary.BigEndian.Uint32(frame[offset:])
		offset += 4
	}
	if len(frame) < offset+4 {
		if messageType == volcErrorResponse {
			return volcResponse{err: msg.Sprintf("Error code %d", code)}, nil
		}
		return volcResponse{}, malformed
	}
	size := int(binary.BigEndian.Uint32(frame[offset:]))
	offset += 4
	if size < 0 || len(frame) < offset+size {
		return volcResponse{}, malformed
	}
	payload := frame[offset : offset+size]
	if compression == volcGzip && len(payload) > 0 {
		reader, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return volcResponse{}, malformed
		}
		payload, err = io.ReadAll(io.LimitReader(reader, providerMessageLimit))
		if err != nil {
			return volcResponse{}, malformed
		}
	}
	if serialization != volcSerialJSON || len(payload) == 0 {
		if messageType == volcErrorResponse {
			return volcResponse{err: msg.Sprintf("Error code %d", code)}, nil
		}
		return response, nil
	}
	var body struct {
		Code    *float64 `json:"code"`
		Message string   `json:"message"`
		Error   string   `json:"error"`
		Result  struct {
			Text       *string `json:"text"`
			Utterances []struct {
				Text string `json:"text"`
			} `json:"utterances"`
		} `json:"result"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		return volcResponse{}, malformed
	}
	if messageType == volcErrorResponse || (body.Code != nil && *body.Code != 0 && *body.Code != volcSuccessCode) {
		message := body.Message
		if message == "" {
			message = body.Error
		}
		if message == "" {
			message = msg.Sprintf("Error code %d", code)
		}
		response.err = message
		return response, nil
	}
	if messageType != volcFullServerResponse {
		return response, nil
	}
	for _, utterance := range body.Result.Utterances {
		response.utterances = append(response.utterances, utterance.Text)
	}
	if body.Result.Text != nil {
		response.text, response.hasText = *body.Result.Text, true
	} else if n := len(body.Result.Utterances); n > 0 {
		response.text, response.hasText = body.Result.Utterances[n-1].Text, true
	}
	return response, nil
}
