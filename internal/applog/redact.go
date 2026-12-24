package applog

import (
	"regexp"

	"github.com/Hello-CTF/NexTerm/internal/secretmask"
)

type redaction struct {
	pattern     *regexp.Regexp
	replacement string
}

var redactions = []redaction{
	// Wider than the rule of secretmask, which stops at a quote: a log line is better short of a word than of a secret.
	{regexp.MustCompile(`(?i)((?:\w+)://(?:[^:/\s@]+):)[^@\s/]+@`), "${1}***@"},
	{regexp.MustCompile(`(?i)("(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key)"\s*:\s*")(?:\\.|[^"\\])*(")`), "${1}***${2}"},
	{regexp.MustCompile(`(?i)((?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key)\s*[=:]\s*['"])[^'"]*(['"])`), "${1}***${2}"},
	{regexp.MustCompile(`(?i)((?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key)\s*[=:]\s*)\S+`), "${1}***"},
	{regexp.MustCompile(`(?i)(^|\s)(-p)\S+`), "${1}${2}***"},
	{regexp.MustCompile(`(?i)(^|\s)(--password[= ])\S+`), "${1}${2}***"},
	{regexp.MustCompile(`(?i)(-a\s+)\S+`), "${1}***"},
	{regexp.MustCompile(`(?i)(authorization\s*:\s*).*`), "${1}***"},
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9\-._~+/]+=*`), "${1}***"},
}

func RedactText(input string) string {
	input = secretmask.Text(input, "***")
	if !mayNeedRedaction(input) {
		return input
	}
	for _, rule := range redactions {
		input = rule.pattern.ReplaceAllString(input, rule.replacement)
	}
	return input
}

// mayNeedRedaction is a conservative prefilter for the rules above: every rule except the bearer rule requires
// at least one of ':', '=', '@', '-', '"' or a single quote. Only s/S and k/K have non-ASCII
// Unicode simple-fold equivalents, so (?i)bearer matches only ASCII case variants of "bearer".
func mayNeedRedaction(input string) bool {
	hasB := false
	for i := 0; i < len(input); i++ {
		switch input[i] {
		case ':', '=', '@', '-', '"', '\'':
			return true
		case 'b', 'B':
			hasB = true
		}
	}
	if !hasB {
		return false
	}
	const bearer = "bearer"
	for i := 0; i+len(bearer) <= len(input); i++ {
		if (input[i] == 'b' || input[i] == 'B') &&
			(input[i+1] == 'e' || input[i+1] == 'E') &&
			(input[i+2] == 'a' || input[i+2] == 'A') &&
			(input[i+3] == 'r' || input[i+3] == 'R') &&
			(input[i+4] == 'e' || input[i+4] == 'E') &&
			(input[i+5] == 'r' || input[i+5] == 'R') {
			return true
		}
	}
	return false
}
