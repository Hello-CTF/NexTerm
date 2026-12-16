package production

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

type voiceTestKV struct {
	mu     sync.Mutex
	values map[string]string
}

func (m *voiceTestKV) SettingGet(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[key]
	return value, ok, nil
}

func (m *voiceTestKV) SettingSet(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[key] = value
	return nil
}

type voiceTestProtector struct{}

func (voiceTestProtector) EncryptSecret(_ context.Context, plaintext string) (string, error) {
	return store.SecretEnvelopePrefix + base64.StdEncoding.EncodeToString([]byte(plaintext)), nil
}

func (voiceTestProtector) DecryptSecret(_ context.Context, envelope string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(envelope, store.SecretEnvelopePrefix))
	return string(data), err
}

type voiceTestProfiles struct {
	profiles map[string]profiles.Profile
}

func (p voiceTestProfiles) ResolvedProfile(_ context.Context, id string) (profiles.Profile, error) {
	profile, ok := p.profiles[id]
	if !ok {
		return profiles.Profile{}, profiles.ErrProfileNotFound
	}
	return profile, nil
}

func (voiceTestProfiles) ClientFor(context.Context, string, ...provider.Option) (*provider.Client, error) {
	return nil, errors.New("not used")
}

type voiceTestStream struct {
	mu      sync.Mutex
	written int
}

func (s *voiceTestStream) Write(_ context.Context, pcm []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written += len(pcm)
	return nil
}
func (s *voiceTestStream) Partial() string                        { return "部分\x1b[2J" }
func (s *voiceTestStream) Err() error                             { return nil }
func (s *voiceTestStream) Finish(context.Context) (string, error) { return "最终文字", nil }
func (s *voiceTestStream) Close() error                           { return nil }

type voiceHarness struct {
	runtime    *voiceRuntime
	dispatcher *ipc.Dispatcher
	opened     chan voice.Credentials
	options    chan voice.StreamOptions
	system     chan string
}

func newVoiceHarness(t *testing.T, shared bool, profileSet map[string]profiles.Profile) *voiceHarness {
	t.Helper()
	h := &voiceHarness{dispatcher: ipc.NewDispatcher(), opened: make(chan voice.Credentials, 4), options: make(chan voice.StreamOptions, 4), system: make(chan string, 4)}
	h.runtime = &voiceRuntime{
		service:  voice.NewService(),
		settings: voice.NewSettingsStore(&voiceTestKV{values: map[string]string{}}, func() store.SecretProtector { return voiceTestProtector{} }),
		profiles: voiceTestProfiles{profiles: profileSet},
		shared:   shared,
		open: func(_ context.Context, credentials voice.Credentials, options voice.StreamOptions) (voice.Stream, error) {
			h.opened <- credentials
			select {
			case h.options <- options:
			default:
			}
			return &voiceTestStream{}, nil
		},
		generate: func(_ context.Context, _ string) (voice.Generator, error) {
			return func(_ context.Context, system, user string) (string, error) {
				h.system <- system
				return strings.TrimSuffix(strings.TrimPrefix(user, "<transcript>\n"), "\n</transcript>") + "。", nil
			}, nil
		},
	}
	t.Cleanup(func() { _ = h.runtime.Shutdown(context.Background()) })
	if err := h.runtime.register(h.dispatcher); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *voiceHarness) call(t *testing.T, ctx context.Context, command string, args any, out any) *ipc.Error {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	response := h.dispatcher.Dispatch(ctx, ipc.Request{Command: command, Args: raw}, ipc.Environment{})
	if !response.OK {
		return response.Error
	}
	if out != nil {
		if err := json.Unmarshal(response.Data, out); err != nil {
			t.Fatal(err)
		}
	}
	return nil
}

// saveFlat stores flat settings the way the card does: the service fields into the default profile (created when
// there is none), the rest as options. out receives the effective default settings.
func (h *voiceHarness) saveFlat(t *testing.T, ctx context.Context, input voiceSettingsDTO, out *voiceSettingsDTO) *ipc.Error {
	t.Helper()
	return h.saveFlatVerified(t, ctx, input, "", out)
}

func (h *voiceHarness) saveFlatVerified(t *testing.T, ctx context.Context, input voiceSettingsDTO, token string, out *voiceSettingsDTO) *ipc.Error {
	t.Helper()
	var config voiceConfigDTO
	if err := h.call(t, ctx, "voice_config_get", struct{}{}, &config); err != nil {
		return err
	}
	profile := voiceProfileDTO{
		ID: config.Device.DefaultProfileID, Provider: input.Provider, ProfileID: input.ProfileID, BaseURL: input.BaseURL,
		APIKey: input.APIKey, AppID: input.AppID, Model: input.Model, Region: input.Region, ResourceID: input.ResourceID, Language: input.Language,
	}
	var saved voiceProfileSaveDTO
	if err := h.call(t, ctx, "voice_profile_save", voiceProfileSaveRequest{Profile: profile, VerifyToken: token}, &saved); err != nil {
		return err
	}
	options := voiceOptionsRequest{
		Preferences: voicePreferencesDTO{
			Hotwords: input.Hotwords, Corrections: input.Corrections, Cleanup: input.Cleanup, CleanupProfileID: input.CleanupProfileID,
			ChatStyle: input.ChatStyle, TerminalStyle: input.TerminalStyle, TerminalEnter: input.TerminalEnter, UseContext: input.UseContext,
			RetryAttempts: input.RetryAttempts,
		},
		Device: voiceDeviceDTO{
			DefaultProfileID: saved.ID, ChatProfileID: config.Device.ChatProfileID, TerminalProfileID: config.Device.TerminalProfileID,
			SilenceThresholdDB: input.SilenceThresholdDB, SilenceAutoStopSeconds: input.SilenceAutoStopSeconds,
			MaxRecordingSeconds: input.MaxRecordingSeconds, EndSilenceMs: input.EndSilenceMs, Sounds: input.Sounds,
		},
	}
	if err := h.call(t, ctx, "voice_options_set", options, nil); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return h.call(t, ctx, "voice_settings_get", voiceSettingsRequest{}, out)
}

func TestVoiceSettingsMaskKey(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	var saved voiceSettingsDTO
	if err := h.saveFlat(t, ctx, voiceSettingsDTO{Provider: "volcengine", APIKey: "vk-secret", TerminalEnter: true}, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.APIKey != voice.MaskedKey || saved.Provider != "volcengine" || !saved.TerminalEnter || saved.Cleanup != "ask" || saved.TerminalStyle != "prompt" {
		t.Fatalf("saved = %+v", saved)
	}
	var loaded voiceSettingsDTO
	if err := h.call(t, ctx, "voice_settings_get", voiceSettingsRequest{}, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.APIKey != voice.MaskedKey {
		t.Fatalf("loaded key = %q", loaded.APIKey)
	}
	loaded.Language = "zh"
	if err := h.saveFlat(t, ctx, loaded, &saved); err != nil {
		t.Fatal(err)
	}
	var started voiceStartDTO
	if err := h.call(t, ctx, "voice_start", voiceStartRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	if got := <-h.opened; got.APIKey != "vk-secret" || got.Provider != voice.ProviderVolcengine {
		t.Fatalf("credentials = %+v", got)
	}
	if !started.Streaming || started.Provider != "volcengine" || started.MaxSeconds != 3600 {
		t.Fatalf("started = %+v", started)
	}
	// The user's cap shortens the provider's limit.
	loaded.MaxRecordingSeconds = 45
	if err := h.saveFlat(t, ctx, loaded, &saved); err != nil {
		t.Fatal(err)
	}
	if err := h.call(t, ctx, "voice_start", voiceStartRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	<-h.opened
	if started.MaxSeconds != 45 {
		t.Fatalf("capped limit = %d s", started.MaxSeconds)
	}
}

func TestVoiceSessionFlowIsPerAccount(t *testing.T) {
	h := newVoiceHarness(t, false, nil)
	alice := ipc.WithUserID(context.Background(), "alice")
	bob := ipc.WithUserID(context.Background(), "bob")
	if err := h.saveFlat(t, alice, voiceSettingsDTO{Provider: "openai", BaseURL: "http://127.0.0.1:9/v1"}, nil); err != nil {
		t.Fatal(err)
	}
	// Bob has not configured a remote provider.
	if err := h.call(t, bob, "voice_start", voiceStartRequest{}, nil); err == nil || err.Code != ipc.CodeUnsupported {
		t.Fatalf("bob start = %v", err)
	}
	var started voiceStartDTO
	if err := h.call(t, alice, "voice_start", voiceStartRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	if started.Streaming {
		t.Fatal("OpenAI-compatible transcription reported as streaming")
	}
	if started.MaxSeconds != 600 {
		t.Fatalf("upload limit = %d s, want 600", started.MaxSeconds)
	}
	audio := base64.StdEncoding.EncodeToString(make([]byte, 3200))
	if err := h.call(t, bob, "voice_append", voiceAppendRequest{SessionID: started.SessionID, Seq: 0, Audio: audio}, nil); err == nil || err.Code != ipc.CodeNotFound {
		t.Fatalf("bob fed alice's session: %v", err)
	}
	var appended voiceAppendDTO
	if err := h.call(t, alice, "voice_append", voiceAppendRequest{SessionID: started.SessionID, Seq: 0, Audio: audio}, &appended); err != nil {
		t.Fatal(err)
	}
	if appended.Partial != "部分[2J" {
		t.Fatalf("partial = %q", appended.Partial)
	}
	if err := h.call(t, alice, "voice_append", voiceAppendRequest{SessionID: started.SessionID, Seq: 1, Audio: "%%%"}, nil); err == nil || err.Code != ipc.CodeBadParam {
		t.Fatalf("bad base64 = %v", err)
	}
	var stopped voiceStopDTO
	if err := h.call(t, alice, "voice_stop", voiceSessionRequest{SessionID: started.SessionID}, &stopped); err != nil {
		t.Fatal(err)
	}
	if stopped.Text != "最终文字" {
		t.Fatalf("text = %q", stopped.Text)
	}
	var cancelled voiceCancelDTO
	if err := h.call(t, alice, "voice_cancel", voiceSessionRequest{SessionID: started.SessionID}, &cancelled); err != nil || !cancelled.Canceled {
		t.Fatalf("cancel after stop = %+v, %v", cancelled, err)
	}
}

func TestVoiceReusesAIProfileCredentials(t *testing.T) {
	proxy := "http://proxy.internal:3128"
	h := newVoiceHarness(t, true, map[string]profiles.Profile{
		"openai":    {ID: "openai", Kind: provider.KindOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: "gsk", Proxy: &proxy},
		"claude":    {ID: "claude", Kind: provider.KindAnthropic, BaseURL: "https://api.anthropic.com", APIKey: "ak"},
		"qwen-intl": {ID: "qwen-intl", BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", APIKey: "sk-ds"},
	})
	ctx := context.Background()
	start := func(settings voiceSettingsDTO) (*ipc.Error, voice.Credentials) {
		if err := h.saveFlat(t, ctx, settings, nil); err != nil {
			t.Fatal(err)
		}
		var started voiceStartDTO
		if err := h.call(t, ctx, "voice_start", voiceStartRequest{}, &started); err != nil {
			return err, voice.Credentials{}
		}
		_ = h.call(t, ctx, "voice_cancel", voiceSessionRequest{SessionID: started.SessionID}, nil)
		return nil, <-h.opened
	}

	err, credentials := start(voiceSettingsDTO{Provider: "openai", ProfileID: "openai", BaseURL: "https://ignored.example", Model: "whisper-large-v3-turbo"})
	if err != nil {
		t.Fatal(err)
	}
	if credentials.BaseURL != "https://api.groq.com/openai/v1" || credentials.APIKey != "gsk" || credentials.Proxy == nil || *credentials.Proxy != proxy || credentials.Model != "whisper-large-v3-turbo" {
		t.Fatalf("openai credentials = %+v", credentials)
	}
	if err, _ := start(voiceSettingsDTO{Provider: "openai", ProfileID: "claude"}); err == nil || err.Code != ipc.CodeBadParam {
		t.Fatalf("anthropic profile accepted: %v", err)
	}
	err, credentials = start(voiceSettingsDTO{Provider: "dashscope", ProfileID: "qwen-intl"})
	if err != nil {
		t.Fatal(err)
	}
	if credentials.APIKey != "sk-ds" || credentials.Region != voice.DashScopeRegionIntl {
		t.Fatalf("dashscope credentials = %+v", credentials)
	}
	if err, _ := start(voiceSettingsDTO{Provider: "dashscope", ProfileID: "openai"}); err == nil || err.Code != ipc.CodeBadParam {
		t.Fatalf("non-DashScope profile accepted: %v", err)
	}
	if err, _ := start(voiceSettingsDTO{Provider: "dashscope", ProfileID: "missing"}); err == nil || err.Code != ipc.CodeNotFound {
		t.Fatalf("missing profile: %v", err)
	}
}

func TestVoiceCleanupStyles(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	if err := h.saveFlat(t, ctx, voiceSettingsDTO{Provider: "browser", ChatStyle: "plain", TerminalStyle: "prompt"}, nil); err != nil {
		t.Fatal(err)
	}
	var result voiceCleanupDTO
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "运行 make test", Target: "terminal"}, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Applied || result.Text != "运行 make test。" {
		t.Fatalf("result = %+v", result)
	}
	if system := <-h.system; !strings.Contains(system, "coding agent") {
		t.Fatalf("terminal cleanup did not use the prompt style: %q", system)
	}
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "你好", Target: "chat"}, &result); err != nil {
		t.Fatal(err)
	}
	if system := <-h.system; !strings.Contains(system, "ordinary dictation") {
		t.Fatalf("chat cleanup did not use the plain style: %q", system)
	}
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "list files", Target: "chat", Style: "command"}, nil); err == nil || err.Code != ipc.CodeBadParam {
		t.Fatalf("command style allowed in chat: %v", err)
	}
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "  ", Target: "chat"}, nil); err == nil {
		t.Fatal("empty text accepted")
	}
}

// Every DTO field survives the trip to voice.Settings and back, so a field added to one mapper but not the other
// fails here instead of being dropped silently.
func TestVoiceSettingsDTORoundTrip(t *testing.T) {
	var dto voiceSettingsDTO
	value := reflect.ValueOf(&dto).Elem()
	for i := 0; i < value.NumField(); i++ {
		field := value.Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString("v" + value.Type().Field(i).Name)
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Int, reflect.Int64:
			field.SetInt(int64(i + 1))
		case reflect.Slice:
			slice := reflect.MakeSlice(field.Type(), 1, 1)
			element := slice.Index(0)
			if element.Kind() == reflect.String {
				element.SetString("x")
			} else {
				for j := 0; j < element.NumField(); j++ {
					element.Field(j).SetString("x")
				}
			}
			field.Set(slice)
		default:
			t.Fatalf("unhandled field kind %s", field.Kind())
		}
	}
	// The profile ID only tells a test which stored key a mask stands for, and the verified flag is output only.
	dto.VoiceProfileID = ""
	if got := voiceSettingsToDTO(voiceSettingsFromDTO(dto), dto.Verified); !reflect.DeepEqual(got, dto) {
		t.Fatalf("round trip lost data:\n got %+v\nwant %+v", got, dto)
	}
}

func TestVoiceTestRunsUnsavedSettingsAndMarksThemVerified(t *testing.T) {
	h := newVoiceHarness(t, false, nil)
	alice := ipc.WithUserID(context.Background(), "alice")
	bob := ipc.WithUserID(context.Background(), "bob")
	if err := h.saveFlat(t, alice, voiceSettingsDTO{Provider: "dashscope", APIKey: "sk-stored"}, nil); err != nil {
		t.Fatal(err)
	}
	var config voiceConfigDTO
	if err := h.call(t, alice, "voice_config_get", struct{}{}, &config); err != nil || len(config.Profiles) != 1 {
		t.Fatalf("config = %+v, %v", config, err)
	}
	profileID := config.Profiles[0].ID
	draft := voiceSettingsDTO{VoiceProfileID: profileID, Provider: "openai", BaseURL: "https://api.groq.com/openai/v1", APIKey: "gsk-typed", Model: "whisper-large-v3-turbo"}
	runTest := func(ctx context.Context, input voiceSettingsDTO) voiceStopDTO {
		t.Helper()
		var started voiceStartDTO
		if err := h.call(t, ctx, "voice_start", voiceStartRequest{Test: &input}, &started); err != nil {
			t.Fatal(err)
		}
		var stopped voiceStopDTO
		if err := h.call(t, ctx, "voice_stop", voiceSessionRequest{SessionID: started.SessionID}, &stopped); err != nil {
			t.Fatal(err)
		}
		return stopped
	}
	// A masked key in a test stands for the edited profile's stored key while the service stays the same.
	runTest(alice, voiceSettingsDTO{VoiceProfileID: profileID, Provider: "dashscope", APIKey: voice.MaskedKey})
	if got := <-h.opened; got.APIKey != "sk-stored" {
		t.Fatalf("masked key resolved to %q", got.APIKey)
	}
	stopped := runTest(alice, draft)
	if got := <-h.opened; got.Provider != voice.ProviderOpenAI || got.APIKey != "gsk-typed" || got.BaseURL != draft.BaseURL {
		t.Fatalf("test credentials = %+v", got)
	}
	if stopped.Text == "" || stopped.VerifyToken == "" {
		t.Fatalf("test stop = %+v", stopped)
	}
	// Testing saved nothing.
	var loaded voiceSettingsDTO
	if err := h.call(t, alice, "voice_settings_get", voiceSettingsRequest{}, &loaded); err != nil || loaded.Provider != "dashscope" || loaded.Verified {
		t.Fatalf("settings after test = %+v, %v", loaded, err)
	}
	// Another account cannot use the token, and a changed model does not match it.
	var saved voiceSettingsDTO
	if err := h.saveFlatVerified(t, bob, draft, stopped.VerifyToken, &saved); err != nil || saved.Verified {
		t.Fatalf("bob redeemed alice's token: %+v, %v", saved, err)
	}
	changed := draft
	changed.Model = "whisper-1"
	if err := h.saveFlatVerified(t, alice, changed, stopped.VerifyToken, &saved); err != nil || saved.Verified {
		t.Fatalf("changed model verified: %+v, %v", saved, err)
	}
	// The tested settings, saved with the token, are verified; the mark survives a reload and an unrelated edit.
	if err := h.saveFlatVerified(t, alice, draft, stopped.VerifyToken, &saved); err != nil || !saved.Verified {
		t.Fatalf("tested settings not verified: %+v, %v", saved, err)
	}
	saved.Language = "en"
	saved.APIKey = voice.MaskedKey
	if err := h.saveFlat(t, alice, saved, &saved); err != nil || !saved.Verified {
		t.Fatalf("unrelated edit dropped the mark: %+v, %v", saved, err)
	}
	// A token works once.
	if err := h.saveFlatVerified(t, alice, changed, stopped.VerifyToken, &saved); err != nil || saved.Verified {
		t.Fatalf("reused token: %+v, %v", saved, err)
	}
	// The masked key never crosses services.
	switched := voiceSettingsDTO{VoiceProfileID: profileID, Provider: "dashscope", APIKey: voice.MaskedKey}
	if err := h.call(t, alice, "voice_start", voiceStartRequest{Test: &switched}, nil); err == nil || err.Code != ipc.CodeUnsupported {
		t.Fatalf("masked key crossed services: %v", err)
	}
}

// Each scene records with its own profile when one is chosen and with the default otherwise; deleting the chosen
// profile falls back to the default.
func TestVoiceSceneProfiles(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	var first, second voiceProfileSaveDTO
	if err := h.call(t, ctx, "voice_profile_save", voiceProfileSaveRequest{Profile: voiceProfileDTO{Name: "Cloud", Provider: "deepgram", APIKey: "dg"}}, &first); err != nil {
		t.Fatal(err)
	}
	if err := h.call(t, ctx, "voice_profile_save", voiceProfileSaveRequest{Profile: voiceProfileDTO{Name: "Local", Provider: "openai", BaseURL: "http://127.0.0.1:9/v1", Language: "en"}}, &second); err != nil {
		t.Fatal(err)
	}
	config := second.Config
	if len(config.Profiles) != 2 || config.Device.DefaultProfileID != first.ID || config.Profiles[0].APIKey != voice.MaskedKey {
		t.Fatalf("config = %+v", config)
	}
	config.Device.TerminalProfileID = second.ID
	if err := h.call(t, ctx, "voice_options_set", voiceOptionsRequest{Preferences: config.Preferences, Device: config.Device}, &config); err != nil {
		t.Fatal(err)
	}
	start := func(target string) voice.Credentials {
		t.Helper()
		var started voiceStartDTO
		if err := h.call(t, ctx, "voice_start", voiceStartRequest{Target: target}, &started); err != nil {
			t.Fatal(err)
		}
		_ = h.call(t, ctx, "voice_cancel", voiceSessionRequest{SessionID: started.SessionID}, nil)
		<-h.options
		return <-h.opened
	}
	if got := start("terminal"); got.Provider != voice.ProviderOpenAI || got.BaseURL != "http://127.0.0.1:9/v1" {
		t.Fatalf("terminal = %+v", got)
	}
	if got := start("chat"); got.Provider != voice.ProviderDeepgram || got.APIKey != "dg" {
		t.Fatalf("chat = %+v", got)
	}
	var effective voiceSettingsDTO
	if err := h.call(t, ctx, "voice_settings_get", voiceSettingsRequest{Target: "terminal"}, &effective); err != nil || effective.Provider != "openai" || effective.Language != "en" {
		t.Fatalf("terminal settings = %+v, %v", effective, err)
	}
	if err := h.call(t, ctx, "voice_profile_delete", voiceProfileDeleteRequest{ID: second.ID}, &config); err != nil {
		t.Fatal(err)
	}
	if config.Device.TerminalProfileID != "" || len(config.Profiles) != 1 {
		t.Fatalf("after delete = %+v", config)
	}
	if got := start("terminal"); got.Provider != voice.ProviderDeepgram {
		t.Fatalf("terminal after delete = %+v", got)
	}
}

func TestVoiceHotwordsAndCorrections(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	var loaded voiceSettingsDTO
	if err := h.call(t, ctx, "voice_settings_get", voiceSettingsRequest{}, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.Hotwords == nil || loaded.Corrections == nil {
		t.Fatalf("empty lists must be [], not null: %+v", loaded)
	}
	input := voiceSettingsDTO{
		Provider: "openai", BaseURL: "http://127.0.0.1:9/v1", Cleanup: "auto",
		Hotwords:    []string{" NexTerm ", "nexterm", "", "kubectl"},
		Corrections: []voiceCorrectionDTO{{From: "最终", To: "final "}, {From: "", To: "x"}},
	}
	var saved voiceSettingsDTO
	if err := h.saveFlat(t, ctx, input, &saved); err != nil {
		t.Fatal(err)
	}
	if strings.Join(saved.Hotwords, "|") != "NexTerm|kubectl" || len(saved.Corrections) != 1 {
		t.Fatalf("saved = %+v", saved)
	}
	var started voiceStartDTO
	if err := h.call(t, ctx, "voice_start", voiceStartRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	<-h.opened
	if options := <-h.options; strings.Join(options.Hotwords, "|") != "NexTerm|kubectl" {
		t.Fatalf("stream hotwords = %q", options.Hotwords)
	}
	var stopped voiceStopDTO
	if err := h.call(t, ctx, "voice_stop", voiceSessionRequest{SessionID: started.SessionID}, &stopped); err != nil {
		t.Fatal(err)
	}
	if stopped.Text != "final文字" {
		t.Fatalf("corrected text = %q", stopped.Text)
	}
	var finalized voiceFinalizeDTO
	if err := h.call(t, ctx, "voice_finalize", voiceFinalizeRequest{Text: "最终答案"}, &finalized); err != nil || finalized.Text != "final答案" {
		t.Fatalf("finalize = %+v, %v", finalized, err)
	}
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "open nexterm", Target: "chat"}, nil); err != nil {
		t.Fatal(err)
	}
	if system := <-h.system; !strings.Contains(system, "<vocabulary>\nNexTerm\nkubectl\n</vocabulary>") || !strings.Contains(system, "最终 => final") {
		t.Fatalf("cleanup prompt lacks the vocabulary: %s", system)
	}
}

func TestVoiceContextOnlyWhenTurnedOn(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	h.runtime.protect = func(_ context.Context, text string) (string, error) {
		return strings.ReplaceAll(text, "alice@example.com", "[EMAIL_1]"), nil
	}
	terminal := "\x1b[1m$ export API_KEY=sk-live-123\x1b[0m\n$ mail alice@example.com\n│ deploy done │\n"
	start := func() voice.StreamOptions {
		t.Helper()
		var started voiceStartDTO
		if err := h.call(t, ctx, "voice_start", voiceStartRequest{Context: terminal}, &started); err != nil {
			t.Fatal(err)
		}
		<-h.opened
		options := <-h.options
		if err := h.call(t, ctx, "voice_cancel", voiceSessionRequest{SessionID: started.SessionID}, nil); err != nil {
			t.Fatal(err)
		}
		return options
	}
	settings := voiceSettingsDTO{Provider: "volcengine", APIKey: "vk", Cleanup: "auto"}
	if err := h.saveFlat(t, ctx, settings, nil); err != nil {
		t.Fatal(err)
	}
	if options := start(); len(options.Context) != 0 {
		t.Fatalf("context sent while off: %q", options.Context)
	}
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "hi", Target: "terminal", Context: terminal}, nil); err != nil {
		t.Fatal(err)
	}
	if system := <-h.system; strings.Contains(system, "<context>") {
		t.Fatal("cleanup received context while off")
	}

	settings.APIKey = voice.MaskedKey
	settings.UseContext = true
	if err := h.saveFlat(t, ctx, settings, nil); err != nil {
		t.Fatal(err)
	}
	options := start()
	joined := strings.Join(options.Context, "\n")
	if joined != "$ export API_KEY=<redacted>\n$ mail [EMAIL_1]\ndeploy done" {
		t.Fatalf("provider context = %q", joined)
	}
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "hi", Target: "terminal", Context: terminal}, nil); err != nil {
		t.Fatal(err)
	}
	if system := <-h.system; !strings.Contains(system, "<context>\n$ export API_KEY=<redacted>\n") || strings.Contains(system, "sk-live-123") {
		t.Fatalf("cleanup context = %s", system)
	}
	// A privacy engine that is required but cannot run keeps the context back from the provider.
	h.runtime.protect = func(context.Context, string) (string, error) { return "", errors.New("model missing") }
	if options := start(); len(options.Context) != 0 {
		t.Fatalf("context sent without the privacy engine: %q", options.Context)
	}
}

func TestVoiceCleanupFallsBackToRules(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	h.runtime.generate = func(context.Context, string) (voice.Generator, error) {
		return nil, ipc.NewError(ipc.CodeUnsupported, "AI model is unavailable")
	}
	var result voiceCleanupDTO
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "嗯，三点开会，不对，三点半开会", Target: "chat"}, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Applied || !result.Rules || result.Text != "三点半开会" {
		t.Fatalf("result = %+v", result)
	}
	// With nothing for the rules to remove, the model failure is reported.
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "run the tests", Target: "chat"}, nil); err == nil || err.Code != ipc.CodeUnsupported {
		t.Fatalf("no-op rules without a model = %v", err)
	}
	// A shell command is never produced by rules: the failure is reported.
	if err := h.call(t, ctx, "voice_cleanup", voiceCleanupRequest{Text: "um list files", Target: "terminal", Style: "command"}, nil); err == nil || err.Code != ipc.CodeUnsupported {
		t.Fatalf("command cleanup without a model = %v", err)
	}
}

func TestVoiceStreamingProvidersWithoutProfileReuseUseTheirOwnKey(t *testing.T) {
	h := newVoiceHarness(t, true, map[string]profiles.Profile{"p1": {ID: "p1", APIKey: "profile-key", Kind: provider.KindOpenAI, BaseURL: "https://api.openai.com/v1"}})
	ctx := context.Background()
	// A stale profile choice from another provider is ignored: Deepgram has no AI profile to borrow from.
	if err := h.saveFlat(t, ctx, voiceSettingsDTO{Provider: "deepgram", APIKey: "dg-key", ProfileID: "p1"}, nil); err != nil {
		t.Fatal(err)
	}
	var started voiceStartDTO
	if err := h.call(t, ctx, "voice_start", voiceStartRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	credentials := <-h.opened
	if credentials.Provider != voice.ProviderDeepgram || credentials.APIKey != "dg-key" {
		t.Fatalf("credentials = %+v", credentials)
	}
	if !started.Streaming || started.MaxSeconds != 3600 {
		t.Fatalf("start = %+v", started)
	}
}

func TestVoiceAssemblyAIIsAStreamingProvider(t *testing.T) {
	h := newVoiceHarness(t, true, nil)
	ctx := context.Background()
	if err := h.saveFlat(t, ctx, voiceSettingsDTO{Provider: "assemblyai", APIKey: "aai-key", EndSilenceMs: 1500}, nil); err != nil {
		t.Fatal(err)
	}
	var started voiceStartDTO
	if err := h.call(t, ctx, "voice_start", voiceStartRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	if credentials := <-h.opened; credentials.Provider != voice.ProviderAssemblyAI || credentials.APIKey != "aai-key" {
		t.Fatalf("credentials = %+v", credentials)
	}
	if options := <-h.options; options.EndSilence != 1500*time.Millisecond {
		t.Fatalf("pause = %v", options.EndSilence)
	}
	if !started.Streaming || started.MaxSeconds != 3600 {
		t.Fatalf("start = %+v", started)
	}
}
