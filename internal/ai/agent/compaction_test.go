package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

var compactionCanaries = []string{"canary-cmd-0 systemctl restart nginx", "canary-path-1 /etc/nginx/nginx.conf"}

type compactionModel struct {
	mu         sync.Mutex
	generate   func(context.Context, []*schema.Message) (*schema.Message, error)
	stream     func(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error)
	inputs     [][]*schema.Message
	generateIn [][]*schema.Message
}

func (m *compactionModel) Generate(ctx context.Context, messages []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	m.generateIn = append(m.generateIn, messages)
	m.mu.Unlock()
	return m.generate(ctx, messages)
}

func (m *compactionModel) Stream(ctx context.Context, messages []*schema.Message, options ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.mu.Lock()
	m.inputs = append(m.inputs, messages)
	m.mu.Unlock()
	if m.stream != nil {
		return m.stream(ctx, messages, options...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("完成", nil)}), nil
}

func (m *compactionModel) snapshotGenerateInputs() [][]*schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]*schema.Message(nil), m.generateIn...)
}

func (m *compactionModel) snapshotInputs() [][]*schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]*schema.Message(nil), m.inputs...)
}

func derivingSummaryGenerate(t *testing.T) func(context.Context, []*schema.Message) (*schema.Message, error) {
	return func(_ context.Context, messages []*schema.Message) (*schema.Message, error) {
		if err := validateSummaryToolPairing(messages); err != nil {
			t.Errorf("invalid summary input: %v", err)
		}
		var facts []string
		for _, message := range messages {
			for _, canary := range compactionCanaries {
				if strings.Contains(message.Content, canary) {
					facts = append(facts, canary)
				}
			}
		}
		return schema.AssistantMessage("摘要："+strings.Join(facts, "；"), nil), nil
	}
}

func compactionRunner(t *testing.T, chat model.BaseChatModel, window uint64) (*Runner, *store.Store) {
	t.Helper()
	storage, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(Config{
		Model: func(context.Context) (model.BaseChatModel, uint64, error) { return chat, window, nil },
		Tools: tools.NewRegistry(tools.Dependencies{}), Store: storage,
	})
	t.Cleanup(func() {
		_ = runner.Close()
		_ = storage.Close()
	})
	return runner, storage
}

func seedLongHistory(t *testing.T, storage *store.Store) string {
	t.Helper()
	row, err := storage.ConvCreate(context.Background(), "长历史", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 12; i++ {
		question := fmt.Sprintf("旧 filler %d %s", i, strings.Repeat("x", 400))
		switch i {
		case 0:
			question = "旧 filler 0 canary-cmd-0 systemctl restart nginx " + strings.Repeat("x", 350)
		case 1:
			question = "旧 filler 1 canary-path-1 /etc/nginx/nginx.conf " + strings.Repeat("x", 350)
		case 11:
			question = "最近的问题：nginx 502 如何修复"
		}
		if err := storage.MsgInsert(ctx, row.ID, "user", map[string]any{"role": "user", "content": question}, nil, nil); err != nil {
			t.Fatal(err)
		}
		answer := fmt.Sprintf("旧回复 %d %s", i, strings.Repeat("y", 400))
		if i == 11 {
			answer = "最近的回复：正在排查"
		}
		if err := storage.MsgInsert(ctx, row.ID, "assistant", map[string]any{"role": "assistant", "content": answer}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	return row.ID
}

func seedOversizedLatestExchange(t *testing.T, storage *store.Store) string {
	t.Helper()
	row, err := storage.ConvCreate(context.Background(), "超预算最近交换", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := storage.MsgInsert(ctx, row.ID, "user", map[string]any{"role": "user", "content": "旧问题 " + strings.Repeat("x", 3100)}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.MsgInsert(ctx, row.ID, "assistant", map[string]any{"role": "assistant", "content": "旧回复 " + strings.Repeat("y", 3100)}, nil, nil); err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func flattenMessages(messages []*schema.Message) string {
	var builder strings.Builder
	for _, message := range messages {
		builder.WriteString(message.Content)
		builder.WriteString("\n")
	}
	return builder.String()
}

func hasStatusPhase(events []Event, phase string) bool {
	for _, event := range events {
		if event.Type == "status" && event.Phase == phase {
			return true
		}
	}
	return false
}

func requireCompactionRunCompleted(t *testing.T, stream *SliceStream, chat *compactionModel) (string, []Event) {
	t.Helper()
	events := waitClosed(t, stream)
	if done, failed := terminalCounts(events); done != 1 || failed != 0 {
		t.Fatalf("run did not complete: done=%d failed=%d events=%+v", done, failed, events)
	}
	inputs := chat.snapshotInputs()
	if len(inputs) == 0 {
		t.Fatal("model was never called")
	}
	context := flattenMessages(inputs[0])
	if !strings.Contains(context, "继续") {
		t.Fatalf("current input missing from model context:\n%s", context)
	}
	return context, events
}

func TestDurableHistorySummarizedKeepingKeyFacts(t *testing.T) {
	chat := &compactionModel{generate: derivingSummaryGenerate(t)}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedLongHistory(t, storage)
	stream := &SliceStream{}
	if _, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream)); err != nil {
		t.Fatal(err)
	}
	context, events := requireCompactionRunCompleted(t, stream, chat)
	if !hasStatusPhase(events, "compacting") {
		t.Fatal("missing compacting status event")
	}
	generateInputs := chat.snapshotGenerateInputs()
	if len(generateInputs) < 2 {
		t.Fatalf("history was not summarized in chunks: %d Generate calls", len(generateInputs))
	}
	var summarizerSeen strings.Builder
	for _, input := range generateInputs {
		if estimatedMessages(input) > 2000*3 {
			t.Fatalf("summary input exceeds model budget: %d bytes", estimatedMessages(input))
		}
		summarizerSeen.WriteString(flattenMessages(input))
	}
	for _, canary := range compactionCanaries {
		if !strings.Contains(summarizerSeen.String(), canary) {
			t.Fatalf("early canary %q never reached the summarizer", canary)
		}
	}
	for _, fact := range append(append([]string{}, compactionCanaries...), "[History Summary]", "最近的问题") {
		if !strings.Contains(context, fact) {
			t.Fatalf("fact %q missing from model context:\n%s", fact, context)
		}
	}
	if strings.Contains(context, "旧 filler 0") || strings.Contains(context, "旧回复 11") {
		t.Fatalf("raw history was not compacted away:\n%s", context)
	}
}

func TestSummarizationFailureFallsBackToTruncation(t *testing.T) {
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		return nil, errors.New("模型不可用")
	}}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedLongHistory(t, storage)
	stream := &SliceStream{}
	if _, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream)); err != nil {
		t.Fatal(err)
	}
	context, events := requireCompactionRunCompleted(t, stream, chat)
	if !hasStatusPhase(events, "compacting") {
		t.Fatal("missing compacting status event")
	}
	if strings.Contains(context, "[History Summary]") {
		t.Fatalf("failed summary still replaced history:\n%s", context)
	}
	if strings.Contains(context, "旧 filler 0") || !strings.Contains(context, "最近的问题") {
		t.Fatalf("fallback truncation did not fit the budget:\n%s", context)
	}
}

func TestSummarizationCancellationIsNotSwallowed(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	chat := &compactionModel{generate: func(ctx context.Context, _ []*schema.Message) (*schema.Message, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedLongHistory(t, storage)
	stream := &SliceStream{}
	response, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("summarization never started")
	}
	if err := runner.Cancel(response.JobID); err != nil {
		t.Fatal(err)
	}
	events := waitClosed(t, stream)
	if done, failed := terminalCounts(events); done != 0 || failed != 1 {
		t.Fatalf("cancellation was swallowed by compaction: done=%d failed=%d", done, failed)
	}
}

func longCompactionMessages() []*schema.Message {
	var messages []*schema.Message
	for i := 0; i < 24; i++ {
		content := fmt.Sprintf("旧 filler %d %s", i, strings.Repeat("x", 400))
		if i == 23 {
			content = "最近的问题：nginx 502 如何修复"
		}
		if i%2 == 0 {
			messages = append(messages, schema.UserMessage(content))
			continue
		}
		messages = append(messages, schema.AssistantMessage(content, nil))
	}
	return messages
}

func hangingSummaryModel(timeoutSeen chan<- time.Duration) *compactionModel {
	return &compactionModel{generate: func(ctx context.Context, _ []*schema.Message) (*schema.Message, error) {
		if deadline, ok := ctx.Deadline(); ok {
			select {
			case timeoutSeen <- time.Until(deadline):
			default:
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return nil, errors.New("summary endpoint never returned")
		}
	}}
}

func TestSummarizationTimeoutFallsBackToTruncation(t *testing.T) {
	t.Parallel()
	timeoutSeen := make(chan time.Duration, 1)
	handler := newCompactionHandler(hangingSummaryModel(timeoutSeen), 2000, nil)
	if handler.summaryTimeout != 90*time.Second {
		t.Fatalf("default summary timeout = %s, want 90s", handler.summaryTimeout)
	}
	handler.summaryTimeout = 500 * time.Millisecond
	state := &adk.ChatModelAgentState{Messages: longCompactionMessages()}
	begin := time.Now()
	_, after, err := handler.BeforeModelRewriteState(context.Background(), state, nil)
	if err != nil {
		t.Fatalf("summary timeout must fall back to truncation: %v", err)
	}
	if elapsed := time.Since(begin); elapsed > 5*time.Second {
		t.Fatalf("summary hang held the round for %s", elapsed)
	}
	select {
	case remaining := <-timeoutSeen:
		if remaining <= 0 || remaining > 500*time.Millisecond {
			t.Fatalf("summary context deadline = %s, want within configured 500ms", remaining)
		}
	default:
		t.Fatal("summary context carried no deadline")
	}
	context := flattenMessages(after.Messages)
	if strings.Contains(context, "[History Summary]") {
		t.Fatalf("timed-out summary still replaced history:\n%s", context)
	}
	if strings.Contains(context, "旧 filler 0") || !strings.Contains(context, "最近的问题") {
		t.Fatalf("fallback truncation did not fit the budget:\n%s", context)
	}
	if estimatedMessages(after.Messages) > 2000*3 {
		t.Fatalf("history still over budget: %d", estimatedMessages(after.Messages))
	}
}

func TestDurableSummarizationTimeoutFallsBackToTruncation(t *testing.T) {
	t.Parallel()
	timeoutSeen := make(chan time.Duration, 1)
	handler := newCompactionHandler(hangingSummaryModel(timeoutSeen), 2000, nil)
	handler.summaryTimeout = 500 * time.Millisecond
	fitted, err := handler.compactHistory(context.Background(), longCompactionMessages())
	if err != nil {
		t.Fatalf("summary timeout must fall back to history truncation: %v", err)
	}
	context := flattenMessages(fitted)
	if strings.Contains(context, "[History Summary]") {
		t.Fatalf("timed-out summary still replaced history:\n%s", context)
	}
	if strings.Contains(context, "旧 filler 0") || !strings.Contains(context, "最近的问题") {
		t.Fatalf("fallback truncation did not fit the budget:\n%s", context)
	}
}

func TestSummarizationCallerCancellationTerminates(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	var once sync.Once
	chat := &compactionModel{generate: func(ctx context.Context, _ []*schema.Message) (*schema.Message, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	handler := newCompactionHandler(chat, 2000, nil)
	handler.summaryTimeout = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := handler.BeforeModelRewriteState(ctx, &adk.ChatModelAgentState{Messages: longCompactionMessages()}, nil)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("summarization never started")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller cancellation must terminate the summary, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("caller cancellation did not terminate the hanging summary")
	}
}

func TestDurableOversizedLatestExchangeSummarized(t *testing.T) {
	chat := &compactionModel{generate: derivingSummaryGenerate(t)}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedOversizedLatestExchange(t, storage)
	stream := &SliceStream{}
	if _, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream)); err != nil {
		t.Fatal(err)
	}
	requireCompactionRunCompleted(t, stream, chat)
	if len(chat.snapshotGenerateInputs()) == 0 {
		t.Fatal("oversized latest exchange was not summarized")
	}
}

func TestDurableCompactionTruncatesToolEnvelopeAndKeepsEnglishProjection(t *testing.T) {
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		return schema.AssistantMessage("摘要：近期工具输出", nil), nil
	}}
	_, storage := compactionRunner(t, chat, 2000)
	conversation, err := storage.ConvCreate(context.Background(), "最近消息后的超大工具结果", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := storage.MsgInsert(ctx, conversation.ID, "user", map[string]any{"role": "user", "content": "最近的问题"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.MsgInsert(ctx, conversation.ID, historyTypeToolCall, map[string]any{
		"type": historyTypeToolCall, "jobId": "job-1", "id": "call-1", "name": "wait_for", "args": map[string]any{"pattern": "done"},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	largeText := "等待超时，最近输出：\n用户输出" + strings.Repeat("x", 12000)
	if err := storage.MsgInsert(ctx, conversation.ID, historyTypeToolResult, map[string]any{
		"type": historyTypeToolResult, "jobId": "job-1", "id": "call-1", "tool": "wait_for", "ok": false, "text": largeText, "exitCode": 1, "truncated": false,
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := storage.MsgList(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	handler := newCompactionHandler(chat, 2000, nil)
	fitted, err := handler.compactHistory(ctx, historyMessages(rows, "other"))
	if err != nil {
		t.Fatal(err)
	}
	var toolMessage *schema.Message
	for _, message := range fitted {
		if message.Role == schema.Tool {
			toolMessage = message
		}
	}
	if toolMessage == nil || !json.Valid([]byte(toolMessage.Content)) {
		t.Fatalf("compaction produced invalid tool JSON: %+v", toolMessage)
	}
	var truncated map[string]any
	if err := json.Unmarshal([]byte(toolMessage.Content), &truncated); err != nil {
		t.Fatal(err)
	}
	text, ok := truncated["text"].(string)
	if !ok || !strings.HasPrefix(text, "Wait timed out. Recent output:\n") || !strings.Contains(text, "[History Truncated]") {
		t.Fatalf("truncated Chinese tool text = %q", text)
	}
	projected := provider.ProjectModelMessages(fitted)
	var projectedTool *schema.Message
	for _, message := range projected {
		if message.Role == schema.Tool {
			projectedTool = message
		}
	}
	if projectedTool == nil || !json.Valid([]byte(projectedTool.Content)) {
		t.Fatalf("projection produced invalid tool JSON: %+v", projectedTool)
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(projectedTool.Content), &envelope); err != nil {
		t.Fatal(err)
	}
	if _, exists := envelope["modelText"]; exists {
		t.Fatalf("modelText leaked after compaction: %+v", envelope)
	}
	projectedText, ok := envelope["text"].(string)
	if !ok || !strings.HasPrefix(projectedText, "wait timed out, recent output:\n") || !strings.Contains(projectedText, "[History Truncated]") {
		t.Fatalf("reloaded English tool projection = %q", projectedText)
	}
}

func TestDurableOversizedLatestExchangeSummaryFailure(t *testing.T) {
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		return nil, errors.New("模型不可用")
	}}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedOversizedLatestExchange(t, storage)
	stream := &SliceStream{}
	if _, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream)); err != nil {
		t.Fatal(err)
	}
	context, _ := requireCompactionRunCompleted(t, stream, chat)
	if strings.Contains(context, "[History Summary]") {
		t.Fatalf("failed summary still replaced history:\n%s", context)
	}
}

func TestDurableOversizedLatestExchangeEmptySummary(t *testing.T) {
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		return schema.AssistantMessage("  ", nil), nil
	}}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedOversizedLatestExchange(t, storage)
	stream := &SliceStream{}
	if _, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream)); err != nil {
		t.Fatal(err)
	}
	context, _ := requireCompactionRunCompleted(t, stream, chat)
	if strings.Contains(context, "[History Summary]") {
		t.Fatalf("empty summary still replaced history:\n%s", context)
	}
}

func TestCompactionHandlerSkipsShortHistory(t *testing.T) {
	t.Parallel()
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		t.Error("summary model must not be called for short history")
		return nil, nil
	}}
	handler := newCompactionHandler(chat, 300, nil)
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.UserMessage("短"), schema.AssistantMessage("短", nil)}}
	_, after, err := handler.BeforeModelRewriteState(context.Background(), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if after != state {
		t.Fatal("short history was rewritten")
	}
}

func TestSummarizeAllCoversHistoryInChunks(t *testing.T) {
	t.Parallel()
	chat := &compactionModel{generate: derivingSummaryGenerate(t)}
	handler := newCompactionHandler(chat, 2000, nil)
	var messages []*schema.Message
	for i := 0; i < 24; i++ {
		content := fmt.Sprintf("旧 filler %d %s", i, strings.Repeat("x", 400))
		if i == 0 {
			content = "旧 filler 0 canary-cmd-0 systemctl restart nginx " + strings.Repeat("x", 350)
		}
		if i == 23 {
			content = "旧 filler 23 canary-path-1 /etc/nginx/nginx.conf " + strings.Repeat("x", 350)
		}
		if i%2 == 0 {
			messages = append(messages, schema.UserMessage(content))
		} else {
			messages = append(messages, schema.AssistantMessage(content, nil))
		}
	}
	summary, err := handler.summarizeAll(context.Background(), messages)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range compactionCanaries {
		if !strings.Contains(summary, canary) {
			t.Fatalf("canary %q missing from derived summary: %s", canary, summary)
		}
	}
	if len(chat.snapshotGenerateInputs()) < 2 {
		t.Fatal("history was not chunked")
	}
}

func TestSummarizeAllRejectsEmptySummary(t *testing.T) {
	t.Parallel()
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		return schema.AssistantMessage("\n ", nil), nil
	}}
	handler := newCompactionHandler(chat, 2000, nil)
	if _, err := handler.summarizeAll(context.Background(), []*schema.Message{schema.UserMessage(strings.Repeat("x", 4000))}); err == nil {
		t.Fatal("empty summary was accepted")
	}
}

// The earlier design kept only the latest user unit; earlier user messages are
// now retained verbatim after the summary, so the expectation includes them.
func TestCompactionFinalizeRetainsLatestUnit(t *testing.T) {
	t.Parallel()
	handler := newCompactionHandler(nil, 2000, nil)
	original := []*schema.Message{
		schema.SystemMessage("sys"),
		schema.UserMessage("旧问题"),
		schema.AssistantMessage("旧回复", nil),
		schema.UserMessage("最近的问题"),
		schema.AssistantMessage("最近回复", nil),
	}
	system, contextMsgs := splitSystemPrefix(original)
	result := handler.finalize(system, contextMsgs, "摘要：保留关键事实", 0)
	if len(result) != 5 || result[0].Role != schema.System || result[1].Role != schema.User || result[2].Content != "旧问题" || result[3].Content != "最近的问题" || result[4].Content != "最近回复" {
		t.Fatalf("unexpected finalized history: %+v", result)
	}
	if !strings.Contains(result[1].Content, "[History Summary]") || !strings.Contains(result[1].Content, "摘要：保留关键事实") {
		t.Fatalf("summary message malformed: %+v", result[1])
	}
}

func usageAssistant(text string, total int) *schema.Message {
	message := schema.AssistantMessage(text, nil)
	message.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: total}}
	return message
}

func TestContextEstimateFollowsReportedUsage(t *testing.T) {
	t.Parallel()
	small := []*schema.Message{schema.UserMessage("q"), usageAssistant("a", 5000), schema.UserMessage(strings.Repeat("x", 300))}
	if got := estimateContextTokens(small, nil); got != 5000+100 {
		t.Fatalf("estimate = %d, want reported 5000 plus 100 for the trailing message", got)
	}
	unreported := []*schema.Message{schema.UserMessage(strings.Repeat("x", 3000)), schema.AssistantMessage("a", nil)}
	if got := estimateContextTokens(unreported, nil); got != (3000+1)/3 {
		t.Fatalf("estimate without usage = %d", got)
	}
}

func TestContextEstimateCountsToolSchemas(t *testing.T) {
	t.Parallel()
	messages := []*schema.Message{schema.UserMessage("q")}
	info := &schema.ToolInfo{Name: "big_tool", Desc: strings.Repeat("d", 3000)}
	if with, without := estimateContextTokens(messages, []*schema.ToolInfo{info}), estimateContextTokens(messages, nil); with-without < 1000 {
		t.Fatalf("tool schema added %d tokens, want about 1000", with-without)
	}
}

func TestWantsSummaryUsesReportedUsageAndToolSchemas(t *testing.T) {
	t.Parallel()
	handler := newCompactionHandler(&compactionModel{}, 1000, nil)
	trigger := compactionTriggerTokens(1000)
	// Few bytes but the provider reported a full context.
	reported := []*schema.Message{schema.UserMessage("hi"), usageAssistant("ok", trigger+1), schema.UserMessage("next")}
	if !handler.wantsSummary(reported, nil) {
		t.Fatal("reported usage above the trigger did not start a summary")
	}
	under := []*schema.Message{schema.UserMessage("hi"), usageAssistant("ok", trigger-100), schema.UserMessage("next")}
	if handler.wantsSummary(under, nil) {
		t.Fatal("history under the trigger started a summary")
	}
	if !handler.wantsSummary(under, []*schema.ToolInfo{{Name: "t", Desc: strings.Repeat("d", 3*200)}}) {
		t.Fatal("tool schema size was not counted toward the trigger")
	}
}

func TestDefaultContextWindowIsConservative(t *testing.T) {
	t.Parallel()
	if defaultContextWindow != 128000 {
		t.Fatalf("defaultContextWindow = %d", defaultContextWindow)
	}
}

func TestFinalizeRetainsEarlierUserMessagesWithinBudgetInOrder(t *testing.T) {
	t.Parallel()
	// Window 300 gives a trigger of 210 tokens, so the user budget is 70 tokens (210 bytes).
	handler := newCompactionHandler(nil, 300, nil)
	history := []*schema.Message{
		schema.UserMessage(strings.Repeat("a", 250)),
		schema.AssistantMessage("", []schema.ToolCall{{ID: "c1", Function: schema.FunctionCall{Name: "exec", Arguments: "{}"}}}),
		schema.ToolMessage("result", "c1"),
		schema.UserMessage("older constraint"),
		schema.AssistantMessage("ok", nil),
		schema.UserMessage("second constraint"),
		schema.AssistantMessage("ok", nil),
		schema.UserMessage("latest"),
	}
	result := handler.finalize(nil, history, "S", 0)
	var users []string
	for _, message := range result {
		if message.Role == schema.User {
			users = append(users, message.Content)
		}
		if message.Role == schema.Tool || len(message.ToolCalls) > 0 {
			t.Fatalf("tool traffic of earlier history leaked: %+v", message)
		}
	}
	want := []string{"[History Summary]\nS", "older constraint", "second constraint", "latest"}
	if strings.Join(users, "|") != strings.Join(want, "|") {
		t.Fatalf("users = %q, want %q (oversized oldest message dropped)", users, want)
	}
}

func TestFinalizePlanStateTodosAndSkills(t *testing.T) {
	t.Parallel()
	history := []*schema.Message{
		schema.UserMessage("do it"),
		schema.AssistantMessage("", []schema.ToolCall{{ID: "s1", Function: schema.FunctionCall{Name: "load_skill", Arguments: `{"name":"ops-runbook"}`}}}),
		schema.ToolMessage("skill body", "s1"),
		schema.UserMessage("latest"),
	}
	handler := newCompactionHandler(nil, 4000, nil)
	handler.todos = func() []tools.TodoItem {
		return []tools.TodoItem{{Content: "restart nginx", Status: "in_progress"}}
	}
	result := handler.finalize(nil, history, "S", 0)
	if len(result) < 2 || !strings.HasPrefix(result[1].Content, planStateMarker) {
		t.Fatalf("plan state not right after the summary: %+v", result)
	}
	for _, want := range []string{"- [in_progress] restart nginx", "Loaded skills: ops-runbook"} {
		if !strings.Contains(result[1].Content, want) {
			t.Fatalf("plan state missing %q: %s", want, result[1].Content)
		}
	}
	// A second compaction keeps the skill the earlier note carried.
	again := handler.finalize(nil, append([]*schema.Message{result[1]}, schema.UserMessage("more")), "S2", 0)
	if !strings.Contains(again[1].Content, "ops-runbook") {
		t.Fatalf("carried skill lost: %s", again[1].Content)
	}
	bare := newCompactionHandler(nil, 4000, nil).finalize(nil, []*schema.Message{schema.UserMessage("a"), schema.UserMessage("b")}, "S", 0)
	for _, message := range bare {
		if strings.HasPrefix(message.Content, planStateMarker) {
			t.Fatalf("plan state present without todos or skills: %+v", bare)
		}
	}
}

func TestMidRunSummaryTriggeredByReportedUsage(t *testing.T) {
	t.Parallel()
	chat := &compactionModel{generate: func(context.Context, []*schema.Message) (*schema.Message, error) {
		return schema.AssistantMessage("summary text", nil), nil
	}}
	handler := newCompactionHandler(chat, 2000, nil)
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{
		schema.UserMessage("keep me"), usageAssistant("reply", compactionTriggerTokens(2000)+10), schema.UserMessage("go on"),
	}}
	_, after, err := handler.BeforeModelRewriteState(context.Background(), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if after == state || !strings.Contains(after.Messages[0].Content, "summary text") {
		t.Fatalf("expected a summary-rewritten state: %+v", after.Messages)
	}
}

func TestFitHistoryBudgetNeverFailsOnOversizedHistory(t *testing.T) {
	t.Parallel()
	messages := []*schema.Message{
		schema.UserMessage(strings.Repeat("u", 4000)),
		schema.AssistantMessage(strings.Repeat("a", 4000), nil),
	}
	fitted, compacted := fitHistoryBudget(messages, 1000)
	if !compacted {
		t.Fatal("oversized history was not compacted")
	}
	if estimatedMessages(fitted) > 3000 {
		t.Fatalf("history still over budget: %d", estimatedMessages(fitted))
	}
	if len(fitted) == 0 {
		t.Fatal("history was dropped entirely")
	}
	single := []*schema.Message{schema.UserMessage(strings.Repeat("u", 9000))}
	fitted, compacted = fitHistoryBudget(single, 1000)
	if !compacted || estimatedMessages(fitted) > 3000 {
		t.Fatalf("single oversized history message not truncated: %d", estimatedMessages(fitted))
	}
}

func seedOversizedSingleMessage(t *testing.T, storage *store.Store) string {
	t.Helper()
	row, err := storage.ConvCreate(context.Background(), "单条超长历史", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := storage.MsgInsert(ctx, row.ID, "user", map[string]any{"role": "user", "content": "早期问题 " + strings.Repeat("x", 100)}, nil, nil); err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("y", 3000) + "canary-cmd-9 systemctl status nginx" + strings.Repeat("y", 1000)
	if err := storage.MsgInsert(ctx, row.ID, "assistant", map[string]any{"role": "assistant", "content": oversized}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.MsgInsert(ctx, row.ID, "user", map[string]any{"role": "user", "content": "最近的问题：nginx 502 如何修复"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.MsgInsert(ctx, row.ID, "assistant", map[string]any{"role": "assistant", "content": "最近的回复：正在排查"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func TestDurableOversizedSingleMessageCanaryReachesSummary(t *testing.T) {
	const canary = "canary-cmd-9 systemctl status nginx"
	chat := &compactionModel{generate: func(_ context.Context, messages []*schema.Message) (*schema.Message, error) {
		var facts []string
		for _, message := range messages {
			if strings.Contains(message.Content, canary) {
				facts = append(facts, canary)
			}
		}
		return schema.AssistantMessage("摘要："+strings.Join(facts, "；"), nil), nil
	}}
	runner, storage := compactionRunner(t, chat, 2000)
	conversationID := seedOversizedSingleMessage(t, storage)
	stream := &SliceStream{}
	if _, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream)); err != nil {
		t.Fatal(err)
	}
	context, _ := requireCompactionRunCompleted(t, stream, chat)
	generateInputs := chat.snapshotGenerateInputs()
	if len(generateInputs) < 2 {
		t.Fatalf("oversized message was not segmented: %d Generate calls", len(generateInputs))
	}
	var summarizerSeen strings.Builder
	for _, input := range generateInputs {
		if estimatedMessages(input) > 2000*3 {
			t.Fatalf("summary input exceeds model budget: %d bytes", estimatedMessages(input))
		}
		summarizerSeen.WriteString(flattenMessages(input))
	}
	if !strings.Contains(summarizerSeen.String(), canary) {
		t.Fatalf("offset canary never reached the summarizer:\n%s", summarizerSeen.String())
	}
	if !strings.Contains(context, canary) {
		t.Fatalf("offset canary missing from final model context:\n%s", context)
	}
}

func TestSummaryUnitsSegmentOversizedFields(t *testing.T) {
	t.Parallel()
	const limit = 2488
	content := strings.Repeat("y", 3000) + "canary-cmd-9 systemctl status nginx" + strings.Repeat("y", 1000)
	segments := summaryUnitSegments([]*schema.Message{schema.AssistantMessage(content, nil)}, limit)
	if len(segments) < 2 {
		t.Fatalf("oversized content was not segmented: %d", len(segments))
	}
	var joined strings.Builder
	for _, segment := range segments {
		if estimatedMessages([]*schema.Message{segment}) > limit {
			t.Fatalf("segment exceeds chunk limit: %d", estimatedMessages([]*schema.Message{segment}))
		}
		joined.WriteString(segment.Content)
	}
	if !strings.Contains(joined.String(), "canary-cmd-9 systemctl status nginx") {
		t.Fatal("segmentation lost the offset canary")
	}
	if got, want := strings.Count(joined.String(), "y"), strings.Count(content, "y"); got != want {
		t.Fatalf("segmentation dropped content beyond the first chunk: %d of %d", got, want)
	}

	call := namedToolCall("c1", "write_file", `{"path":"/tmp/a","content":"`+strings.Repeat("z", 2800)+`canary-arg-7 tail fact`+strings.Repeat("z", 200)+`"}`)
	segments = summaryUnitSegments([]*schema.Message{schema.AssistantMessage("", []schema.ToolCall{call})}, limit)
	var callText strings.Builder
	for _, segment := range segments {
		if estimatedMessages([]*schema.Message{segment}) > limit {
			t.Fatalf("tool-call segment exceeds chunk limit: %d", estimatedMessages([]*schema.Message{segment}))
		}
		callText.WriteString(segment.Content)
	}
	if !strings.Contains(callText.String(), "canary-arg-7 tail fact") {
		t.Fatal("tool call arguments were truncated instead of segmented")
	}

	small := schema.UserMessage("短消息")
	chunks := chunkMessagesForSummary([]*schema.Message{small}, limit)
	if len(chunks) != 1 || len(chunks[0]) != 1 || chunks[0][0] != small {
		t.Fatal("small message must pass through unchanged")
	}
}

func validateSummaryToolPairing(messages []*schema.Message) error {
	calls := map[string]bool{}
	for _, message := range messages {
		if message.Role == schema.Assistant {
			for _, call := range message.ToolCalls {
				calls[call.ID] = true
			}
		}
		if message.Role == schema.Tool && !calls[message.ToolCallID] {
			return fmt.Errorf("tool message %s has no matching tool call", message.ToolCallID)
		}
	}
	return nil
}

func TestMergeSummariesSegmentsLongSegment(t *testing.T) {
	t.Parallel()
	const canary = "canary-merge-tail-4 关键命令"
	long := strings.Repeat("s", 2700) + canary + strings.Repeat("s", 60)
	chat := &compactionModel{generate: func(_ context.Context, messages []*schema.Message) (*schema.Message, error) {
		var facts []string
		for _, message := range messages {
			if strings.Contains(message.Content, canary) {
				facts = append(facts, canary)
			}
		}
		return schema.AssistantMessage("合并摘要："+strings.Join(facts, "；"), nil), nil
	}}
	handler := newCompactionHandler(chat, 2000, nil)
	summary, err := handler.mergeSummaries(context.Background(), []string{long, strings.Repeat("t", 400)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, canary) {
		t.Fatalf("merge lost the tail canary: %q", summary)
	}
	var seen strings.Builder
	for _, input := range chat.snapshotGenerateInputs() {
		if estimatedMessages(input) > 3000 {
			t.Fatalf("merge input exceeds chunk budget: %d", estimatedMessages(input))
		}
		seen.WriteString(flattenMessages(input))
	}
	if !strings.Contains(seen.String(), canary) {
		t.Fatal("tail canary never entered a merge input")
	}
}

func TestSummarizeAllKeepsToolPairing(t *testing.T) {
	t.Parallel()
	chat := &compactionModel{generate: func(_ context.Context, messages []*schema.Message) (*schema.Message, error) {
		if err := validateSummaryToolPairing(messages); err != nil {
			t.Errorf("invalid summary input: %v", err)
		}
		var facts []string
		for _, message := range messages {
			for _, canary := range []string{"canary-arg-tail-5", "canary-tool-result-3", "canary-pair-result-8"} {
				if strings.Contains(message.Content, canary) {
					facts = append(facts, canary)
				}
			}
		}
		return schema.AssistantMessage("摘要："+strings.Join(facts, "；"), nil), nil
	}}
	handler := newCompactionHandler(chat, 2000, nil)
	oversizedCall := namedToolCall("c1", "write_file", `{"path":"/tmp/a","content":"`+strings.Repeat("z", 2800)+`canary-arg-tail-5`+strings.Repeat("z", 100)+`"}`)
	pairCall := namedToolCall("c2", "read_file", `{"path":"/tmp/b"}`)
	messages := []*schema.Message{
		schema.UserMessage("用户要求写文件 " + strings.Repeat("x", 200)),
		schema.AssistantMessage("", []schema.ToolCall{oversizedCall}),
		schema.ToolMessage("写入结果 canary-tool-result-3 成功 "+strings.Repeat("t", 100), "c1"),
		schema.UserMessage("中间填充 " + strings.Repeat("m", 2200)),
		schema.AssistantMessage("", []schema.ToolCall{pairCall}),
		schema.ToolMessage("读取结果 canary-pair-result-8 成功", "c2"),
		schema.UserMessage("收尾问题 " + strings.Repeat("y", 300)),
		schema.AssistantMessage("收尾回复 "+strings.Repeat("w", 200), nil),
	}
	summary, err := handler.summarizeAll(context.Background(), messages)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range []string{"canary-arg-tail-5", "canary-tool-result-3", "canary-pair-result-8"} {
		if !strings.Contains(summary, canary) {
			t.Fatalf("canary %q missing from derived summary: %s", canary, summary)
		}
	}
	paired := false
	for _, input := range chat.snapshotGenerateInputs() {
		for index, message := range input {
			if message.Role == schema.Tool && message.ToolCallID == "c2" && index > 0 && input[index-1].Role == schema.Assistant && len(input[index-1].ToolCalls) == 1 && input[index-1].ToolCalls[0].ID == "c2" {
				paired = true
			}
		}
	}
	if !paired {
		t.Fatal("small assistant/tool pair was split across chunks")
	}
}

func TestSummarizeAllProjectsToolResultsBeforeSegmentation(t *testing.T) {
	t.Parallel()
	chat := &compactionModel{generate: func(_ context.Context, _ []*schema.Message) (*schema.Message, error) {
		return schema.AssistantMessage("摘要：保留用户数据", nil), nil
	}}
	handler := newCompactionHandler(chat, 64, nil)
	content := `{"ok":false,"text":"等待超时，最近输出：\n用户最近输出` + strings.Repeat("数据", 1000) + `","exitCode":1,"truncated":false}`
	message := schema.ToolMessage(content, "orphan")
	message.ToolName = "wait_for"
	if _, err := handler.summarizeAll(context.Background(), []*schema.Message{message}); err != nil {
		t.Fatal(err)
	}
	inputs := chat.snapshotGenerateInputs()
	if len(inputs) < 2 {
		t.Fatalf("oversized tool result was not segmented: %d inputs", len(inputs))
	}
	projectedSeen := false
	userDataSeen := false
	for _, input := range inputs {
		flattened := flattenMessages(input)
		if strings.Contains(flattened, "等待超时，最近输出") {
			t.Fatalf("Chinese machine header reached summary input: %s", flattened)
		}
		if strings.Contains(flattened, "wait timed out, recent output:") {
			projectedSeen = true
		}
		if strings.Contains(flattened, "用户最近输出") {
			userDataSeen = true
		}
	}
	if !projectedSeen || !userDataSeen {
		t.Fatalf("projection evidence missing: English header=%v user data=%v", projectedSeen, userDataSeen)
	}
	if message.Content != content {
		t.Fatalf("compaction mutated the original tool message: %s", message.Content)
	}
}

func compactionUsageMessage(content string, prompt, completion int, callID string) *schema.Message {
	message := assistantWithUsage(content, prompt, completion)
	message.ResponseMeta.Usage.PromptTokenDetails.CachedTokens = prompt / 10
	message.Extra = map[string]any{
		provider.MessageExtraCallID:        callID,
		provider.MessageExtraCacheCreation: uint64(completion / 2),
	}
	return message
}

func TestRunAggregatesSummaryAndMergeUsage(t *testing.T) {
	for _, test := range []struct {
		name       string
		mergeErr   bool
		unknownErr bool
	}{
		{name: "success"},
		{name: "partial merge failure", mergeErr: true},
		{name: "unknown failure", unknownErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var summaryCalls, mergeCalls, knownSummaryCalls int
			var summaryPrompt, summaryCompletion, summaryCached, summaryCacheCreation int
			chat := &compactionModel{}
			chat.generate = func(_ context.Context, messages []*schema.Message) (*schema.Message, error) {
				summaryCalls++
				time.Sleep(5 * time.Millisecond)
				if test.unknownErr {
					return nil, errors.New("summary usage unavailable")
				}
				merging := len(messages) == 2 && strings.HasPrefix(messages[1].Content, summaryMergeInstruction())
				content := strings.Repeat("s", 1600)
				prompt, completion := 100+summaryCalls, 10+summaryCalls
				if merging {
					mergeCalls++
					content = "合并摘要"
					prompt, completion = 300+mergeCalls, 30+mergeCalls
				}
				callID := fmt.Sprintf("provider-summary-%d", summaryCalls)
				if summaryCalls == 1 {
					callID = ""
				}
				response := compactionUsageMessage(content, prompt, completion, callID)
				knownSummaryCalls++
				summaryPrompt += prompt
				summaryCompletion += completion
				summaryCached += prompt / 10
				summaryCacheCreation += completion / 2
				if merging && test.mergeErr {
					return response, errors.New("merge failed after usage")
				}
				return response, nil
			}
			chat.stream = func(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
				return schema.StreamReaderFromArray([]*schema.Message{compactionUsageMessage("完成", 40, 7, "provider-main")}), nil
			}
			runner, storage := sceneRunner(t, chat, func(config *Config) {
				config.Model = func(context.Context) (model.BaseChatModel, uint64, error) { return chat, 2000, nil }
			})
			conversationID := seedLongHistory(t, storage)
			stream := &SliceStream{}
			response, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream))
			if err != nil {
				t.Fatal(err)
			}
			events := waitClosed(t, stream)
			if done, failed := terminalCounts(events); done != 1 || failed != 0 {
				t.Fatalf("terminal counts done=%d failed=%d events=%+v", done, failed, events)
			}
			if !test.unknownErr && mergeCalls == 0 {
				t.Fatal("merge summary path was not exercised")
			}

			row, err := storage.RunGet(context.Background(), response.JobID)
			if err != nil {
				t.Fatal(err)
			}
			wantPrompt := int64(40 + summaryPrompt)
			wantCompletion := int64(7 + summaryCompletion)
			wantCacheCreation := int64(3 + summaryCacheCreation)
			if row.TokensIn != wantPrompt || row.TokensOut != wantCompletion || row.CacheCreationTokens != wantCacheCreation {
				t.Fatalf("run usage = %+v, want tokens %d/%d cache %d; summary calls=%d merge calls=%d", row, wantPrompt, wantCompletion, wantCacheCreation, summaryCalls, mergeCalls)
			}

			seenCallIDs := map[string]bool{}
			var summaryEvents, mainEvents int
			var eventPrompt, eventCompletion, eventCached int64
			var summaryLatency bool
			for _, event := range events {
				if event.Type == "done" && (event.TokensIn != uint64(wantPrompt) || event.TokensOut != uint64(wantCompletion)) {
					t.Fatalf("done duplicated or dropped usage: %+v", event)
				}
				if event.Type != "usage" {
					continue
				}
				if event.CallID == "" || seenCallIDs[event.CallID] {
					t.Fatalf("usage call ID is empty or duplicated: %+v", event)
				}
				seenCallIDs[event.CallID] = true
				eventPrompt += int64(event.PromptTokens)
				eventCompletion += int64(event.CompletionTokens)
				eventCached += int64(event.CachedTokens)
				encoded, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				var payload struct{ Channel string }
				if err := json.Unmarshal(encoded, &payload); err != nil {
					t.Fatal(err)
				}
				switch payload.Channel {
				case "summary":
					summaryEvents++
					summaryLatency = summaryLatency || event.LatencyMS > 0
				case "main":
					mainEvents++
				default:
					t.Fatalf("usage event has unknown channel: %+v", event)
				}
			}
			if summaryEvents != knownSummaryCalls || mainEvents != 1 {
				t.Fatalf("usage events summary=%d want %d, main=%d; all events=%+v", summaryEvents, knownSummaryCalls, mainEvents, events)
			}
			if knownSummaryCalls > 0 && !summaryLatency {
				t.Fatal("summary usage did not retain Generate latency")
			}
			if eventPrompt != wantPrompt || eventCompletion != wantCompletion || eventCached != int64(4+summaryCached) {
				t.Fatalf("event usage = %d/%d cached %d, want %d/%d cached %d", eventPrompt, eventCompletion, eventCached, wantPrompt, wantCompletion, 4+summaryCached)
			}
		})
	}
}

func TestInitializeFailureKeepsSummaryUsage(t *testing.T) {
	var summaryCalls, prompt, completion, cacheCreation int
	chat := &compactionModel{}
	chat.generate = func(context.Context, []*schema.Message) (*schema.Message, error) {
		summaryCalls++
		time.Sleep(5 * time.Millisecond)
		callPrompt, callCompletion := 100+summaryCalls, 10+summaryCalls
		prompt += callPrompt
		completion += callCompletion
		cacheCreation += callCompletion / 2
		return compactionUsageMessage("摘要", callPrompt, callCompletion, "summary-init-failure"), nil
	}
	chat.stream = func(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
		return nil, errors.New("main model must not be called")
	}
	runner, storage := sceneRunner(t, chat, func(config *Config) {
		config.Model = func(context.Context) (model.BaseChatModel, uint64, error) { return chat, 2000, nil }
		config.Subagents = &tools.SubagentConfig{}
	})
	conversationID := seedLongHistory(t, storage)
	stream := &SliceStream{}
	response, err := runner.Start(context.Background(), ChatArgs{ConversationID: conversationID, Message: "继续", Scope: tools.Scope{SessionID: "session"}}, StaticStream(stream))
	if err != nil {
		t.Fatal(err)
	}
	events := waitClosed(t, stream)
	if done, failed := terminalCounts(events); done != 0 || failed != 1 {
		t.Fatalf("terminal counts done=%d failed=%d events=%+v", done, failed, events)
	}
	if summaryCalls == 0 {
		t.Fatal("initialization failure happened before summary usage was exercised")
	}
	row, err := storage.RunGet(context.Background(), response.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if row.TokensIn != int64(prompt) || row.TokensOut != int64(completion) || row.CacheCreationTokens != int64(cacheCreation) || row.LatencyMS <= 0 {
		t.Fatalf("initialization failure dropped summary usage: row=%+v, want %d/%d cache %d with latency", row, prompt, completion, cacheCreation)
	}
}
