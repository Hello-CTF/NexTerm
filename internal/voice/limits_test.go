package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestProviderLimits(t *testing.T) {
	cases := []struct {
		name        string
		credentials Credentials
		capSeconds  int
		want        time.Duration
	}{
		{"zhipu by host", Credentials{Provider: ProviderOpenAI, BaseURL: "https://open.bigmodel.cn/api/paas/v4"}, 0, 30 * time.Second},
		{"zhipu by model", Credentials{Provider: ProviderOpenAI, BaseURL: "https://proxy.example/v1", Model: "GLM-ASR-2512"}, 0, 30 * time.Second},
		{"openai upload", Credentials{Provider: ProviderOpenAI, BaseURL: "https://api.openai.com/v1"}, 0, 10 * time.Minute},
		{"local whisper", Credentials{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:8000/v1"}, 0, 10 * time.Minute},
		{"dashscope streaming", Credentials{Provider: ProviderDashScope}, 0, time.Hour},
		{"volcengine streaming", Credentials{Provider: ProviderVolcengine}, 0, time.Hour},
		{"user cap shortens", Credentials{Provider: ProviderDashScope}, 90, 90 * time.Second},
		{"user cap never lengthens", Credentials{Provider: ProviderOpenAI, Model: "glm-asr"}, 600, 30 * time.Second},
	}
	for _, tc := range cases {
		if got := RecordingLimit(tc.credentials, tc.capSeconds); got != tc.want {
			t.Errorf("%s: limit = %v, want %v", tc.name, got, tc.want)
		}
	}
	if limitBytes(time.Hour, true) != maxUploadBytes || limitBytes(10*time.Minute, true) != 600*SampleRate*2 {
		t.Fatal("upload byte guard")
	}
	if limitBytes(time.Hour, false) != 3600*SampleRate*2 {
		t.Fatal("streaming bytes")
	}
}

func TestServiceEnforcesSessionLimit(t *testing.T) {
	service := newService(time.Now, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{final: "kept"}
	id, err := service.Start(context.Background(), "", SessionConfig{Limit: 3 * time.Second}, opener(stream))
	if err != nil {
		t.Fatal(err)
	}
	second := make([]byte, SampleRate*2)
	for seq := int64(0); seq < 3; seq++ {
		if _, err := service.Append(context.Background(), "", id, seq, second); err != nil {
			t.Fatalf("append %d within the limit: %v", seq, err)
		}
	}
	if _, err := service.Append(context.Background(), "", id, 3, second); !errors.Is(err, ErrTooLong) {
		t.Fatalf("append past the limit: %v", err)
	}
	if text, err := service.Stop(context.Background(), "", id); err != nil || text != "kept" {
		t.Fatalf("stop after the limit = %q, %v", text, err)
	}
}

func TestServiceReapsSessionPastItsLimit(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	service := newService(clock, time.Hour)
	defer service.Shutdown(context.Background())
	stream := &fakeStream{}
	id, _ := service.Start(context.Background(), "", SessionConfig{Limit: time.Minute}, opener(stream))
	// The client keeps appending, so only the limit can end the session.
	advance := func(d time.Duration, seq int64) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
		_, _ = service.Append(context.Background(), "", id, seq, nil)
		service.reapOnce()
	}
	for seq := int64(0); seq < 4; seq++ {
		advance(20*time.Second, seq)
	}
	if service.Active() != 1 {
		t.Fatal("session reaped before its limit and grace period")
	}
	advance(20*time.Second, 4)
	if service.Active() != 0 || !stream.isClosed() {
		t.Fatal("session kept past its limit")
	}
}
