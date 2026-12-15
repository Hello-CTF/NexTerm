package voice

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestContextLinesCleansTerminalOutput(t *testing.T) {
	raw := "\x1b[32muser@host\x1b[0m:~$ git status\r\n" +
		"╭──────────────╮\n" +
		"│ Claude Code  │\n" +
		"╰──────────────╯\n" +
		"\n" +
		"   main  ~/src \n" +
		"On branch main\n" +
		"On branch main\n" +
		"\x1b]0;title\x07nothing to commit\n" +
		"-----\n"
	got := ContextLines(raw)
	want := []string{"user@host:~$ git status", "Claude Code", "main ~/src", "On branch main", "nothing to commit"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %q", got)
	}
}

func TestContextLinesKeepsTheNewestWithinBounds(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	got := ContextLines(b.String())
	if len(got) != MaxContextLines || got[0] != "line 30" || got[len(got)-1] != "line 49" {
		t.Fatalf("lines = %q", got)
	}
	wide := strings.Repeat("字", 500) + "\n" + strings.Repeat("词", 500)
	lines := ContextLines(wide)
	total := 0
	for _, line := range lines {
		total += contextTokens(line)
	}
	if total > MaxContextTokens || len(lines) != 1 || !strings.HasPrefix(lines[0], "词") {
		t.Fatalf("token budget: %d tokens in %d lines", total, len(lines))
	}
	huge := ContextLines(strings.Repeat("字", MaxContextTokens*3))
	if len(huge) != 1 || contextTokens(huge[0]) > MaxContextTokens {
		t.Fatalf("oversized single line kept %d tokens", contextTokens(huge[0]))
	}
}

func TestVolcengineCorpusBudgetsHotwords(t *testing.T) {
	var terms []string
	for i := range 40 {
		terms = append(terms, "持久终端"+string(rune('A'+i%26)))
	}
	corpus := volcengineCorpus(StreamOptions{Hotwords: terms})
	var parsed struct {
		Hotwords []struct {
			Word string `json:"word"`
		} `json:"hotwords"`
	}
	if err := json.Unmarshal([]byte(corpus), &parsed); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, word := range parsed.Hotwords {
		total += contextTokens(word.Word)
	}
	if len(parsed.Hotwords) == 0 || len(parsed.Hotwords) == len(terms) || total > volcengineHotwordTokens {
		t.Fatalf("%d of %d hotwords kept, %d tokens", len(parsed.Hotwords), len(terms), total)
	}
}
