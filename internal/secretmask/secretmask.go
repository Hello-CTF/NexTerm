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
	// accept, if set, has the last word on a match. rest is the text after it.
	accept func(credential, rest string) bool
}

// start is a word boundary, or what hides one because it ends in a letter, a digit or an underscore: an escape as in
// JSON, a percent escape, a colour code (written out or not), a name joined with an underscore.
const start = `(\b|_|\\[nrt]|\\u[0-9A-Fa-f]{4}|\\x[0-9A-Fa-f]{2}|%[0-9A-Fa-f]{2}|\[[0-9;]*m)`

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
	// A password may hold slashes before its first @, but not ://, which starts another URL, and further @ as long as
	// the rest looks like one word.
	{prefixes: []string{"://"},
		pattern: regexp.MustCompile("([A-Za-z][A-Za-z0-9+.-]*://[^\\s/:@'\"`[]*:)((?:[^\\s/@\":]/*|:/?)+(?:@[^\\s/@\",;<>()]+)*)@"), accept: password},
}

// port matches what follows the host of a URL without a password, up to an @ that belongs to something else.
var port = regexp.MustCompile("^(?:[0-9]{1,5}[/,;?#)|<>'`\\]\\\\]|(?:[$<{%]|(?i:port))[^/]*/)")

// digest is what follows the @ of an image: docker://nginx:1.29@sha256:... With a password before the image, as in
// docker://user:password@nginx:1.29@sha256:..., the match holds an @ of its own.
var digest = regexp.MustCompile("^@sha(?:256|512):[0-9a-f]{32}")

func password(credential, rest string) bool {
	return !port.MatchString(credential) && (strings.Contains(credential, "@") || !digest.MatchString(rest))
}

// randomKey tells a key from a name such as sk-learn-model-server-deployment.
func randomKey(credential, _ string) bool {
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
	keyBegin  = regexp.MustCompile(`-----BEGIN[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----`)
	keyEnd    = regexp.MustCompile(`-----END[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----`)
	keyHeader = regexp.MustCompile(`^(?:Proc-Type|DEK-Info|Version|Comment): [^\n\\]*`)
)

// maxKeyBytes bounds the search for the end of a key: text between a BEGIN line and an END line far below it need
// not be a key. Longer keys are recognized by their lines.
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
		} else {
			end = keyLines(text[strings.LastIndexByte(text[:at[0]], '\n')+1:at[0]], rest)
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

const (
	base64Chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	// minKeyLine is the length from which a line of base64 alone counts as part of a key.
	minKeyLine = 20
)

// keyLines returns the length of the key that text starts with, after its BEGIN line, or 0. Whatever follows the
// last line of the key is not part of it. lead is what a log wrote before the BEGIN line, and so before the others.
func keyLines(lead, text string) (end int) {
	lead = strings.TrimSpace(lead)
	for at := 0; ; {
		gap := lineBreaks(text[at:])
		if gap == 0 {
			return end
		}
		at += gap
		if n := leadLength(lead, text[at:]); n > 0 {
			at += n
			at += len(text[at:]) - len(strings.TrimLeft(text[at:], " \t"))
		}
		if found := keyEnd.FindStringIndex(text[at:min(len(text), at+200)]); end > 0 && found != nil && found[0] == 0 {
			return at + found[1]
		}
		if header := keyHeader.FindString(text[at:min(len(text), at+200)]); header != "" {
			at += len(header)
			continue
		}
		body := len(text[at:]) - len(strings.TrimLeft(text[at:], base64Chars))
		line := body + len(text[at+body:]) - len(strings.TrimLeft(text[at+body:], "="))
		if after := text[at+line:]; after != "" && !strings.ContainsRune(" \t\r\n\\\"'`,;<)}", rune(after[0])) {
			return end
		}
		if body < minKeyLine && line > 0 && (end == 0 || !lastKeyLine(text[at:at+line])) {
			return end
		}
		at += line
		if line > 0 {
			end = at
		}
	}
}

// lineBreaks returns the length of the white space text starts with, escaped any number of times or not at all.
func lineBreaks(text string) int {
	at := 0
	for at < len(text) {
		if strings.IndexByte(" \t\r\n", text[at]) >= 0 {
			at++
			continue
		}
		slashes := len(text[at:]) - len(strings.TrimLeft(text[at:], `\`))
		if slashes == 0 || at+slashes == len(text) || strings.IndexByte("nrt", text[at+slashes]) < 0 {
			break
		}
		at += slashes + 1
	}
	return at
}

// leadLength returns the length of lead at the start of text, where any number may stand for another: times and
// line numbers change from line to line.
func leadLength(lead, text string) int {
	at := 0
	for lead != "" {
		number, other := digits(lead), digits(text[at:])
		if (number == 0) != (other == 0) {
			return 0
		}
		if number == 0 {
			if at == len(text) || lead[0] != text[at] {
				return 0
			}
			number, other = 1, 1
		}
		lead, at = lead[number:], at+other
	}
	return at
}

func digits(text string) int { return len(text) - len(strings.TrimLeft(text, "0123456789")) }

// lastKeyLine tells the short last line of a key from a word such as Done.
func lastKeyLine(line string) bool {
	letters := strings.Trim(line, "0123456789+/=")
	return letters != "" && (len(letters) < len(line) || strings.ContainsAny(letters[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ToUpper(letters) != letters)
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
			if rule.accept != nil && !rule.accept(text[at[4]:at[5]], text[at[5]:]) {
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
