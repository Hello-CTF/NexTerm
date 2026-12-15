package aicontext

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/cloudwego/eino/schema"
)

func TestRenderIncludesScreenAndStablePrompt(t *testing.T) {
	t.Parallel()
	bundle := Bundle{Session: &SessionBrief{Name: "web", Kind: "ssh"}, Screen: "visible", Tail: []string{"tail"}, Recon: "recon", Selection: "selection"}
	rendered := Render(bundle)
	for _, expected := range []string{"[Current Terminal Screen]", "visible", "[Recent Terminal Output]", "[Environment Recon Snapshot]", "[User-Selected Text]"} {
		if !strings.Contains(rendered, expected) {
			t.Errorf("missing %q in %q", expected, rendered)
		}
	}
	first, second := SystemPrompt("en"), SystemPrompt("en")
	if first != second || first == "" {
		t.Fatal("stable prompt changed or empty")
	}
}

func TestBudgetTrimmingDropsLowPriorityAndStaysValid(t *testing.T) {
	t.Parallel()
	bundle := Bundle{Screen: strings.Repeat("屏", 20000), Tail: []string{strings.Repeat("t", 30000)}, Recon: strings.Repeat("r", 30000), Selection: strings.Repeat("s", 30000)}
	TrimToBudget(&bundle)
	rendered := Render(bundle)
	if len(rendered) > BudgetBytes {
		t.Fatalf("rendered size = %d, budget = %d", len(rendered), BudgetBytes)
	}
	if !utf8.ValidString(rendered) {
		t.Fatal("invalid UTF-8 after trimming")
	}
	if bundle.Selection != "" {
		t.Fatal("selection should be dropped first")
	}
	if bundle.Screen == "" {
		t.Fatal("screen should have highest priority")
	}
}

func TestDisconnectedTriggerMatchesActualToolResult(t *testing.T) {
	prompt := SystemPrompt("")
	if !strings.Contains(prompt, `if a result says "disconnected"`) {
		t.Fatalf("system prompt lacks the disconnected trigger: %s", prompt)
	}
	const actual = "The connection was closed: the database service has shut down. Reconnect."
	message := schema.ToolMessage(`{"ok":false,"text":"`+actual+`","exitCode":1,"truncated":false}`, "call-1")
	message.ToolName = "db_query"
	projected := provider.ProjectModelMessages([]*schema.Message{message})
	var envelope map[string]any
	if err := json.Unmarshal([]byte(projected[0].Content), &envelope); err != nil {
		t.Fatal(err)
	}
	text, _ := envelope["text"].(string)
	if text != actual {
		t.Fatalf("actual disconnect projection = %v", envelope["text"])
	}
	if !strings.Contains(strings.ToLower(text), "disconnected") {
		t.Fatalf("the model-facing disconnect result does not say \"disconnected\", so the system prompt trigger never fires: %q", text)
	}
}

func TestReplyLanguageFollowsUserWithLocaleFallback(t *testing.T) {
	t.Parallel()
	for locale, language := range map[string]string{"en": "English", "ja": "Japanese", "zh-TW": "Traditional Chinese", "": "Simplified Chinese", "xx": "Simplified Chinese"} {
		prompt := SystemPrompt(locale)
		if !strings.Contains(prompt, "Reply in the language of the user's latest message") {
			t.Fatalf("locale %q: prompt does not follow the user's language: %s", locale, prompt)
		}
		if !strings.Contains(prompt, "reply in "+language+".") {
			t.Errorf("locale %q: fallback is not %s: %s", locale, language, prompt)
		}
		if !strings.Contains(PlanPrompt(locale), "reply in "+language+".") {
			t.Errorf("locale %q: plan prompt lost the fallback", locale)
		}
	}
}
