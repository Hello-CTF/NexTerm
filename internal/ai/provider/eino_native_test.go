package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

func TestNativeGenerateHonorsOverrideToolsFallbackAndMetadata(t *testing.T) {
	provider := &fakeProvider{steps: []fakeStep{errorStep(http.StatusTooManyRequests), blockStep("served-backup", "ok")}}
	client := newFakeClient(t, provider, Config{Model: "primary", FallbackModel: "backup"}, 0, nil, nil)
	base, err := client.ChatModel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	chatModel, err := base.WithTools([]*schema.ToolInfo{{Name: "write", Desc: "write a file"}})
	if err != nil {
		t.Fatal(err)
	}
	message, err := chatModel.Generate(context.Background(), []*schema.Message{{Role: schema.RoleType("user"), Content: "hi"}}, model.WithModel("override"))
	if err != nil {
		t.Fatal(err)
	}
	requests := provider.Requests()
	if !reflect.DeepEqual(requestModels(requests), []string{"override", "backup"}) || requests[1].toolCount != 1 {
		t.Fatalf("native requests = %+v", requests)
	}
	if message.Content != "ok" {
		t.Fatalf("native message = %+v", message)
	}
	if extraString(message.Extra, MessageExtraRunID) == "" || extraString(message.Extra, MessageExtraCallID) == "" ||
		extraString(message.Extra, MessageExtraServingModel) != "served-backup" || extraUint64(message.Extra, MessageExtraContextWindow) != 1000 {
		t.Fatalf("native metadata = %+v", message.Extra)
	}
}

func TestNativeStreamHonorsOverrideToolsFallbackAndMetadata(t *testing.T) {
	provider := &fakeProvider{steps: []fakeStep{errorStep(http.StatusInternalServerError), streamStep("served-backup", "stream-ok")}}
	client := newFakeClient(t, provider, Config{Model: "primary", FallbackModel: "backup", Stream: true}, 0, nil, nil)
	base, err := client.ChatModel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	chatModel, err := base.WithTools([]*schema.ToolInfo{{Name: "write"}})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := chatModel.Stream(context.Background(), []*schema.Message{{Role: schema.RoleType("user"), Content: "hi"}}, model.WithModel("override"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var messages []*schema.Message
	for {
		message, err := reader.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if len(messages) == 0 || messages[0].Content != "stream-ok" {
		t.Fatalf("native stream messages = %+v", messages)
	}
	runID := extraString(messages[0].Extra, MessageExtraRunID)
	callID := extraString(messages[0].Extra, MessageExtraCallID)
	servingModel := extraString(messages[0].Extra, MessageExtraServingModel)
	contextWindow := extraUint64(messages[0].Extra, MessageExtraContextWindow)
	for _, message := range messages[1:] {
		// String extras are concatenated by schema.ConcatMessages, so only the
		// first frame may carry them.
		if extraString(message.Extra, MessageExtraRunID) != "" || extraString(message.Extra, MessageExtraCallID) != "" ||
			extraString(message.Extra, MessageExtraServingModel) != "" || extraUint64(message.Extra, MessageExtraContextWindow) != contextWindow {
			t.Fatalf("later frame metadata = %+v", message.Extra)
		}
	}
	if merged, err := schema.ConcatMessages(messages); err != nil ||
		extraString(merged.Extra, MessageExtraRunID) != runID || extraString(merged.Extra, MessageExtraCallID) != callID ||
		extraString(merged.Extra, MessageExtraServingModel) != servingModel {
		t.Fatalf("merged metadata = %+v err=%v", merged, err)
	}
	if runID == "" || callID == "" || servingModel != "served-backup" || contextWindow != 1000 {
		t.Fatalf("stream metadata = %s/%s/%s/%d", runID, callID, servingModel, contextWindow)
	}
	requests := provider.Requests()
	if !reflect.DeepEqual(requestModels(requests), []string{"override", "backup"}) || !requests[1].stream || requests[1].toolCount != 1 {
		t.Fatalf("native stream requests = %+v", requests)
	}
}

func TestNativeStreamDoesNotReplayAfterFirstFrame(t *testing.T) {
	provider := &fakeProvider{steps: []fakeStep{{
		status: http.StatusOK,
		body:   "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\ndata: invalid\n\n",
	}, streamStep("backup", "must-not-run")}}
	client := newFakeClient(t, provider, Config{Model: "primary", FallbackModel: "backup", Stream: true}, 3, nil, nil)
	chatModel, err := client.ChatModel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reader, err := chatModel.Stream(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var contents []string
	for {
		message, recvErr := reader.Recv()
		if errors.Is(recvErr, io.EOF) {
			t.Fatal("stream ended without the provider error")
		}
		if recvErr != nil {
			break
		}
		contents = append(contents, message.Content)
	}
	if !reflect.DeepEqual(contents, []string{"partial"}) {
		t.Fatalf("replayed native frames = %v", contents)
	}
	if got := requestModels(provider.Requests()); !reflect.DeepEqual(got, []string{"primary"}) {
		t.Fatalf("post-frame native requests = %v", got)
	}
}

func nativeProjectionInput() []*schema.Message {
	content := `{"ok":true,"text":"无表","modelText":"no tables","exitCode":0,"truncated":false,"custom":{"label":"保留"}}`
	return []*schema.Message{
		schema.UserMessage("用户数据保持中文"),
		schema.AssistantMessage("", []schema.ToolCall{{ID: "call-1", Type: "function", Function: schema.FunctionCall{Name: "db_list_tables", Arguments: `{}`}}}),
		schema.ToolMessage(content, "call-1"),
		schema.AssistantMessage("模型中文回答保持不变", nil),
	}
}

func requireNativeProjectionRequests(t *testing.T, requests []recordedRequest) {
	t.Helper()
	if len(requests) == 0 {
		t.Fatal("no native requests captured")
	}
	for index, request := range requests {
		if len(request.messages) != 4 {
			t.Fatalf("request %d messages = %+v", index, request.messages)
		}
		if got := string(request.messages[0]["content"]); got != `"用户数据保持中文"` {
			t.Errorf("request %d user content = %s", index, got)
		}
		if got := string(request.messages[3]["content"]); got != `"模型中文回答保持不变"` {
			t.Errorf("request %d assistant content = %s", index, got)
		}
		var content string
		if err := json.Unmarshal(request.messages[2]["content"], &content); err != nil {
			t.Fatalf("request %d tool content: %v", index, err)
		}
		var envelope map[string]any
		if err := json.Unmarshal([]byte(content), &envelope); err != nil {
			t.Fatalf("request %d tool envelope: %v", index, err)
		}
		if envelope["text"] != "no tables" {
			t.Errorf("request %d model text = %v", index, envelope["text"])
		}
		if _, exists := envelope["modelText"]; exists {
			t.Errorf("request %d leaked modelText: %+v", index, envelope)
		}
		custom, _ := envelope["custom"].(map[string]any)
		if custom["label"] != "保留" {
			t.Errorf("request %d unknown metadata = %+v", index, envelope["custom"])
		}
	}
}

func TestNativeGenerateProjectsBeforeRetryAndFallback(t *testing.T) {
	provider := &fakeProvider{steps: []fakeStep{
		errorStep(http.StatusInternalServerError), errorStep(http.StatusTooManyRequests),
		errorStep(http.StatusInternalServerError), blockStep("backup", "ok"),
	}}
	client := newFakeClient(t, provider, Config{Model: "primary", FallbackModel: "backup"}, 1, nil, nil)
	chatModel, err := client.ChatModel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	input := nativeProjectionInput()
	original := input[2].Content
	if _, err := chatModel.Generate(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	requests := provider.Requests()
	if len(requests) != 4 {
		t.Fatalf("native requests = %d, want retry and fallback total 4", len(requests))
	}
	requireNativeProjectionRequests(t, requests)
	if input[2].Content != original {
		t.Fatalf("runNative mutated its input: %s", input[2].Content)
	}
}

func TestNativeStreamProjectsBeforeFallback(t *testing.T) {
	provider := &fakeProvider{steps: []fakeStep{errorStep(http.StatusInternalServerError), streamStep("backup", "ok")}}
	client := newFakeClient(t, provider, Config{Model: "primary", FallbackModel: "backup", Stream: true}, 0, nil, nil)
	chatModel, err := client.ChatModel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	input := nativeProjectionInput()
	original := input[2].Content
	reader, err := chatModel.Stream(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for {
		_, err := reader.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	requireNativeProjectionRequests(t, provider.Requests())
	if input[2].Content != original {
		t.Fatalf("runNative mutated its input: %s", input[2].Content)
	}
}

func TestProjectModelMessagesIsCloneAndIdempotent(t *testing.T) {
	input := nativeProjectionInput()
	original := input[2].Content
	first := ProjectModelMessages(input)
	second := ProjectModelMessages(first)
	if first[2] == input[2] || first[0] == input[0] {
		t.Fatal("projection reused input message pointers")
	}
	if input[2].Content != original {
		t.Fatalf("projection mutated source content: %s", input[2].Content)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("projection is not idempotent:\nfirst=%+v\nsecond=%+v", first, second)
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(second[2].Content), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["text"] != "no tables" {
		t.Fatalf("projected text = %v", envelope["text"])
	}
	if _, exists := envelope["modelText"]; exists {
		t.Fatalf("modelText leaked: %+v", envelope)
	}
}

func TestModelProjectionPassesSourceTextThrough(t *testing.T) {
	tests := []struct {
		name string
		view modelResultView
	}{
		{name: "file content", view: modelResultView{Tool: "read_file", OK: true, Text: "没有资产\n用户中文"}},
		{name: "empty table text", view: modelResultView{Tool: "db_list_tables", OK: true, Text: "No tables"}},
		{name: "empty search text", view: modelResultView{Tool: "search_files", OK: true, Text: "No match"}},
		{name: "docker output", view: modelResultView{Tool: "docker_exec", OK: true, Text: "(no output)"}},
		{name: "subagent answer", view: modelResultView{Tool: "spawn_subagent", OK: true, Text: "没有资产\n子代理中文答案"}},
		{name: "failed done summary", view: modelResultView{Tool: "done", OK: false, Text: "没有资产\n失败摘要"}},
		{name: "panic", view: modelResultView{Tool: "spawn_subagent", Text: "Tool spawn_subagent crashed during execution: 没有资产", Panic: true}},
		{name: "truncated output", view: modelResultView{Tool: "search_files", OK: true, Text: "用户数据\n[output truncated]", Truncated: true}},
		{name: "audit suffix", view: modelResultView{Tool: "exec_commands", OK: true, Text: "$ printf 用户数据\n[audit write failed: 用户数据]"}},
		{name: "built-in asset name", view: modelResultView{Tool: "list_assets", Text: "The built-in asset \"This device\" does not accept sync writes (each device has an independent identity)"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := projectModelResult(test.view)
			if got != test.view.Text {
				t.Fatalf("projection = %q, want %q", got, test.view.Text)
			}
			test.view.Text = got
			if second := projectModelResult(test.view); second != got {
				t.Fatalf("second projection = %q, want %q", second, got)
			}
		})
	}
}

func TestModelProjectionPrefersModelText(t *testing.T) {
	view := modelResultView{Tool: "docker_exec", OK: true, Text: "Docker 输出中文\n[audit write failed: 用户详情]", ModelText: "Docker 输出中文"}
	if got := projectModelResult(view); got != view.ModelText {
		t.Fatalf("projection = %q, want model text %q", got, view.ModelText)
	}
}

func TestProjectModelErrorTextKeepsTheError(t *testing.T) {
	const text = "The connection was closed: the database service has shut down. Reconnect. 用户「数据」"
	if got := ProjectModelErrorText(text); got != text {
		t.Fatalf("error projection = %q, want %q", got, text)
	}
	if got := ProjectModelOutput("db_query", false, text, true, true); got != text {
		t.Fatalf("output projection = %q, want %q", got, text)
	}
}

func TestProjectModelMessagesKeepsEnvelopeFields(t *testing.T) {
	messages := []*schema.Message{
		schema.ToolMessage(`{"ok":false,"text":"Tool spawn_subagent crashed during execution: 没有资产","exitCode":1,"truncated":false,"panic":true}`, "panic"),
		schema.ToolMessage(`{"ok":true,"text":"用户数据\n[output truncated]","exitCode":0,"truncated":true}`, "truncated"),
	}
	for _, message := range messages {
		message.ToolName = "spawn_subagent"
	}
	originals := []string{messages[0].Content, messages[1].Content}
	first := ProjectModelMessages(messages)
	second := ProjectModelMessages(first)
	for index := range messages {
		if messages[index].Content != originals[index] {
			t.Fatalf("message %d source changed: %s", index, messages[index].Content)
		}
		var want, got map[string]any
		if err := json.Unmarshal([]byte(originals[index]), &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(first[index].Content), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("message %d envelope = %+v, want %+v", index, got, want)
		}
		if second[index].Content != first[index].Content {
			t.Fatalf("message %d second projection changed:\nfirst=%s\nsecond=%s", index, first[index].Content, second[index].Content)
		}
	}
}

func TestProjectModelMessagesUsesModelTextOfCallIDMatchedResult(t *testing.T) {
	input := []*schema.Message{
		schema.AssistantMessage("", []schema.ToolCall{{ID: "call-1", Function: schema.FunctionCall{Name: "read_file", Arguments: `{}`}}}),
		schema.ToolMessage(`{"ok":true,"text":"没有资产","modelText":"model view","exitCode":0,"truncated":false}`, "call-1"),
	}
	projected := ProjectModelMessages(input)
	var envelope map[string]any
	if err := json.Unmarshal([]byte(projected[1].Content), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["text"] != "model view" {
		t.Fatalf("model text was not used: %+v", envelope)
	}
	if _, exists := envelope["modelText"]; exists {
		t.Fatalf("modelText leaked: %+v", envelope)
	}
}

func TestProjectModelMessagesLeavesUnrecognizedJSONUntouched(t *testing.T) {
	const content = `{"text":"没有资产","custom":"用户中文"}`
	message := schema.ToolMessage(content, "call-1")
	projected := ProjectModelMessages([]*schema.Message{message})
	if projected[0].Content != content {
		t.Fatalf("unrecognized JSON changed: %s", projected[0].Content)
	}
}
