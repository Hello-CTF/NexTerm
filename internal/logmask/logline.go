package logmask

import (
	"regexp"
	"strconv"
	"strings"
)

// logField is one key=value pair of the text log format.
var logField = regexp.MustCompile(`([^\s="]+)=("(?:\\.|[^"\\])*"|[^\s"]*)`)

var (
	logTime  = regexp.MustCompile(`^time=\d{4}-\d\d-\d\dT[\d:.]+(?:Z|[+-]\d\d:\d\d)(?:\s|$)`)
	logLevel = regexp.MustCompile(`^(?:DEBUG|INFO|WARN|ERROR)(?:[+-]\d+)?$`)
)

// LogLine masks one line of a text log that was written without masking.
func (m *Masker) LogLine(line string) string {
	return m.guard(line, func(line string) string {
		if !logTime.MatchString(line) {
			return m.text(line)
		}
		var b strings.Builder
		end := 0
		fields := logField.FindAllStringSubmatchIndex(line, -1)
		free := len(fields) == 3 || len(fields) == 4 && line[fields[3][0]:fields[3][1]] == "component=http"
		for i, at := range fields {
			b.WriteString(m.gap(line[end:at[0]]))
			end = at[1]
			key, raw := line[at[2]:at[3]], line[at[4]:at[5]]
			b.WriteString(key)
			b.WriteByte('=')
			if i == 0 || i == 1 && logLevel.MatchString(raw) {
				b.WriteString(raw) // time and level; an attribute may have the same name
				continue
			}
			b.WriteString(m.field(key, raw, free))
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

// field masks one value. free says that the line has only a message, as output of a library has.
func (m *Masker) field(key, raw string, free bool) string {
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
	case "msg":
		if free && strings.ContainsAny(value, `:"'`) {
			masked = m.text(value)
		} else {
			masked = m.sentence(value)
		}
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
