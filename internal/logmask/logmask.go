// Package logmask replaces addresses, paths, user names and known names in log text with placeholders such as
// <host-1>. A placeholder stands for the same value everywhere in one capture, so events can still be matched.
// The mapping exists only in memory. It is used for diagnostic recordings, which are made to be shared; the ordinary
// log is not masked.
package logmask

import (
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"
)

const (
	// Failed replaces a value whose masking went wrong: the value is dropped, never written as it is.
	Failed = "[masking failed]"

	maxTextBytes    = 64 << 10
	maxPlaceholders = 1 << 16
)

// Name is a value known to be private although it follows no pattern, such as an asset name.
type Name struct {
	Kind  string // asset, host, user, group, device
	Value string
}

type Options struct {
	Home string // written as ~
	// FirstID numbers the first placeholder. A second pass over text that already holds placeholders starts higher,
	// so that its numbers cannot be taken for those of the first pass.
	FirstID int
}

type nameSet struct {
	words   map[string]string // one run of letters and digits, lower case, to its kind
	phrases []Name            // everything else, lower case
}

type Masker struct {
	home  *regexp.Regexp
	first int
	names atomic.Pointer[nameSet]

	mu     sync.Mutex
	ids    map[string]string
	counts map[string]int
}

func New(options Options) *Masker {
	if options.FirstID < 1 {
		options.FirstID = 1
	}
	return &Masker{home: homePattern(options.Home), first: options.FirstID, ids: map[string]string{}, counts: map[string]int{}}
}

// SetNames replaces the known names. Short names and everyday technical words are ignored: masking "ssh" because an
// asset is called that hides nothing and makes the log unreadable.
func (m *Masker) SetNames(names []Name) {
	set := &nameSet{words: make(map[string]string, len(names))}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		value := strings.ToLower(strings.TrimSpace(name.Value))
		if seen[value] || everydayWords[value] || utf8.RuneCountInString(value) < 2 || isASCII(value) && len(value) < 3 {
			continue
		}
		seen[value] = true
		if isASCII(value) && strings.IndexFunc(value, func(r rune) bool { return !alphanumeric(r) }) < 0 {
			set.words[value] = name.Kind
			continue
		}
		set.phrases = append(set.phrases, Name{Kind: name.Kind, Value: value})
	}
	m.names.Store(set)
}

// Text masks free text, typically an error.
func (m *Masker) Text(value string) string { return m.guard(value, m.text) }

// Message masks a log message. Messages are fixed English sentences, so only unmistakable patterns are replaced.
func (m *Masker) Message(value string) string {
	return m.guard(value, func(value string) string {
		if !strings.ContainsAny(value, `/\.:@~`) {
			return value
		}
		p := &pass{m: m, text: m.scrubHome(value)}
		p.addresses()
		p.absolutePaths()
		return p.result()
	})
}

// Code masks a stack dump, whose function names and source positions must stay readable.
func (m *Masker) Code(value string) string {
	return m.guard(value, func(value string) string {
		lines := strings.SplitAfter(m.scrubHome(value), "\n")
		for i, line := range lines {
			if !strings.ContainsAny(line, `/\:`) && strings.Count(line, ".") < 3 {
				continue
			}
			p := &pass{m: m, text: line}
			p.text = homeRoot.ReplaceAllStringFunc(p.text, func(match string) string { return p.park(p.path(match)) })
			p.replace(urlPattern, p.url)
			p.ips()
			lines[i] = p.result()
		}
		return strings.Join(lines, "")
	})
}

// Attr masks the string value of a log attribute.
func (m *Masker) Attr(key, value string) string {
	if vocabularyKeys[key] && vocabularyValue.MatchString(value) {
		return value
	}
	if codeKeys[key] {
		return m.Code(value)
	}
	if kind := keyKinds[key]; kind != "" {
		return m.guard(value, func(value string) string { return m.whole(kind, value) })
	}
	return m.Text(value)
}

// whole masks a value whose key says that all of it is a host, a path, a user or a name.
func (m *Masker) whole(kind, value string) string {
	value = m.scrubHome(value)
	if value == "" || everydayWords[strings.ToLower(value)] || digits(value) || generatedID.MatchString(value) || strings.Contains(value, "://") {
		return m.text(value)
	}
	if isPlaceholder(value) {
		return value
	}
	switch kind {
	case "path":
		if appBundleFile.MatchString(value) {
			return value
		}
		return m.path(value)
	case "host":
		if user, host, ok := strings.Cut(value, "@"); ok {
			return m.placeholder("user", user) + "@" + m.whole(kind, host)
		}
		if host, port, err := net.SplitHostPort(value); err == nil {
			masked := host
			if host != "" {
				masked = m.host(host)
			}
			return net.JoinHostPort(masked, port)
		}
		return m.host(value)
	}
	if names := m.names.Load(); names != nil {
		if known, ok := names.words[strings.ToLower(value)]; ok {
			kind = known
		}
	}
	return m.placeholder(kind, value)
}

func (m *Masker) guard(value string, mask func(string) string) (out string) {
	defer func() {
		if recover() != nil {
			out = Failed
		}
	}()
	return mask(strings.Map(func(r rune) rune {
		if isParked(r) {
			return '?'
		}
		return r
	}, value))
}

// placeholder returns the stable stand-in of value.
func (m *Masker) placeholder(kind, value string) string {
	key := kind + "\x00" + strings.ToLower(value)
	m.mu.Lock()
	defer m.mu.Unlock()
	if known, ok := m.ids[key]; ok {
		return known
	}
	if len(m.ids) >= maxPlaceholders {
		return "<" + kind + "-other>"
	}
	made := fmt.Sprintf("<%s-%d>", kind, m.first+m.counts[kind])
	m.counts[kind]++
	m.ids[key] = made
	return made
}

func (m *Masker) scrubHome(value string) string {
	if m.home == nil {
		return value
	}
	return m.home.ReplaceAllString(value, "~$1")
}

// homePattern matches home only as a whole path element, so /Users/ann does not rewrite /Users/anna.
func homePattern(home string) *regexp.Regexp {
	home = strings.TrimSpace(home)
	if home == "" {
		return nil
	}
	home = strings.TrimRight(filepath.Clean(home), `/\`)
	if len(home) < 3 {
		return nil
	}
	flags := ""
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		flags = "(?i)" // case-insensitive file systems by default
	}
	return regexp.MustCompile(flags + regexp.QuoteMeta(home) + `([/\\"'\s,;:)\]]|$)`)
}

// parkBase starts the private use area. A finished part of the text is swapped for one such rune, which no rule matches.
const (
	parkBase  = 0xE000
	parkLimit = 0x1900
)

type pass struct {
	m      *Masker
	text   string
	parked []string
}

func (p *pass) park(value string) string {
	if len(p.parked) >= parkLimit {
		panic("too many masked parts")
	}
	p.parked = append(p.parked, value)
	return string(rune(parkBase + len(p.parked) - 1))
}

func isParked(r rune) bool { return r >= parkBase && r < parkBase+parkLimit }

func (p *pass) replace(pattern *regexp.Regexp, mask func(string) string) {
	p.text = pattern.ReplaceAllStringFunc(p.text, func(match string) string { return p.park(mask(match)) })
}

func (p *pass) result() string { return p.restore(p.text) }

// The mapping must see the value itself: a parked rune means something else in every pass.
func (p *pass) path(value string) string { return p.m.path(p.restore(value)) }
func (p *pass) host(value string) string { return p.m.host(p.restore(value)) }
func (p *pass) url(value string) string  { return p.m.url(p.restore(value)) }
func (p *pass) named(kind, value string) string {
	return p.m.placeholder(kind, p.restore(value))
}

func (p *pass) restore(text string) string { return p.restoreBelow(text, len(p.parked)) }

// restoreBelow only accepts parts made before the one that holds text, so it always ends.
func (p *pass) restoreBelow(text string, limit int) string {
	if strings.IndexFunc(text, isParked) < 0 {
		return text
	}
	var b strings.Builder
	for _, r := range text {
		if isParked(r) {
			index := int(r - parkBase)
			if index >= limit {
				panic("a masked part refers to a later one")
			}
			b.WriteString(p.restoreBelow(p.parked[index], index))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (m *Masker) text(value string) string {
	names := m.names.Load()
	if !strings.ContainsAny(value, `/\.:@~"'`) && !strings.Contains(value, " ") && !names.any(value) {
		return value
	}
	if generatedID.MatchString(value) {
		return value
	}
	truncated := len(value) > maxTextBytes
	if truncated {
		value = strings.ToValidUTF8(value[:maxTextBytes], "")
	}
	p := &pass{m: m, text: m.scrubHome(value)}
	p.keep(placeholderPattern)
	p.times()
	// Names come first, while they still stand on their own: "asset zeus is down" and "zeus:22" both hold one.
	p.knownPhrases(names)
	p.replace(urlPattern, p.url)
	p.quoted(names)
	p.fileErrors()
	p.addresses()
	p.absolutePaths()
	p.knownWords(names)
	p.contextNames()
	p.hostPorts()
	p.domains()
	p.relativePaths()
	out := p.result()
	if truncated {
		out += "[truncated]"
	}
	return out
}

func (p *pass) keep(pattern *regexp.Regexp) {
	p.replace(pattern, func(match string) string { return match })
}

// times keeps clock times. A run of two-digit groups with more of them around it is part of an address.
func (p *pass) times() {
	var b strings.Builder
	end := 0
	for _, at := range timestamp.FindAllStringIndex(p.text, -1) {
		if addressBefore.MatchString(p.text[max(0, at[0]-2):at[0]]) || addressAfter.MatchString(p.text[at[1]:min(len(p.text), at[1]+2)]) {
			continue
		}
		b.WriteString(p.text[end:at[0]])
		b.WriteString(p.park(p.text[at[0]:at[1]]))
		end = at[1]
	}
	b.WriteString(p.text[end:])
	p.text = b.String()
}

func (p *pass) addresses() {
	p.replace(urlPattern, p.url)
	p.replace(emailPattern, func(match string) string { return p.named("email", match) })
	p.replace(userAtHost, func(match string) string {
		at := strings.LastIndexByte(match, '@')
		return p.named("user", match[:at]) + "@" + p.host(match[at+1:])
	})
	p.ips()
	p.replace(fingerprint, func(match string) string { return p.named("fingerprint", match) })
}

func (p *pass) ips() {
	p.text = ipv6Candidate.ReplaceAllStringFunc(p.text, func(match string) string {
		bare := strings.Trim(match, "[].")
		if address, err := netip.ParseAddr(bare); err != nil || !address.Is6() {
			return match
		}
		return strings.Replace(match, bare, p.park(p.host(bare)), 1)
	})
	p.text = replaceIndexed(ipv4Pattern, p.text, func(match, before string) string {
		// Chrome/131.0.0.0 and v1.2.3.4 are versions.
		if last, _ := utf8.DecodeLastRuneInString(before); last == '.' || last == 'v' || alphanumeric(last) || versionPrefix.MatchString(before) {
			return match
		}
		if _, err := netip.ParseAddr(match); err != nil {
			return match
		}
		return p.park(p.host(match))
	})
}

// replaceIndexed also passes the few bytes before a match.
func replaceIndexed(pattern *regexp.Regexp, text string, mask func(match, before string) string) string {
	var b strings.Builder
	end := 0
	for _, at := range pattern.FindAllStringIndex(text, -1) {
		b.WriteString(text[end:at[0]])
		b.WriteString(mask(text[at[0]:at[1]], text[max(0, at[0]-utf8.UTFMax):at[0]]))
		end = at[1]
	}
	b.WriteString(text[end:])
	return b.String()
}

// quoted masks quoted text. Errors quote what the user typed, so only values known to be harmless are kept.
func (p *pass) quoted(names *nameSet) {
	mask := func(inner string) string {
		switch {
		case inner == "", quotedWords[strings.ToLower(inner)], generatedID.MatchString(inner), digits(inner):
			return p.park(inner)
		case strings.IndexFunc(inner, func(r rune) bool { return !isParked(r) }) < 0:
			return inner
		case names != nil && names.words[strings.ToLower(inner)] != "":
			return p.park(p.named(names.words[strings.ToLower(inner)], inner))
		case absolutePath.MatchString(inner) && !strings.ContainsAny(inner, "\n"):
			return p.park(p.path(inner))
		case netipOrDomain(inner):
			return p.park(p.host(inner))
		}
		return p.park(p.named("text", inner))
	}
	p.text = doubleQuoted.ReplaceAllStringFunc(p.text, func(match string) string {
		return `"` + mask(match[1:len(match)-1]) + `"`
	})
	p.text = otherQuoted.ReplaceAllStringFunc(p.text, func(match string) string {
		g := otherQuoted.FindStringSubmatch(match)
		return g[1] + g[2] + mask(g[3]) + g[4]
	})
}

// fileErrors masks the subject of "open <path>: reason", where the path may hold spaces.
func (p *pass) fileErrors() {
	p.text = pathError.ReplaceAllStringFunc(p.text, func(match string) string {
		g := pathError.FindStringSubmatch(match)
		return g[1] + p.park(p.path(g[2])) + g[3]
	})
	p.text = plainFileError.ReplaceAllStringFunc(p.text, func(match string) string {
		g := plainFileError.FindStringSubmatch(match)
		if fileErrorWords[strings.ToLower(g[2])] || strings.IndexFunc(g[2], isParked) >= 0 {
			return match
		}
		return g[1] + p.park(p.path(g[2])) + g[3]
	})
}

func (p *pass) absolutePaths() {
	p.text = absolutePath.ReplaceAllStringFunc(p.text, func(match string) string {
		g := absolutePath.FindStringSubmatch(match)
		if appBundleFile.MatchString(g[2]) {
			return g[1] + p.park(g[2])
		}
		return g[1] + p.park(p.path(g[2]))
	})
}

// contextNames masks names without a dot where the sentence says what they are.
func (p *pass) contextNames() {
	p.text = hostContext.ReplaceAllStringFunc(p.text, func(match string) string {
		g := hostContext.FindStringSubmatch(match)
		if everydayWords[strings.ToLower(g[2])] {
			return match
		}
		return g[1] + p.park(p.host(g[2]))
	})
	p.text = userContext.ReplaceAllStringFunc(p.text, func(match string) string {
		g := userContext.FindStringSubmatch(match)
		if everydayWords[strings.ToLower(g[2])] {
			return match
		}
		return g[1] + p.park(p.named("user", g[2]))
	})
}

func (p *pass) hostPorts() {
	p.text = hostPort.ReplaceAllStringFunc(p.text, func(match string) string {
		colon := strings.LastIndexByte(match, ':')
		host := match[:colon]
		if digits(host) || everydayWords[strings.ToLower(host)] || sourceFile.MatchString(host) {
			return match
		}
		return p.park(p.host(host)) + match[colon:]
	})
}

func (p *pass) domains() {
	p.text = domainPattern.ReplaceAllStringFunc(p.text, func(match string) string {
		if !isDomain(match) || publicHosts[strings.ToLower(match)] {
			return match
		}
		return p.park(p.host(match))
	})
}

func (p *pass) relativePaths() {
	p.text = relativePath.ReplaceAllStringFunc(p.text, func(match string) string {
		g := relativePath.FindStringSubmatch(match)
		if harmlessSlash.MatchString(g[2]) {
			return match
		}
		return g[1] + p.park(p.path(g[2]))
	})
}

func (n *nameSet) any(value string) bool {
	if n == nil {
		return false
	}
	lower := strings.ToLower(value)
	if _, ok := n.words[lower]; ok {
		return true
	}
	for _, token := range strings.FieldsFunc(lower, func(r rune) bool { return !alphanumeric(r) }) {
		if _, ok := n.words[token]; ok {
			return true
		}
	}
	for _, phrase := range n.phrases {
		if strings.Contains(lower, phrase.Value) {
			return true
		}
	}
	return false
}

func (p *pass) knownPhrases(names *nameSet) {
	if names == nil {
		return
	}
	lower := strings.ToLower(p.text)
	for _, name := range names.phrases {
		if !strings.Contains(lower, name.Value) {
			continue
		}
		pattern := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(name.Value))
		kind, wide := name.Kind, !isASCII(name.Value) // Chinese and similar text has no spaces between words
		source := p.text
		var b strings.Builder
		end := 0
		for _, at := range pattern.FindAllStringIndex(source, -1) {
			before, _ := utf8.DecodeLastRuneInString(source[:at[0]])
			after, _ := utf8.DecodeRuneInString(source[at[1]:])
			if !wide && (at[0] > 0 && alphanumeric(before) || at[1] < len(source) && alphanumeric(after)) {
				continue
			}
			b.WriteString(source[end:at[0]])
			b.WriteString(p.park(p.m.placeholder(kind, name.Value)))
			end = at[1]
		}
		b.WriteString(source[end:])
		p.text = b.String()
		lower = strings.ToLower(p.text)
	}
}

func (p *pass) knownWords(names *nameSet) {
	if names == nil || len(names.words) == 0 {
		return
	}
	p.text = wordPattern.ReplaceAllStringFunc(p.text, func(match string) string {
		if kind, ok := names.words[strings.ToLower(match)]; ok {
			return p.park(p.m.placeholder(kind, match))
		}
		return match
	})
}

// host keeps loopback addresses and well-known public hosts, and says whether an address is a private one.
func (m *Masker) host(host string) string {
	bare := strings.Trim(host, "[]")
	if address, err := netip.ParseAddr(bare); err == nil {
		address = address.Unmap()
		switch {
		case address.IsLoopback(), address.IsUnspecified():
			return host
		case address.IsPrivate(), address.IsLinkLocalUnicast():
			return strings.Replace(host, bare, m.placeholder("lan-ip", address.String()), 1)
		}
		return strings.Replace(host, bare, m.placeholder("ip", address.String()), 1)
	}
	if bare == "" || strings.EqualFold(bare, "localhost") || publicHosts[strings.ToLower(bare)] || isPlaceholder(bare) {
		return host
	}
	if names := m.names.Load(); names != nil {
		if kind, ok := names.words[strings.ToLower(bare)]; ok {
			return m.placeholder(kind, bare)
		}
	}
	return m.placeholder("host", strings.TrimSuffix(bare, "."))
}

func (m *Masker) url(match string) string {
	scheme, rest, _ := strings.Cut(match, "://")
	tail := ""
	for len(rest) > 0 && strings.ContainsRune(`.,:;)]}\`, rune(rest[len(rest)-1])) {
		rest, tail = rest[:len(rest)-1], rest[len(rest)-1:]+tail
	}
	if strings.HasPrefix(tail, "]") && strings.Contains(rest, "[") && !strings.Contains(rest, "]") {
		rest, tail = rest+"]", tail[1:]
	}
	authority, path := rest, ""
	if at := strings.IndexAny(rest, "/?#"); at >= 0 {
		authority, path = rest[:at], rest[at:]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[at+1:]
	}
	port := ""
	if at := strings.LastIndexByte(authority, ':'); at >= 0 && !strings.HasSuffix(authority, "]") {
		authority, port = authority[:at], authority[at:]
	}
	if path != "" && path != "/" && !isPlaceholder(path[1:]) {
		path = "/" + m.placeholder("path", path)
	}
	return scheme + "://" + m.host(authority) + port + path + tail
}

// path masks each unknown element on its own, so depth, common parents and file types stay visible.
func (m *Masker) path(path string) string {
	separator := "/"
	if strings.Contains(path, `\`) {
		separator = `\`
	}
	leading := path[:len(path)-len(strings.TrimLeft(path, `/\`))]
	trailing := ""
	if len(path) > len(leading) && strings.HasSuffix(path, separator) {
		trailing = separator
	}
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' })
	owner := false // the next element is an account name
	for i, part := range parts {
		wasOwner := owner
		owner = strings.EqualFold(part, "Users") || part == "home"
		switch {
		case isPlaceholder(part):
		case wasOwner && part != "~":
			parts[i] = m.placeholder("user", part)
		case i == 0 && len(part) == 2 && part[1] == ':', commonFolders[part], part == appSupport, generatedID.MatchString(part):
		default:
			extension := ""
			if at := strings.LastIndexByte(part, '.'); at > 0 && plainExtensions[strings.ToLower(part[at+1:])] {
				extension = part[at:]
				if isPlaceholder(part[:at]) {
					continue
				}
			}
			parts[i] = m.placeholder("name", part) + extension
		}
	}
	return leading + strings.Join(parts, separator) + trailing
}

func isPlaceholder(value string) bool {
	return value != "" && placeholderPattern.FindString(value) == value
}

func isDomain(value string) bool {
	value = strings.ToLower(strings.TrimSuffix(value, "."))
	suffix, listed := publicsuffix.PublicSuffix(value)
	return suffix != value && (listed || strings.Contains(suffix, ".") || privateSuffixes[suffix])
}

func netipOrDomain(value string) bool {
	if _, err := netip.ParseAddr(strings.Trim(value, "[]")); err == nil {
		return true
	}
	return domainPattern.FindString(value) == value && isDomain(value)
}

func isASCII(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
}

func alphanumeric(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func digits(value string) bool { return strings.Trim(value, "0123456789") == "" }

func allParked(value string) bool {
	return value != "" && strings.IndexFunc(value, func(r rune) bool { return !isParked(r) }) < 0
}
