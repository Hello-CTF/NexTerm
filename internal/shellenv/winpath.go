package shellenv

import "strings"

// mergeWindowsPATH joins Windows PATH lists in order, keeping the first of entries that differ only in case or a
// trailing separator. Entries that are not absolute (empty, relative or an unexpanded %VARIABLE%) are dropped,
// as a command is never looked up in them.
func mergeWindowsPATH(lists ...string) string {
	seen := map[string]bool{}
	var merged []string
	for _, list := range lists {
		for _, entry := range strings.Split(list, ";") {
			entry = strings.Trim(strings.TrimSpace(entry), `"`)
			if !windowsAbsolute(entry) {
				continue
			}
			key := strings.ToLower(strings.TrimRight(entry, `\/`))
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, entry)
		}
	}
	return strings.Join(merged, ";")
}

// windowsAbsolute reports a drive path such as C:\Tools or a UNC path such as \\server\share.
func windowsAbsolute(path string) bool {
	if strings.HasPrefix(path, `\\`) {
		return len(path) > 2
	}
	if len(path) < 3 || path[1] != ':' || (path[2] != '\\' && path[2] != '/') {
		return false
	}
	letter := path[0] | 0x20
	return letter >= 'a' && letter <= 'z'
}
