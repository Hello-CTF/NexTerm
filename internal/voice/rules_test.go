package voice

import "testing"

func TestRuleCleanupDeletesFillersStuttersAndRepairs(t *testing.T) {
	cases := map[string]string{
		"嗯，帮我看一下日志":                           "帮我看一下日志",
		"呃 那个，就是 把端口改一下":                      "就是 把端口改一下",
		"三点开会，不对，三点半开会":                       "三点半开会",
		"把副本改成三个，不对，五个":                       "把副本改成五个",
		"use main, no wait, use develop":      "use develop",
		"um so uh run the the tests":          "so run the tests",
		"I I think we should merge":           "I think we should merge",
		"我我觉得这个这个方案可以":                        "我觉得这个方案可以",
		"Hmm, okay.":                          "okay.",
		"um.":                                 "um.",
		"run tests, sorry, I mean the linter": "run tests, sorry, I mean the linter",
	}
	for input, want := range cases {
		if got := RuleCleanup(input); got != want {
			t.Errorf("RuleCleanup(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRuleCleanupKeepsMeaning(t *testing.T) {
	keep := []string{
		"那个文件在哪里",                      // 那个 as a demonstrative
		"好啊，就这么办",                      // 啊 as a sentence particle
		"不要删，不对，要删",                    // the repair would delete a negation
		"周二开会，不对，周三",                   // no shared frame: ambiguous, left to the speaker
		"that that is fine",            // a doubled word that can be grammatical
		"echo hello hello",             // a repeated argument
		"deploy to staging, I mean it", // a cue without a repeated frame
	}
	for _, text := range keep {
		if got := RuleCleanup(text); got != text {
			t.Errorf("RuleCleanup(%q) = %q, want it unchanged", text, got)
		}
	}
}
