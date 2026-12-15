package sshconfig

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strings"
)

// PreviewXshell reads the .xsh session files below an Xshell sessions folder; subfolders become groups.
func PreviewXshell(dir string, existing []ExistingAsset, existingKeys []ExistingKey, limits Limits) (*ImportPreview, error) {
	c := newClientCollector("Xshell", limits)
	if err := walkClientSessions(dir, ".xsh", c, func(file, group, name string, data []byte) {
		addXshellSession(c, c.decode(data, file), file, group, name)
	}); err != nil {
		return nil, err
	}
	return previewClientResult(SourceXshell, c.finish("Xshell"), existing, existingKeys, limits), nil
}

func addXshellSession(c *clientCollector, text, where, group, name string) {
	sections := map[string]*iniSection{}
	for _, section := range parseINI(text) {
		sections[strings.ToUpper(section.name)] = section
	}
	get := func(section, key string) string {
		if s := sections[section]; s != nil {
			return s.get(key)
		}
		return ""
	}
	if sections["CONNECTION"] == nil {
		c.diagnose("config-unparsed", where, msg.T("%s is not an Xshell session file; skipped"), where)
		return
	}
	protocol := get("CONNECTION", "Protocol")
	if protocol == "" {
		protocol = "SSH"
	}
	item := clientSession{
		name:     name,
		group:    group,
		protocol: protocol,
		host:     get("CONNECTION", "Host"),
		port:     get("CONNECTION", "Port"),
		username: get("CONNECTION:AUTHENTICATION", "UserName"),
		where:    where,
	}
	// Method 1 is public-key authentication; the key is a name in Xshell's own key store, not a file.
	if key := get("CONNECTION:AUTHENTICATION", "UserKey"); key != "" && get("CONNECTION:AUTHENTICATION", "Method") == "1" {
		item.keyWarning = msg.Sprintf("The session uses the Xshell user key %q, which is stored in Xshell's key manager and cannot be imported directly; export it from Xshell in OpenSSH format, then import the key and bind it to this host", key)
	}
	if proxy := get("CONNECTION:PROXY", "Proxy"); proxy != "" {
		item.warnings = append(item.warnings, msg.Sprintf("The session's proxy %q is not imported; set the proxy again on the asset if needed", proxy))
	}
	c.add(item)
}
