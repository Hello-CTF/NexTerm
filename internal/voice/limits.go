package voice

import (
	"net/url"
	"strings"
	"time"
)

const (
	// zhipuASRLimit is Zhipu GLM-ASR's limit on one uploaded file.
	zhipuASRLimit = 30 * time.Second
	// uploadLimit bounds a one-shot upload: ten minutes, which keeps the WAV under maxUploadBytes.
	uploadLimit = 10 * time.Minute
	// streamingLimit bounds a streaming session, a product limit rather than a provider one.
	streamingLimit = 60 * time.Minute
	// maxUploadBytes keeps one uploaded WAV under the 25 MB limit of OpenAI and Groq.
	maxUploadBytes = 24<<20 - 44
	// MaxRecordingSeconds is the largest user cap the settings accept.
	MaxRecordingSeconds = int(streamingLimit / time.Second)
)

// isZhipuASR reports whether OpenAI-compatible credentials point at Zhipu's GLM-ASR, matching the card's preset by
// host or model name.
func isZhipuASR(credentials Credentials) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(credentials.Model)), "glm-asr") {
		return true
	}
	parsed, err := url.Parse(strings.TrimSpace(credentials.BaseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "open.bigmodel.cn" || strings.HasSuffix(host, ".bigmodel.cn")
}

// ProviderLimit is the longest recording the provider of credentials accepts in one session.
func ProviderLimit(credentials Credentials) time.Duration {
	switch {
	case credentials.Provider.Streaming():
		return streamingLimit
	case credentials.Provider == ProviderOpenAI && isZhipuASR(credentials):
		return zhipuASRLimit
	}
	return uploadLimit
}

// RecordingLimit is the provider's limit, shortened by the user's cap in seconds when one is set.
func RecordingLimit(credentials Credentials, capSeconds int) time.Duration {
	limit := ProviderLimit(credentials)
	if capSeconds > 0 {
		limit = min(limit, time.Duration(capSeconds)*time.Second)
	}
	return limit
}

// limitBytes is the PCM a session of limit may receive; one-shot uploads also stay under maxUploadBytes.
func limitBytes(limit time.Duration, upload bool) int {
	size := int(limit/time.Second) * SampleRate * 2
	if upload {
		size = min(size, maxUploadBytes)
	}
	return size
}
