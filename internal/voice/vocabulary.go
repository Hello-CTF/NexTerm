package voice

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxHotwords and MaxHotwordRunes bound the vocabulary sent to providers and the cleanup model.
	MaxHotwords     = 64
	MaxHotwordRunes = 2048
	maxHotwordRunes = 64
	// MaxCorrections bounds the correction table.
	MaxCorrections      = 100
	maxCorrectionRunes  = 200
	hotwordPromptRunes  = 400
	hotwordPromptJoiner = ", "
)

// Correction replaces a recurring misrecognition with what was meant.
type Correction struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// cleanTerm makes one setting value a single line without control characters, at most limit runes.
func cleanTerm(text string, limit int) string {
	text = CleanTranscript(text, false)
	if utf8.RuneCountInString(text) > limit {
		text = strings.TrimSpace(string([]rune(text)[:limit]))
	}
	return text
}

// NormalizeHotwords trims the terms, drops empty ones and repeats (ignoring case), and keeps the first ones within
// MaxHotwords terms and MaxHotwordRunes characters.
func NormalizeHotwords(terms []string) []string {
	var out []string
	seen := map[string]bool{}
	total := 0
	for _, term := range terms {
		term = cleanTerm(term, maxHotwordRunes)
		key := strings.ToLower(term)
		if term == "" || seen[key] {
			continue
		}
		size := utf8.RuneCountInString(term)
		if len(out) >= MaxHotwords || total+size > MaxHotwordRunes {
			break
		}
		seen[key] = true
		total += size
		out = append(out, term)
	}
	return out
}

// NormalizeCorrections trims the entries, drops those without a "from" and later repeats of the same "from"
// (ignoring case), and keeps the first MaxCorrections.
func NormalizeCorrections(corrections []Correction) []Correction {
	var out []Correction
	seen := map[string]bool{}
	for _, correction := range corrections {
		from := cleanTerm(correction.From, maxCorrectionRunes)
		to := cleanTerm(correction.To, maxCorrectionRunes)
		key := strings.ToLower(from)
		if from == "" || from == to || seen[key] {
			continue
		}
		if len(out) >= MaxCorrections {
			break
		}
		seen[key] = true
		out = append(out, Correction{From: from, To: to})
	}
	return out
}

// hotwordPrompt is the vocabulary as one prompt for providers that take free text.
func hotwordPrompt(hotwords []string, limit int) string {
	var b strings.Builder
	for _, term := range hotwords {
		next := term
		if b.Len() > 0 {
			next = hotwordPromptJoiner + term
		}
		if utf8.RuneCountInString(b.String())+utf8.RuneCountInString(next) > limit {
			break
		}
		b.WriteString(next)
	}
	return b.String()
}

func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_'
}

func hasCJK(text string) bool {
	for _, r := range text {
		if isCJK(r) {
			return true
		}
	}
	return false
}

type correctionMatch struct {
	start, end int
	to         string
}

// ApplyCorrections replaces every occurrence of each correction's "from" in one pass, so a replacement is never
// corrected again. A Latin "from" matches whole words, ignoring case; one with Chinese, Japanese or Korean characters
// matches as a substring, exactly. Where matches overlap the earlier, then the longer, wins.
func ApplyCorrections(text string, corrections []Correction) string {
	if text == "" || len(corrections) == 0 {
		return text
	}
	var matches []correctionMatch
	lower := strings.ToLower(text)
	for _, correction := range corrections {
		if correction.From == "" {
			continue
		}
		if hasCJK(correction.From) {
			for offset := 0; ; {
				index := strings.Index(text[offset:], correction.From)
				if index < 0 {
					break
				}
				start := offset + index
				matches = append(matches, correctionMatch{start, start + len(correction.From), correction.To})
				offset = start + len(correction.From)
			}
			continue
		}
		from := strings.ToLower(correction.From)
		// Lowercasing can change byte lengths outside ASCII; whole-word matching then falls back to exact case.
		haystack, needle := lower, from
		if len(lower) != len(text) || len(from) != len(correction.From) {
			haystack, needle = text, correction.From
		}
		for offset := 0; ; {
			index := strings.Index(haystack[offset:], needle)
			if index < 0 {
				break
			}
			start := offset + index
			end := start + len(needle)
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, _ := utf8.DecodeRuneInString(text[end:])
			first, _ := utf8.DecodeRuneInString(text[start:])
			last, _ := utf8.DecodeLastRuneInString(text[:end])
			boundedBefore := start == 0 || !isWordRune(before) || !isWordRune(first)
			boundedAfter := end == len(text) || !isWordRune(after) || !isWordRune(last)
			if boundedBefore && boundedAfter {
				matches = append(matches, correctionMatch{start, end, correction.To})
			}
			offset = start + max(1, len(needle))
		}
	}
	if len(matches) == 0 {
		return text
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].start != matches[j].start {
			return matches[i].start < matches[j].start
		}
		return matches[i].end > matches[j].end
	})
	var b strings.Builder
	cursor := 0
	for _, match := range matches {
		if match.start < cursor {
			continue
		}
		b.WriteString(text[cursor:match.start])
		b.WriteString(match.to)
		cursor = match.end
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// skeleton is text lowercased without spaces, punctuation and symbols, with the positions where a word ended in the
// original (so a term must end at a word boundary to count).
func skeleton(text string) (string, map[int]bool) {
	var b strings.Builder
	boundaries := map[int]bool{0: true}
	var previous rune
	for _, r := range strings.ToLower(text) {
		if !isWordRune(r) {
			boundaries[b.Len()] = true
			previous = 0
			continue
		}
		if previous != 0 && (isCJK(r) || isCJK(previous)) {
			boundaries[b.Len()] = true
		}
		b.WriteRune(r)
		previous = r
	}
	boundaries[b.Len()] = true
	return b.String(), boundaries
}

// HotwordEcho reports whether a transcript is the vocabulary read back rather than speech: vocabulary terms, each
// starting and ending on a word boundary, make up at least echoCoverage of the transcript's letters and digits, with
// at least three of them (or every term of a shorter list). Speech that uses some of the vocabulary among other words
// is kept, and so is one matching term, which is the vocabulary working as intended.
func HotwordEcho(text string, hotwords []string) bool {
	if len(hotwords) < 2 {
		return false
	}
	body, boundaries := skeleton(text)
	if body == "" {
		return false
	}
	terms := make([]string, 0, len(hotwords))
	for _, term := range hotwords {
		if skeletonTerm, _ := skeleton(term); skeletonTerm != "" {
			terms = append(terms, skeletonTerm)
		}
	}
	// Longest first, so a term that contains another is matched whole.
	sort.SliceStable(terms, func(i, j int) bool { return len(terms[i]) > len(terms[j]) })
	covered, matches := 0, 0
	for offset := 0; offset < len(body); {
		matched := false
		if boundaries[offset] {
			for _, term := range terms {
				end := offset + len(term)
				if strings.HasPrefix(body[offset:], term) && boundaries[end] {
					covered += utf8.RuneCountInString(term)
					matches++
					offset = end
					matched = true
					break
				}
			}
		}
		if !matched {
			_, size := utf8.DecodeRuneInString(body[offset:])
			offset += size
		}
	}
	return matches >= min(echoMinTerms, len(terms)) && covered*100 >= utf8.RuneCountInString(body)*echoCoverage
}

const (
	echoMinTerms = 3
	echoCoverage = 80
)
