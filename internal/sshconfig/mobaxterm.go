package sshconfig

import (
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"os"
	"regexp"
	"strings"
)

// mobaSSHType is the session type code MobaXterm writes for SSH bookmarks.
const mobaSSHType = "109"

// Field positions in the %-separated settings of a MobaXterm SSH bookmark.
const (
	mobaFieldHost        = 1
	mobaFieldPort        = 2
	mobaFieldUser        = 3
	mobaFieldGatewayHost = 8
	mobaFieldKey         = 14
)

var mobaPathVariable = regexp.MustCompile(`^_[A-Za-z]+_`)

// PreviewMobaXterm reads the bookmarks of a MobaXterm.ini file.
func PreviewMobaXterm(path string, existing []ExistingAsset, existingKeys []ExistingKey, limits Limits) (*ImportPreview, error) {
	data, err := readClientFile(path)
	if err != nil {
		return nil, err
	}
	text, assumed := decodeClientTextLegacy(data)
	result, err := ParseMobaXterm(text, path, limits)
	if err != nil {
		return nil, err
	}
	reportAssumedEncoding(result, path, assumed)
	return previewClientResult(SourceMobaXterm, result, existing, existingKeys, limits), nil
}

// ParseMobaXterm maps the SSH bookmarks of MobaXterm.ini to hosts. Each [Bookmarks] or [Bookmarks_N] section is one
// folder named by its SubRep value; a bookmark line is name=#type#settings#terminal#....
func ParseMobaXterm(text, where string, limits Limits) (*Result, error) {
	c := newClientCollector("MobaXterm", limits)
	home, _ := os.UserHomeDir()
	found := false
	for _, section := range parseINI(text) {
		if !strings.HasPrefix(strings.ToLower(section.name), "bookmarks") {
			continue
		}
		found = true
		group := section.get("SubRep")
		for _, key := range section.keys {
			lower := strings.ToLower(key)
			if lower == "subrep" || lower == "imgnum" {
				continue
			}
			value := section.get(key)
			if !strings.HasPrefix(value, "#") {
				continue
			}
			parts := strings.Split(value, "#")
			if len(parts) < 3 {
				continue
			}
			sessionType := strings.TrimSpace(parts[1])
			if sessionType != mobaSSHType {
				c.diagnose("session-protocol-skipped", where, msg.T("Session %q is not an SSH session (MobaXterm type %s); skipped"), key, sessionType)
				continue
			}
			fields := strings.Split(parts[2], "%")
			field := func(index int) string {
				if index < len(fields) {
					return strings.TrimSpace(fields[index])
				}
				return ""
			}
			item := clientSession{
				name:     key,
				group:    group,
				protocol: "ssh",
				host:     field(mobaFieldHost),
				port:     field(mobaFieldPort),
				username: field(mobaFieldUser),
				where:    where,
			}
			if gateway := field(mobaFieldGatewayHost); gateway != "" {
				item.warnings = append(item.warnings, msg.Sprintf("The session's SSH gateway %s is not imported; set a jump host on the asset if needed", gateway))
			}
			if keyFile := field(mobaFieldKey); keyFile != "" {
				keyFile = strings.Replace(keyFile, "_ProfileDir_", home, 1)
				if mobaPathVariable.MatchString(keyFile) {
					item.keyWarning = msg.Sprintf("Private key path %s uses a MobaXterm path variable and cannot be resolved; bind a key to this host after importing", keyFile)
				} else {
					item.keyFile = keyFile
				}
			}
			c.add(item)
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: no [Bookmarks] section in %s", ErrNoClientSessions, where)
	}
	return c.finish("MobaXterm"), nil
}
