package voice

import "testing"

func TestRuleCleanupLeavesRealWordsAndDoublings(t *testing.T) {
	for _, text := range []string{
		"the bolt is 5 mm wide",
		"er is the suffix",
		"wait 5 um then retry",
		"what this is is unclear",
		"it was so so good",
		"I know that that works",
		"she had had enough",
	} {
		if got := RuleCleanup(text); got != text {
			t.Errorf("RuleCleanup(%q) = %q, want it unchanged", text, got)
		}
	}
	for input, want := range map[string]string{
		"um, run it":           "run it",
		"so uh 5 tests failed": "so 5 tests failed",
		"hmm the the build":    "the build",
	} {
		if got := RuleCleanup(input); got != want {
			t.Errorf("RuleCleanup(%q) = %q, want %q", input, got, want)
		}
	}
}
