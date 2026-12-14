package voice

import "testing"

func TestJoinSegments(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"先运行测试", "然后提交"}, "先运行测试然后提交"},
		{[]string{"run tests", "then commit"}, "run tests then commit"},
		{[]string{"运行 npm test", "然后提交"}, "运行 npm test 然后提交"},
		{[]string{"好的。", "下一步"}, "好的。下一步"},
		{[]string{"", "  a ", ""}, "a"},
	}
	for _, tc := range cases {
		if got := joinSegments(tc.in...); got != tc.want {
			t.Errorf("joinSegments(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCleanTranscript(t *testing.T) {
	in := "ls\x1b]0;evil\x07 -la\r\nnext\u2028line\u202e\u200b\tend\x9b"
	if got := CleanTranscript(in, true); got != "ls]0;evil -la\nnext\nline end" {
		t.Fatalf("with newlines = %q", got)
	}
	if got := CleanTranscript(in, false); got != "ls]0;evil -la next line end" {
		t.Fatalf("single line = %q", got)
	}
	if got := CleanTranscript("👨\u200d💻 ok", false); got != "👨\u200d💻 ok" {
		t.Fatalf("emoji joiner removed: %q", got)
	}
}

func TestNormalizeLanguage(t *testing.T) {
	for input, want := range map[string]string{"zh-CN": "zh", "EN_us": "en", "auto": "", "": "", "yue": "yue", "x1": "", "english": ""} {
		if got := normalizeLanguage(input); got != want {
			t.Errorf("normalizeLanguage(%q) = %q, want %q", input, got, want)
		}
	}
}
