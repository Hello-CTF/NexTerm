package voice

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Rule-based cleanup is the fallback when the AI cleanup fails or its answer is rejected. It only deletes: filler
// sounds, immediate stutters and explicit self-corrections whose correction repeats the corrected frame. Anything
// ambiguous stays, because a wrong deletion changes what the speaker meant.

var (
	// Chinese hesitation sounds at the start of a clause, with the pause after them.
	zhHesitation = regexp.MustCompile(`(^|[，。！？；、,.!?;]\s*)(?:嗯+|呃+|额+|唔+|啊+)(?:[，、,]\s*|\s+|$)`)
	// "那个" and "就是说" as a pause at the start of a clause, only when a comma marks the pause.
	zhFillerWord = regexp.MustCompile(`(^|[，。！？；,.!?;]\s*)(?:那个|就是说|然后呢)[，,]\s*`)
	// English hesitation words that are never real words; "er" and "mm" are left alone ("5 mm", the suffix "er").
	enHesitation = regexp.MustCompile(`(?i)(^|[\s,.;!?])(?:um+|uh+|uhm+|erm+|hmm+)(?:,\s*|\s+|$|([.;!?]))`)
	// Words that are almost never doubled on purpose; "is", "so", "that" and "had" are, so they are not listed.
	enStutter = regexp.MustCompile(`(?i)\b(i|the|a|an|to|and|we|it|in|of)(?:[\s,]+)(\b\w+\b)`)
	// Chinese words that are almost never doubled on purpose.
	zhStutter = regexp.MustCompile(`(这个|那个|就是|我们|然后|我)(?:[，,\s]*)(这个|那个|就是|我们|然后|我)`)
	// A self-correction cue between two clauses.
	repairCue = regexp.MustCompile(`(?i)[，,、]\s*(?:不对|不是不是|哦不|说错了|no wait|wait no|i mean|sorry|no no)[，,、]?\s*`)
	// A Chinese quantity: numerals and a unit.
	zhQuantity   = regexp.MustCompile(`[0-9零〇一二两三四五六七八九十百千万]+(?:点半|点|个|元|块|天|号|人|张|台|件|分钟|分|秒|次|行|页|岁|小时)`)
	negationWord = regexp.MustCompile(`(?i)不|没|别|\bnot\b|\bno\b|\bnever\b|n't\b|\bdon\b`)
	extraSpaces  = regexp.MustCompile(`[ \t]{2,}`)
	spaceBeforeP = regexp.MustCompile(`\s+([,.;!?，。；！？、])`)
	doubledComma = regexp.MustCompile(`([，、,])\s*[，、,]+`)
	leadingPunct = regexp.MustCompile(`^[\s，、,;；]+`)
)

// RuleCleanup tidies a transcript without a model, by deletion only.
func RuleCleanup(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return text
	}
	out := text
	out = repairSelfCorrections(out)
	out = zhHesitation.ReplaceAllString(out, "$1")
	out = zhFillerWord.ReplaceAllString(out, "$1")
	out = removeEnglishHesitations(out)
	out = removeStutters(out)
	out = tidySpacing(out)
	if !hasWordRunes(out) {
		// Nothing but fillers: deleting everything is not a cleanup.
		return text
	}
	return out
}

// removeEnglishHesitations deletes English filler sounds, except right after a number, where a short token is
// more likely a unit than a filler.
func removeEnglishHesitations(text string) string {
	var b strings.Builder
	cursor := 0
	for _, match := range enHesitation.FindAllStringSubmatchIndex(text, -1) {
		before, _ := utf8.DecodeLastRuneInString(strings.TrimRight(text[:match[3]], " \t"))
		if unicode.IsDigit(before) {
			continue
		}
		b.WriteString(text[cursor:match[0]])
		b.WriteString(text[match[2]:match[3]])
		if match[4] >= 0 {
			b.WriteString(text[match[4]:match[5]])
		}
		cursor = match[1]
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func hasWordRunes(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func tidySpacing(text string) string {
	text = doubledComma.ReplaceAllString(text, "$1")
	text = spaceBeforeP.ReplaceAllString(text, "$1")
	text = extraSpaces.ReplaceAllString(text, " ")
	text = leadingPunct.ReplaceAllString(text, "")
	return strings.TrimSpace(text)
}

func removeStutters(text string) string {
	for {
		next := enStutter.ReplaceAllStringFunc(text, func(match string) string {
			parts := enStutter.FindStringSubmatch(match)
			if !strings.EqualFold(parts[1], parts[2]) {
				return match
			}
			return parts[2]
		})
		next = zhStutter.ReplaceAllStringFunc(next, func(match string) string {
			parts := zhStutter.FindStringSubmatch(match)
			if parts[1] != parts[2] {
				return match
			}
			return parts[2]
		})
		if next == text {
			return text
		}
		text = next
	}
}

// clauseBounds returns the clause before a cue (from the previous clause boundary) and after it (to the next).
func clauseBounds(text string, cue []int) (int, int) {
	start := strings.LastIndexAny(text[:cue[0]], "，,、。.!！?？;；\n")
	if start < 0 {
		start = 0
	} else {
		_, size := utf8.DecodeRuneInString(text[start:])
		start += size
	}
	end := len(text)
	if index := strings.IndexAny(text[cue[1]:], "，,、。.!！?？;；\n"); index >= 0 {
		end = cue[1] + index
	}
	for start < cue[0] && text[start] == ' ' {
		start++
	}
	return start, end
}

// repairSelfCorrections deletes "X, no wait, Y" down to "Y" when Y restates X's frame: the same words but one
// (English), a shared beginning (Chinese), or a quantity with the same unit. A cue alone deletes nothing, and a
// repair that would remove a negation is left alone.
func repairSelfCorrections(text string) string {
	for range 8 {
		changed := false
		for _, cue := range repairCue.FindAllStringIndex(text, -1) {
			start, end := clauseBounds(text, cue)
			left, right := strings.TrimSpace(text[start:cue[0]]), strings.TrimSpace(text[cue[1]:end])
			if left == "" || right == "" {
				continue
			}
			from := repairStart(text, start, cue[0], left, right)
			if from < 0 || negationWord.MatchString(text[from:cue[0]]) {
				continue
			}
			text = text[:from] + text[cue[1]:]
			changed = true
			break
		}
		if !changed {
			return text
		}
	}
	return text
}

func repairStart(text string, start, cueStart int, left, right string) int {
	leftWords, rightWords := strings.Fields(strings.ToLower(left)), strings.Fields(strings.ToLower(right))
	if !hasCJK(left) && !hasCJK(right) {
		if len(leftWords) >= 2 && len(leftWords) == len(rightWords) {
			differences := 0
			for i := range leftWords {
				if strings.Trim(leftWords[i], ".,!?") != strings.Trim(rightWords[i], ".,!?") {
					differences++
				}
			}
			if differences == 1 {
				return start
			}
		}
		return -1
	}
	l, r := []rune(left), []rune(right)
	prefix := 0
	for prefix < min(len(l), len(r)) && l[prefix] == r[prefix] && !unicode.IsSpace(l[prefix]) {
		prefix++
	}
	if prefix >= 2 {
		return start
	}
	// "改成三个，不对，五个": the quantity at the end of the clause is replaced by the one after the cue.
	quantities := zhQuantity.FindAllStringIndex(left, -1)
	replacement := zhQuantity.FindStringIndex(right)
	if len(quantities) == 0 || replacement == nil || replacement[0] != 0 {
		return -1
	}
	last := quantities[len(quantities)-1]
	if last[1] != len(left) {
		return -1
	}
	oldUnit, _ := utf8.DecodeLastRuneInString(left[last[0]:last[1]])
	newUnit, _ := utf8.DecodeLastRuneInString(right[:replacement[1]])
	if oldUnit != newUnit {
		return -1
	}
	return start + strings.Index(text[start:cueStart], left) + last[0]
}
