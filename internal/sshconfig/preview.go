package sshconfig

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"slices"
	"strings"
)

type PlanAction string

const (
	PlanAdd              PlanAction = "add"
	PlanSkipDuplicate    PlanAction = "skip-duplicate"
	PlanConflictAlias    PlanAction = "conflict-alias"
	PlanConflictEndpoint PlanAction = "conflict-endpoint"
	PlanBlockedJump      PlanAction = "blocked-jump"
)

type ExistingAsset struct {
	ID        string
	Name      string
	Host      string
	Port      int32
	Username  string
	UpdatedAt int64
}

type ExistingKey struct {
	ID          string
	Name        string
	Fingerprint string
	Path        string
	UpdatedAt   int64
}

type HostPreview struct {
	Alias          string
	Hostname       string
	Port           int
	Username       string
	IdentityFiles  []string
	KeyName        string
	KeyFingerprint string
	ProxyJump      string
	AuthMethod     string
	// Group is the slash-separated folder path the source client filed the
	// session under; empty for OpenSSH and Termius imports.
	Group           string
	Source          string
	Action          PlanAction
	Warnings        []string
	TargetID        string
	TargetUpdatedAt int64
}

type KeyPreview struct {
	Aliases     []string
	Fingerprint string
	KeyType     string
	Path        string
	// AltPaths lists additional paths that resolve to the same key file
	// (symlink alias or target inside the scanned directory); host
	// IdentityFile entries pointing at any of them bind to this key.
	AltPaths        []string
	Source          string
	Action          PlanAction
	Warnings        []string
	TargetID        string
	TargetUpdatedAt int64
	// Encrypted reports a passphrase-protected key file: copying it into the vault needs the passphrase.
	Encrypted bool
}

type ImportPreview struct {
	Source      string
	Hosts       []HostPreview
	Keys        []KeyPreview
	Diagnostics []Diagnostic
	Truncated   bool
}

type endpoint struct {
	host     string
	port     int
	username string
}

// PreviewSSHConfigText plans hosts parsed from pasted config text. It reads no key file.
func PreviewSSHConfigText(result *Result, existing []ExistingAsset, limits Limits) *ImportPreview {
	return previewHosts("ssh-config", result, existing, nil, limits)
}

func PreviewSSHConfig(result *Result, existing []ExistingAsset, existingKeys []ExistingKey, limits Limits) *ImportPreview {
	return previewHosts("ssh-config", result, existing, existingKeys, limits)
}

// previewHosts plans hosts that reference private keys by file path: OpenSSH config and the session files of other
// clients, which share the duplicate, conflict, key and jump planning.
func previewHosts(source string, result *Result, existing []ExistingAsset, existingKeys []ExistingKey, limits Limits) *ImportPreview {
	limits = withDefaultLimits(limits)
	preview := &ImportPreview{Source: source, Diagnostics: result.Diagnostics, Truncated: result.Truncated}
	existingByName, existingByEndpoint := indexExistingAssets(existing)
	batchNames := map[string]endpoint{}
	batchEndpoints := map[endpoint]string{}
	hosts := make([]HostPreview, 0, len(result.Hosts))
	reportedIdentities := map[string]bool{}
	for _, host := range result.Hosts {
		if _, exists := existingByName[strings.ToLower(host.Alias)]; exists && host.GeneratedJump {
			continue
		}
		item := HostPreview{
			Alias:         host.Alias,
			Hostname:      host.Hostname,
			Port:          host.Port,
			Username:      host.Username,
			IdentityFiles: preview.usableIdentityFiles(host.IdentityFiles, reportedIdentities),
			ProxyJump:     host.ProxyJump,
			Group:         host.Group,
			Source:        host.Source,
			Action:        PlanAdd,
			Warnings:      slices.Clone(host.Warnings),
		}
		switch {
		case len(item.IdentityFiles) > 0:
			item.AuthMethod = "key"
		case host.AuthMethod == "password":
			item.AuthMethod = "password"
		case host.AuthMethod == "key":
			// Pasted text: the host names a key file that was not read.
			item.AuthMethod = "key"
		}
		planHostAction(&item, existingByName, existingByEndpoint, batchNames, batchEndpoints)
		ep := endpointOf(item.Hostname, item.Port, item.Username)
		if _, ok := batchNames[strings.ToLower(item.Alias)]; !ok {
			batchNames[strings.ToLower(item.Alias)] = ep
		}
		if _, ok := batchEndpoints[ep]; !ok {
			batchEndpoints[ep] = item.Alias
		}
		hosts = append(hosts, item)
	}
	validateProxyJumps(hosts, existing)
	preview.Hosts = hosts
	preview.Keys = planConfigKeys(preview, hosts, existingKeys, limits)
	return preview
}

// usableIdentityFiles keeps the identity files that exist and reports each skipped one once, so a host without a
// usable file falls back to agent auth instead of a key path OpenSSH would ignore.
func (preview *ImportPreview) usableIdentityFiles(paths []string, reported map[string]bool) []string {
	usable, skipped := UsableIdentityFiles(paths)
	for _, path := range skipped {
		if reported[path] {
			continue
		}
		reported[path] = true
		preview.Diagnostics = append(preview.Diagnostics, Diagnostic{
			Code:    "key-unreadable",
			Source:  path,
			Message: msg.T("IdentityFile does not exist or cannot be read; ignored"),
		})
	}
	return usable
}

func planHostAction(item *HostPreview, existingByName map[string]ExistingAsset, existingByEndpoint map[endpoint]ExistingAsset, batchNames map[string]endpoint, batchEndpoints map[endpoint]string) {
	lower := strings.ToLower(item.Alias)
	ep := endpointOf(item.Hostname, item.Port, item.Username)
	if conflict, ok := existingByName[lower]; ok {
		item.TargetID = conflict.ID
		item.TargetUpdatedAt = conflict.UpdatedAt
		if sameEndpoint(conflict, item.Hostname, item.Port, item.Username) {
			item.Action = PlanSkipDuplicate
		} else {
			item.Action = PlanConflictAlias
			item.Warnings = append(item.Warnings, msg.Sprintf("Alias %q is already used by an existing asset with a different endpoint", item.Alias))
		}
		return
	}
	if conflict, ok := existingByEndpoint[ep]; ok {
		item.TargetID = conflict.ID
		item.TargetUpdatedAt = conflict.UpdatedAt
		item.Action = PlanConflictEndpoint
		item.Warnings = append(item.Warnings, msg.Sprintf("Endpoint %s:%d is already imported as %q", item.Hostname, item.Port, conflict.Name))
		return
	}
	if prevEp, ok := batchNames[lower]; ok {
		if prevEp == ep {
			item.Action = PlanSkipDuplicate
			item.Warnings = append(item.Warnings, msg.Sprintf("Alias %q duplicates an earlier entry in this import", item.Alias))
		} else {
			item.Action = PlanConflictAlias
			item.Warnings = append(item.Warnings, msg.Sprintf("Alias %q is also used by a different host in this import", item.Alias))
		}
		return
	}
	if _, ok := batchEndpoints[ep]; ok {
		item.Action = PlanConflictEndpoint
		item.Warnings = append(item.Warnings, msg.Sprintf("Endpoint %s:%d appears more than once in this import", item.Hostname, item.Port))
	}
}

func planConfigKeys(preview *ImportPreview, hosts []HostPreview, existingKeys []ExistingKey, limits Limits) []KeyPreview {
	byPath := map[string]bool{}
	for _, host := range hosts {
		for _, path := range host.IdentityFiles {
			byPath[path] = true
		}
	}
	paths := make([]string, 0, len(byPath))
	for path := range byPath {
		paths = append(paths, path)
	}
	slices.Sort(paths)

	existingByName, existingFPNames := indexExistingKeys(existingKeys)
	seenFingerprints := map[string]bool{}
	batchNames := map[string]bool{}
	keys := make([]KeyPreview, 0, len(paths))
	inspected := 0
	for _, path := range paths {
		if inspected >= limits.MaxKeys {
			truncate(preview, msg.T("Key count exceeds the limit of %d"), limits.MaxKeys)
			break
		}
		inspected++
		info, err := InspectKeyFile(path)
		if err != nil {
			preview.Diagnostics = append(preview.Diagnostics, Diagnostic{
				Code:    "key-unreadable",
				Source:  path,
				Message: msg.T("IdentityFile cannot be inspected"),
			})
			continue
		}
		item := KeyPreview{
			Aliases:     []string{info.Name},
			Fingerprint: info.Fingerprint,
			KeyType:     info.KeyType,
			Path:        path,
			Source:      preview.Source,
			Action:      PlanAdd,
			Encrypted:   info.Encrypted,
		}
		decideKeyAction(&item, seenFingerprints, existingByName, existingFPNames, batchNames)
		seenFingerprints[info.Fingerprint] = true
		if len(item.Aliases) > 0 {
			batchNames[strings.ToLower(item.Aliases[0])] = true
		}
		keys = append(keys, item)
	}
	return keys
}

func decideKeyAction(item *KeyPreview, seenFingerprints map[string]bool, existingByName map[string]ExistingKey, existingFPNames map[string]string, batchNames map[string]bool) {
	name := ""
	if len(item.Aliases) > 0 {
		name = item.Aliases[0]
	}
	switch {
	case seenFingerprints[item.Fingerprint]:
		item.Action = PlanSkipDuplicate
	case item.Fingerprint != "" && existingFPNames[item.Fingerprint] != "":
		item.Action = PlanSkipDuplicate
	case hasKeyName(existingByName, name):
		existing := existingByName[strings.ToLower(name)]
		item.TargetID = existing.ID
		item.TargetUpdatedAt = existing.UpdatedAt
		item.Action = PlanConflictAlias
		item.Warnings = append(item.Warnings, msg.Sprintf("Key name %q is already used by a key with a different fingerprint", name))
	case batchNames[strings.ToLower(name)]:
		item.Action = PlanConflictAlias
		item.Warnings = append(item.Warnings, msg.Sprintf("Key name %q is also used by a different key in this import", name))
	}
}

func hasKeyName(byName map[string]ExistingKey, name string) bool {
	_, ok := byName[strings.ToLower(name)]
	return ok
}

func validateProxyJumps(hosts []HostPreview, existing []ExistingAsset) {
	existingNames := map[string]bool{}
	existingByName := map[string]ExistingAsset{}
	for _, asset := range existing {
		lower := strings.ToLower(asset.Name)
		if !existingNames[lower] {
			existingByName[lower] = asset
		}
		existingNames[lower] = true
	}
	canonicalAdd := map[string]int{}
	for i := range hosts {
		if hosts[i].Action != PlanAdd {
			continue
		}
		lower := strings.ToLower(hosts[i].Alias)
		if _, ok := canonicalAdd[lower]; !ok {
			canonicalAdd[lower] = i
		}
	}
	edges := make([][]int, len(hosts))
	blocked := make([]bool, len(hosts))
	for i := range hosts {
		imported := hosts[i].Action == PlanAdd
		// A hop that resolves to an existing asset connects with that asset's settings; say so when the hop asks for
		// another user or port.
		for _, hop := range parseJumpHops(hosts[i].ProxyJump) {
			asset, ok := existingByName[strings.ToLower(hop.host)]
			if !ok || strings.EqualFold(hop.host, hosts[i].Alias) {
				continue
			}
			if hop.user != "" && hop.user != asset.Username || hop.port != 0 && hop.port != int(asset.Port) {
				hosts[i].Warnings = append(hosts[i].Warnings, msg.Sprintf("The user or port given by ProxyJump %s differs from the settings of the existing asset %q. After the import the jump host connects with that asset's own settings.", hop.raw, asset.Name))
			}
		}
		for _, hop := range jumpHops(hosts[i].ProxyJump) {
			if strings.EqualFold(hop, hosts[i].Alias) {
				hosts[i].Warnings = append(hosts[i].Warnings, msg.Sprintf("Jump host %q is the host itself", hop))
				blocked[i] = true
				continue
			}
			lower := strings.ToLower(hop)
			if existingNames[lower] {
				continue
			}
			target, ok := canonicalAdd[lower]
			if !ok {
				hosts[i].Warnings = append(hosts[i].Warnings, msg.Sprintf("Jump host %q matches no imported or existing host", hop))
				blocked[i] = true
				continue
			}
			if imported {
				edges[i] = append(edges[i], target)
			}
		}
	}
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make([]int, len(hosts))
	var stack []int
	var visit func(int)
	visit = func(node int) {
		color[node] = gray
		stack = append(stack, node)
		for _, next := range edges[node] {
			if color[next] == gray {
				start := 0
				for i, n := range stack {
					if n == next {
						start = i
						break
					}
				}
				for _, n := range stack[start:] {
					warning := msg.Sprintf("Jump chain loops through %q", hosts[next].Alias)
					if !containsString(hosts[n].Warnings, warning) {
						hosts[n].Warnings = append(hosts[n].Warnings, warning)
					}
					blocked[n] = true
				}
				continue
			}
			if color[next] == white {
				visit(next)
			}
		}
		stack = stack[:len(stack)-1]
		color[node] = black
	}
	for i := range hosts {
		if color[i] == white {
			visit(i)
		}
	}
	for {
		changed := false
		for i := range hosts {
			if blocked[i] {
				continue
			}
			for _, target := range edges[i] {
				if !blocked[target] && importableAction(hosts[target].Action) {
					continue
				}
				blocked[i] = true
				hosts[i].Warnings = append(hosts[i].Warnings, msg.Sprintf("Jump host %q cannot be imported", hosts[target].Alias))
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	for i := range hosts {
		if blocked[i] && hosts[i].Action == PlanAdd {
			hosts[i].Action = PlanBlockedJump
		}
	}
}

func importableAction(action PlanAction) bool {
	return action == PlanAdd || action == PlanSkipDuplicate
}

func jumpHops(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "none") {
		return nil
	}
	fields := strings.Split(raw, ",")
	hops := make([]string, 0, len(fields))
	for _, field := range fields {
		if hop := jumpHostPart(field); hop != "" {
			hops = append(hops, hop)
		}
	}
	return hops
}

func jumpHostPart(hop string) string {
	hop = strings.TrimSpace(hop)
	if at := strings.LastIndex(hop, "@"); at >= 0 {
		hop = hop[at+1:]
	}
	if strings.HasPrefix(hop, "[") {
		if end := strings.Index(hop, "]"); end > 0 {
			return hop[1:end]
		}
	}
	if colon := strings.LastIndex(hop, ":"); colon > 0 {
		hop = hop[:colon]
	}
	return hop
}

func endpointOf(host string, port int, username string) endpoint {
	return endpoint{
		host:     strings.ToLower(strings.TrimSpace(host)),
		port:     port,
		username: strings.ToLower(strings.TrimSpace(username)),
	}
}

func sameEndpoint(asset ExistingAsset, host string, port int, username string) bool {
	return endpointOf(asset.Host, int(asset.Port), asset.Username) == endpointOf(host, port, username)
}
