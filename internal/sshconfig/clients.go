package sshconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// Session files of other clients are read whole; a session directory of a few
// thousand hosts stays far below these bounds.
const (
	maxClientFileBytes  = 16 << 20
	maxClientFiles      = 10000
	maxClientDepth      = 16
	maxClientTotalBytes = 64 << 20
)

// Import sources for the session stores of other SSH clients.
const (
	SourcePuTTY     = "putty"
	SourceMobaXterm = "mobaxterm"
	SourceXshell    = "xshell"
	SourceSecureCRT = "securecrt"
)

// ErrNoClientSessions reports a file or folder that holds no sessions of the selected client.
var ErrNoClientSessions = errors.New("sshconfig: no sessions of the selected client")

// clientSession is one saved session of another client before it is planned.
type clientSession struct {
	name     string
	group    string
	protocol string
	host     string
	port     string
	username string
	keyFile  string
	// keyWarning replaces the key file when the session names a key NexTerm cannot read directly.
	keyWarning string
	warnings   []string
	where      string
}

// clientCollector turns sessions of one client into parser hosts and diagnostics.
type clientCollector struct {
	client string
	limits Limits
	result Result
}

func newClientCollector(client string, limits Limits) *clientCollector {
	return &clientCollector{client: client, limits: withDefaultLimits(limits)}
}

func (c *clientCollector) diagnose(code, where, format string, args ...any) {
	c.result.Diagnostics = append(c.result.Diagnostics, Diagnostic{Code: code, Source: where, Message: fmt.Sprintf(format, args...)})
}

func (c *clientCollector) add(session clientSession) {
	name := sanitizeValue(session.name)
	if name == "" {
		name = sanitizeValue(session.host)
	}
	if protocol := strings.ToLower(strings.TrimSpace(session.protocol)); protocol != "ssh" {
		c.diagnose("session-protocol-skipped", session.where, msg.T("Session %q uses the %s protocol; NexTerm currently imports only SSH sessions; skipped"), name, session.protocol)
		return
	}
	host := sanitizeValue(session.host)
	username := sanitizeValue(session.username)
	if at := strings.LastIndex(host, "@"); at >= 0 {
		if username == "" {
			username = host[:at]
		}
		host = host[at+1:]
	}
	if host == "" {
		c.diagnose("session-host-missing", session.where, msg.T("Session %q has no host address; skipped"), name)
		return
	}
	port := 22
	if raw := strings.TrimSpace(session.port); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 65535 {
			c.diagnose("invalid-port", session.where, msg.T("Session %q has an invalid port %q; skipped"), name, raw)
			return
		}
		port = value
	}
	if len(c.result.Hosts) >= c.limits.MaxHosts {
		if !c.result.Truncated {
			c.result.Truncated = true
			c.diagnose("limit-truncated", session.where, msg.T("Host count exceeds the limit of %d"), c.limits.MaxHosts)
		}
		return
	}
	item := Host{
		Alias:      name,
		Hostname:   host,
		Port:       port,
		Username:   username,
		Group:      cleanClientGroup(session.group),
		AuthMethod: "password",
		Source:     session.where,
		Warnings:   session.warnings,
	}
	keyFile := sanitizeValue(session.keyFile)
	switch {
	case session.keyWarning != "":
		item.AuthMethod = ""
		item.Warnings = append(item.Warnings, session.keyWarning)
	case strings.EqualFold(filepath.Ext(strings.ReplaceAll(keyFile, `\`, "/")), ".ppk"):
		item.AuthMethod = ""
		item.Warnings = append(item.Warnings, msg.Sprintf("Private key %s is in PuTTY format (.ppk), which NexTerm cannot use directly; export it to OpenSSH format with PuTTYgen, then import the key and bind it to this host", keyFile))
	case keyFile != "":
		item.IdentityFiles = []string{expandPath(keyFile)}
		item.AuthMethod = ""
	}
	if username == "" {
		item.Warnings = append(item.Warnings, msg.T("The session does not store a username; fill it in after importing, otherwise root is used when connecting"))
	}
	c.result.Hosts = append(c.result.Hosts, item)
}

// finish disambiguates sessions that share a name in different folders and reports that no password was imported.
func (c *clientCollector) finish(where string) *Result {
	groupsByName := map[string]map[string]bool{}
	for _, host := range c.result.Hosts {
		lower := strings.ToLower(host.Alias)
		if groupsByName[lower] == nil {
			groupsByName[lower] = map[string]bool{}
		}
		groupsByName[lower][strings.ToLower(host.Group)] = true
	}
	for i := range c.result.Hosts {
		host := &c.result.Hosts[i]
		if host.Group != "" && len(groupsByName[strings.ToLower(host.Alias)]) > 1 {
			host.Alias = host.Group + "/" + host.Alias
		}
	}
	if len(c.result.Hosts) > 0 {
		c.diagnose("password-not-imported", where, msg.T("%s stores passwords encrypted or obfuscated, so they are not imported; hosts that use password authentication need the password entered again when connecting, or bound"), c.client)
	}
	return &c.result
}

// cleanClientGroup normalizes a client folder path to slash-separated, non-empty segments.
func cleanClientGroup(group string) string {
	group = strings.ReplaceAll(group, `\`, "/")
	segments := strings.Split(group, "/")
	out := segments[:0]
	for _, segment := range segments {
		if segment = sanitizeValue(segment); segment != "" && segment != "." && segment != ".." {
			out = append(out, segment)
		}
	}
	return strings.Join(out, "/")
}

// readClientFile reads one bounded session file, following a symlink to a regular file.
func readClientFile(name string) ([]byte, error) {
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("sshconfig: %s is not a regular file", name)
	}
	if info.Size() > maxClientFileBytes {
		return nil, fmt.Errorf("sshconfig: %s exceeds size limit %d", name, maxClientFileBytes)
	}
	file, err := openSharedDelete(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxClientFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxClientFileBytes {
		return nil, fmt.Errorf("sshconfig: %s exceeds size limit %d", name, maxClientFileBytes)
	}
	return data, nil
}

// decodeClientText decodes the text encodings Windows clients write: UTF-8 with or without BOM, UTF-16 (regedit
// exports and Xshell sessions) with a BOM or, little-endian, without one, and the ANSI code page of older files.
// Line endings become "\n".
func decodeClientText(data []byte) string {
	text, _ := decodeClientTextLegacy(data)
	return text
}

// decodeClientTextLegacy also names the legacy code page it had to assume for text that is not Unicode: the file
// does not say which one it uses, so GB18030 (a superset of GBK) is tried first and Windows-1252 is the fallback.
func decodeClientTextLegacy(data []byte) (text, assumed string) {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		text = string(data[3:])
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		text = decodeUTF16(data[2:], false)
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		text = decodeUTF16(data[2:], true)
	case len(data) >= 4 && data[0] != 0 && data[1] == 0 && data[2] != 0 && data[3] == 0:
		text = decodeUTF16(data, false)
	case utf8.Valid(data):
		text = string(data)
	default:
		if decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data); err == nil && !bytes.ContainsRune(decoded, utf8.RuneError) {
			text, assumed = string(decoded), "GB18030"
		} else if decoded, err := charmap.Windows1252.NewDecoder().Bytes(data); err == nil {
			text, assumed = string(decoded), "Windows-1252"
		} else {
			text = string(data)
		}
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n"), assumed
}

// decode decodes one session file and reports a legacy code page it had to assume, since names read with the wrong
// one come out garbled.
func (c *clientCollector) decode(data []byte, where string) string {
	text, assumed := decodeClientTextLegacy(data)
	reportAssumedEncoding(&c.result, where, assumed)
	return text
}

func reportAssumedEncoding(result *Result, where, assumed string) {
	if assumed == "" {
		return
	}
	result.Diagnostics = append(result.Diagnostics, Diagnostic{
		Code:    "encoding-assumed",
		Source:  where,
		Message: msg.Sprintf("%s is not Unicode-encoded and was decoded as %s. If names look garbled, save the file as UTF-8 first.", where, assumed),
	})
}

// ClientDefaultPaths lists where a client keeps its sessions on the given OS, most recent version first. PuTTY has
// none: on Windows its sessions are read from the registry.
func ClientDefaultPaths(source, goos, home string, getenv func(string) string) []string {
	if home == "" {
		return nil
	}
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	join := func(parts ...string) string { return strings.Join(parts, sep) }
	switch source {
	case SourceMobaXterm:
		if goos != "windows" {
			return nil
		}
		paths := []string{join(home, "Documents", "MobaXterm", "MobaXterm.ini")}
		if appdata := getenv("APPDATA"); appdata != "" {
			paths = append(paths, join(appdata, "MobaXterm", "MobaXterm.ini"))
		}
		return paths
	case SourceXshell:
		if goos != "windows" {
			return nil
		}
		base := join(home, "Documents", "NetSarang Computer")
		return []string{
			join(base, "8", "Xshell", "Sessions"),
			join(base, "7", "Xshell", "Sessions"),
			join(base, "6", "Xshell", "Sessions"),
			join(home, "Documents", "NetSarang", "Xshell", "Sessions"),
		}
	case SourceSecureCRT:
		switch goos {
		case "windows":
			if appdata := getenv("APPDATA"); appdata != "" {
				return []string{join(appdata, "VanDyke", "Config", "Sessions")}
			}
			return nil
		case "darwin":
			return []string{join(home, "Library", "Application Support", "VanDyke", "SecureCRT", "Config", "Sessions")}
		default:
			return []string{join(home, ".vandyke", "SecureCRT", "Config", "Sessions")}
		}
	}
	return nil
}

// FindClientDefaultPath returns the first default session location of a client that exists on this machine, and the
// locations it looked at.
func FindClientDefaultPath(source string) (found string, tried []string) {
	home, _ := os.UserHomeDir()
	tried = ClientDefaultPaths(source, runtime.GOOS, home, os.Getenv)
	for _, candidate := range tried {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, tried
		}
	}
	return "", tried
}

func decodeUTF16(data []byte, bigEndian bool) string {
	units := make([]uint16, 0, len(data)/2)
	for i := 0; i+1 < len(data); i += 2 {
		if bigEndian {
			units = append(units, uint16(data[i])<<8|uint16(data[i+1]))
		} else {
			units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
		}
	}
	return string(utf16.Decode(units))
}

type iniSection struct {
	name   string
	values map[string]string
	keys   []string
}

// parseINI splits Windows INI text into sections; keys are matched case-insensitively and keep file order.
func parseINI(text string) []*iniSection {
	var sections []*iniSection
	current := &iniSection{values: map[string]string{}}
	sections = append(sections, current)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = &iniSection{name: strings.TrimSpace(line[1 : len(line)-1]), values: map[string]string{}}
			sections = append(sections, current)
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		lower := strings.ToLower(key)
		if _, seen := current.values[lower]; !seen {
			current.keys = append(current.keys, key)
		}
		current.values[lower] = strings.TrimSpace(value)
	}
	return sections
}

func (s *iniSection) get(key string) string { return s.values[strings.ToLower(key)] }

// walkClientSessions visits the session files with the given extension below dir; the relative directory of each
// file is its folder. Symlinked directories are not followed.
func walkClientSessions(dir, ext string, c *clientCollector, visit func(file, group, name string, data []byte)) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("sshconfig: %s is not a directory", dir)
	}
	files := 0
	var total int64
	found := false
	err = filepath.WalkDir(dir, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if file == dir {
				return walkErr
			}
			c.diagnose("file-unreadable", file, msg.T("Cannot read %s; skipped"), file)
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if rel, relErr := filepath.Rel(dir, file); relErr == nil && rel != "." && strings.Count(filepath.ToSlash(rel), "/")+1 > maxClientDepth {
				c.diagnose("limit-depth", file, msg.T("Directory depth exceeds the limit of %d; skipped %s"), maxClientDepth, file)
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ext) {
			return nil
		}
		// Lstat keeps the walk inside the chosen folder: symlinked files are not followed.
		if li, lerr := os.Lstat(file); lerr != nil || !li.Mode().IsRegular() {
			c.diagnose("file-unreadable", file, msg.T("Cannot read %s; skipped"), file)
			return nil
		}
		if files >= maxClientFiles {
			if !c.result.Truncated {
				c.result.Truncated = true
				c.diagnose("limit-truncated", file, msg.T("Session file count exceeds the limit of %d"), maxClientFiles)
			}
			return filepath.SkipAll
		}
		if info, serr := entry.Info(); serr == nil {
			total += info.Size()
		}
		if total > maxClientTotalBytes {
			if !c.result.Truncated {
				c.result.Truncated = true
				c.diagnose("limit-truncated", file, msg.T("Total session file size exceeds the limit of %d bytes"), int64(maxClientTotalBytes))
			}
			return filepath.SkipAll
		}
		files++
		found = true
		data, err := readClientFile(file)
		if err != nil {
			c.diagnose("file-unreadable", file, msg.T("Cannot read %s; skipped"), file)
			return nil
		}
		rel, err := filepath.Rel(dir, filepath.Dir(file))
		if err != nil || rel == "." {
			rel = ""
		}
		name := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		visit(file, path.Clean("/" + filepath.ToSlash(rel))[1:], name, data)
		return nil
	})
	if err == nil && !found {
		err = ErrNoClientSessions
	}
	return err
}

// previewClientResult plans hosts parsed from another client's sessions.
func previewClientResult(source string, result *Result, existing []ExistingAsset, existingKeys []ExistingKey, limits Limits) *ImportPreview {
	preview := previewHosts(source, result, existing, existingKeys, limits)
	if result.Truncated {
		preview.Truncated = true
	}
	return preview
}
