package provider

import (
	"context"
	"maps"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// WithPrivacy resolves the current owner's opt-in for each request. A nil
// exchange means disabled; an error must block before any provider is contacted.
func WithPrivacy(resolve func(context.Context) (*privacy.Exchange, error)) Option {
	return func(options *clientOptions) { options.privacy = resolve }
}

// PrivacyOverride is a model profile's redaction choice: empty follows the
// owner's global switch, "on" redacts even when it is off, "off" never redacts.
type PrivacyOverride string

const (
	PrivacyFollow PrivacyOverride = ""
	PrivacyOn     PrivacyOverride = "on"
	PrivacyOff    PrivacyOverride = "off"
)

// Valid reports whether the override is one of the known choices.
func (o PrivacyOverride) Valid() bool {
	return o == PrivacyFollow || o == PrivacyOn || o == PrivacyOff
}

// WithPrivacyOverride applies a model profile's redaction choice on top of
// WithPrivacy, whatever order the options come in.
func WithPrivacyOverride(override PrivacyOverride) Option {
	return func(options *clientOptions) { options.privacyOverride = override }
}

type requestPrivacyKey struct{}

// WithRequestPrivacy carries a conversation's temporary redaction choice for
// the requests made under ctx; it wins over the profile's override and the
// owner's switch. PrivacyFollow leaves those in charge.
func WithRequestPrivacy(ctx context.Context, override PrivacyOverride) context.Context {
	if override == PrivacyFollow || !override.Valid() {
		return ctx
	}
	return context.WithValue(ctx, requestPrivacyKey{}, override)
}

// RequestPrivacy returns the choice WithRequestPrivacy attached, or PrivacyFollow.
func RequestPrivacy(ctx context.Context) PrivacyOverride {
	override, _ := ctx.Value(requestPrivacyKey{}).(PrivacyOverride)
	return override
}

// privacyFor picks the resolver of one request: the request's own choice, else the profile's.
func (c *Client) privacyFor(ctx context.Context) func(context.Context) (*privacy.Exchange, error) {
	override := c.privacyOverride
	if request := RequestPrivacy(ctx); request != PrivacyFollow {
		override = request
	}
	return resolvePrivacy(c.privacy, override)
}

// resolvePrivacy combines the owner's resolver with the profile's override.
func resolvePrivacy(resolve func(context.Context) (*privacy.Exchange, error), override PrivacyOverride) func(context.Context) (*privacy.Exchange, error) {
	switch {
	case resolve == nil || override == PrivacyOff:
		return nil
	case override == PrivacyOn:
		return func(ctx context.Context) (*privacy.Exchange, error) { return resolve(privacy.WithForceEnabled(ctx)) }
	default:
		return resolve
	}
}

// privacyFailure names the local model only when it or its runtime failed;
// other causes such as a locked vault keep a neutral prefix.
func privacyFailure(err error) error {
	if privacy.IsModelError(err) {
		return msg.Errorf("AI data masking failed and the request was not sent (check the local privacy model): %w", err)
	}
	return msg.Errorf("AI data masking failed and the request was not sent: %w", err)
}

func (c *Client) runNative(ctx context.Context, input []*schema.Message, options []model.Option, preferStream bool, onFrame nativeFrameHandler) (nativeResult, error) {
	input = ProjectModelMessages(input)
	resolve := c.privacyFor(ctx)
	if resolve == nil {
		return c.runNativePlain(ctx, input, options, preferStream, onFrame)
	}
	exchange, err := resolve(ctx)
	if err != nil {
		return nativeResult{}, privacyFailure(err)
	}
	if exchange == nil {
		return c.runNativePlain(ctx, input, options, preferStream, onFrame)
	}
	input, options, err = protectNativeRequest(ctx, exchange, input, options)
	if err != nil {
		return nativeResult{}, privacyFailure(err)
	}
	var protectedHandler nativeFrameHandler
	var frameErr error
	var frameExtra map[string]any
	text, reasoning := exchange.NewRestorer(), exchange.NewRestorer()
	if onFrame != nil {
		protectedHandler = func(message *schema.Message) error {
			if err := privacyTextResponse(message); err != nil {
				frameErr = err
				return err
			}
			copy := *message
			frameExtra = message.Extra
			copy.Content = text.Push(message.Content, false)
			copy.ReasoningContent = reasoning.Push(message.ReasoningContent, false)
			copy.Extra = restoredExtra(message.Extra, copy.ReasoningContent)
			// Arguments may split inside JSON escapes as well as placeholders.
			// Only emit calls once the complete JSON has been safely restored.
			copy.ToolCalls = nil
			// decorateMessage has already projected text parts into Content.
			copy.MultiContent = nil
			copy.AssistantGenMultiContent = nil
			frameErr = onFrame(&copy)
			return frameErr
		}
	}
	result, requestErr := c.runNativePlain(ctx, input, options, preferStream, protectedHandler)
	result.completion.Content = exchange.Restore(result.completion.Content)
	result.completion.Reasoning = exchange.Restore(result.completion.Reasoning)
	for i := range result.completion.ToolCalls {
		arguments, err := exchange.RestoreJSON(result.completion.ToolCalls[i].Function.Arguments)
		if err != nil {
			result.completion.ToolCalls = nil
			return result, msg.Errorf("Failed to restore AI tool arguments: %w", err)
		}
		result.completion.ToolCalls[i].Function.Arguments = arguments
	}
	if result.message != nil {
		if err := privacyTextResponse(result.message); err != nil {
			return nativeResult{}, err
		}
		copy := *result.message
		copy.Content = exchange.Restore(copy.Content)
		copy.MultiContent = nil
		copy.AssistantGenMultiContent = nil
		copy.ReasoningContent = exchange.Restore(copy.ReasoningContent)
		copy.Extra = restoredExtra(copy.Extra, copy.ReasoningContent)
		copy.ToolCalls = slices.Clone(copy.ToolCalls)
		for i := range copy.ToolCalls {
			arguments, err := exchange.RestoreJSON(copy.ToolCalls[i].Function.Arguments)
			if err != nil {
				return nativeResult{}, err
			}
			copy.ToolCalls[i].Function.Arguments = arguments
		}
		result.message = &copy
	}
	if onFrame != nil && frameErr == nil {
		last := &schema.Message{Role: schema.Assistant, Content: text.Push("", true), ReasoningContent: reasoning.Push("", true)}
		// The Anthropic content carrier already rode on the frame it came with.
		last.Extra = withoutExtra(restoredExtra(frameExtra, last.ReasoningContent), anthropicContentKey)
		if requestErr == nil {
			for i, call := range result.completion.ToolCalls {
				last.ToolCalls = append(last.ToolCalls, schema.ToolCall{Index: new(i), ID: call.ID, Type: call.Type, Function: schema.FunctionCall{Name: call.Function.Name, Arguments: call.Function.Arguments}})
			}
		}
		if last.Content != "" || last.ReasoningContent != "" || len(last.ToolCalls) > 0 {
			if err := onFrame(last); err != nil {
				return result, err
			}
		}
	}
	return result, requestErr
}

const privacyInstruction = "Privacy placeholders such as <PRIVATE_EMAIL_...> and <SECRET_...> represent original values retained locally. Preserve each placeholder exactly when referencing that value, including in tool argument string values. Do not infer, modify, or decode them."

// reasoningExtraKey is where eino-ext's OpenAI adapter mirrors reasoning text
// (GetReasoningContent); it must carry restored text, never placeholders.
const reasoningExtraKey = "reasoning-content"

func protectNativeRequest(ctx context.Context, e *privacy.Exchange, input []*schema.Message, options []model.Option) ([]*schema.Message, []model.Option, error) {
	// The first pass collects every value the detector finds anywhere in the
	// request, so the second pass redacts each one in every field, including
	// fields where the detector alone would have missed it. Detection results
	// are cached by the exchange, so the second pass does not re-infer.
	if _, err := protectNativeMessages(ctx, e, input); err != nil {
		return nil, nil, err
	}
	result, err := protectNativeMessages(ctx, e, input)
	if err != nil {
		return nil, nil, err
	}
	if e.Redacted() {
		result = withPrivacyInstruction(result)
	}
	// Match AstrLink's default declaration policy: built-in tool schemas are
	// harness metadata. Their protocol names, enums and documentation stay
	// unchanged; user data in call arguments and results is protected above.
	return result, options, nil
}

// withPrivacyInstruction merges into a leading system message because some
// backends reject more than one system message.
func withPrivacyInstruction(messages []*schema.Message) []*schema.Message {
	if len(messages) > 0 && messages[0] != nil && messages[0].Role == schema.System {
		first := *messages[0]
		if first.Content == "" {
			first.Content = privacyInstruction
		} else {
			first.Content = privacyInstruction + "\n\n" + first.Content
		}
		messages[0] = &first
		return messages
	}
	return append([]*schema.Message{schema.SystemMessage(privacyInstruction)}, messages...)
}

// restoredExtra copies metadata, replacing the adapter's reasoning mirror with
// restored text so it never exposes placeholders to consumers.
func restoredExtra(extra map[string]any, reasoning string) map[string]any {
	if _, ok := extra[reasoningExtraKey]; !ok {
		return extra
	}
	copy := maps.Clone(extra)
	if reasoning == "" {
		delete(copy, reasoningExtraKey)
	} else {
		copy[reasoningExtraKey] = reasoning
	}
	return copy
}

func withoutExtra(extra map[string]any, key string) map[string]any {
	if _, ok := extra[key]; !ok {
		return extra
	}
	copy := maps.Clone(extra)
	delete(copy, key)
	return copy
}

func protectNativeMessages(ctx context.Context, e *privacy.Exchange, input []*schema.Message) ([]*schema.Message, error) {
	protect := func(text string) (string, error) { return e.Protect(ctx, text) }
	result := make([]*schema.Message, 0, len(input)+1)
	for _, message := range input {
		if message == nil {
			result = append(result, nil)
			continue
		}
		copy := *message
		var err error
		copy.Content, err = protect(message.Content)
		if err != nil {
			return nil, err
		}
		copy.ReasoningContent, err = protect(message.ReasoningContent)
		if err != nil {
			return nil, err
		}
		// The OpenAI adapter serializes Name into the request body; ToolName and Extra stay local.
		copy.Name, err = protect(message.Name)
		if err != nil {
			return nil, err
		}
		// Media parts are sent unchanged; the user is told images are not redacted.
		copy.MultiContent = slices.Clone(message.MultiContent)
		for i := range copy.MultiContent {
			if copy.MultiContent[i].Type != "" && copy.MultiContent[i].Type != schema.ChatMessagePartTypeText {
				continue
			}
			copy.MultiContent[i].Text, err = protect(copy.MultiContent[i].Text)
			if err != nil {
				return nil, err
			}
		}
		copy.UserInputMultiContent = slices.Clone(message.UserInputMultiContent)
		for i := range copy.UserInputMultiContent {
			if copy.UserInputMultiContent[i].Type != schema.ChatMessagePartTypeText {
				continue
			}
			copy.UserInputMultiContent[i].Text, err = protect(copy.UserInputMultiContent[i].Text)
			if err != nil {
				return nil, err
			}
		}
		copy.AssistantGenMultiContent = slices.Clone(message.AssistantGenMultiContent)
		for i := range copy.AssistantGenMultiContent {
			if copy.AssistantGenMultiContent[i].Type != schema.ChatMessagePartTypeText {
				continue
			}
			copy.AssistantGenMultiContent[i].Text, err = protect(copy.AssistantGenMultiContent[i].Text)
			if err != nil {
				return nil, err
			}
		}
		copy.ToolCalls = slices.Clone(message.ToolCalls)
		for i := range copy.ToolCalls {
			copy.ToolCalls[i].Function.Arguments, err = e.ProtectJSON(ctx, copy.ToolCalls[i].Function.Arguments)
			if err != nil {
				return nil, err
			}
		}
		result = append(result, &copy)
	}
	return result, nil
}

func privacyTextResponse(message *schema.Message) error {
	for _, part := range message.MultiContent {
		if part.Type != "" && part.Type != schema.ChatMessagePartTypeText {
			return msg.New("AI privacy protection does not support multimedia replies yet")
		}
	}
	for _, part := range message.AssistantGenMultiContent {
		if part.Type != "" && part.Type != schema.ChatMessagePartTypeText {
			return msg.New("AI privacy protection does not support multimedia replies yet")
		}
	}
	return nil
}
