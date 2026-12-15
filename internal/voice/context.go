package voice

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxContextLines and MaxContextTokens bound the context sent with a recording: Volcengine reads at most 800
	// tokens of it, and the cleanup prompt needs no more.
	MaxContextLines  = 20
	MaxContextTokens = 800
	// MaxContextInput bounds what a client may send before it is cleaned.
	MaxContextInput = 32 << 10
)

// terminalEscapes matches OSC, DCS and other control strings, CSI sequences and two-character escapes.
var terminalEscapes = regexp.MustCompile(`\x1b[\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b\[[0-?]*[ -/]*[@-~]|\x1b[ -/]*[0-~]`)

// structuralRune reports box drawing, block and geometric glyphs and the Powerline private-use range, which frame
// terminal UIs and prompts but carry no words.
func structuralRune(r rune) bool {
	return (r >= 0x2500 && r <= 0x25ff) || (r >= 0xe0a0 && r <= 0xe0ff) || (r >= 0xf000 && r <= 0xf8ff)
}

func cleanContextLine(line string) string {
	line = terminalEscapes.ReplaceAllString(line, "")
	line = strings.Map(func(r rune) rune {
		if structuralRune(r) {
			return ' '
		}
		return r
	}, line)
	return CleanTranscript(line, false)
}

func hasWords(line string) bool {
	for _, r := range line {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// contextTokens estimates tokens: one per Chinese, Japanese or Korean (or other non-ASCII) character, one per four
// ASCII bytes.
func contextTokens(text string) int {
	wide, ascii := 0, 0
	for _, r := range text {
		if r > unicode.MaxASCII {
			wide++
		} else {
			ascii++
		}
	}
	return wide + (ascii+3)/4
}

// ContextLines cleans recent terminal output or conversation text for use as recognition and cleanup context:
// escape sequences, box drawing and Powerline glyphs go, blank lines, lines without words and repeats of the line
// before are dropped, and the most recent lines are kept, at most MaxContextLines and MaxContextTokens.
func ContextLines(raw string) []string {
	if len(raw) > MaxContextInput {
		raw = raw[len(raw)-MaxContextInput:]
		for len(raw) > 0 && !utf8.RuneStart(raw[0]) {
			raw = raw[1:]
		}
	}
	var lines []string
	previous := ""
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = cleanContextLine(line)
		if line == "" || !hasWords(line) || line == previous {
			continue
		}
		lines = append(lines, line)
		previous = line
	}
	if len(lines) > MaxContextLines {
		lines = lines[len(lines)-MaxContextLines:]
	}
	// Keep the newest lines within the token budget; a single line over it is cut to fit.
	budget := MaxContextTokens
	start := len(lines)
	for start > 0 {
		cost := contextTokens(lines[start-1])
		if cost > budget {
			if start == len(lines) {
				runes := []rune(lines[start-1])
				for len(runes) > 0 && contextTokens(string(runes)) > budget {
					runes = runes[len(runes)/8+1:]
				}
				lines[start-1] = string(runes)
				start--
			}
			break
		}
		budget -= cost
		start--
	}
	return lines[start:]
}
