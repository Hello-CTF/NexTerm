package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/textclip"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

type ConversationDTO struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Scope     any    `json:"scope"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

type MessageDTO struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversationId"`
	Role           string `json:"role"`
	Content        any    `json:"content"`
	TokensIn       *int64 `json:"tokensIn"`
	TokensOut      *int64 `json:"tokensOut"`
	CreatedAt      int64  `json:"createdAt"`
}

// stripReferencePrefix drops the "[Reference]" list the chat composer puts before
// a message with @ references, so a title describes what the user asked. Messages
// stored by earlier versions start with the Chinese header "[引用]".
func stripReferencePrefix(message string) string {
	lines := strings.Split(message, "\n")
	if len(lines) < 3 || (lines[0] != "[Reference]" && lines[0] != "[引用]") {
		return message
	}
	index := 1
	for index < len(lines) && strings.HasPrefix(lines[index], "- ") {
		index++
	}
	if index == 1 || index >= len(lines) || lines[index] != "" {
		return message
	}
	return strings.Join(lines[index+1:], "\n")
}

func AutoTitle(message string) string {
	line := ""
	for _, candidate := range strings.FieldsFunc(stripReferencePrefix(message), func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.TrimSpace(candidate) != "" {
			line = candidate
			break
		}
	}
	line = strings.Join(strings.Fields(line), " ")
	if utf8.RuneCountInString(line) > 24 {
		return textclip.Runes(line, 24) + "…"
	}
	if line == "" {
		return msg.T("New conversation")
	}
	return line
}

const (
	titleMaxRunes                 = 20
	defaultTitleGenerationTimeout = 15 * time.Second
)

func titlePrompt(message string) string {
	runes := []rune(message)
	if len(runes) > 500 {
		message = string(runes[:500])
	}
	return "Summarize the topic of the following user message as a conversation title, in no more than 20 characters. Output only the title text itself, with no other content:\n" + message
}

func normalizeTitle(content string) string {
	line := ""
	for _, candidate := range strings.FieldsFunc(content, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.TrimSpace(candidate) != "" {
			line = candidate
			break
		}
	}
	line = strings.TrimSpace(line)
	line = strings.Trim(line, "\"'`“”‘’「」『』")
	line = strings.Join(strings.Fields(line), " ")
	return textclip.Runes(line, titleMaxRunes)
}

func (r *Runner) maybeGenerateConversationTitle(current *job) {
	if r.config.Model == nil || r.store == nil || r.runs == nil {
		return
	}
	conversationID := current.args.ConversationID
	message := strings.TrimSpace(current.args.Message)
	if conversationID == "" || message == "" {
		return
	}
	if _, loaded := r.titleInFlight.LoadOrStore(conversationID, struct{}{}); loaded {
		return
	}
	profileID := current.args.ModelProfileID
	factory := r.config.Model
	if profileID != "" && r.config.ModelForProfile != nil {
		factory = func(ctx context.Context) (model.BaseChatModel, uint64, error) {
			return r.config.ModelForProfile(ctx, profileID)
		}
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer r.titleInFlight.Delete(conversationID)
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Warn("conversation title generation panicked", "error", recovered)
			}
		}()
		parent := current.ctx
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), r.config.TitleTimeout)
		defer cancel()
		if r.closeCtx != nil {
			stopClose := context.AfterFunc(r.closeCtx, cancel)
			defer stopClose()
		}
		r.generateConversationTitle(ctx, factory, conversationID, message, profileID)
	}()
}

// conditionalTitleRenamer is implemented by stores that support an atomic
// compare-and-swap rename; it keeps a user rename that lands while the title model is
// running from being overwritten by the generated title.
type conditionalTitleRenamer interface {
	ConvRenameIfTitle(ctx context.Context, id, expectedTitle, title string) (bool, error)
}

func (r *Runner) generateConversationTitle(ctx context.Context, factory ModelFactory, conversationID, message, profileID string) {
	row, err := r.store.ConvGet(ctx, conversationID)
	if err != nil || row.Title != AutoTitle(message) {
		return
	}
	ctx = privacy.WithConversation(ctx, conversationID)
	started := time.Now()
	title, tokensIn, tokensOut, err := generateTitle(ctx, factory, message)
	if err != nil || title == "" {
		return
	}
	if renamer, ok := r.store.(conditionalTitleRenamer); ok {
		renamed, err := renamer.ConvRenameIfTitle(ctx, conversationID, AutoTitle(message), title)
		if err != nil || !renamed {
			return
		}
	} else {
		row, err := r.store.ConvGet(ctx, conversationID)
		if err != nil || row.Title != AutoTitle(message) {
			return
		}
		if err := r.store.ConvRename(ctx, conversationID, title); err != nil {
			return
		}
	}
	r.recordTitleUsage(ctx, conversationID, profileID, title, tokensIn, tokensOut, time.Since(started).Milliseconds())
}

func generateTitle(ctx context.Context, factory ModelFactory, message string) (string, int64, int64, error) {
	chatModel, _, err := factory(ctx)
	if err != nil {
		return "", 0, 0, err
	}
	response, err := chatModel.Generate(ctx, []*schema.Message{schema.UserMessage(titlePrompt(message))})
	if err != nil {
		return "", 0, 0, err
	}
	if response == nil {
		return "", 0, 0, msg.New("The title generation response was empty")
	}
	var tokensIn, tokensOut int64
	if response.ResponseMeta != nil && response.ResponseMeta.Usage != nil {
		tokensIn = int64(max(response.ResponseMeta.Usage.PromptTokens, 0))
		tokensOut = int64(max(response.ResponseMeta.Usage.CompletionTokens, 0))
	}
	return normalizeTitle(response.Content), tokensIn, tokensOut, nil
}

const (
	retitleContextLimit   = 8
	retitleContextRunes   = 200
	retitlePrefixMaxRunes = 16
)

func splitTitlePrefix(title string) (prefix, topic string) {
	if strings.HasPrefix(title, "【") {
		if idx := strings.Index(title, "】"); idx >= 0 {
			return cutTitleTopic(title, idx+len("】"))
		}
	}
	if idx := strings.IndexAny(title, ":："); idx > 0 {
		sepLen := 1
		if strings.HasPrefix(title[idx:], "：") {
			sepLen = len("：")
		}
		after := []rune(title[idx+sepLen:])
		before := []rune(title[:idx])
		// A colon between digits (times like 12:30) is not a prefix separator.
		if len(before) > 0 && len(after) > 0 && unicode.IsDigit(before[len(before)-1]) && unicode.IsDigit(after[0]) {
			return "", title
		}
		if len([]rune(title[:idx+sepLen])) <= retitlePrefixMaxRunes {
			return cutTitleTopic(title, idx+sepLen)
		}
	}
	return "", title
}

func cutTitleTopic(title string, restStart int) (string, string) {
	trimmed := strings.TrimSpace(title[restStart:])
	return title[:len(title)-len(trimmed)], trimmed
}

func retitleContextLines(rows []store.MessageRow) []string {
	lines := make([]string, 0, retitleContextLimit)
	for _, row := range rows {
		if row.Role != "user" && row.Role != "assistant" {
			continue
		}
		var envelope struct {
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(row.ContentJSON), &envelope) != nil {
			continue
		}
		text := strings.Join(strings.Fields(envelope.Content), " ")
		if text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > retitleContextRunes {
			text = string(runes[:retitleContextRunes]) + "…"
		}
		lines = append(lines, row.Role+": "+text)
	}
	if len(lines) > retitleContextLimit {
		lines = lines[len(lines)-retitleContextLimit:]
	}
	return lines
}

func retitlePrompt(currentTitle, prefix string, context []string) string {
	var b strings.Builder
	b.WriteString("Below are the current title of an AI conversation and its recent messages.\nCurrent title: ")
	b.WriteString(currentTitle)
	b.WriteString("\n")
	if len(context) > 0 {
		b.WriteString("Recent messages:\n")
		for _, line := range context {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	if prefix == "" {
		b.WriteString("Summarize the topic of this conversation as the new title, in no more than 20 characters. Output only the title text itself, with no other content.")
	} else {
		fmt.Fprintf(&b, "%q is the grouping prefix of the title. Summarize only a new topic part for this conversation (no more than 20 characters); do not include the prefix in the output, and do not output any other content.", prefix)
	}
	return b.String()
}

func (r *Runner) RetitleConversation(ctx context.Context, conversationID string) (string, error) {
	if r.config.Model == nil || r.store == nil {
		return "", msg.New("Title generation is not configured")
	}
	row, err := r.store.ConvGet(ctx, conversationID)
	if err != nil {
		return "", err
	}
	rows, err := r.store.MsgList(ctx, conversationID)
	if err != nil {
		return "", err
	}
	ctx = privacy.WithConversation(ctx, conversationID)
	prefix, _ := splitTitlePrefix(row.Title)
	ctx, cancel := context.WithTimeout(ctx, r.config.TitleTimeout)
	defer cancel()
	started := time.Now()
	topic, tokensIn, tokensOut, err := generateTitle(ctx, r.config.Model, retitlePrompt(row.Title, prefix, retitleContextLines(rows)))
	if err != nil {
		return "", err
	}
	if topic == "" {
		return "", msg.New("The title generation response was empty")
	}
	title := prefix + topic
	if err := r.store.ConvRename(ctx, conversationID, title); err != nil {
		return "", err
	}
	if r.runs != nil {
		profileID := ""
		if r.config.Profiles != nil {
			if active, ok, err := r.config.Profiles.ActiveProfile(ctx); err == nil && ok {
				profileID = active.ID
			}
		}
		r.recordTitleUsage(ctx, conversationID, profileID, title, tokensIn, tokensOut, time.Since(started).Milliseconds())
	}
	return title, nil
}

func (r *Runner) recordTitleUsage(ctx context.Context, conversationID, profileID, title string, tokensIn, tokensOut, latencyMS int64) {
	runID := r.config.NewID()
	if strings.TrimSpace(runID) == "" {
		return
	}
	finished := time.Now().UnixMilli()
	_ = r.runs.RunInsert(ctx, store.RunRow{
		ID: runID, ConversationID: conversationID, Status: store.RunStatusCompleted,
		Source: store.RunSourceTitle, ProfileID: profileID, Answer: title, Turns: 1,
		TokensIn: tokensIn, TokensOut: tokensOut, LatencyMS: latencyMS, FinishedAt: &finished,
	})
}

func conversationDTO(row store.ConversationRow) ConversationDTO {
	var scope any
	if json.Unmarshal([]byte(row.ScopeJSON), &scope) != nil {
		scope = map[string]any{}
	}
	return ConversationDTO{ID: row.ID, Title: row.Title, Scope: scope, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
}

func messageDTO(row store.MessageRow) MessageDTO {
	var content any
	if json.Unmarshal([]byte(row.ContentJSON), &content) != nil {
		content = map[string]any{}
	}
	return MessageDTO{ID: row.ID, ConversationID: row.ConversationID, Role: row.Role, Content: content, TokensIn: row.TokensIn, TokensOut: row.TokensOut, CreatedAt: row.CreatedAt}
}

func (r *Runner) CreateConversation(ctx context.Context, title string, scope any) (ConversationDTO, error) {
	if strings.TrimSpace(title) == "" {
		title = msg.T("New conversation")
	}
	row, err := r.store.ConvCreate(ctx, title, map[string]any{"scope": scope})
	return conversationDTO(row), err
}

func (r *Runner) Messages(ctx context.Context, conversationID string) ([]MessageDTO, error) {
	rows, err := r.store.MsgList(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	result := make([]MessageDTO, len(rows))
	for i, row := range rows {
		result[i] = messageDTO(row)
	}
	return result, nil
}
