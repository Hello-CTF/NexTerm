package logmask

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const startBytes = 3 // the shortest phrase has this many bytes

// nameSet holds the known names, folded by fold. Looking for them costs the same for ten names and for ten thousand.
type nameSet struct {
	words   map[string]string // one run of ASCII letters and digits, to its kind
	phrases map[string]string // everything else, to its kind
	// lengths are the byte lengths of the phrases that begin with a key, longest first.
	lengths map[[startBytes]byte][]int
}

// SetNames replaces the known names. Short names and everyday technical words are ignored: masking "ssh" because an
// asset is called that hides nothing and makes the log unreadable.
func (m *Masker) SetNames(names []Name) {
	set := &nameSet{words: make(map[string]string, len(names)), phrases: map[string]string{}, lengths: map[[startBytes]byte][]int{}}
	for _, name := range names {
		value := strings.TrimSpace(name.Value)
		if host, _, err := net.SplitHostPort(value); err == nil && name.Kind == "host" {
			value = host
		}
		value = fold(value)
		if _, err := netip.ParseAddr(strings.Trim(value, "[]")); err == nil {
			continue // the rules for addresses find it, and say what kind it is
		}
		if set.kind(value) != "" || everydayWords[value] || utf8.RuneCountInString(value) < 2 || len(value) < startBytes {
			continue
		}
		if isASCII(value) && strings.IndexFunc(value, func(r rune) bool { return !alphanumeric(r) }) < 0 {
			set.words[value] = name.Kind
			continue
		}
		set.phrases[value] = name.Kind
		start := [startBytes]byte([]byte(value))
		if !slices.Contains(set.lengths[start], len(value)) {
			set.lengths[start] = append(set.lengths[start], len(value))
		}
	}
	for _, lengths := range set.lengths {
		slices.SortFunc(lengths, func(a, b int) int { return b - a })
	}
	m.names.Store(set)
}

// fold lowers letters and turns line breaks and tabs into spaces, without moving any byte: a position in the result
// is the same position in text.
func fold(text string) string {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); {
		c := text[i]
		if c < utf8.RuneSelf {
			switch {
			case c >= 'A' && c <= 'Z':
				c += 'a' - 'A'
			case c == '\n', c == '\t', c == '\r':
				c = ' '
			}
			out = append(out, c)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if lower := unicode.ToLower(r); r != utf8.RuneError && utf8.RuneLen(lower) == size {
			out = utf8.AppendRune(out, lower)
		} else {
			out = append(out, text[i:i+size]...)
		}
		i += size
	}
	return string(out)
}

// kind says what a value is known as, or nothing.
func (n *nameSet) kind(value string) string {
	if n == nil {
		return ""
	}
	value = fold(value)
	if kind := n.words[value]; kind != "" {
		return kind
	}
	return n.phrases[value]
}

func (n *nameSet) any(value string) bool {
	if n == nil {
		return false
	}
	folded := fold(value)
	for _, token := range strings.FieldsFunc(folded, func(r rune) bool { return !alphanumeric(r) }) {
		if _, ok := n.words[token]; ok {
			return true
		}
	}
	_, _, found := n.phrase(folded, 0)
	return found
}

// phrase finds the next known phrase at or after from; of several that begin at one place, the longest.
func (n *nameSet) phrase(folded string, from int) (start, end int, found bool) {
	if len(n.phrases) == 0 {
		return 0, 0, false
	}
	for i := from; i+startBytes <= len(folded); i++ {
		if !utf8.RuneStart(folded[i]) {
			continue
		}
		lengths := n.lengths[[startBytes]byte([]byte(folded[i:i+startBytes]))]
		for _, length := range lengths {
			if i+length > len(folded) {
				continue
			}
			value := folded[i : i+length]
			if _, ok := n.phrases[value]; !ok {
				continue
			}
			// Chinese and similar text has no spaces between words.
			if isASCII(value) && (endsInWord(folded[:i]) || startsWithWord(folded[i+length:])) {
				continue
			}
			return i, i + length, true
		}
	}
	return 0, 0, false
}

func endsInWord(text string) bool {
	r, size := utf8.DecodeLastRuneInString(text)
	return size > 0 && alphanumeric(r)
}

func startsWithWord(text string) bool {
	r, size := utf8.DecodeRuneInString(text)
	return size > 0 && alphanumeric(r)
}

// hostAround widens start and end to the whole host name they lie in.
func hostAround(text string, start, end int) (int, int) {
	inHost := func(r rune) bool { return r == '.' || r == '-' || r == '_' || alphanumeric(r) }
	left := start - len(text[:start]) + len(strings.TrimRightFunc(text[:start], inHost))
	right := len(text) - len(strings.TrimLeftFunc(text[end:], inHost))
	token := text[left:right]
	left += len(token) - len(strings.TrimLeft(token, ".-_"))
	right -= len(token) - len(strings.TrimRight(token, ".-_"))
	return min(left, start), max(right, end)
}

// maskName replaces a known name. A name inside a longer host name replaces all of it: the rest would tell as much.
func (p *pass) maskName(kind string, start, end int) (string, int, int) {
	left, right := hostAround(p.text, start, end)
	if whole := p.text[left:right]; (left < start || right > end) && (kind == "host" || isDomain(whole)) {
		return p.park(p.host(whole)), left, right
	}
	return p.park(p.m.placeholder(kind, fold(p.text[start:end]))), start, end
}

func (p *pass) knownPhrases(names *nameSet) {
	if names == nil || len(names.phrases) == 0 {
		return
	}
	folded := fold(p.text)
	var b strings.Builder
	end := 0
	for {
		start, stop, found := names.phrase(folded, end)
		if !found {
			break
		}
		masked, left, right := p.maskName(names.phrases[folded[start:stop]], start, stop)
		b.WriteString(p.text[end:max(left, end)])
		b.WriteString(masked)
		end = right
	}
	b.WriteString(p.text[end:])
	p.text = b.String()
}

func (p *pass) knownWords(names *nameSet) {
	if names == nil || len(names.words) == 0 {
		return
	}
	var b strings.Builder
	end := 0
	for _, at := range wordPattern.FindAllStringIndex(p.text, -1) {
		kind := names.words[fold(p.text[at[0]:at[1]])]
		if kind == "" || at[0] < end {
			continue
		}
		masked, left, right := p.maskName(kind, at[0], at[1])
		b.WriteString(p.text[end:max(left, end)])
		b.WriteString(masked)
		end = right
	}
	b.WriteString(p.text[end:])
	p.text = b.String()
}
