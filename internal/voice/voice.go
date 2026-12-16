// Package voice turns microphone audio into text through a remote speech recognition provider, and optionally tidies
// the transcript with one of the user's AI model profiles. The frontend captures audio and sends it here, so provider
// credentials stay in the encrypted settings and the same path works on the desktop, on mobile and in browser mode.
// Audio is only held in memory for the length of one session; it is never written to disk or logged.
package voice

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netproxy"
)

// SampleRate is the only capture format accepted: 16 kHz mono signed 16-bit little-endian PCM.
const SampleRate = 16000

// Provider names a speech recognition engine.
type Provider string

const (
	// ProviderBrowser is the browser's own Web Speech API, run entirely by the frontend.
	ProviderBrowser Provider = "browser"
	// ProviderOpenAI is any endpoint that implements POST /audio/transcriptions (OpenAI, Groq, SiliconFlow, Zhipu
	// GLM-ASR, a local faster-whisper or LocalAI server). It transcribes once, after recording stops.
	ProviderOpenAI Provider = "openai"
	// ProviderDashScope is Alibaba Cloud Model Studio's realtime Qwen3-ASR over WebSocket, with live partial text.
	ProviderDashScope Provider = "dashscope"
	// ProviderVolcengine is Volcengine (Doubao) streaming ASR over WebSocket, with live partial text.
	ProviderVolcengine Provider = "volcengine"
	// ProviderDeepgram is Deepgram live transcription over WebSocket, with live partial text.
	ProviderDeepgram Provider = "deepgram"
	// ProviderAssemblyAI is AssemblyAI's v3 streaming API over WebSocket, with live partial text.
	ProviderAssemblyAI Provider = "assemblyai"
)

// Valid reports whether p is a known provider.
func (p Provider) Valid() bool {
	switch p {
	case ProviderBrowser, ProviderOpenAI, ProviderDashScope, ProviderVolcengine, ProviderDeepgram, ProviderAssemblyAI:
		return true
	}
	return false
}

// Remote reports whether the backend runs the provider.
func (p Provider) Remote() bool {
	return p == ProviderOpenAI || p.Streaming()
}

// TakesContext reports whether the provider has a field for recent dialog context.
func (p Provider) TakesContext() bool {
	return p == ProviderVolcengine
}

// Streaming reports whether the provider returns text while audio is still arriving.
func (p Provider) Streaming() bool {
	return p == ProviderDashScope || p == ProviderVolcengine || p == ProviderDeepgram || p == ProviderAssemblyAI
}

// ReusesProfileKey reports whether the provider can borrow the key of an AI model profile.
func (p Provider) ReusesProfileKey() bool {
	return p == ProviderOpenAI || p == ProviderDashScope
}

var (
	ErrNotConfigured   = msg.New("No speech recognition service is configured. Choose a service and enter the key in \"Settings → Voice input\".")
	ErrSessionNotFound = msg.New("The voice session does not exist or has ended")
	ErrTooManySessions = msg.New("Too many voice inputs are running at once. End other recordings first.")
	ErrSequence        = msg.New("Voice data arrived out of order. Record again.")
	ErrTooLong         = msg.New("The single-recording time limit was reached")
	ErrBadAudio        = msg.New("Invalid voice data format")
)

// Credentials is everything a provider needs to open a stream. Endpoint overrides the provider's fixed URL and is
// only set by tests: user settings never choose the WebSocket host of a streaming provider.
type Credentials struct {
	Provider   Provider
	BaseURL    string
	APIKey     string
	AppID      string
	Model      string
	Region     string
	ResourceID string
	Proxy      *string
	Endpoint   string
	// Egress is the multi-user server's outbound connection policy; nil on the desktop and mobile app.
	Egress *netguard.Egress
}

// StreamOptions are per-session choices.
type StreamOptions struct {
	// Language is a BCP 47 primary tag ("zh", "en") or empty to let the provider detect it.
	Language string
	// Prompt is optional vocabulary context for providers that accept one.
	Prompt string
	// RetryAttempts is the total number of attempts of a one-shot upload; zero or one means no retry.
	RetryAttempts int
	// Hotwords bias recognition towards these spellings where the provider has a field for them.
	Hotwords []string
	// Context is recent terminal output or conversation, oldest line first, for providers that take dialog context.
	Context []string
	// EndSilence is the pause that ends an utterance for providers that detect it; 0 uses DefaultEndSilenceMs.
	EndSilence time.Duration
}

// endSilenceMs is the pause in milliseconds, clamped to the supported range.
func (o StreamOptions) endSilenceMs() int {
	return clampInt(int(o.EndSilence/time.Millisecond), DefaultEndSilenceMs, MinEndSilenceMs, MaxEndSilenceMs)
}

// Stream is one recognition session.
type Stream interface {
	// Write sends PCM audio in SampleRate mono 16-bit little endian.
	Write(ctx context.Context, pcm []byte) error
	// Partial is the best transcript so far; empty for providers that only answer at the end.
	Partial() string
	// Err is the asynchronous provider failure, if any.
	Err() error
	// Finish ends the audio and returns the final transcript.
	Finish(ctx context.Context) (string, error)
	// Close releases the connection without waiting for a result.
	Close() error
}

// Open starts a stream for the credentials' provider.
func Open(ctx context.Context, credentials Credentials, options StreamOptions) (Stream, error) {
	switch credentials.Provider {
	case ProviderOpenAI:
		return openOpenAI(credentials, options)
	case ProviderDashScope:
		return openDashScope(ctx, credentials, options)
	case ProviderVolcengine:
		return openVolcengine(ctx, credentials, options)
	case ProviderDeepgram:
		return openDeepgram(ctx, credentials, options)
	case ProviderAssemblyAI:
		return openAssemblyAI(ctx, credentials, options)
	}
	return nil, ErrNotConfigured
}

// httpClient builds the client a provider uses: the system or environment proxy, or the AI profile's own proxy when
// the credentials were borrowed from a profile. On the multi-user server its connections follow the outbound
// connection policy.
func httpClient(credentials Credentials) (*http.Client, error) {
	proxy := credentials.Proxy
	transport := netproxy.Transport()
	accountProxy := false
	if proxy != nil && strings.TrimSpace(*proxy) != "" {
		proxyURL, err := url.Parse(strings.TrimSpace(*proxy))
		if err != nil || proxyURL.Hostname() == "" {
			return nil, msg.New("Invalid proxy address")
		}
		switch proxyURL.Scheme {
		case "http", "https", "socks5":
		default:
			return nil, msg.New("Unsupported proxy protocol")
		}
		transport.Proxy = http.ProxyURL(proxyURL)
		accountProxy = true
	}
	credentials.Egress.GuardTransport(context.Background(), transport, !accountProxy)
	return &http.Client{Transport: transport}, nil
}

// normalizeLanguage reduces a tag such as "zh-CN" to its primary subtag; "auto" and empty mean detection.
func normalizeLanguage(language string) string {
	language = strings.ToLower(strings.TrimSpace(language))
	if language == "" || language == "auto" {
		return ""
	}
	if index := strings.IndexAny(language, "-_"); index > 0 {
		language = language[:index]
	}
	for _, r := range language {
		if r < 'a' || r > 'z' {
			return ""
		}
	}
	if len(language) > 3 {
		return ""
	}
	return language
}

// redactSecret removes a key from a provider message before it reaches the user.
func redactSecret(message, secret string) string {
	if secret = strings.TrimSpace(secret); secret != "" {
		message = strings.ReplaceAll(message, secret, "[redacted]")
	}
	return message
}

// clip shortens provider error bodies so a misconfigured endpoint's HTML page does not flood the UI.
func clip(text string, limit int) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
