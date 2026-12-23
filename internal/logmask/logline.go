package logmask

import (
	"regexp"
	"strconv"
	"strings"
)

// logField is one key=value pair of the text log format.
var logField = regexp.MustCompile(`([^\s="]+)=("(?:\\.|[^"\\])*"|[^\s"]*)`)

// LogLine masks one line of a text log that was written without masking.
func (m *Masker) LogLine(line string) string {
	return m.guard(line, func(line string) string {
		if !strings.HasPrefix(line, "time=") {
			return m.text(line)
		}
		var b strings.Builder
		end := 0
		for _, at := range logField.FindAllStringSubmatchIndex(line, -1) {
			b.WriteString(m.gap(line[end:at[0]]))
			end = at[1]
			key, raw := line[at[2]:at[3]], line[at[4]:at[5]]
			b.WriteString(key)
			b.WriteByte('=')
			b.WriteString(m.field(key, raw))
		}
		b.WriteString(m.gap(line[end:]))
		return b.String()
	})
}

// gap is what lies between two fields: a space, or the rest of a line that is not in the expected format.
func (m *Masker) gap(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	return m.text(text)
}

func (m *Masker) field(key, raw string) string {
	value := raw
	if strings.HasPrefix(raw, `"`) {
		unquoted, err := strconv.Unquote(raw)
		if err != nil {
			return Failed
		}
		value = unquoted
	}
	var masked string
	switch key {
	case "time", "level":
		return raw
	case "msg":
		masked = m.Message(value)
	default:
		if number(value) {
			return raw
		}
		masked = m.Attr(key[strings.LastIndexByte(key, '.')+1:], value)
	}
	if masked == value {
		return raw
	}
	if value != raw || strings.ContainsAny(masked, " \"=\n\t") {
		return strconv.Quote(masked)
	}
	return masked
}

var numberPattern = regexp.MustCompile(`^-?\d+(?:\.\d+)?(?:ns|µs|ms|s|m|h)?$`)

func number(value string) bool { return numberPattern.MatchString(value) }
