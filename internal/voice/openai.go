package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultOpenAIBaseURL is used when neither the settings nor a reused AI profile name an endpoint.
	DefaultOpenAIBaseURL = "https://api.openai.com/v1"
	// DefaultOpenAIModel is the transcription model used when none is set.
	DefaultOpenAIModel = "whisper-1"
	// openAIAttemptTimeout bounds one upload; Service.Stop waits long enough for every attempt and backoff.
	openAIAttemptTimeout = 60 * time.Second
	openAIReplyLimit     = 1 << 20
	// maxRetryAfter is the longest Retry-After a 429 may ask for and still be retried while the user waits.
	maxRetryAfter = 10 * time.Second
)

// openAIBackoff is the wait before the second and later attempts; tests shorten it.
var openAIBackoff = []time.Duration{time.Second, 2 * time.Second}

// sleepContext waits d or until ctx ends; tests replace it.
var sleepContext = func(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// openAIStream buffers the whole recording and uploads it as one WAV file when recording stops, which is what every
// OpenAI-compatible transcription endpoint accepts.
type openAIStream struct {
	credentials Credentials
	options     StreamOptions
	client      *http.Client

	mu     sync.Mutex
	pcm    []byte
	closed bool
}

func openOpenAI(credentials Credentials, options StreamOptions) (*openAIStream, error) {
	if _, err := transcriptionURL(credentials.BaseURL); err != nil {
		return nil, err
	}
	client, err := httpClient(credentials.Proxy)
	if err != nil {
		return nil, err
	}
	client.Timeout = openAIAttemptTimeout
	return &openAIStream{credentials: credentials, options: options, client: client}, nil
}

// transcriptionURL appends /audio/transcriptions to a base URL such as https://api.openai.com/v1, keeping a query
// string (Azure's api-version) and refusing embedded user info.
func transcriptionURL(base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		base = DefaultOpenAIBaseURL
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", msg.New("The speech recognition endpoint URL must start with http:// or https://")
	}
	if parsed.User != nil {
		return "", msg.New("The speech recognition endpoint URL cannot contain a user name or password")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(path, "/audio/transcriptions") {
		path += "/audio/transcriptions"
	}
	parsed.Path = path
	parsed.Fragment = ""
	return parsed.String(), nil
}

func (s *openAIStream) Write(_ context.Context, pcm []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrSessionNotFound
	}
	s.pcm = append(s.pcm, pcm...)
	return nil
}

func (s *openAIStream) Partial() string { return "" }

func (s *openAIStream) Err() error { return nil }

func (s *openAIStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.pcm = nil
	return nil
}

func (s *openAIStream) Finish(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", ErrSessionNotFound
	}
	pcm := s.pcm
	s.pcm = nil
	s.closed = true
	s.mu.Unlock()
	if len(pcm) == 0 {
		return "", nil
	}
	return s.transcribe(ctx, pcm)
}

func (s *openAIStream) transcribe(ctx context.Context, pcm []byte) (string, error) {
	prompt := strings.TrimSpace(s.options.Prompt)
	fromHotwords := false
	if prompt == "" && len(s.options.Hotwords) > 0 {
		// The transcription prompt biases spelling; Whisper reads at most 224 tokens of it.
		prompt, fromHotwords = hotwordPrompt(s.options.Hotwords, hotwordPromptRunes), true
	}
	wav := WAV(pcm)
	text, err := s.upload(ctx, wav, prompt, s.options.RetryAttempts)
	if err != nil || !fromHotwords || !HotwordEcho(text, s.options.Hotwords) {
		return text, err
	}
	// The model read the vocabulary back instead of transcribing; ask once more without it, a single attempt, and
	// only when a whole attempt still fits before the caller gives up.
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < openAIAttemptTimeout {
		return "", nil
	}
	return s.upload(ctx, wav, "", 1)
}

func (s *openAIStream) upload(ctx context.Context, wav []byte, prompt string, attempts int) (string, error) {
	endpoint, err := transcriptionURL(s.credentials.BaseURL)
	if err != nil {
		return "", err
	}
	model := strings.TrimSpace(s.credentials.Model)
	if model == "" {
		model = DefaultOpenAIModel
	}
	fields := [][2]string{{"model", model}, {"response_format", "json"}}
	if language := normalizeLanguage(s.options.Language); language != "" {
		fields = append(fields, [2]string{"language", language})
	}
	if prompt != "" {
		fields = append(fields, [2]string{"prompt", clip(prompt, hotwordPromptRunes)})
	}
	body, contentType, err := transcriptionBody(fields, wav)
	if err != nil {
		return "", err
	}
	return s.post(ctx, endpoint, contentType, body, attempts)
}

func transcriptionBody(fields [][2]string, wav []byte) ([]byte, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, field := range fields {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			return nil, "", err
		}
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="audio.wav"`},
		"Content-Type":        {"audio/wav"},
	})
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(wav); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), writer.FormDataContentType(), nil
}

// post uploads the body, retrying a timeout, a connection failure, HTTP 429 and 5xx up to attempts in total. Any
// other answer, and a cancelled context, ends at once.
func (s *openAIStream) post(ctx context.Context, endpoint, contentType string, body []byte, attempts int) (string, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			wait := openAIBackoff[min(attempt-1, len(openAIBackoff)-1)]
			var retryAfter *retryAfterError
			if errors.As(lastErr, &retryAfter) && retryAfter.wait > 0 {
				wait = retryAfter.wait
			}
			if err := sleepContext(ctx, wait); err != nil {
				return "", lastErr
			}
		}
		text, retry, err := s.postOnce(ctx, endpoint, contentType, body)
		if err == nil {
			return text, nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			break
		}
	}
	var retryAfter *retryAfterError
	if errors.As(lastErr, &retryAfter) {
		return "", retryAfter.err
	}
	return "", lastErr
}

// retryAfterError carries a 429's Retry-After wait to the retry loop.
type retryAfterError struct {
	err  error
	wait time.Duration
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

func (s *openAIStream) postOnce(ctx context.Context, endpoint, contentType string, body []byte) (string, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	request.Header.Set("Content-Type", contentType)
	if key := strings.TrimSpace(s.credentials.APIKey); key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := s.client.Do(request)
	if err != nil {
		// The client's own timeout and connection failures are transient; the caller's cancellation is not.
		return "", ctx.Err() == nil, msg.Errorf("Speech recognition request failed: %s", redactSecret(err.Error(), s.credentials.APIKey))
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, openAIReplyLimit))
	if err != nil {
		return "", ctx.Err() == nil, msg.Errorf("Failed to read the speech recognition result: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		statusErr := openAIStatusError(response.StatusCode, data, s.credentials.APIKey)
		switch {
		case response.StatusCode == http.StatusTooManyRequests:
			wait, ok := parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
			if !ok {
				// The service asked for a longer pause than a user waits for.
				return "", false, statusErr
			}
			return "", true, &retryAfterError{err: statusErr, wait: wait}
		case response.StatusCode >= 500:
			return "", true, statusErr
		}
		return "", false, statusErr
	}
	var reply struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", false, msg.New("The speech recognition service returned a result that cannot be parsed. Make sure the endpoint URL supports /audio/transcriptions.")
	}
	return strings.TrimSpace(reply.Text), false, nil
}

// parseRetryAfter reads a Retry-After header in seconds or as an HTTP date. A missing or unreadable value returns
// zero and true (use the normal backoff); a wait longer than maxRetryAfter returns false.
func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, true
	}
	var wait time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	} else {
		return 0, true
	}
	if wait <= 0 {
		return 0, true
	}
	if wait > maxRetryAfter {
		return 0, false
	}
	return wait, true
}

func openAIStatusError(status int, body []byte, secret string) error {
	detail := ""
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		detail = envelope.Error.Message
		if detail == "" {
			detail = envelope.Message
		}
	}
	if detail == "" && !bytes.Contains(bytes.ToLower(body), []byte("<html")) {
		detail = string(body)
	}
	detail = clip(redactSecret(detail, secret), 200)
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return msg.Errorf("The speech recognition service rejected the key (HTTP %d): %s", status, detail)
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return msg.Errorf("This endpoint does not provide speech transcription (HTTP %d). Make sure the service supports /audio/transcriptions and check the model name.", status)
	case http.StatusTooManyRequests:
		return msg.Errorf("The speech recognition service is rate limited or out of quota (HTTP 429): %s", detail)
	}
	return msg.Errorf("Speech recognition failed (HTTP %d): %s", status, detail)
}

// WAV wraps 16 kHz mono 16-bit PCM in a RIFF header.
func WAV(pcm []byte) []byte {
	out := make([]byte, 44+len(pcm))
	copy(out[0:], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+len(pcm)))
	copy(out[8:], "WAVE")
	copy(out[12:], "fmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], 1)
	binary.LittleEndian.PutUint16(out[22:], 1)
	binary.LittleEndian.PutUint32(out[24:], SampleRate)
	binary.LittleEndian.PutUint32(out[28:], SampleRate*2)
	binary.LittleEndian.PutUint16(out[32:], 2)
	binary.LittleEndian.PutUint16(out[34:], 16)
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(len(pcm)))
	copy(out[44:], pcm)
	return out
}
