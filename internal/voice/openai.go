package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultOpenAIBaseURL is used when neither the settings nor a reused AI profile name an endpoint.
	DefaultOpenAIBaseURL = "https://api.openai.com/v1"
	// DefaultOpenAIModel is the transcription model used when none is set.
	DefaultOpenAIModel = "whisper-1"
	openAITimeout      = 90 * time.Second
	openAIReplyLimit   = 1 << 20
)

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
	client.Timeout = openAITimeout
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
		return "", errors.New("语音识别接口地址必须以 http:// 或 https:// 开头")
	}
	if parsed.User != nil {
		return "", errors.New("语音识别接口地址不能包含用户名或密码")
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
	endpoint, err := transcriptionURL(s.credentials.BaseURL)
	if err != nil {
		return "", err
	}
	model := strings.TrimSpace(s.credentials.Model)
	if model == "" {
		model = DefaultOpenAIModel
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	fields := [][2]string{{"model", model}, {"response_format", "json"}}
	if language := normalizeLanguage(s.options.Language); language != "" {
		fields = append(fields, [2]string{"language", language})
	}
	if prompt := strings.TrimSpace(s.options.Prompt); prompt != "" {
		fields = append(fields, [2]string{"prompt", clip(prompt, 400)})
	}
	for _, field := range fields {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			return "", err
		}
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="audio.wav"`},
		"Content-Type":        {"audio/wav"},
	})
	if err != nil {
		return "", err
	}
	if _, err := part.Write(WAV(pcm)); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if key := strings.TrimSpace(s.credentials.APIKey); key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("语音识别请求失败：%s", redactSecret(err.Error(), s.credentials.APIKey))
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, openAIReplyLimit))
	if err != nil {
		return "", fmt.Errorf("读取语音识别结果失败：%w", err)
	}
	if response.StatusCode != http.StatusOK {
		return "", openAIStatusError(response.StatusCode, data, s.credentials.APIKey)
	}
	var reply struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", errors.New("语音识别服务返回了无法解析的结果，请确认接口地址支持 /audio/transcriptions")
	}
	return strings.TrimSpace(reply.Text), nil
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
		return fmt.Errorf("语音识别服务拒绝了密钥（HTTP %d）：%s", status, detail)
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return fmt.Errorf("该接口不提供语音转写（HTTP %d），请确认服务支持 /audio/transcriptions 并检查模型名", status)
	case http.StatusTooManyRequests:
		return fmt.Errorf("语音识别服务限流或额度不足（HTTP 429）：%s", detail)
	}
	return fmt.Errorf("语音识别失败（HTTP %d）：%s", status, detail)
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
