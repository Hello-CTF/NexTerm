package voice

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// joinSegments joins utterances the provider finished separately: two Chinese, Japanese or Korean runs, or a run
// next to full-width punctuation, join without a space, everything else with one.
func joinSegments(segments ...string) string {
	var b strings.Builder
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		if b.Len() > 0 {
			last, _ := utf8.DecodeLastRuneInString(b.String())
			first, _ := utf8.DecodeRuneInString(segment)
			if !(closeJoined(last) && closeJoined(first)) && !fullWidthPunct(last) && !fullWidthPunct(first) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(segment)
	}
	return b.String()
}

func closeJoined(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) || fullWidthPunct(r)
}

func fullWidthPunct(r rune) bool {
	return (r >= 0x3000 && r <= 0x303f) || (r >= 0xff00 && r <= 0xffef)
}

// CleanTranscript removes control and formatting characters a provider or a model could return, keeping line
// breaks only where allowNewlines is set. It is applied to everything this package hands back.
func CleanTranscript(text string, allowNewlines bool) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029':
			if allowNewlines {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		case r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || (r >= 0x7f && r <= 0x9f):
		case unicode.Is(unicode.Cf, r) && r != '\u200d':
			// Bidi overrides, zero-width spaces and other invisible format characters; ZWJ stays for emoji.
		case r == utf8.RuneError:
		default:
			b.WriteRune(r)
		}
	}
	out := b.String()
	if !allowNewlines {
		out = strings.Join(strings.Fields(out), " ")
	}
	return strings.TrimSpace(out)
}
