// Package secretmask replaces credentials that can be told by their form alone: tokens with a fixed prefix, private
// keys, and the password in a URL. Credentials that only their name gives away (password=...) are up to the callers.
//
// The token patterns are adapted from Betterleaks and gitleaks (MIT, see LICENSE-gitleaks). They differ in that a
// token cut off by an output limit still matches if enough of it is left, and that they need no entropy check.
package secretmask

import (
	"regexp"
	"strings"
)

type rule struct {
	// prefixes are the literals one of which starts every match; the pattern runs only where one was seen.
	prefixes []string
	// pattern has two groups: the text before the credential, which stays, and the credential.
	pattern *regexp.Regexp
	// accept, if set, has the last word on a match.
	accept func(credential string) bool
}

// start is a word boundary, or an escaped line break as in JSON, whose letter would hide the boundary.
const start = `(\b|\\[nrt])`

var rules = []rule{
	{prefixes: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"},
		pattern: regexp.MustCompile(`()((?:gh[pousr]_[0-9A-Za-z]{20,}|github_pat_\w{20,}))`)},
	{prefixes: []string{"glpat-", "gldt-", "glrt-", "glptt-", "glcbt-", "glft-", "glffct-", "glimt-", "glsoat-", "glagent-", "gloas-", "GR1348941"},
		pattern: regexp.MustCompile(start + `((?:glpat-[\w-]{15,}|gl(?:dt|rt|ptt|cbt|ft|ffct|imt|soat)-[\w-]{20,})(?:\.[0-9a-z]{1,2}(?:\.?[0-9a-z]{1,9})?\b)?|gl(?:agent|oas)-[\w-]{50,}|GR1348941[\w-]{15,})`)},
	{prefixes: []string{"AKIA", "ASIA", "ABIA", "ACCA", "A3T", "ABSK"},
		pattern: regexp.MustCompile(start + `((?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[A-Z2-7]{16}\b|ABSK[A-Za-z0-9+/]{100,}={0,2})`)},
	{prefixes: []string{"xoxa-", "xoxb-", "xoxc-", "xoxd-", "xoxe-", "xoxo-", "xoxp-", "xoxr-", "xoxs-", "xoxe.xox", "xapp-"},
		pattern: regexp.MustCompile(start + `(xox[a-eoprs]-[0-9A-Za-z%/+-]{10,}={0,2}|xoxe\.xox[bp]-\d-[0-9A-Za-z]{10,}|xapp-\d-[0-9A-Za-z-]{10,})`)},
	{prefixes: []string{"hooks.slack.com/"},
		pattern: regexp.MustCompile(`(hooks\.slack\.com/(?:services|workflows|triggers)/)([A-Za-z0-9+/]{20,})`)},
	{prefixes: []string{"AIza", "AQ.Ab8RN6"},
		pattern: regexp.MustCompile(start + `(AIza[\w-]{30,}|AQ\.Ab8RN6[\w-]{30,})`)},
	{prefixes: []string{"npm_", "hf_", "api_org_"},
		pattern: regexp.MustCompile(start + `(npm_[0-9A-Za-z]{30,}|(?:hf|api_org)_[0-9A-Za-z]{30,})`)},
	// The keys of OpenAI, Anthropic and the services that copied their form.
	{prefixes: []string{"sk-"},
		pattern: regexp.MustCompile(start + `(sk-[\w-]{20,})`), accept: randomKey},
	{prefixes: []string{"eyJ"},
		pattern: regexp.MustCompile(start + `(eyJ[\w-]{10,}\.[\w-]{10,}(?:\.[\w-]*)*)`)},
	{prefixes: []string{"://"},
		pattern: regexp.MustCompile("([A-Za-z][A-Za-z0-9+.-]*://[^\\s/:@'\"`]*:)([^\\s/@\"]+)@")},
}

// randomKey tells a key from a name such as sk-learn-model-server-deployment.
func randomKey(credential string) bool {
	upper, digit, run := false, false, 0
	for _, r := range credential[len("sk-"):] {
		run++
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= '0' && r <= '9':
			digit = true
		case r == '-' || r == '_':
			run = 0
		}
		if upper && digit || run >= 20 {
			return true
		}
	}
	return false
}

const beginKey = "-----BEGIN"

var (
	keyBegin = regexp.MustCompile(`-----BEGIN[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----`)
	keyEnd   = regexp.MustCompile(`-----END[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----`)
	// keyLines are the lines of a key whose end is missing. Whatever follows them is not part of the key.
	keyLines = regexp.MustCompile(`^(?:(?:\s|\\[nrt])+(?:(?:Proc-Type|DEK-Info|Version|Comment): [^\n\\]*|[A-Za-z0-9+/]{20,}={0,2}))+`)
)

// maxKeyBytes is more than any private key in text form takes.
const maxKeyBytes = 32 << 10

func maskPrivateKeys(text, mask string) string {
	var out strings.Builder
	for {
		at := keyBegin.FindStringIndex(text)
		if at == nil {
			break
		}
		rest := text[at[1]:]
		window := rest[:min(len(rest), maxKeyBytes)]
		if next := strings.Index(window, beginKey); next >= 0 {
			window = window[:next]
		}
		end := 0
		if found := keyEnd.FindStringIndex(window); found != nil {
			end = found[1]
		} else if found := keyLines.FindStringIndex(window); found != nil {
			end = found[1]
		}
		if end == 0 { // the line alone, for example found by grep
			out.WriteString(text[:at[1]])
		} else {
			out.WriteString(text[:at[0]] + mask)
		}
		text = rest[end:]
	}
	if out.Len() == 0 {
		return text
	}
	return out.String() + text
}

type prefix struct {
	text string
	rule uint32
}

const keyRule = 1 << 31

// byFirstByte finds all prefixes in one pass over the text, which most texts end with.
var byFirstByte = func() (table [256][]prefix) {
	table['-'] = []prefix{{beginKey, keyRule}}
	for index, rule := range rules {
		for _, text := range rule.prefixes {
			table[text[0]] = append(table[text[0]], prefix{text, 1 << index})
		}
	}
	return table
}()

func seen(text string) (found uint32) {
	for i := range len(text) {
		for _, prefix := range byFirstByte[text[i]] {
			if strings.HasPrefix(text[i:], prefix.text) {
				found |= prefix.rule
			}
		}
	}
	return found
}

// Text returns text with mask in place of every credential.
func Text(text, mask string) string {
	found := seen(text)
	if found == 0 {
		return text
	}
	if found&keyRule != 0 {
		text = maskPrivateKeys(text, mask)
	}
	for index, rule := range rules {
		if found&(1<<index) == 0 {
			continue
		}
		var out strings.Builder
		end := 0
		for _, at := range rule.pattern.FindAllStringSubmatchIndex(text, -1) {
			if rule.accept != nil && !rule.accept(text[at[4]:at[5]]) {
				continue
			}
			out.WriteString(text[end:at[4]])
			out.WriteString(mask)
			end = at[5]
		}
		if end > 0 {
			text = out.String() + text[end:]
		}
	}
	return text
}
