package production

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
	"github.com/cloudwego/eino/schema"
)

const voiceCleanupTimeout = 45 * time.Second

// voiceSettingsDTO is the voice input configuration as the settings card edits it. apiKey is masked when a key is
// stored; sending the mask back keeps it and an empty value clears it.
type voiceSettingsDTO struct {
	Provider         string `json:"provider"`
	ProfileID        string `json:"profileId"`
	BaseURL          string `json:"baseUrl"`
	APIKey           string `json:"apiKey"`
	AppID            string `json:"appId"`
	Model            string `json:"model"`
	Region           string `json:"region"`
	ResourceID       string `json:"resourceId"`
	Language         string `json:"language"`
	Cleanup          string `json:"cleanup"`
	CleanupProfileID string `json:"cleanupProfileId"`
	ChatStyle        string `json:"chatStyle"`
	TerminalStyle    string `json:"terminalStyle"`
	TerminalEnter    bool   `json:"terminalEnter"`
	RetryAttempts    int    `json:"retryAttempts"`
	// SilenceThresholdDB is in dBFS; SilenceAutoStopSeconds 0 turns the auto-stop off.
	SilenceThresholdDB     int `json:"silenceThresholdDb"`
	SilenceAutoStopSeconds int `json:"silenceAutoStopSeconds"`
	// MaxRecordingSeconds caps a recording below the provider's limit; 0 uses the provider's limit.
	MaxRecordingSeconds int `json:"maxRecordingSeconds"`
	// EndSilenceMs is the pause that ends an utterance for streaming providers.
	EndSilenceMs int  `json:"endSilenceMs"`
	Sounds       bool `json:"sounds"`
	// Hotwords are spelled exactly so by the recognizer (where it has a field) and the cleanup model.
	Hotwords []string `json:"hotwords"`
	// Corrections replace recurring misrecognitions in every final transcript.
	Corrections []voiceCorrectionDTO `json:"corrections"`
	// UseContext sends recent terminal output or conversation to the speech provider and the cleanup model.
	UseContext bool `json:"useContext"`
	// Verified is set when a test from the settings card succeeded with exactly this service, endpoint, model, key
	// source and key. It is read-only.
	Verified bool `json:"verified"`
	// VerifyToken, sent with a save, is the token a successful test returned; it marks the saved settings verified
	// when they are the ones tested.
	VerifyToken string `json:"verifyToken,omitempty"`
}

type voiceCorrectionDTO struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type voiceFinalizeRequest struct {
	// Text is a transcript the browser's own recognizer produced.
	Text string `json:"text"`
	// Test applies these unsaved settings, as voice_start does, instead of the stored ones.
	Test *voiceSettingsDTO `json:"test,omitempty"`
}

type voiceFinalizeDTO struct {
	Text string `json:"text"`
}

type voiceStartRequest struct {
	// Language overrides the configured recognition language for this session; empty keeps it.
	Language string `json:"language,omitempty"`
	// Test runs this session with unsaved settings from the settings card instead of the stored ones. A masked key
	// stands for the stored key of the same service. A successful stop returns a token for voice_settings_set.
	Test *voiceSettingsDTO `json:"test,omitempty"`
	// Context is recent terminal output or conversation; it is used only when the settings turn context on.
	Context string `json:"context,omitempty"`
}

type voiceStartDTO struct {
	SessionID string `json:"sessionId"`
	Provider  string `json:"provider"`
	// Streaming is set when partial text arrives while recording.
	Streaming bool `json:"streaming"`
	// MaxSeconds is the longest this recording may run: the provider's limit or the user's shorter cap.
	MaxSeconds int `json:"maxSeconds"`
}

type voiceAppendRequest struct {
	SessionID string `json:"sessionId"`
	Seq       int64  `json:"seq"`
	// Audio is base64 of 16 kHz mono 16-bit little-endian PCM.
	Audio string `json:"audio"`
}

type voiceAppendDTO struct {
	Partial string `json:"partial"`
	// Limit is set when the recording reached its maximum length; the client should stop.
	Limit bool `json:"limit"`
}

type voiceSessionRequest struct {
	SessionID string `json:"sessionId"`
}

type voiceStopDTO struct {
	Text string `json:"text"`
	// VerifyToken is set when a test session produced text; saving the tested settings with it marks them verified.
	VerifyToken string `json:"verifyToken,omitempty"`
}

type voiceCancelDTO struct {
	Canceled bool `json:"canceled"`
}

type voiceCleanupRequest struct {
	Text string `json:"text"`
	// Target is "chat" or "terminal"; it picks the configured style unless Style is set.
	Target string `json:"target"`
	Style  string `json:"style,omitempty"`
	// Context is recent terminal output or conversation; it is used only when the settings turn context on.
	Context string `json:"context,omitempty"`
}

type voiceCleanupDTO struct {
	Text    string `json:"text"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
	// Rules is set when the AI cleanup failed or was rejected and Text is the rule-based cleanup.
	Rules bool `json:"rules,omitempty"`
}

// voiceProfiles is the part of the AI profile manager voice input uses.
type voiceProfiles interface {
	ResolvedProfile(ctx context.Context, id string) (profiles.Profile, error)
	ClientFor(ctx context.Context, id string, options ...provider.Option) (*provider.Client, error)
}

type voiceRuntime struct {
	// egress is the multi-user server's outbound connection policy for the transcription services; nil elsewhere.
	egress   *netguard.Egress
	service  *voice.Service
	settings *voice.SettingsStore
	profiles voiceProfiles
	shared   bool
	// open starts a provider stream; tests replace it.
	open func(ctx context.Context, credentials voice.Credentials, options voice.StreamOptions) (voice.Stream, error)
	// generate runs a cleanup model call; nil uses the profile manager.
	generate func(ctx context.Context, profileID string) (voice.Generator, error)
	// protect masks private values in text bound for the speech provider with the AI privacy engine; nil, or a nil
	// exchange when the user turned the engine off, leaves it unchanged.
	protect func(ctx context.Context, text string) (string, error)

	verifyMu sync.Mutex
	// tests are the running test sessions and the configuration each tests, by session ID.
	tests map[string]voiceTested
	// verified are tokens of successful tests, waiting for the tested settings to be saved.
	verified map[string]voiceTested
}

// voiceTested is a tested configuration: the fields a test exercises, with the key as typed (or masked) reduced to a
// digest so a typed key is not kept in memory longer than the session.
type voiceTested struct {
	owner   string
	config  string
	expires time.Time
}

const (
	voiceVerifyLifetime = 30 * time.Minute
	voiceVerifyMax      = 16
)

func voiceTestedConfig(input voiceSettingsDTO) string {
	sum := sha256.New()
	for _, part := range []string{input.Provider, input.ProfileID, input.BaseURL, input.Model, input.Region, input.ResourceID, input.AppID, input.APIKey} {
		sum.Write([]byte(strings.TrimSpace(part)))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (r *voiceRuntime) rememberTest(sessionID, owner string, input voiceSettingsDTO) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	if r.tests == nil {
		r.tests = map[string]voiceTested{}
	}
	now := time.Now()
	// A session the reaper ended never reaches stop or cancel; its entry lapses here.
	for id, entry := range r.tests {
		if now.After(entry.expires) {
			delete(r.tests, id)
		}
	}
	r.tests[sessionID] = voiceTested{owner: owner, config: voiceTestedConfig(input), expires: now.Add(voiceVerifyLifetime)}
}

// finishTest forgets a test session and, when it succeeded, returns a token for the tested configuration.
func (r *voiceRuntime) finishTest(sessionID string, succeeded bool) string {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	tested, ok := r.tests[sessionID]
	delete(r.tests, sessionID)
	if !ok || !succeeded {
		return ""
	}
	if r.verified == nil {
		r.verified = map[string]voiceTested{}
	}
	now := time.Now()
	for token, entry := range r.verified {
		if now.After(entry.expires) || len(r.verified) >= voiceVerifyMax {
			delete(r.verified, token)
		}
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	tested.expires = now.Add(voiceVerifyLifetime)
	r.verified[token] = tested
	return token
}

// redeemVerify reports whether token belongs to owner and to a test of exactly the configuration being saved.
func (r *voiceRuntime) redeemVerify(owner string, input voiceSettingsDTO) bool {
	if input.VerifyToken == "" {
		return false
	}
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	tested, ok := r.verified[input.VerifyToken]
	if !ok || tested.owner != owner || time.Now().After(tested.expires) || tested.config != voiceTestedConfig(input) {
		return false
	}
	delete(r.verified, input.VerifyToken)
	return true
}

func newVoiceRuntime(database *store.Store, manager *profiles.Manager, privacyManager *privacy.Manager, shared bool) *voiceRuntime {
	runtime := &voiceRuntime{
		service:  voice.NewService(),
		settings: voice.NewSettingsStore(database, database.SecretProtector),
		shared:   shared,
		open:     voice.Open,
	}
	if privacyManager != nil {
		runtime.protect = func(ctx context.Context, text string) (string, error) {
			exchange, err := privacyManager.Exchange(ctx)
			if err != nil || exchange == nil {
				return text, err
			}
			return exchange.Protect(ctx, text)
		}
	}
	if manager != nil {
		runtime.profiles = manager
	}
	return runtime
}

func (r *voiceRuntime) owner(ctx context.Context) (string, error) {
	return owner.ID(ctx, r.shared)
}

func (r *voiceRuntime) register(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "voice_settings_get", func(ctx context.Context, _ *ipc.Call, _ struct{}) (voiceSettingsDTO, error) {
				ownerID, err := r.owner(ctx)
				if err != nil {
					return voiceSettingsDTO{}, err
				}
				settings, err := r.settings.Load(ctx, ownerID)
				if err != nil {
					return voiceSettingsDTO{}, err
				}
				return voiceSettingsToDTO(settings.Masked(), settings.IsVerified()), nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_settings_set", func(ctx context.Context, _ *ipc.Call, input voiceSettingsDTO) (voiceSettingsDTO, error) {
				ownerID, err := r.owner(ctx)
				if err != nil {
					return voiceSettingsDTO{}, err
				}
				next := voiceSettingsFromDTO(input)
				if r.redeemVerify(ownerID, input) {
					next.Verified = voice.VerifyPending
				}
				saved, err := r.settings.Save(ctx, ownerID, next)
				if err != nil {
					return voiceSettingsDTO{}, err
				}
				return voiceSettingsToDTO(saved.Masked(), saved.IsVerified()), nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_start", func(ctx context.Context, _ *ipc.Call, input voiceStartRequest) (voiceStartDTO, error) {
				return r.start(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_append", func(ctx context.Context, _ *ipc.Call, input voiceAppendRequest) (voiceAppendDTO, error) {
				return r.append(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_stop", func(ctx context.Context, _ *ipc.Call, input voiceSessionRequest) (voiceStopDTO, error) {
				ownerID, err := r.owner(ctx)
				if err != nil {
					return voiceStopDTO{}, err
				}
				text, err := r.service.Stop(ctx, ownerID, input.SessionID)
				token := r.finishTest(input.SessionID, err == nil && text != "")
				if err != nil {
					return voiceStopDTO{}, voiceIPCError(err)
				}
				return voiceStopDTO{Text: text, VerifyToken: token}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_cancel", func(ctx context.Context, _ *ipc.Call, input voiceSessionRequest) (voiceCancelDTO, error) {
				ownerID, err := r.owner(ctx)
				if err != nil {
					return voiceCancelDTO{}, err
				}
				if err := r.service.Cancel(ownerID, input.SessionID); err != nil {
					return voiceCancelDTO{}, voiceIPCError(err)
				}
				r.finishTest(input.SessionID, false)
				return voiceCancelDTO{Canceled: true}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_finalize", func(ctx context.Context, _ *ipc.Call, input voiceFinalizeRequest) (voiceFinalizeDTO, error) {
				return r.finalize(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "voice_cleanup", func(ctx context.Context, _ *ipc.Call, input voiceCleanupRequest) (voiceCleanupDTO, error) {
				return r.cleanup(ctx, input)
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func (r *voiceRuntime) Shutdown(ctx context.Context) error {
	return r.service.Shutdown(ctx)
}

// credentials resolves what the configured provider needs, reading the key from the reused AI profile or from the
// voice settings.
func (r *voiceRuntime) credentials(ctx context.Context, settings voice.Settings, typedKey *string) (voice.Credentials, error) {
	credentials := voice.Credentials{
		Provider: settings.Provider, BaseURL: settings.BaseURL, AppID: settings.AppID, Model: settings.Model,
		Region: settings.Region, ResourceID: settings.ResourceID, Egress: r.egress.For(ctx),
	}
	if !settings.Provider.Remote() {
		return voice.Credentials{}, ipc.WrapError(ipc.CodeUnsupported, voice.ErrNotConfigured.Error(), voice.ErrNotConfigured)
	}
	if settings.ProfileID != "" && settings.Provider.ReusesProfileKey() {
		if r.profiles == nil {
			return voice.Credentials{}, ipc.NewError(ipc.CodeUnsupported, msg.T("The AI model profile is unavailable, so its key cannot be reused"))
		}
		profile, err := r.profiles.ResolvedProfile(ctx, settings.ProfileID)
		if err != nil {
			return voice.Credentials{}, aiIPCError(err)
		}
		credentials.APIKey = profile.APIKey
		credentials.Proxy = profile.Proxy
		switch settings.Provider {
		case voice.ProviderOpenAI:
			if profile.Kind != provider.KindOpenAI {
				return voice.Credentials{}, ipc.NewError(ipc.CodeBadParam, msg.T("The selected AI model profile is not an OpenAI-compatible endpoint and cannot be used for speech transcription"))
			}
			credentials.BaseURL = profile.BaseURL
		case voice.ProviderDashScope:
			if !voice.IsDashScopeURL(profile.BaseURL) {
				return voice.Credentials{}, ipc.NewError(ipc.CodeBadParam, msg.T("The selected AI model profile is not an Alibaba Cloud Model Studio (DashScope) endpoint, so its key cannot be reused"))
			}
			credentials.Region = voice.DashScopeRegion(profile.BaseURL)
		}
		return credentials, nil
	}
	var key string
	if typedKey != nil {
		key = *typedKey
	} else {
		stored, err := r.settings.Key(ctx, settings)
		if err != nil {
			return voice.Credentials{}, err
		}
		key = stored
	}
	credentials.APIKey = key
	if key == "" && settings.Provider != voice.ProviderOpenAI {
		return voice.Credentials{}, ipc.WrapError(ipc.CodeUnsupported, voice.ErrNotConfigured.Error(), voice.ErrNotConfigured)
	}
	return credentials, nil
}

func (r *voiceRuntime) start(ctx context.Context, input voiceStartRequest) (voiceStartDTO, error) {
	ownerID, err := r.owner(ctx)
	if err != nil {
		return voiceStartDTO{}, err
	}
	settings, err := r.settings.Load(ctx, ownerID)
	if err != nil {
		return voiceStartDTO{}, err
	}
	var typedKey *string
	if input.Test != nil {
		settings, typedKey, err = testSettings(settings, *input.Test)
		if err != nil {
			return voiceStartDTO{}, err
		}
	}
	credentials, err := r.credentials(ctx, settings, typedKey)
	if err != nil {
		return voiceStartDTO{}, err
	}
	options := voice.StreamOptions{Language: settings.Language, RetryAttempts: settings.RetryAttempts, Hotwords: settings.Hotwords,
		EndSilence: time.Duration(settings.EndSilenceMs) * time.Millisecond}
	if settings.UseContext && settings.Provider.TakesContext() {
		options.Context = r.providerContext(ctx, input.Context)
	}
	if language := strings.TrimSpace(input.Language); language != "" {
		options.Language = language
	}
	limit := voice.RecordingLimit(credentials, settings.MaxRecordingSeconds)
	corrections := settings.Corrections
	config := voice.SessionConfig{
		Limit: limit, Upload: !settings.Provider.Streaming(),
		Finalize: func(text string) string { return voice.ApplyCorrections(text, corrections) },
	}
	id, err := r.service.Start(ctx, ownerID, config, func(sessionCtx context.Context) (voice.Stream, error) {
		return r.open(sessionCtx, credentials, options)
	})
	if err != nil {
		return voiceStartDTO{}, voiceIPCError(err)
	}
	if input.Test != nil {
		r.rememberTest(id, ownerID, *input.Test)
	}
	return voiceStartDTO{
		SessionID: id, Provider: string(settings.Provider), Streaming: settings.Provider.Streaming(),
		MaxSeconds: int(limit / time.Second),
	}, nil
}

func (r *voiceRuntime) append(ctx context.Context, input voiceAppendRequest) (voiceAppendDTO, error) {
	ownerID, err := r.owner(ctx)
	if err != nil {
		return voiceAppendDTO{}, err
	}
	if base64.StdEncoding.DecodedLen(len(input.Audio)) > voice.MaxAppendBytes+3 {
		return voiceAppendDTO{}, voiceIPCError(voice.ErrBadAudio)
	}
	pcm, err := base64.StdEncoding.DecodeString(input.Audio)
	if err != nil {
		return voiceAppendDTO{}, voiceIPCError(voice.ErrBadAudio)
	}
	partial, err := r.service.Append(ctx, ownerID, input.SessionID, input.Seq, pcm)
	if errors.Is(err, voice.ErrTooLong) {
		return voiceAppendDTO{Partial: voice.CleanTranscript(partial, true), Limit: true}, nil
	}
	if err != nil {
		return voiceAppendDTO{}, voiceIPCError(err)
	}
	return voiceAppendDTO{Partial: voice.CleanTranscript(partial, true)}, nil
}

// providerContext cleans the client's context for a speech provider: secrets matched by pattern are scrubbed, and the
// AI privacy engine, when on, masks what it detects. If the engine is required but cannot run, no context is sent.
func (r *voiceRuntime) providerContext(ctx context.Context, raw string) []string {
	lines := voice.ContextLines(tools.RedactText(raw))
	if len(lines) == 0 || r.protect == nil {
		return lines
	}
	protected, err := r.protect(ctx, strings.Join(lines, "\n"))
	if err != nil {
		return nil
	}
	return voice.ContextLines(protected)
}

// finalize applies the corrections to a transcript the browser's own recognizer produced, which never passes through
// a session.
func (r *voiceRuntime) finalize(ctx context.Context, input voiceFinalizeRequest) (voiceFinalizeDTO, error) {
	ownerID, err := r.owner(ctx)
	if err != nil {
		return voiceFinalizeDTO{}, err
	}
	settings, err := r.settings.Load(ctx, ownerID)
	if err != nil {
		return voiceFinalizeDTO{}, err
	}
	if input.Test != nil {
		settings = voiceSettingsFromDTO(*input.Test).Normalized()
	}
	text := voice.CleanTranscript(input.Text, true)
	return voiceFinalizeDTO{Text: voice.CleanTranscript(voice.ApplyCorrections(text, settings.Corrections), true)}, nil
}

func (r *voiceRuntime) cleanup(ctx context.Context, input voiceCleanupRequest) (voiceCleanupDTO, error) {
	ownerID, err := r.owner(ctx)
	if err != nil {
		return voiceCleanupDTO{}, err
	}
	settings, err := r.settings.Load(ctx, ownerID)
	if err != nil {
		return voiceCleanupDTO{}, err
	}
	style := settings.ChatStyle
	if input.Target == "terminal" {
		style = settings.TerminalStyle
	}
	if requested := voice.Style(input.Style); requested != "" {
		if !requested.Valid() || (requested == voice.StyleCommand && input.Target != "terminal") {
			return voiceCleanupDTO{}, ipc.BadParam(msg.Errorf("Unsupported cleanup mode: %s", input.Style))
		}
		style = requested
	}
	if strings.TrimSpace(input.Text) == "" {
		return voiceCleanupDTO{}, ipc.BadParam(msg.New("There is no text to clean up"))
	}
	ctx, cancel := context.WithTimeout(ctx, voiceCleanupTimeout)
	defer cancel()
	generate, err := r.generator(ctx, settings.CleanupProfileID)
	if err != nil {
		if style == voice.StyleCommand {
			return voiceCleanupDTO{}, err
		}
		// No usable model: the rule-based cleanup still removes fillers, stutters and self-corrections.
		generate = func(context.Context, string, string) (string, error) { return "", err }
	}
	options := voice.CleanupOptions{Style: style, Language: settings.Language, Hotwords: settings.Hotwords, Corrections: settings.Corrections}
	if settings.UseContext {
		// The cleanup call goes through the profile's client, whose privacy guard covers the whole prompt.
		options.Context = voice.ContextLines(tools.RedactText(input.Context))
	}
	result, err := voice.Cleanup(ctx, generate, options, input.Text)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return voiceCleanupDTO{}, ipc.WrapError(ipc.CodeTimeout, msg.T("AI cleanup timed out"), err)
		}
		var appErr *ipc.Error
		if errors.As(err, &appErr) {
			return voiceCleanupDTO{}, appErr
		}
		return voiceCleanupDTO{}, aiCallError(msg.Sprintf("AI cleanup failed: %s", aiCallReason(err)), err)
	}
	return voiceCleanupDTO{Text: result.Text, Applied: result.Applied, Reason: result.Reason, Rules: result.Rules}, nil
}

// generator returns the cleanup model of profileID, or of the active profile when it is empty. The call goes through
// the profile's client, so the AI privacy guard applies to the transcript like to any other prompt.
func (r *voiceRuntime) generator(ctx context.Context, profileID string) (voice.Generator, error) {
	if r.generate != nil {
		return r.generate(ctx, profileID)
	}
	if r.profiles == nil {
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The AI model is unavailable, so the text cannot be cleaned up"))
	}
	client, err := r.profiles.ClientFor(ctx, profileID)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf("The AI model is unavailable: %s", err.Error()), err)
	}
	chatModel, _, err := client.BaseChatModel(ctx)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf("The AI model is unavailable: %s", err.Error()), err)
	}
	return func(ctx context.Context, system, user string) (string, error) {
		response, err := chatModel.Generate(ctx, []*schema.Message{schema.SystemMessage(system), schema.UserMessage(user)})
		if err != nil {
			return "", err
		}
		if response == nil {
			return "", msg.New("AI returned an empty response")
		}
		return response.Content, nil
	}, nil
}

// testSettings turns the card's unsaved settings into the ones a test session runs with. A masked key stands for the
// stored key of the same service; any other key is used as typed and never stored.
func testSettings(stored voice.Settings, input voiceSettingsDTO) (voice.Settings, *string, error) {
	draft := voiceSettingsFromDTO(input).Normalized()
	key := strings.TrimSpace(draft.APIKey)
	switch {
	case key == voice.MaskedKey && draft.Provider == stored.Provider:
		draft.APIKey = stored.APIKey
		return draft, nil, nil
	case key == voice.MaskedKey:
		key = ""
	case strings.ContainsAny(key, "\r\n"):
		return voice.Settings{}, nil, ipc.BadParam(msg.New("The API Key cannot contain line breaks"))
	}
	draft.APIKey = ""
	return draft, &key, nil
}

func voiceIPCError(err error) error {
	var appErr *ipc.Error
	switch {
	case errors.As(err, &appErr):
		return appErr
	case errors.Is(err, voice.ErrSessionNotFound):
		return ipc.WrapError(ipc.CodeNotFound, err.Error(), err)
	case errors.Is(err, voice.ErrBadAudio), errors.Is(err, voice.ErrSequence):
		return ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	case errors.Is(err, voice.ErrTooManySessions):
		return ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	case errors.Is(err, voice.ErrNotConfigured):
		return ipc.WrapError(ipc.CodeUnsupported, err.Error(), err)
	case errors.Is(err, context.DeadlineExceeded):
		return ipc.WrapError(ipc.CodeTimeout, msg.T("Speech recognition timed out"), err)
	}
	return ipc.WrapError(ipc.CodeInternal, err.Error(), err)
}

func voiceSettingsToDTO(settings voice.Settings, verified bool) voiceSettingsDTO {
	dto := voiceSettingsDTO{
		Provider: string(settings.Provider), ProfileID: settings.ProfileID, BaseURL: settings.BaseURL,
		APIKey: settings.APIKey, AppID: settings.AppID, Model: settings.Model, Region: settings.Region,
		ResourceID: settings.ResourceID, Language: settings.Language, Cleanup: string(settings.Cleanup),
		CleanupProfileID: settings.CleanupProfileID, ChatStyle: string(settings.ChatStyle),
		TerminalStyle: string(settings.TerminalStyle), TerminalEnter: settings.TerminalEnter,
		RetryAttempts: settings.RetryAttempts, SilenceThresholdDB: settings.SilenceThresholdDB,
		SilenceAutoStopSeconds: settings.AutoStopSeconds(), MaxRecordingSeconds: settings.MaxRecordingSeconds,
		EndSilenceMs: settings.EndSilenceMs,
		Sounds:       settings.Sounds, Verified: verified,
		Hotwords: append([]string{}, settings.Hotwords...), Corrections: []voiceCorrectionDTO{},
		UseContext: settings.UseContext,
	}
	for _, correction := range settings.Corrections {
		dto.Corrections = append(dto.Corrections, voiceCorrectionDTO{From: correction.From, To: correction.To})
	}
	return dto
}

func voiceSettingsFromDTO(input voiceSettingsDTO) voice.Settings {
	settings := voice.Settings{
		Provider: voice.Provider(input.Provider), ProfileID: input.ProfileID, BaseURL: input.BaseURL,
		APIKey: input.APIKey, AppID: input.AppID, Model: input.Model, Region: input.Region,
		ResourceID: input.ResourceID, Language: input.Language, Cleanup: voice.CleanupMode(input.Cleanup),
		CleanupProfileID: input.CleanupProfileID, ChatStyle: voice.Style(input.ChatStyle),
		TerminalStyle: voice.Style(input.TerminalStyle), TerminalEnter: input.TerminalEnter,
		RetryAttempts: input.RetryAttempts, SilenceThresholdDB: input.SilenceThresholdDB,
		SilenceAutoStopSeconds: &input.SilenceAutoStopSeconds, MaxRecordingSeconds: input.MaxRecordingSeconds,
		EndSilenceMs: input.EndSilenceMs,
		Sounds:       input.Sounds, Hotwords: input.Hotwords, UseContext: input.UseContext,
	}
	for _, correction := range input.Corrections {
		settings.Corrections = append(settings.Corrections, voice.Correction{From: correction.From, To: correction.To})
	}
	return settings
}
