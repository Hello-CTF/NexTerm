// Package sshconfig parses OpenSSH client config files into bounded import previews.
package sshconfig

import (
	"bufio"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

type Limits struct {
	MaxFileBytes    int64
	MaxLineBytes    int
	MaxIncludeDepth int
	MaxFiles        int
	MaxHosts        int
	MaxKeys         int
	// GenerateJumpHosts makes a ProxyJump hop that names no Host alias a host of its own (see addLiteralJumpHosts).
	// The import sets it; other consumers keep one host per Host alias.
	GenerateJumpHosts bool
	// RootDir confines the root config file and every file reached through
	// Include directives (after glob expansion and symlink resolution) to its
	// directory tree. Empty disables the confinement (desktop behavior).
	RootDir string
}

var DefaultLimits = Limits{
	MaxFileBytes:    1 << 20,
	MaxLineBytes:    64 << 10,
	MaxIncludeDepth: 8,
	MaxFiles:        128,
	MaxHosts:        10000,
	MaxKeys:         10000,
}

type Host struct {
	Alias         string
	Hostname      string
	Port          int
	Username      string
	IdentityFiles []string
	ProxyJump     string
	Source        string
	// Group and AuthMethod are only set by the parsers of other clients' session files and of pasted text: the
	// session's folder path, and "password" or "key" when the host authenticates with a password or key file that is
	// never imported. Warnings are notes about settings the import drops.
	Group      string
	AuthMethod string
	Warnings   []string
	// GeneratedJump marks a host made from a ProxyJump hop that names no Host alias. The preview drops it when an
	// existing asset already has that name, because the jump then resolves to that asset.
	GeneratedJump bool
}

type Diagnostic struct {
	Code    string
	Source  string
	Message string
}

type Result struct {
	Hosts       []Host
	Diagnostics []Diagnostic
	Truncated   bool
}

type fileParser struct {
	limits   Limits
	result   Result
	visited  map[string]bool
	active   map[string]bool
	files    int
	blocks   []*block
	boundary string
	// literal, general and reportedTokens are set by resolveHosts for resolveAlias: the blocks naming each alias, the
	// global and wildcard blocks, and the HostName tokens already reported.
	literal        map[string][]int
	general        []int
	reportedTokens map[string]bool
	// textOnly parses pasted text: no file is opened for Include, and IdentityFile paths stay as written.
	textOnly bool
	// rootDir is the directory of the root config file; relative Include paths resolve against it first.
	rootDir string
}

type directive struct {
	key  string
	val  string
	line int
}

// block is one Host section, or a global section (directives before the first Host of a file), which applies to
// every host. Blocks keep file order with includes expanded in place: the order OpenSSH applies them in.
type block struct {
	global     bool
	patterns   []string
	directives []directive
	source     string
	line       int
}

func Parse(path string, limits Limits) (*Result, error) {
	limits = withDefaultLimits(limits)
	p := &fileParser{
		limits:  limits,
		visited: map[string]bool{},
		active:  map[string]bool{},
	}
	abs, err := filepath.Abs(expandPath(path))
	if err != nil {
		return nil, err
	}
	if limits.RootDir != "" {
		boundary, err := filepath.Abs(limits.RootDir)
		if err != nil {
			return nil, err
		}
		p.boundary = canonicalHomePath(boundary)
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, err
		}
		if !pathWithinDir(p.boundary, resolved) {
			return nil, fmt.Errorf("sshconfig: %s escapes root boundary %s", abs, p.boundary)
		}
		abs = resolved
	}
	p.rootDir = filepath.Dir(abs)
	if err := p.parseFile(abs, 0); err != nil {
		return nil, err
	}
	p.resolveHosts()
	p.addLiteralJumpHosts()
	return &p.result, nil
}

// TextSource is the Source of hosts and diagnostics parsed from pasted config text.
const TextSource = "pasted"

// ParseText parses OpenSSH config text that was pasted or uploaded instead of read from a path on this machine. It
// opens no file: every Include is reported and skipped, and IdentityFile paths, which belong to the machine the text
// came from, are dropped with a warning on each host that names one.
func ParseText(text string, limits Limits) (*Result, error) {
	limits = withDefaultLimits(limits)
	if int64(len(text)) > limits.MaxFileBytes {
		return nil, fmt.Errorf("sshconfig: pasted config exceeds size limit %d", limits.MaxFileBytes)
	}
	p := &fileParser{limits: limits, visited: map[string]bool{}, active: map[string]bool{}, textOnly: true}
	if err := p.parseReader(strings.NewReader(text), TextSource, 0); err != nil {
		return nil, err
	}
	p.resolveHosts()
	p.addLiteralJumpHosts()
	for i := range p.result.Hosts {
		host := &p.result.Hosts[i]
		if len(host.IdentityFiles) == 0 {
			continue
		}
		host.Warnings = append(host.Warnings, msg.Sprintf("IdentityFile %s was not read: pasted configs do not read key files. After the import this host uses key authentication without a bound credential, so bind a key to it.", sanitizeValue(strings.Join(host.IdentityFiles, "、"))))
		host.IdentityFiles = nil
		host.AuthMethod = "key"
	}
	return &p.result, nil
}

func pathWithinDir(boundary, path string) bool {
	rel, err := filepath.Rel(boundary, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ssh", "config")
}

func withDefaultLimits(l Limits) Limits {
	d := DefaultLimits
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = d.MaxFileBytes
	}
	if l.MaxLineBytes <= 0 {
		l.MaxLineBytes = d.MaxLineBytes
	}
	if l.MaxIncludeDepth <= 0 {
		l.MaxIncludeDepth = d.MaxIncludeDepth
	}
	if l.MaxFiles <= 0 {
		l.MaxFiles = d.MaxFiles
	}
	if l.MaxHosts <= 0 {
		l.MaxHosts = d.MaxHosts
	}
	if l.MaxKeys <= 0 {
		l.MaxKeys = d.MaxKeys
	}
	return l
}

func (p *fileParser) parseFile(path string, depth int) error {
	if p.active[path] {
		p.diagnose("include-cycle", path, 0, msg.T("Include cycle; skipped %s"), path)
		return nil
	}
	if p.visited[path] {
		return nil
	}
	if depth > p.limits.MaxIncludeDepth {
		p.diagnose("include-depth-exceeded", path, 0, msg.T("Include nesting exceeds the limit of %d"), p.limits.MaxIncludeDepth)
		return nil
	}
	if p.files >= p.limits.MaxFiles {
		if !p.result.Truncated {
			p.result.Truncated = true
			p.diagnose("limit-truncated", path, 0, msg.T("Config file count exceeds the limit of %d"), p.limits.MaxFiles)
		}
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > p.limits.MaxFileBytes {
		if depth == 0 {
			return fmt.Errorf("sshconfig: %s exceeds size limit %d", path, p.limits.MaxFileBytes)
		}
		p.diagnose("file-too-large", path, 0, msg.T("The included file exceeds the size limit of %d bytes"), p.limits.MaxFileBytes)
		return nil
	}

	p.visited[path] = true
	p.active[path] = true
	p.files++
	defer delete(p.active, path)

	f, err := openSharedDelete(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return p.parseReader(f, path, depth)
}

func (p *fileParser) parseReader(f io.Reader, path string, depth int) error {
	var cur *block
	var global *block
	inMatch := false

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), p.limits.MaxLineBytes)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := splitDirective(line)
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "host":
			inMatch = false
			cur = &block{patterns: strings.Fields(val), source: path, line: lineNo}
			p.blocks = append(p.blocks, cur)
			for _, pattern := range cur.patterns {
				if isWildcardPattern(pattern) {
					p.diagnose("host-pattern-skipped", path, lineNo, msg.T("Wildcard Host pattern %q is not imported as a host; its settings apply to matching hosts"), pattern)
				}
			}
			continue
		case "match":
			cur = nil
			inMatch = true
			p.diagnose("match-skipped", path, lineNo, "%s", msg.T("Match blocks are not supported; their settings are skipped"))
			continue
		case "include":
			if p.textOnly {
				p.diagnose("include-not-read", path, lineNo, msg.T("Pasted configs do not read Include files, so hosts in %s were not imported. Paste the content of those files as well."), val)
				continue
			}
			if cur != nil || inMatch {
				p.diagnose("include-ignored", path, lineNo, "%s", msg.T("Include inside a Host or Match block ignored"))
				continue
			}
			// Directives after the included files belong to a new global section, so file order is kept.
			global = nil
			for _, match := range p.includeMatches(filepath.Dir(path), val) {
				if p.boundary != "" {
					resolved, err := filepath.EvalSymlinks(match)
					if err != nil || !pathWithinDir(p.boundary, resolved) {
						p.diagnose("include-out-of-bounds", match, 0, msg.T("The included file is outside the allowed directory %s"), p.boundary)
						continue
					}
					match = resolved
				}
				if err := p.parseFile(match, depth+1); err != nil {
					return err
				}
			}
			continue
		}
		if inMatch {
			continue
		}
		lower := strings.ToLower(key)
		switch lower {
		case "hostname", "user", "identityfile", "proxyjump", "proxycommand":
		case "port":
			if port, err := strconv.Atoi(val); err != nil || port < 1 || port > 65535 {
				p.diagnose("invalid-port", path, lineNo, msg.T("Port %q is invalid and ignored"), val)
				continue
			}
		default:
			continue
		}
		target := cur
		if target == nil {
			if global == nil {
				global = &block{global: true, source: path, line: lineNo}
				p.blocks = append(p.blocks, global)
			}
			target = global
		}
		target.directives = append(target.directives, directive{key: lower, val: val, line: lineNo})
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("sshconfig: %s: %w", path, err)
	}
	return nil
}

// resolveHosts turns every concrete Host alias into a host, applying the directives of each block that matches the
// alias in file order with the first value winning, as OpenSSH does. Wildcard and negated patterns only contribute
// settings; repeated blocks for one alias merge.
func (p *fileParser) resolveHosts() {
	type aliasEntry struct {
		alias  string
		source string
	}
	var aliases []aliasEntry
	firstSource := map[string]string{}
	literal := map[string][]int{}
	var general []int
	for idx, b := range p.blocks {
		if b.global {
			general = append(general, idx)
			continue
		}
		wildcard := false
		for _, pattern := range b.patterns {
			if isWildcardPattern(pattern) {
				wildcard = true
			}
		}
		if wildcard {
			general = append(general, idx)
		}
		for _, pattern := range b.patterns {
			if isWildcardPattern(pattern) {
				continue
			}
			alias := sanitizeValue(pattern)
			if alias == "" {
				continue
			}
			if !wildcard {
				if list := literal[alias]; len(list) == 0 || list[len(list)-1] != idx {
					literal[alias] = append(list, idx)
				}
			}
			if source, dup := firstSource[alias]; dup {
				p.diagnose("duplicate-alias", b.source, b.line, msg.T("Host %q is already defined in %s; the settings are merged and earlier values win"), alias, source)
				continue
			}
			firstSource[alias] = b.source
			aliases = append(aliases, aliasEntry{alias: alias, source: b.source})
		}
	}

	p.literal, p.general, p.reportedTokens = literal, general, map[string]bool{}
	for _, entry := range aliases {
		if len(p.result.Hosts) >= p.limits.MaxHosts {
			if !p.result.Truncated {
				p.result.Truncated = true
				p.diagnose("limit-truncated", entry.source, 0, msg.T("Host count exceeds the limit of %d"), p.limits.MaxHosts)
			}
			return
		}
		p.result.Hosts = append(p.result.Hosts, p.resolveAlias(entry.alias, entry.source))
	}
}

// resolveAlias applies every block that matches alias in file order, the first value winning.
func (p *fileParser) resolveAlias(alias, source string) Host {
	host := Host{Alias: alias, Source: source}
	var hostname, username, proxyJump, proxyCommand string
	var hostnameDirective directive
	var hostnameSource string
	apply := func(b *block) {
		for _, d := range b.directives {
			switch d.key {
			case "hostname":
				if hostname == "" {
					hostname = d.val
					hostnameDirective = d
					hostnameSource = b.source
				}
			case "port":
				if host.Port == 0 {
					host.Port, _ = strconv.Atoi(d.val)
				}
			case "user":
				if username == "" {
					username = d.val
				}
			case "identityfile":
				ident := d.val
				if !p.textOnly {
					ident = expandPath(ident)
				}
				if !containsString(host.IdentityFiles, ident) {
					host.IdentityFiles = append(host.IdentityFiles, ident)
				}
			case "proxyjump":
				// OpenSSH keeps whichever of ProxyJump and ProxyCommand comes first.
				if proxyJump == "" && proxyCommand == "" {
					proxyJump = d.val
				}
			case "proxycommand":
				if proxyJump == "" && proxyCommand == "" {
					proxyCommand = d.val
				}
			}
		}
	}
	// literal[alias] (blocks naming the alias) and general (global and wildcard blocks) are both ascending block
	// indexes; merge them to keep file order.
	lits := p.literal[alias]
	i, j := 0, 0
	for i < len(lits) || j < len(p.general) {
		if j >= len(p.general) || i < len(lits) && lits[i] < p.general[j] {
			apply(p.blocks[lits[i]])
			i++
			continue
		}
		if b := p.blocks[p.general[j]]; b.global || hostPatternsMatch(b.patterns, alias) {
			apply(b)
		}
		j++
	}
	if hostname != "" {
		expanded, unsupported := expandHostnameTokens(hostname, alias)
		hostname = expanded
		for _, token := range unsupported {
			where := fmt.Sprintf("%s:%d", hostnameSource, hostnameDirective.line)
			if p.reportedTokens[where+token] {
				continue
			}
			p.reportedTokens[where+token] = true
			p.diagnose("hostname-token-unsupported", hostnameSource, hostnameDirective.line, msg.T("%s in HostName cannot be expanded yet and is kept as written"), token)
		}
	}
	host.Hostname = sanitizeValue(hostname)
	host.Username = sanitizeValue(username)
	host.ProxyJump = sanitizeValue(proxyJump)
	if host.Hostname == "" {
		host.Hostname = alias
	}
	if host.Port == 0 {
		host.Port = 22
	}
	if command := sanitizeValue(proxyCommand); command != "" && !strings.EqualFold(command, "none") {
		host.Warnings = append(host.Warnings, msg.Sprintf("ProxyCommand %q is not imported and this host will connect directly. To connect through a jump host, set one for it after the import.", command))
	}
	return host
}

// addLiteralJumpHosts reports a ProxyJump hop that names a Host alias but overrides its user or port, because an
// asset jump link uses the alias's own settings. With Limits.GenerateJumpHosts it also turns a hop that names no
// alias ("ProxyJump admin@10.0.0.1:2222") into a host of its own, so the hosts behind it import with their jump
// instead of being blocked. Wildcard blocks apply to it as they do when OpenSSH connects to the hop; user and port
// written in the hop win.
func (p *fileParser) addLiteralJumpHosts() {
	byAlias := map[string]int{}
	for i, host := range p.result.Hosts {
		if _, ok := byAlias[strings.ToLower(host.Alias)]; !ok {
			byAlias[strings.ToLower(host.Alias)] = i
		}
	}
	count := len(p.result.Hosts)
	for i := 0; i < count; i++ {
		for _, hop := range parseJumpHops(p.result.Hosts[i].ProxyJump) {
			if hop.host == "" || strings.EqualFold(hop.host, p.result.Hosts[i].Alias) {
				continue
			}
			idx, known := byAlias[strings.ToLower(hop.host)]
			if !known {
				if !p.limits.GenerateJumpHosts {
					continue
				}
				if len(p.result.Hosts) >= p.limits.MaxHosts {
					if !p.result.Truncated {
						p.result.Truncated = true
						p.diagnose("limit-truncated", p.result.Hosts[i].Source, 0, msg.T("Host count exceeds the limit of %d"), p.limits.MaxHosts)
					}
					return
				}
				jump := p.resolveAlias(hop.host, p.result.Hosts[i].Source)
				// The hop's own jump settings are not followed: OpenSSH would, but a generated host stays one link.
				if jump.ProxyJump != "" && !strings.EqualFold(jump.ProxyJump, "none") {
					jump.Warnings = append(jump.Warnings, msg.Sprintf("ProxyJump %s set for it by a wildcard Host was not imported. If needed, set a jump host for it after the import.", jump.ProxyJump))
				}
				jump.ProxyJump = ""
				jump.GeneratedJump = true
				if hop.user != "" {
					jump.Username = hop.user
				}
				if hop.port != 0 {
					jump.Port = hop.port
				}
				jump.Warnings = append(jump.Warnings, msg.Sprintf("Jump host generated automatically for host %q from ProxyJump %s", p.result.Hosts[i].Alias, hop.raw))
				byAlias[strings.ToLower(hop.host)] = len(p.result.Hosts)
				p.result.Hosts = append(p.result.Hosts, jump)
				continue
			}
			target := p.result.Hosts[idx]
			if hop.user != "" && hop.user != target.Username || hop.port != 0 && hop.port != target.Port {
				warning := msg.Sprintf("The user or port given by ProxyJump %s differs from the settings of host %q (%s). After the import the jump host connects with the settings of %q itself.", hop.raw, target.Alias, endpointLabel(target), target.Alias)
				if !containsString(p.result.Hosts[i].Warnings, warning) {
					p.result.Hosts[i].Warnings = append(p.result.Hosts[i].Warnings, warning)
				}
			}
		}
	}
}

func endpointLabel(host Host) string {
	label := fmt.Sprintf("%s:%d", host.Hostname, host.Port)
	if host.Username != "" {
		label = host.Username + "@" + label
	}
	return label
}

type jumpHop struct {
	raw  string
	user string
	host string
	port int
}

// parseJumpHops splits a ProxyJump value into its [user@]host[:port] hops; ssh:// URIs are accepted.
func parseJumpHops(raw string) []jumpHop {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "none") {
		return nil
	}
	var hops []jumpHop
	for _, field := range strings.Split(raw, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		hop := jumpHop{raw: field}
		rest := field
		if at := strings.LastIndex(rest, "@"); at >= 0 {
			hop.user = strings.TrimPrefix(rest[:at], "ssh://")
			rest = rest[at+1:]
		}
		rest = strings.TrimPrefix(rest, "ssh://")
		port := ""
		if strings.HasPrefix(rest, "[") {
			if end := strings.Index(rest, "]"); end > 0 {
				hop.host = rest[1:end]
				port = strings.TrimPrefix(rest[end+1:], ":")
			}
		} else if colon := strings.LastIndex(rest, ":"); colon > 0 && strings.Count(rest, ":") == 1 {
			hop.host, port = rest[:colon], rest[colon+1:]
		} else {
			hop.host = rest
		}
		if value, err := strconv.Atoi(strings.TrimSuffix(port, "/")); err == nil && value >= 1 && value <= 65535 {
			hop.port = value
		}
		hops = append(hops, hop)
	}
	return hops
}

// hostPatternsMatch reports whether a Host line matches alias: some pattern matches and no negated pattern does.
func hostPatternsMatch(patterns []string, alias string) bool {
	matched := false
	for _, pattern := range patterns {
		if negated, ok := strings.CutPrefix(pattern, "!"); ok {
			if matchHostPattern(negated, alias) {
				return false
			}
			continue
		}
		if matchHostPattern(pattern, alias) {
			matched = true
		}
	}
	return matched
}

// matchHostPattern matches s against an OpenSSH pattern, where * matches any run of characters and ? one character.
func matchHostPattern(pattern, s string) bool {
	p, str := []rune(pattern), []rune(s)
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(str) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == str[si]):
			pi++
			si++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// expandHostnameTokens expands the HostName tokens OpenSSH supports there: %h (the host alias) and %%. Any other
// token stays as written and is returned so it can be reported.
func expandHostnameTokens(value, alias string) (string, []string) {
	if !strings.Contains(value, "%") {
		return value, nil
	}
	var out strings.Builder
	var unsupported []string
	for i := 0; i < len(value); i++ {
		if value[i] != '%' || i+1 >= len(value) {
			out.WriteByte(value[i])
			continue
		}
		switch value[i+1] {
		case 'h':
			out.WriteString(alias)
		case '%':
			out.WriteByte('%')
		default:
			token := value[i : i+2]
			if !containsString(unsupported, token) {
				unsupported = append(unsupported, token)
			}
			out.WriteString(token)
		}
		i++
	}
	return out.String(), unsupported
}

func (p *fileParser) diagnose(code, source string, line int, format string, args ...interface{}) {
	where := source
	if line > 0 {
		where = fmt.Sprintf("%s:%d", source, line)
	}
	p.result.Diagnostics = append(p.result.Diagnostics, Diagnostic{
		Code:    code,
		Source:  where,
		Message: fmt.Sprintf(format, args...),
	})
}

func splitDirective(line string) (string, string, bool) {
	line = strings.TrimSpace(stripTrailingComment(line))
	if line == "" {
		return "", "", false
	}
	ws := strings.IndexAny(line, " \t")
	if eq := strings.Index(line, "="); eq >= 0 && (ws < 0 || eq < ws) {
		if key := strings.TrimSpace(line[:eq]); key != "" {
			return key, strings.TrimSpace(line[eq+1:]), true
		}
	}
	parts := strings.Fields(line)
	if len(parts) < 2 {
		return "", "", false
	}
	key := parts[0]
	val := strings.TrimSpace(line[len(key):])
	val = strings.TrimSpace(strings.TrimPrefix(val, "="))
	val = trimQuotes(val)
	if val == "" {
		return "", "", false
	}
	return key, val, true
}

// stripTrailingComment drops a comment that follows a directive on the same line, which OpenSSH allows: a # that
// starts a word outside quotes.
func stripTrailingComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return line[:i]
		}
	}
	return line
}

func trimQuotes(s string) string {
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			return s[1 : len(s)-1]
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// includeMatches resolves an Include value. OpenSSH looks for relative paths in ~/.ssh, the directory of the root
// config, rather than next to the including file; the including file's directory stays as a fallback for a pattern
// that matches nothing there.
func (p *fileParser) includeMatches(includingDir, raw string) []string {
	if p.rootDir == "" || p.rootDir == includingDir {
		return resolveIncludes(includingDir, raw)
	}
	var out []string
	for _, field := range strings.Fields(raw) {
		matches := resolveIncludes(p.rootDir, field)
		if len(matches) == 0 {
			matches = resolveIncludes(includingDir, field)
		}
		out = append(out, matches...)
	}
	return out
}

func resolveIncludes(baseDir, raw string) []string {
	var out []string
	for _, field := range strings.Fields(raw) {
		field = expandPath(strings.Trim(field, `"'`))
		if !filepath.IsAbs(field) {
			field = filepath.Join(baseDir, field)
		}
		matches, err := filepath.Glob(field)
		if err != nil {
			continue
		}
		out = append(out, matches...)
	}
	return out
}

func expandPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, `"'`)
	home, _ := os.UserHomeDir()
	if home != "" {
		expanded := strings.Contains(p, "%d")
		if expanded {
			p = strings.ReplaceAll(p, "%d", home)
		}
		if p == "~" {
			return home
		}
		if strings.HasPrefix(p, "~/") || filepath.Separator == '\\' && strings.HasPrefix(p, `~\`) {
			return filepath.Join(home, p[2:])
		}
		if expanded && filepath.Separator == '\\' {
			return filepath.FromSlash(p)
		}
	}
	return p
}

func isWildcardPattern(pattern string) bool {
	return strings.ContainsAny(pattern, "*?!")
}

func sanitizeValue(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func containsString(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
