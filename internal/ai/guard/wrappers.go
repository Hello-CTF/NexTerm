package guard

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strconv"
	"strings"
)

type execWrapper struct {
	valueShorts  string
	valueLongs   []string
	flagShorts   string
	flagLongs    []string
	skipArgs     int
	pidOption    bool
	stdinCommand bool
	stdinArgs    bool

	shellScript bool
}

var execWrappers = map[string]execWrapper{
	"nice":        {valueShorts: "n", valueLongs: []string{"adjustment"}},
	"nohup":       {},
	"timeout":     {valueShorts: "ks", valueLongs: []string{"kill-after", "signal"}, flagShorts: "v", flagLongs: []string{"preserve-status", "foreground", "verbose"}, skipArgs: 1},
	"stdbuf":      {valueShorts: "ioe", valueLongs: []string{"input", "output", "error"}},
	"command":     {flagShorts: "pvV"},
	"builtin":     {},
	"exec":        {valueShorts: "a", flagShorts: "cl"},
	"time":        {flagShorts: "p"},
	"watch":       {valueShorts: "n", valueLongs: []string{"interval"}, flagShorts: "bdeptx", flagLongs: []string{"beep", "color", "differences", "errexit", "chgexit", "precise", "no-title", "exec", "version", "help"}, shellScript: true},
	"chrt":        {valueShorts: "p", valueLongs: []string{"pid"}, flagShorts: "frobFm", flagLongs: []string{"fifo", "rr", "other", "batch", "deadline", "reset-on-fork", "max"}, skipArgs: 1, pidOption: true},
	"setsid":      {flagShorts: "cwf", flagLongs: []string{"ctty", "wait", "fork"}},
	"ionice":      {valueShorts: "cnpu", valueLongs: []string{"class", "classdata", "uid", "pid"}, pidOption: true},
	"unshare":     {flagShorts: "f", valueLongs: []string{"map-user", "map-group", "setgroups"}, flagLongs: []string{"fork", "map-auto", "map-root-user", "mount-proc", "uts", "ipc", "net", "pid", "user", "cgroup", "time", "keep-caps"}},
	"nsenter":     {valueShorts: "t", valueLongs: []string{"target", "setuid", "setgid", "root", "wd"}, flagShorts: "amuipnCUT", flagLongs: []string{"all", "preserve-credentials", "no-fork", "mount", "uts", "ipc", "net", "pid", "cgroup", "user", "time"}},
	"systemd-run": {valueShorts: "pE", valueLongs: []string{"unit", "description", "slice", "property", "uid", "gid", "nice", "working-directory", "setenv", "on-calendar", "timer-property", "path-property"}, flagShorts: "q", flagLongs: []string{"scope", "user", "system", "quiet", "no-block", "wait", "collect", "send-sighup", "pipe", "interactive", "pty"}},
	"at":          {valueShorts: "fqt", flagShorts: "bmMlcvVrd", stdinCommand: true},
	"batch":       {flagShorts: "m", stdinCommand: true},
	"xargs":       {valueShorts: "adEIJLnsP", valueLongs: []string{"arg-file", "delimiter", "eof", "replace", "max-lines", "max-args", "max-chars", "max-procs", "process-slot-var"}, flagShorts: "0eilprtx", flagLongs: []string{"null", "no-run-if-empty", "interactive", "verbose", "exit", "show-limits"}, stdinArgs: true},
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

type wrapperScan struct {
	forName      string
	pidMode      bool
	replace      string
	replaceSplit bool
	fileInput    string
	listOnly     bool
	removeOnly   bool
	nulMode      bool
	hasDelimiter bool
	delimiter    string
	maxArgs      string
	linesLimit   string
	sizeLimit    string
	noRunIfEmpty bool
	execMode     bool
}

func (s *wrapperScan) recordValue(key, value string) {
	switch key {
	case "replace", "I":
		s.replace = value
	case "J":

		s.replace = value
		s.replaceSplit = true
	case "file", "f", "arg-file", "a":
		s.fileInput = value
	case "d", "delimiter":
		s.hasDelimiter = true
		s.delimiter = value
	case "n", "max-args":
		s.maxArgs = value
	case "L", "max-lines":
		s.linesLimit = value
	case "s", "max-chars":
		if s.forName == "xargs" {
			s.sizeLimit = value
		}
	}
}

func (s *wrapperScan) recordFlag(key string) {
	switch key {
	case "l":
		if s.forName == "xargs" {

			if s.linesLimit == "" {
				s.linesLimit = "1"
			}
		} else {
			s.listOnly = true
		}
	case "r", "d":
		if s.forName == "xargs" {
			s.noRunIfEmpty = true
		} else {
			s.removeOnly = true
		}
	case "i":

		if s.forName == "xargs" && s.replace == "" {
			s.replace = "{}"
		}
	case "x", "exec":
		s.execMode = true
	case "0", "null":
		s.nulMode = true
	case "no-run-if-empty":
		s.noRunIfEmpty = true
	}
}

type wrapperParse struct {
	scan   wrapperScan
	nested []string
	reason string
}

func parseWrapper(name string, wrapper execWrapper, args []string) wrapperParse {
	index := 0
	scan := wrapperScan{forName: name}
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if strings.HasPrefix(arg, "--") {
			long, value, attached := strings.Cut(arg[2:], "=")
			if containsString(wrapper.valueLongs, long) {
				if wrapper.pidOption && long == "pid" {
					scan.pidMode = true
				}
				if !attached {
					index++
					value = ""
					if index < len(args) {
						value = args[index]
					}
				}
				scan.recordValue(long, value)
				index++
				continue
			}
			if containsString(wrapper.flagLongs, long) {
				scan.recordFlag(long)
				index++
				continue
			}
			return wrapperParse{reason: msg.Sprintf("%s contains unrecognized long options", name)}
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			letters := arg[1:]
			for len(letters) > 0 {
				letter := letters[0]
				if strings.IndexByte(wrapper.valueShorts, letter) >= 0 {
					if wrapper.pidOption && letter == 'p' {
						scan.pidMode = true
					}
					value := letters[1:]
					if value == "" {
						index++
						if index < len(args) {
							value = args[index]
						}
					}
					scan.recordValue(string(letter), value)
					letters = ""
					continue
				}
				if strings.IndexByte(wrapper.flagShorts, letter) >= 0 {
					scan.recordFlag(string(letter))
					letters = letters[1:]
					continue
				}
				return wrapperParse{reason: msg.Sprintf("%s contains unrecognized options", name)}
			}
			index++
			continue
		}
		break
	}
	for skip := 0; skip < wrapper.skipArgs && index < len(args); skip++ {
		index++
	}
	if index > len(args) {
		index = len(args)
	}
	return wrapperParse{scan: scan, nested: args[index:]}
}

func (c *classifier) classifyWrapper(name string, wrapper execWrapper, args []string, stdin pipeInput) Ruling {
	parsed := parseWrapper(name, wrapper, args)
	if parsed.reason != "" {
		return Indeterminate(parsed.reason)
	}
	scan := parsed.scan
	if wrapper.stdinCommand {

		if scan.fileInput != "" {
			return Dangerous(msg.Sprintf("%s runs commands from a file whose content cannot be verified", name))
		}
		if scan.listOnly {
			return Allow()
		}
		if scan.removeOnly {
			return Confirm(KindService, msg.Sprintf("%s deletes a scheduled task", name))
		}
		if stdin.kind == stdinPipe || stdin.kind == stdinHeredoc {
			if !stdin.ok {
				return Dangerous(msg.T("The pipe hands content to an interpreter to run, and NexTerm cannot review that content"))
			}

			return Worst(Confirm(KindService, msg.Sprintf("%s installs a scheduled task", name)), c.classifyText(stdin.text))
		}
		return Dangerous(msg.Sprintf("%s runs commands from standard input", name))
	}
	if wrapper.pidOption && scan.pidMode {
		return Confirm(KindProcess, msg.T("Process scheduling parameter changes"))
	}
	if len(parsed.nested) == 0 {
		if wrapper.stdinArgs {

			return Allow()
		}
		if name == "exec" {

			return Allow()
		}
		return Indeterminate(msg.Sprintf("%s is missing the command to run", name))
	}
	if wrapper.stdinArgs {
		return c.classifyXargs(parsed.nested, scan, stdin)
	}
	if wrapper.shellScript && !scan.execMode {

		return c.classifyText(strings.Join(parsed.nested, " "))
	}
	return c.child().classifyArgv(parsed.nested, stdin)
}

func (c *classifier) classifyXargs(nested []string, scan wrapperScan, stdin pipeInput) Ruling {
	if scan.fileInput != "" {
		return Dangerous(msg.T("xargs builds commands from a file"))
	}
	if stdin.kind == stdinFile {
		return Dangerous(msg.T("xargs builds commands from a file"))
	}
	if stdin.kind != stdinPipe && stdin.kind != stdinHeredoc || !stdin.ok {
		if recursiveDeleteCommand(nested) {
			return Dangerous(msg.T("xargs invokes recursive deletion on uncontrolled input"))
		}
		return Dangerous(msg.T("xargs builds commands from standard input"))
	}
	if scan.replace != "" {
		return c.classifyXargsReplace(nested, scan, stdin.text)
	}
	if scan.sizeLimit != "" {
		return Dangerous(msg.T("The xargs batching arguments cannot be modeled precisely"))
	}
	if scan.linesLimit != "" {
		if scan.maxArgs != "" {
			return Dangerous(msg.T("The xargs batching arguments conflict"))
		}
		return c.classifyXargsLineBatches(nested, scan, stdin)
	}
	if scan.nulMode && scan.hasDelimiter {
		return Dangerous(msg.T("The xargs delimiter arguments conflict"))
	}
	words, ok := xargsInputWords(scan, stdin.text)
	if !ok {
		return Dangerous(msg.T("The xargs input cannot be parsed precisely"))
	}
	if len(words) == 0 {
		if scan.noRunIfEmpty {
			return Allow()
		}

		return c.child().classifyArgv(nested, pipeInput{})
	}
	batch := len(words)
	if scan.maxArgs != "" {
		value, err := strconv.Atoi(scan.maxArgs)
		if err != nil || value <= 0 {
			return Indeterminate(msg.T("The xargs -n argument is invalid"))
		}
		batch = value
	}
	result := Allow()
	for start := 0; start < len(words); start += batch {
		end := start + batch
		if end > len(words) {
			end = len(words)
		}
		argv := make([]string, 0, len(nested)+end-start)
		argv = append(argv, nested...)
		argv = append(argv, words[start:end]...)
		result = Worst(result, c.child().classifyArgv(argv, pipeInput{}))
	}
	return result
}

func (c *classifier) classifyXargsLineBatches(nested []string, scan wrapperScan, stdin pipeInput) Ruling {
	limit, err := strconv.Atoi(scan.linesLimit)
	if err != nil || limit <= 0 {
		return Indeterminate(msg.T("The xargs -L argument is invalid"))
	}
	lines := xargsLogicalLines(stdin.text)
	if len(lines) == 0 {
		if scan.noRunIfEmpty {
			return Allow()
		}
		return c.child().classifyArgv(nested, pipeInput{})
	}
	result := Allow()
	for start := 0; start < len(lines); start += limit {
		end := start + limit
		if end > len(lines) {
			end = len(lines)
		}
		words, ok := xargsWords(strings.Join(lines[start:end], "\n"))
		if !ok {
			return Dangerous(msg.T("The xargs input cannot be parsed precisely"))
		}
		argv := make([]string, 0, len(nested)+len(words))
		argv = append(argv, nested...)
		argv = append(argv, words...)
		result = Worst(result, c.child().classifyArgv(argv, pipeInput{}))
	}
	return result
}

func xargsLogicalLines(input string) []string {
	physical := strings.Split(input, "\n")
	var logical []string
	for index := 0; index < len(physical); index++ {
		line := physical[index]
		for strings.HasSuffix(line, " ") || strings.HasSuffix(line, "\t") {
			if index+1 >= len(physical) {
				break
			}
			index++
			line += physical[index]
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		logical = append(logical, line)
	}
	return logical
}

func (c *classifier) classifyXargsReplace(nested []string, scan wrapperScan, input string) Ruling {
	result := Allow()
	classified := 0
	for _, line := range strings.Split(input, "\n") {
		if line == "" {
			continue
		}
		classified++
		result = Worst(result, c.classifyXargsLine(nested, scan, line))
	}
	if classified == 0 {
		return Dangerous(msg.T("xargs builds commands from standard input"))
	}
	return result
}

func xargsInputWords(scan wrapperScan, input string) ([]string, bool) {
	switch {
	case scan.hasDelimiter:
		if scan.delimiter == "" {
			return nil, false
		}
		items := strings.Split(input, scan.delimiter[:1])
		if len(items) > 0 && items[len(items)-1] == "" {
			items = items[:len(items)-1]
		}
		return items, true
	case scan.nulMode:
		items := strings.Split(input, "\x00")
		if len(items) > 0 && items[len(items)-1] == "" {
			items = items[:len(items)-1]
		}
		return items, true
	default:
		return xargsWords(input)
	}
}

func xargsWords(input string) ([]string, bool) {
	var words []string
	var current strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(input); i++ {
		ch := input[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if quote == '"' && ch == '\\' && i+1 < len(input) {
				if next := input[i+1]; next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					current.WriteByte(next)
					i++
					continue
				}
			}
			current.WriteByte(ch)
			continue
		}
		switch {
		case ch == '\'' || ch == '"':
			quote = ch
			inWord = true
		case ch == '\\':
			if i+1 >= len(input) {
				return nil, false
			}
			current.WriteByte(input[i+1])
			i++
			inWord = true
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\v' || ch == '\f':
			if inWord {
				words = append(words, current.String())
				current.Reset()
				inWord = false
			}
		default:
			current.WriteByte(ch)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inWord {
		words = append(words, current.String())
	}
	return words, true
}

func xargsProcessedLine(line string) (string, bool) {
	var out strings.Builder
	var quote byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			if quote == '"' && ch == '\\' && i+1 < len(line) {
				if next := line[i+1]; next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					out.WriteByte(next)
					i++
					continue
				}
			}
			out.WriteByte(ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '\\':
			if i+1 >= len(line) {
				return "", false
			}
			out.WriteByte(line[i+1])
			i++
		default:
			out.WriteByte(ch)
		}
	}
	if quote != 0 {
		return "", false
	}
	return out.String(), true
}

func (c *classifier) classifyXargsLine(nested []string, scan wrapperScan, line string) Ruling {
	processed, ok := xargsProcessedLine(line)
	if !ok {
		return Dangerous(msg.T("The xargs input cannot be parsed precisely"))
	}
	substituted := make([]string, len(nested))
	for i, token := range nested {
		substituted[i] = strings.ReplaceAll(token, scan.replace, processed)
	}
	result := c.child().classifyArgv(substituted, pipeInput{})
	if scan.replaceSplit {
		words, ok := xargsWords(line)
		if !ok {
			return Worst(result, Dangerous(msg.T("The xargs input cannot be parsed precisely")))
		}
		combined := make([]string, 0, len(nested)+len(words))
		replaced := false
		for _, token := range nested {
			if token == scan.replace {
				combined = append(combined, words...)
				replaced = true
				continue
			}
			combined = append(combined, token)
		}
		if !replaced {
			combined = append(combined, words...)
		}
		result = Worst(result, c.child().classifyArgv(combined, pipeInput{}))
	}
	return result
}

func recursiveDeleteCommand(tokens []string) bool {
	switch commandName(tokens[0]) {
	case "rm", "rmdir", "shred":
	default:
		return false
	}
	for _, arg := range tokens[1:] {
		if strings.HasPrefix(arg, "-") && (strings.ContainsRune(arg, 'r') || strings.ContainsRune(arg, 'R')) {
			return true
		}
	}
	return false
}
