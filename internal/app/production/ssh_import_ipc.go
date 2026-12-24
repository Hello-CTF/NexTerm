package production

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/keys"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/sshconfig"
	"github.com/Hello-CTF/NexTerm/internal/sshconfig/termiusdb"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	gossh "golang.org/x/crypto/ssh"
	"gorm.io/gorm"
)

type sshImportPreviewRequest struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	// Text is OpenSSH config text pasted or uploaded by the user (source "ssh-config" only). It replaces Path: no
	// file on this machine is read for it, neither Include files nor keys.
	Text      string `json:"text"`
	Confirmed bool   `json:"confirmed"`
}

type sshImportItemAction struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

type sshImportApplyRequest struct {
	Source    string                `json:"source"`
	Path      string                `json:"path"`
	Text      string                `json:"text"`
	Confirmed bool                  `json:"confirmed"`
	GroupID   *string               `json:"groupId"`
	Tags      *string               `json:"tags"`
	Hosts     []sshImportItemAction `json:"hosts"`
	Keys      []sshImportItemAction `json:"keys"`
	// CopyKeys stores the content of imported key files in the vault instead of a reference to their path, so the
	// keys sync to other devices. KeyPassphrases maps key ids to the passphrase of an encrypted key file; a key that
	// cannot be copied is imported as a file reference and reported in the result.
	CopyKeys       bool              `json:"copyKeys"`
	KeyPassphrases map[string]string `json:"keyPassphrases"`
}

type sshImportHostDTO struct {
	ID             string   `json:"id"`
	Alias          string   `json:"alias"`
	Hostname       string   `json:"hostname"`
	Port           int      `json:"port"`
	Username       string   `json:"username"`
	IdentityFiles  []string `json:"identityFiles"`
	KeyName        string   `json:"keyName"`
	KeyFingerprint string   `json:"keyFingerprint"`
	ProxyJump      string   `json:"proxyJump"`
	AuthMethod     string   `json:"authMethod"`
	Group          string   `json:"group"`
	Source         string   `json:"source"`
	Action         string   `json:"action"`
	Warnings       []string `json:"warnings"`
}

type sshImportKeyDTO struct {
	ID          string   `json:"id"`
	Aliases     []string `json:"aliases"`
	Fingerprint string   `json:"fingerprint"`
	KeyType     string   `json:"keyType"`
	Path        string   `json:"path"`
	Source      string   `json:"source"`
	Action      string   `json:"action"`
	Warnings    []string `json:"warnings"`
	Encrypted   bool     `json:"encrypted"`
}

// sshImportKeyResultDTO reports how one imported key was stored: "copied" into the vault or "referenced" by file
// path, with the reason when a requested copy was not possible.
type sshImportKeyResultDTO struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

type sshImportDiagnosticDTO struct {
	Code    string `json:"code"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

type sshImportPreviewDTO struct {
	Source      string                   `json:"source"`
	Path        string                   `json:"path"`
	Hosts       []sshImportHostDTO       `json:"hosts"`
	Keys        []sshImportKeyDTO        `json:"keys"`
	Diagnostics []sshImportDiagnosticDTO `json:"diagnostics"`
	Truncated   bool                     `json:"truncated"`
}

type sshImportApplyDTO struct {
	AssetsCreated      int                     `json:"assetsCreated"`
	AssetsUpdated      int                     `json:"assetsUpdated"`
	CredentialsCreated int                     `json:"credentialsCreated"`
	CredentialsUpdated int                     `json:"credentialsUpdated"`
	GroupsCreated      int                     `json:"groupsCreated"`
	Skipped            int                     `json:"skipped"`
	Warnings           []string                `json:"warnings"`
	Keys               []sshImportKeyResultDTO `json:"keys"`
}

type vaultGenerateKeyRequest struct {
	Name       string `json:"name"`
	Algorithm  string `json:"algorithm"`
	Bits       int    `json:"bits"`
	Passphrase string `json:"passphrase"`
	Comment    string `json:"comment"`
}

type generatedKeyDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Algorithm   string `json:"algorithm"`
	Bits        int    `json:"bits"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"publicKey"`
}

type sshImportPlanner struct {
	database         *store.Store
	vault            *vault.Vault
	termiusKeySource func() (termiusdb.KeySource, error)
	desktop          bool
	multiUser        bool // structural multi-user server; refuses server-path sources without an owner context too
}

type sshImportPlan struct {
	preview     *sshconfig.ImportPreview
	path        string
	termiusKeys map[string]string
	existing    sshImportExisting
}

type sshImportExisting struct {
	assets        []sshconfig.ExistingAsset
	keys          []sshconfig.ExistingKey
	assetIDByName map[string]string
	credIDByName  map[string]string
	credIDByFP    map[string]string
}

func registerSSHImportCommands(dispatcher *ipc.Dispatcher, database *store.Store, credentialVault *vault.Vault, desktop, multiUser bool) error {
	planner := &sshImportPlanner{database: database, vault: credentialVault, termiusKeySource: termiusdb.PlatformKeySource, desktop: desktop, multiUser: multiUser}
	return planner.registerCommands(dispatcher)
}

func (p *sshImportPlanner) registerCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.RegisterNested(dispatcher, "ssh_import_preview", func(ctx context.Context, _ *ipc.Call, input sshImportPreviewRequest) (sshImportPreviewDTO, error) {
				plan, err := p.deriveText(ctx, input.Source, input.Path, input.Text, input.Confirmed, false)
				if err != nil {
					return sshImportPreviewDTO{}, err
				}
				return sshImportPreviewDTOFromPlan(plan), nil
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "ssh_import_apply", func(ctx context.Context, _ *ipc.Call, input sshImportApplyRequest) (sshImportApplyDTO, error) {
				return p.apply(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "vault_generate_key", func(ctx context.Context, _ *ipc.Call, input vaultGenerateKeyRequest) (generatedKeyDTO, error) {
				return p.generateKey(ctx, input)
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func sshImportPreviewDTOFromPlan(plan *sshImportPlan) sshImportPreviewDTO {
	hostIDs, keyIDs := sshImportPreviewIDs(plan.preview)
	dto := sshImportPreviewDTO{
		Source:      plan.preview.Source,
		Path:        plan.path,
		Hosts:       make([]sshImportHostDTO, 0, len(plan.preview.Hosts)),
		Keys:        make([]sshImportKeyDTO, 0, len(plan.preview.Keys)),
		Diagnostics: make([]sshImportDiagnosticDTO, 0, len(plan.preview.Diagnostics)),
		Truncated:   plan.preview.Truncated,
	}
	for i, host := range plan.preview.Hosts {
		dto.Hosts = append(dto.Hosts, sshImportHostDTO{
			ID:             hostIDs[i],
			Alias:          host.Alias,
			Hostname:       host.Hostname,
			Port:           host.Port,
			Username:       host.Username,
			IdentityFiles:  nonNilStrings(host.IdentityFiles),
			KeyName:        host.KeyName,
			KeyFingerprint: host.KeyFingerprint,
			ProxyJump:      host.ProxyJump,
			AuthMethod:     host.AuthMethod,
			Group:          host.Group,
			Source:         host.Source,
			Action:         string(host.Action),
			Warnings:       nonNilStrings(host.Warnings),
		})
	}
	for i, key := range plan.preview.Keys {
		dto.Keys = append(dto.Keys, sshImportKeyDTO{
			ID:          keyIDs[i],
			Aliases:     nonNilStrings(key.Aliases),
			Fingerprint: key.Fingerprint,
			KeyType:     key.KeyType,
			Path:        key.Path,
			Source:      key.Source,
			Action:      string(key.Action),
			Warnings:    nonNilStrings(key.Warnings),
			Encrypted:   key.Encrypted,
		})
	}
	for _, diagnostic := range plan.preview.Diagnostics {
		dto.Diagnostics = append(dto.Diagnostics, sshImportDiagnosticDTO{
			Code:    diagnostic.Code,
			Source:  diagnostic.Source,
			Message: diagnostic.Message,
		})
	}
	return dto
}

// nonNilStrings keeps list fields from serializing as JSON null: a Go nil
// slice marshals to null, and frontend consumers read .length on the decoded
// arrays, which crashed the import UI whenever an entry had no warnings.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func sshImportToken(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("%x", sum)
}

func sshImportHostIdentity(item *sshconfig.HostPreview, occurrence int) string {
	return "h_" + sshImportToken(struct {
		Item       *sshconfig.HostPreview
		Occurrence int
	}{Item: item, Occurrence: occurrence})
}

func sshImportKeyIdentity(item *sshconfig.KeyPreview, occurrence int) string {
	return "k_" + sshImportToken(struct {
		Item       *sshconfig.KeyPreview
		Occurrence int
	}{Item: item, Occurrence: occurrence})
}

func sshImportPreviewIDs(preview *sshconfig.ImportPreview) ([]string, []string) {
	hostIDs := make([]string, len(preview.Hosts))
	hostCounts := map[string]int{}
	for i := range preview.Hosts {
		item := &preview.Hosts[i]
		base := sshImportHostIdentity(item, 0)
		hostIDs[i] = sshImportHostIdentity(item, hostCounts[base])
		hostCounts[base]++
	}
	keyIDs := make([]string, len(preview.Keys))
	keyCounts := map[string]int{}
	for i := range preview.Keys {
		item := &preview.Keys[i]
		base := sshImportKeyIdentity(item, 0)
		keyIDs[i] = sshImportKeyIdentity(item, keyCounts[base])
		keyCounts[base]++
	}
	return hostIDs, keyIDs
}

func (p *sshImportPlanner) derive(ctx context.Context, source, path string, confirmed, withMaterial bool) (*sshImportPlan, error) {
	return p.deriveText(ctx, source, path, "", confirmed, withMaterial)
}

// maxImportTextBytes bounds pasted config text; a config of a few thousand hosts stays far below it.
const maxImportTextBytes = 1 << 20

// deriveText plans an import. Pasted text (source "ssh-config") reads nothing from this machine, so it is the one
// OpenSSH source a multi-user server, a browser and a phone can use.
func (p *sshImportPlanner) deriveText(ctx context.Context, source, path, text string, confirmed, withMaterial bool) (*sshImportPlan, error) {
	pasted := strings.TrimSpace(text) != ""
	if pasted {
		if source != "ssh-config" {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Only OpenSSH configs support importing pasted content"))
		}
		if len(text) > maxImportTextBytes {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The pasted SSH config exceeds the size limit of %d MiB. Import it in batches.", maxImportTextBytes>>20))
		}
		existing, err := p.loadExisting(ctx)
		if err != nil {
			return nil, err
		}
		result, err := sshconfig.ParseText(text, sshconfig.Limits{MaxFileBytes: maxImportTextBytes, GenerateJumpHosts: true})
		if err != nil {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to parse the SSH config: %s", err.Error()))
		}
		plan := &sshImportPlan{existing: existing, preview: sshconfig.PreviewSSHConfigText(result, existing.assets, sshconfig.Limits{})}
		blockUnmappableJumps(plan.preview)
		return plan, nil
	}
	if p.multiUser || ipc.OwnerID(ctx) != "" {
		switch source {
		case "ssh-config", "ssh-home":
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The multi-user server does not support importing from a server path: it would read the SSH config and private keys on the server"))
		case "termius":
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The multi-user server does not support importing from a server path: it would read the Termius data on the server"))
		}
	}
	if _, ok := sshImportClientNames[source]; ok && (!p.desktop || p.multiUser || ipc.OwnerID(ctx) != "") {
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Importing from other clients is desktop-only: the server cannot read session files on the browser's computer"))
	}
	existing, err := p.loadExisting(ctx)
	if err != nil {
		return nil, err
	}
	plan := &sshImportPlan{existing: existing}
	switch source {
	case "ssh-config":
		effective := strings.TrimSpace(path)
		if effective == "" {
			effective = sshconfig.DefaultConfigPath()
		}
		if effective == "" {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The default SSH config file path was not found; specify it manually"))
		}
		if err := p.guardServerImportPath(effective); err != nil {
			return nil, err
		}
		result, err := sshconfig.Parse(effective, sshconfig.Limits{RootDir: p.serverSSHRoot(), GenerateJumpHosts: true})
		if err != nil {
			if os.IsNotExist(err) {
				return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("SSH config file %s not found", effective))
			}
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to parse the SSH config: %s", err.Error()))
		}
		plan.preview = sshconfig.PreviewSSHConfig(result, existing.assets, existing.keys, sshconfig.Limits{})
		plan.path = effective
	case "ssh-home":
		dir := strings.TrimSpace(path)
		if dir == "" {
			dir = sshconfig.DefaultSSHHome()
		}
		if dir == "" {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The default SSH directory path was not found; specify it manually"))
		}
		if err := p.guardServerImportPath(dir); err != nil {
			return nil, err
		}
		limits := sshconfig.Limits{}
		if !p.desktop {
			limits.RootDir = dir
		}
		preview, err := sshconfig.PreviewHome(dir, existing.assets, existing.keys, limits)
		if err != nil {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to scan the SSH directory: %s", err.Error()))
		}
		plan.preview = preview
		plan.path = dir
	case "termius":
		if !confirmed {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Reading local Termius data requires explicit confirmation"))
		}
		dbPath := strings.TrimSpace(path)
		effectiveDBPath := dbPath
		if effectiveDBPath == "" {
			effectiveDBPath = termiusdb.DefaultDBPath()
		}
		platformSource, err := p.termiusKeySource()
		if err != nil {
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.Sprintf("The current platform does not support reading Termius data: %s", err.Error()))
		}
		if err := p.guardServerImportPath(effectiveDBPath); err != nil {
			return nil, err
		}
		var cachedKey []byte
		keySource := termiusdb.KeySource(func() ([]byte, error) {
			if cachedKey == nil {
				key, err := platformSource()
				if err != nil {
					return nil, err
				}
				cachedKey = key
			}
			return cachedKey, nil
		})
		if withMaterial {
			_, keyRecords, err := termiusdb.Export(dbPath, keySource)
			if err != nil {
				return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to read Termius data: %s", err.Error()))
			}
			plan.termiusKeys = map[string]string{}
			for _, record := range keyRecords {
				fingerprint, _, err := sshconfig.FingerprintPrivateKey([]byte(record.PrivateKey))
				if err != nil {
					continue
				}
				plan.termiusKeys[fingerprint] = record.PrivateKey
			}
		}
		preview, err := sshconfig.PreviewTermius(sshconfig.TermiusOptions{DBPath: dbPath, Confirmed: true, KeySource: keySource}, existing.assets, existing.keys, sshconfig.Limits{})
		if err != nil {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to read Termius data: %s", err.Error()))
		}
		plan.preview = preview
		plan.path = effectiveDBPath
	case sshconfig.SourcePuTTY, sshconfig.SourceMobaXterm, sshconfig.SourceXshell, sshconfig.SourceSecureCRT:
		preview, effective, err := previewClientSource(source, strings.TrimSpace(path), existing)
		if err != nil {
			return nil, err
		}
		plan.preview = preview
		plan.path = effective
	default:
		return nil, ipc.BadParam(msg.Errorf("Unknown import source %q", source))
	}
	blockUnmappableJumps(plan.preview)
	return plan, nil
}

var sshImportClientNames = map[string]string{
	sshconfig.SourcePuTTY:     "PuTTY",
	sshconfig.SourceMobaXterm: "MobaXterm",
	sshconfig.SourceXshell:    "Xshell",
	sshconfig.SourceSecureCRT: "SecureCRT",
}

// previewClientSource reads the sessions of another client from the file or folder the user picked; PuTTY without a
// path reads the Windows registry.
func previewClientSource(source, path string, existing sshImportExisting) (*sshconfig.ImportPreview, string, error) {
	client := sshImportClientNames[source]
	if path == "" && source != sshconfig.SourcePuTTY {
		// Without a path the client's own default session location is used, so preview and apply read the same place.
		found, tried := sshconfig.FindClientDefaultPath(source)
		if found == "" {
			message := msg.Sprintf("Choose the %s session file or folder to import", client)
			if len(tried) > 0 {
				message = msg.Sprintf("No %s sessions were found in the default location (looked in %s). Choose the %s session file or folder to import.", client, strings.Join(tried, "、"), client)
			}
			return nil, "", ipc.NewError(ipc.CodeBadParam, message)
		}
		path = found
	}
	var (
		preview *sshconfig.ImportPreview
		err     error
	)
	switch source {
	case sshconfig.SourcePuTTY:
		preview, err = sshconfig.PreviewPuTTY(path, existing.assets, existing.keys, sshconfig.Limits{})
	case sshconfig.SourceMobaXterm:
		preview, err = sshconfig.PreviewMobaXterm(path, existing.assets, existing.keys, sshconfig.Limits{})
	case sshconfig.SourceXshell:
		preview, err = sshconfig.PreviewXshell(path, existing.assets, existing.keys, sshconfig.Limits{})
	case sshconfig.SourceSecureCRT:
		preview, err = sshconfig.PreviewSecureCRT(path, existing.assets, existing.keys, sshconfig.Limits{})
	}
	effective := path
	if effective == "" {
		effective = `HKCU\` + sshconfig.PuTTYSessionsKey
	}
	switch {
	case err == nil:
		return preview, effective, nil
	case errors.Is(err, sshconfig.ErrPuTTYRegistryUnsupported):
		return nil, "", ipc.NewError(ipc.CodeUnsupported, msg.T("This platform has no PuTTY registry; on Windows, export HKEY_CURRENT_USER\\Software\\SimonTatham\\PuTTY\\Sessions with regedit, then choose that .reg file"))
	case errors.Is(err, sshconfig.ErrNoClientSessions):
		return nil, "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("In %s, no %s sessions were found", effective, client))
	case os.IsNotExist(err):
		return nil, "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Cannot find %s", effective))
	default:
		return nil, "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to read %s sessions: %s", client, err.Error()))
	}
}

// guardServerImportPath restricts import paths to the current user's home .ssh directory in the server-side assembly
// (nexterm-server, desktop=false), rejecting out-of-bounds paths so arbitrary path reads cannot reach through the server-side /rpc;
// desktop paths come from system dialogs and are not restricted.
func (p *sshImportPlanner) guardServerImportPath(path string) error {
	if p.desktop {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("In server mode, the current user's home directory cannot be located"))
	}
	rel, err := filepath.Rel(filepath.Join(home, ".ssh"), path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("In server mode, only paths inside the current user's .ssh directory can be imported: %s", path))
	}
	return nil
}

// serverSSHRoot returns the directory that canonically confines server-side SSH
// config parsing (the current user's .ssh directory), or "" on desktop where
// paths come from system dialogs and are not restricted. Callers must pass
// guardServerImportPath first, which guarantees the home directory is known in
// server mode.
func (p *sshImportPlanner) serverSSHRoot() string {
	if p.desktop {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".ssh")
}

// blockUnmappableJumps blocks hosts whose ProxyJump cannot be stored as asset jump links. Asset jumps chain
// recursively, so "ProxyJump b,c" (connect b, then c, then the host) maps to host -> c -> b: every hop after the
// first must be a host this import creates that has no other jump of its own. A host whose jump target gets blocked
// here is blocked too.
func blockUnmappableJumps(preview *sshconfig.ImportPreview) {
	hosts := preview.Hosts
	canonical := map[string]int{}
	for i := range hosts {
		if hosts[i].Action != sshconfig.PlanAdd {
			continue
		}
		lower := strings.ToLower(hosts[i].Alias)
		if _, ok := canonical[lower]; !ok {
			canonical[lower] = i
		}
	}
	for {
		changed := false
		required := map[int]string{}
		for i := range hosts {
			host := &hosts[i]
			if host.Action != sshconfig.PlanAdd && host.Action != sshconfig.PlanConflictAlias {
				continue
			}
			problem, links := sshImportJumpChainProblem(hosts, canonical, required, i)
			if problem == "" {
				for idx, prev := range links {
					required[idx] = prev
				}
				continue
			}
			host.Action = sshconfig.PlanBlockedJump
			host.Warnings = append(host.Warnings, problem)
			changed = true
		}
		if !changed {
			return
		}
	}
}

// sshImportJumpChainProblem explains why the ProxyJump of hosts[self] cannot be mapped, or returns the jump links
// (middle hop index -> lower-cased predecessor alias) its chain needs. required holds the links other mappable
// chains already claimed.
func sshImportJumpChainProblem(hosts []sshconfig.HostPreview, canonical map[string]int, required map[int]string, self int) (string, map[int]string) {
	raw := hosts[self].ProxyJump
	hops := sshImportJumpHops(raw)
	for _, hop := range hops {
		if idx, ok := canonical[strings.ToLower(hop)]; ok && idx != self && hosts[idx].Action == sshconfig.PlanBlockedJump {
			return msg.Sprintf("Jump host %q cannot be imported, so this host is not imported", hop), nil
		}
	}
	if len(hops) <= 1 {
		return "", nil
	}
	// The connector counts the target asset in its chain, so a host can have at most maxJumpAssetHops-1 jump hosts.
	if maxHops := maxJumpAssetHops - 1; len(hops) > maxHops {
		return msg.Sprintf("Multi-hop ProxyJump %s exceeds the jump chain limit of %d, so the host is not imported", raw, maxHops), nil
	}
	links := map[int]string{}
	for k := 1; k < len(hops); k++ {
		mid, prev := hops[k], hops[k-1]
		idx, ok := canonical[strings.ToLower(mid)]
		if !ok {
			return msg.Sprintf("Multi-hop ProxyJump %s cannot be mapped: intermediate jump host %q is not created by this import, so the host is not imported. Give %q the jump host %q and use a single hop, or add the host manually", raw, mid, mid, prev), nil
		}
		own := sshImportJumpHops(hosts[idx].ProxyJump)
		if len(own) > 1 || len(own) == 1 && !strings.EqualFold(own[0], prev) {
			return msg.Sprintf("Multi-hop ProxyJump %s cannot be mapped: intermediate jump host %q has its own ProxyJump %s instead of %q, so the host is not imported", raw, mid, hosts[idx].ProxyJump, prev), nil
		}
		lowerPrev := strings.ToLower(prev)
		if want, ok := required[idx]; ok && want != lowerPrev {
			return msg.Sprintf("Multi-hop ProxyJump %s cannot be mapped: another host's multi-hop chain already requires intermediate jump host %q to go through %q, so the host is not imported", raw, mid, want), nil
		}
		if want, ok := links[idx]; ok && want != lowerPrev {
			return msg.Sprintf("Multi-hop ProxyJump %s cannot be mapped: intermediate jump host %q appears more than once, so the host is not imported", raw, mid), nil
		}
		links[idx] = lowerPrev
	}
	// Follow the jumps the links produce from this host; a revisited host means the chain loops.
	next := func(idx int) (int, bool) {
		jump := ""
		if prev, ok := links[idx]; ok {
			jump = prev
		} else if prev, ok := required[idx]; ok {
			jump = prev
		} else if own := sshImportJumpHops(hosts[idx].ProxyJump); len(own) > 0 {
			jump = strings.ToLower(own[len(own)-1])
		}
		target, ok := canonical[jump]
		return target, ok
	}
	visited := map[int]bool{self: true}
	for node, ok := next(self); ok; node, ok = next(node) {
		if visited[node] {
			return msg.Sprintf("Multi-hop ProxyJump %s cannot be mapped: the resulting jump chain loops, so the host is not imported", raw), nil
		}
		visited[node] = true
	}
	return "", links
}

func (p *sshImportPlanner) loadExisting(ctx context.Context) (sshImportExisting, error) {
	var result sshImportExisting
	rows, err := p.database.AssetList(ctx, false)
	if err != nil {
		return result, err
	}
	result.assetIDByName = map[string]string{}
	// Duplicates are matched on the username a connection would use, so an asset inheriting its username from a
	// group is not imported a second time.
	for _, resolved := range p.database.ResolveAssets(ctx, rows) {
		row := resolved.AssetRow
		if row.Kind != session.KindSSH && row.Kind != session.KindDocker {
			continue
		}
		asset := sshconfig.ExistingAsset{ID: row.ID, Name: row.Name, UpdatedAt: row.UpdatedAt}
		if row.Host != nil {
			asset.Host = *row.Host
		}
		if row.Port != nil {
			asset.Port = *row.Port
		}
		if row.Username != nil {
			asset.Username = *row.Username
		}
		result.assets = append(result.assets, asset)
		result.assetIDByName[strings.ToLower(row.Name)] = row.ID
	}
	credRows, err := p.database.CredentialList(ctx)
	if err != nil {
		return result, err
	}
	result.credIDByName = map[string]string{}
	result.credIDByFP = map[string]string{}
	unlocked := p.vault.Status().Unlocked
	for _, row := range credRows {
		if row.Kind != vault.KindPrivateKey {
			continue
		}
		item := sshconfig.ExistingKey{ID: row.ID, Name: row.Name, UpdatedAt: row.UpdatedAt}
		result.credIDByName[strings.ToLower(row.Name)] = row.ID
		if unlocked {
			if plaintext, err := p.vault.DecryptCredentialString(ctx, row); err == nil {
				payload := vault.ParsePrivateKeyPayload(plaintext)
				item.Fingerprint = productionPayloadFingerprint(payload)
				item.Path = stringValue(payload.File)
			}
		}
		if item.Fingerprint != "" {
			result.credIDByFP[item.Fingerprint] = row.ID
		}
		result.keys = append(result.keys, item)
	}
	return result, nil
}

func productionPayloadFingerprint(payload vault.PrivateKeyPayload) string {
	if payload.Key != nil {
		if fingerprint, err := productionPEMFingerprint([]byte(*payload.Key), payload.Passphrase); err == nil {
			return fingerprint
		}
	}
	if payload.File != nil && *payload.File != "" {
		return productionKeyFileFingerprint(*payload.File, payload.Passphrase)
	}
	return ""
}

func productionPEMFingerprint(pemData []byte, passphrase *string) (string, error) {
	var (
		signer gossh.Signer
		err    error
	)
	if passphrase != nil && *passphrase != "" {
		signer, err = gossh.ParsePrivateKeyWithPassphrase(pemData, []byte(*passphrase))
	} else {
		signer, err = gossh.ParsePrivateKey(pemData)
	}
	if err != nil {
		return "", err
	}
	return gossh.FingerprintSHA256(signer.PublicKey()), nil
}

func productionKeyFileFingerprint(path string, passphrase *string) string {
	if info, err := sshconfig.InspectKeyFile(path); err == nil {
		return info.Fingerprint
	}
	if passphrase == nil || *passphrase == "" {
		return ""
	}
	data, err := productionReadKeyFileBounded(path)
	if err != nil {
		return ""
	}
	fingerprint, err := productionPEMFingerprint(data, passphrase)
	if err != nil {
		return ""
	}
	return fingerprint
}

const maxImportKeyFileBytes = 1 << 20

func productionReadKeyFileBounded(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if mode := info.Mode(); mode&os.ModeSymlink != 0 {
		target, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !target.Mode().IsRegular() {
			return nil, fmt.Errorf("key file %s is not a regular file", path)
		}
	} else if !mode.IsRegular() {
		return nil, fmt.Errorf("key file %s is not a regular file", path)
	}
	if info.Size() > maxImportKeyFileBytes {
		return nil, fmt.Errorf("key file %s exceeds size limit %d", path, maxImportKeyFileBytes)
	}
	file, err := sshconfig.OpenSharedDelete(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxImportKeyFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxImportKeyFileBytes {
		return nil, fmt.Errorf("key file %s exceeds size limit %d", path, maxImportKeyFileBytes)
	}
	return data, nil
}

func (p *sshImportPlanner) apply(ctx context.Context, input sshImportApplyRequest) (sshImportApplyDTO, error) {
	result := sshImportApplyDTO{Warnings: []string{}, Keys: []sshImportKeyResultDTO{}}
	plan, err := p.deriveText(ctx, input.Source, input.Path, input.Text, input.Confirmed, true)
	if err != nil {
		return result, err
	}
	if !p.vault.Status().Unlocked {
		return result, ipc.NewError(ipc.CodeForbidden, msg.T("The credential vault is locked; unlock it before importing"))
	}
	if err := p.prepareDestination(ctx, &input); err != nil {
		return result, err
	}
	if err := validateImportSelections(plan.preview, input); err != nil {
		return result, err
	}
	groups, err := p.loadImportGroups(ctx, plan.preview, input.GroupID)
	if err != nil {
		return result, err
	}
	if err := p.database.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return p.applyWrites(ctx, tx, plan, input, groups, &result)
	}); err != nil {
		if errors.Is(err, store.ErrWriteConflict) {
			return result, sshImportPreviewChangedError()
		}
		return result, ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Import failed; all asset, credential and audit writes of this import were rolled back: %s", err.Error()), err)
	}
	return result, nil
}

func sshImportPreviewChangedError() error {
	return ipc.NewError(ipc.CodeBadParam, msg.T("The import preview has changed; preview again before importing"))
}

func validateImportSelections(preview *sshconfig.ImportPreview, input sshImportApplyRequest) error {
	hostIDs, keyIDs := sshImportPreviewIDs(preview)
	hostSet := make(map[string]bool, len(hostIDs))
	for _, id := range hostIDs {
		hostSet[id] = true
	}
	keySet := make(map[string]bool, len(keyIDs))
	for _, id := range keyIDs {
		keySet[id] = true
	}
	for _, selection := range input.Hosts {
		if !hostSet[selection.ID] {
			return sshImportPreviewChangedError()
		}
	}
	for _, selection := range input.Keys {
		if !keySet[selection.ID] {
			return sshImportPreviewChangedError()
		}
	}
	return nil
}

func (p *sshImportPlanner) prepareDestination(ctx context.Context, input *sshImportApplyRequest) error {
	if input.GroupID != nil {
		id := strings.TrimSpace(*input.GroupID)
		if id == "" {
			input.GroupID = nil
		} else {
			input.GroupID = &id
			if _, err := p.database.GroupGet(ctx, id); err != nil {
				return err
			}
		}
	}
	if input.Tags != nil {
		tags := store.NormalizeAssetTags(*input.Tags)
		input.Tags = &tags
	}
	return nil
}

func sshImportIsNotFound(err error) bool {
	var appErr *ipc.Error
	return errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound
}

func (p *sshImportPlanner) validateCredentialTarget(ctx context.Context, tx *gorm.DB, item *sshconfig.KeyPreview) error {
	row, err := p.database.CredentialGetRowTx(ctx, tx, item.TargetID)
	if err != nil {
		if sshImportIsNotFound(err) {
			return sshImportPreviewChangedError()
		}
		return err
	}
	if row.ID != item.TargetID || row.UpdatedAt != item.TargetUpdatedAt {
		return sshImportPreviewChangedError()
	}
	return nil
}

func (p *sshImportPlanner) validateAssetTarget(ctx context.Context, tx *gorm.DB, item *sshconfig.HostPreview) error {
	row, err := p.database.AssetGetTx(ctx, tx, item.TargetID)
	if err != nil {
		if sshImportIsNotFound(err) {
			return sshImportPreviewChangedError()
		}
		return err
	}
	if row.ID != item.TargetID || row.UpdatedAt != item.TargetUpdatedAt || row.DeletedAt != nil {
		return sshImportPreviewChangedError()
	}
	return nil
}

func (p *sshImportPlanner) validateOverwriteTargets(ctx context.Context, tx *gorm.DB, input sshImportApplyRequest, hostByID map[string]*sshconfig.HostPreview, keyByID map[string]*sshconfig.KeyPreview) error {
	for _, selection := range input.Keys {
		item := keyByID[selection.ID]
		if item == nil {
			return sshImportPreviewChangedError()
		}
		if selection.Action == "overwrite" && item.Action == sshconfig.PlanConflictAlias && item.TargetID != "" {
			if err := p.validateCredentialTarget(ctx, tx, item); err != nil {
				return err
			}
		}
	}
	for _, selection := range input.Hosts {
		item := hostByID[selection.ID]
		if item == nil {
			return sshImportPreviewChangedError()
		}
		if selection.Action == "overwrite" && item.Action == sshconfig.PlanConflictAlias && item.TargetID != "" {
			if err := p.validateAssetTarget(ctx, tx, item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *sshImportPlanner) applyWrites(ctx context.Context, tx *gorm.DB, plan *sshImportPlan, input sshImportApplyRequest, groups *sshImportGroups, result *sshImportApplyDTO) error {
	if groups == nil {
		groups = newSSHImportGroups(p.database, input.GroupID)
	}
	preview := plan.preview
	hostIDs, keyIDs := sshImportPreviewIDs(preview)
	keyByID := map[string]*sshconfig.KeyPreview{}
	for i, id := range keyIDs {
		keyByID[id] = &preview.Keys[i]
	}
	hostByID := map[string]*sshconfig.HostPreview{}
	for i, id := range hostIDs {
		hostByID[id] = &preview.Hosts[i]
	}
	if err := p.validateOverwriteTargets(ctx, tx, input, hostByID, keyByID); err != nil {
		return err
	}
	credIDByKeyFP := map[string]string{}
	overwrittenCredIDs := map[string]bool{}
	invalidateCredentialFingerprints := func(id string) {
		for fingerprint, mapped := range credIDByKeyFP {
			if mapped == id {
				delete(credIDByKeyFP, fingerprint)
			}
		}
		for fingerprint, mapped := range plan.existing.credIDByFP {
			if mapped == id {
				delete(plan.existing.credIDByFP, fingerprint)
			}
		}
	}
	type keyOutcome struct {
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
		Action      string `json:"action"`
	}
	keyOutcomes := make([]keyOutcome, 0, len(input.Keys))
	for index, selection := range input.Keys {
		item := keyByID[selection.ID]
		if item == nil {
			return sshImportPreviewChangedError()
		}
		name := ""
		if len(item.Aliases) > 0 {
			name = item.Aliases[0]
		}
		outcome := keyOutcome{Name: name, Fingerprint: item.Fingerprint}
		switch {
		case selection.Action == "import" && item.Action == sshconfig.PlanAdd:
			payload, stored, err := p.importKeyPayload(ctx, plan, item, input.CopyKeys, input.KeyPassphrases[selection.ID])
			if err != nil {
				return msg.Errorf("Failed to read key #%d %q: %w", index+1, name, err)
			}
			stored.ID, stored.Name = selection.ID, name
			result.Keys = append(result.Keys, stored)
			id, err := createProductionCredentialTx(ctx, p.vault, p.database, tx, name, vault.KindPrivateKey, payload)
			if err != nil {
				return msg.Errorf("Failed to write key #%d %q: %w", index+1, name, err)
			}
			if item.Fingerprint != "" {
				credIDByKeyFP[item.Fingerprint] = id
			}
			result.CredentialsCreated++
			outcome.Action = "created"
		case selection.Action == "overwrite" && item.Action == sshconfig.PlanConflictAlias:
			id := item.TargetID
			if id == "" {
				result.Warnings = append(result.Warnings, msg.Sprintf("The conflicting object for key %q no longer exists; skipped", name))
				result.Skipped++
				outcome.Action = "skipped"
				break
			}
			if overwrittenCredIDs[id] {
				result.Warnings = append(result.Warnings, msg.Sprintf("Credential %q was overwritten in this import; the duplicate was skipped (the first overwrite wins)", name))
				result.Skipped++
				outcome.Action = "skipped"
				break
			}
			if err := p.validateCredentialTarget(ctx, tx, item); err != nil {
				return msg.Errorf("Failed to validate the conflict target of key #%d %q: %w", index+1, name, err)
			}
			payload, stored, err := p.importKeyPayload(ctx, plan, item, input.CopyKeys, input.KeyPassphrases[selection.ID])
			if err != nil {
				return msg.Errorf("Failed to read key #%d %q: %w", index+1, name, err)
			}
			stored.ID, stored.Name = selection.ID, name
			result.Keys = append(result.Keys, stored)
			if err := overwriteProductionCredentialTx(ctx, p.vault, p.database, tx, id, item.TargetUpdatedAt, name, vault.KindPrivateKey, payload); err != nil {
				return msg.Errorf("Failed to write key #%d %q: %w", index+1, name, err)
			}
			invalidateCredentialFingerprints(id)
			if item.Fingerprint != "" {
				credIDByKeyFP[item.Fingerprint] = id
			}
			overwrittenCredIDs[id] = true
			result.CredentialsUpdated++
			outcome.Action = "updated"
		default:
			result.Skipped++
			outcome.Action = "skipped"
		}
		keyOutcomes = append(keyOutcomes, outcome)
	}

	type appliedHost struct {
		item    *sshconfig.HostPreview
		assetID string
	}
	applied := make([]appliedHost, 0, len(input.Hosts))
	assetIDByAlias := map[string]string{}
	createdIDByAlias := map[string]string{}
	overwrittenAssetIDs := map[string]bool{}
	type hostOutcome struct {
		Alias  string `json:"alias"`
		Action string `json:"action"`
	}
	hostOutcomes := make([]hostOutcome, 0, len(input.Hosts))
	for index, selection := range input.Hosts {
		item := hostByID[selection.ID]
		if item == nil {
			return sshImportPreviewChangedError()
		}
		outcome := hostOutcome{Alias: item.Alias}
		switch {
		case selection.Action == "import" && item.Action == sshconfig.PlanConflictEndpoint && createdIDByAlias[strings.ToLower(item.Alias)] != "":
			result.Warnings = append(result.Warnings, msg.Sprintf("Host %q was already added in this import; the duplicate with the same name was skipped", item.Alias))
			result.Skipped++
			outcome.Action = "skipped"
		// An endpoint conflict is the same address under another name; importing it keeps both assets.
		case selection.Action == "import" && (item.Action == sshconfig.PlanAdd || item.Action == sshconfig.PlanConflictEndpoint):
			groupID, err := groups.resolve(ctx, tx, item.Group)
			if err != nil {
				return msg.Errorf("Host %d (%q): failed to create group %q: %w", index+1, item.Alias, item.Group, err)
			}
			id, err := p.importHost(ctx, tx, plan, item, credIDByKeyFP, result, groupID, input.Tags)
			if err != nil {
				return msg.Errorf("Failed to write host #%d %q: %w", index+1, item.Alias, err)
			}
			applied = append(applied, appliedHost{item: item, assetID: id})
			if _, ok := assetIDByAlias[strings.ToLower(item.Alias)]; !ok {
				assetIDByAlias[strings.ToLower(item.Alias)] = id
			}
			if _, ok := createdIDByAlias[strings.ToLower(item.Alias)]; !ok {
				createdIDByAlias[strings.ToLower(item.Alias)] = id
			}
			result.AssetsCreated++
			outcome.Action = "created"
		case selection.Action == "overwrite" && item.Action == sshconfig.PlanConflictAlias:
			id := item.TargetID
			if id == "" {
				result.Warnings = append(result.Warnings, msg.Sprintf("The conflicting object for host %q no longer exists; skipped", item.Alias))
				result.Skipped++
				outcome.Action = "skipped"
				break
			}
			if overwrittenAssetIDs[id] {
				result.Warnings = append(result.Warnings, msg.Sprintf("Asset %q was already overwritten in this import, so the duplicate was skipped (the first overwrite wins)", item.Alias))
				result.Skipped++
				outcome.Action = "skipped"
				break
			}
			if err := p.validateAssetTarget(ctx, tx, item); err != nil {
				return msg.Errorf("Failed to validate the conflict target of host #%d %q: %w", index+1, item.Alias, err)
			}
			// An overwrite keeps the asset's group unless a destination group was chosen.
			groupID := input.GroupID
			if groupID != nil {
				var err error
				if groupID, err = groups.resolve(ctx, tx, item.Group); err != nil {
					return msg.Errorf("Host %d (%q): failed to create group %q: %w", index+1, item.Alias, item.Group, err)
				}
			}
			if err := p.overwriteHost(ctx, tx, plan, item, id, credIDByKeyFP, result, groupID, input.Tags); err != nil {
				return msg.Errorf("Failed to write host #%d %q: %w", index+1, item.Alias, err)
			}
			overwrittenAssetIDs[id] = true
			if _, ok := assetIDByAlias[strings.ToLower(item.Alias)]; !ok {
				assetIDByAlias[strings.ToLower(item.Alias)] = id
			}
			applied = append(applied, appliedHost{item: item, assetID: id})
			result.AssetsUpdated++
			outcome.Action = "updated"
		default:
			result.Skipped++
			outcome.Action = "skipped"
		}
		hostOutcomes = append(hostOutcomes, outcome)
	}

	for _, done := range applied {
		if done.item.ProxyJump == "" {
			continue
		}
		if err := p.mapProxyJump(ctx, tx, done.item, done.assetID, plan, assetIDByAlias, createdIDByAlias, result); err != nil {
			return msg.Errorf("Failed to write the jump host mapping for host %q: %w", done.item.Alias, err)
		}
	}

	result.GroupsCreated = groups.created
	auditPayload := map[string]any{
		"source":             input.Source,
		"groupsCreated":      groups.created,
		"groupId":            input.GroupID,
		"tags":               input.Tags,
		"assetsCreated":      result.AssetsCreated,
		"assetsUpdated":      result.AssetsUpdated,
		"credentialsCreated": result.CredentialsCreated,
		"credentialsUpdated": result.CredentialsUpdated,
		"skipped":            result.Skipped,
		"hosts":              hostOutcomes,
		"keys":               keyOutcomes,
	}
	if err := p.database.AuditInsertTx(ctx, tx, store.AuditInput{Source: "user", Kind: "ssh-import", Payload: auditPayload}); err != nil {
		return msg.Errorf("Failed to write the import audit: %w", err)
	}
	return nil
}

// sshImportGroups files hosts under the folders of their source client: each folder path becomes a chain of groups
// below the destination group, reusing a same-named group (case-insensitive) at each level and creating the rest.
type sshImportGroups struct {
	database *store.Store
	base     *string
	children map[string]map[string]string
	resolved map[string]*string
	created  int
}

// loadImportGroups indexes the existing groups when the preview files any host in a folder; it reads them before the
// import transaction starts.
func (p *sshImportPlanner) loadImportGroups(ctx context.Context, preview *sshconfig.ImportPreview, base *string) (*sshImportGroups, error) {
	groups := newSSHImportGroups(p.database, base)
	if !slices.ContainsFunc(preview.Hosts, func(host sshconfig.HostPreview) bool { return host.Group != "" }) {
		return groups, nil
	}
	rows, err := p.database.GroupList(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		groups.remember(stringValue(row.ParentID), row.Name, row.ID)
	}
	return groups, nil
}

func newSSHImportGroups(database *store.Store, base *string) *sshImportGroups {
	return &sshImportGroups{database: database, base: base, children: map[string]map[string]string{}, resolved: map[string]*string{}}
}

func (g *sshImportGroups) remember(parentID, name, id string) {
	if g.children[parentID] == nil {
		g.children[parentID] = map[string]string{}
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if _, ok := g.children[parentID][lower]; !ok {
		g.children[parentID][lower] = id
	}
}

func (g *sshImportGroups) resolve(ctx context.Context, tx *gorm.DB, folder string) (*string, error) {
	if folder == "" {
		return g.base, nil
	}
	key := strings.ToLower(folder)
	if id, ok := g.resolved[key]; ok {
		return id, nil
	}
	parent := g.base
	for _, segment := range strings.Split(folder, "/") {
		parentID := stringValue(parent)
		id, ok := g.children[parentID][strings.ToLower(segment)]
		if !ok {
			row, err := g.database.GroupCreateTx(ctx, tx, parent, segment)
			if err != nil {
				return nil, err
			}
			id = row.ID
			g.remember(parentID, segment, id)
			g.created++
		}
		parent = &id
	}
	g.resolved[key] = parent
	return parent, nil
}

// importKeyPayload returns the credential payload of one imported key and how it is stored. A key file is referenced
// by path unless copying was requested and the file can be read and opened, with the given passphrase when it is
// encrypted; a copy that is not possible falls back to the reference and says why.
func (p *sshImportPlanner) importKeyPayload(ctx context.Context, plan *sshImportPlan, item *sshconfig.KeyPreview, copyKey bool, passphrase string) (string, sshImportKeyResultDTO, error) {
	if item.Source == "termius" {
		material, ok := plan.termiusKeys[item.Fingerprint]
		if !ok {
			return "", sshImportKeyResultDTO{}, ipc.NewError(ipc.CodeInternal, msg.Sprintf("The material for Termius key %q is unavailable", item.Aliases[0]))
		}
		return vault.InlinePrivateKey(material, nil).Encode(), sshImportKeyResultDTO{Outcome: "copied"}, nil
	}
	if ipc.OwnerID(ctx) != "" {
		return "", sshImportKeyResultDTO{}, store.RejectServerSSHFile()
	}
	reference := vault.ReferencedPrivateKey(item.Path, nil).Encode()
	if !copyKey {
		return reference, sshImportKeyResultDTO{Outcome: "referenced"}, nil
	}
	referenced := func(reason string) (string, sshImportKeyResultDTO, error) {
		return reference, sshImportKeyResultDTO{Outcome: "referenced", Reason: reason}, nil
	}
	data, err := productionReadKeyFileBounded(item.Path)
	if err != nil {
		return referenced(msg.T("The key file cannot be read; imported by file reference"))
	}
	var stored *string
	var signer gossh.Signer
	if item.Encrypted {
		if passphrase == "" {
			return referenced(msg.T("The private key is protected by a passphrase but none was provided; imported by file reference"))
		}
		// The vault stores a passphrase without surrounding spaces, so the copy is only made when that form opens the key.
		trimmed := strings.TrimSpace(passphrase)
		if signer, err = gossh.ParsePrivateKeyWithPassphrase(data, []byte(trimmed)); err != nil {
			if trimmed != passphrase {
				return referenced(msg.T("The passphrase has leading or trailing spaces that the credential vault cannot store as is; imported by file reference"))
			}
			return referenced(msg.T("The passphrase is incorrect; imported by file reference"))
		}
		stored = &trimmed
	} else if signer, err = gossh.ParsePrivateKey(data); err != nil {
		return referenced(msg.T("The key file cannot be parsed; imported by file reference"))
	}
	if item.Fingerprint != "" && gossh.FingerprintSHA256(signer.PublicKey()) != item.Fingerprint {
		return referenced(msg.T("The key file changed after the preview; imported by file reference"))
	}
	return vault.InlinePrivateKey(string(data), stored).Encode(), sshImportKeyResultDTO{Outcome: "copied"}, nil
}

func (p *sshImportPlanner) hostAuth(ctx context.Context, plan *sshImportPlan, item *sshconfig.HostPreview, credIDByKeyFP map[string]string) (authKind, credID, keyPath string, warnings []string) {
	if item.Source == "termius" {
		if item.KeyFingerprint != "" {
			if id, ok := credIDByKeyFP[item.KeyFingerprint]; ok {
				return "key", id, "", nil
			}
			if id, ok := plan.existing.credIDByFP[item.KeyFingerprint]; ok {
				return "key", id, "", nil
			}
		}
		if item.KeyName != "" || item.AuthMethod == "key" {
			warnings = append(warnings, msg.Sprintf("The key referenced by host %q was not imported (skipped, unparseable, or a different fingerprint); no credential bound", item.Alias))
			return "key", "", "", warnings
		}
		if item.AuthMethod == "password" {
			warnings = append(warnings, msg.Sprintf("Host %q uses password authentication; bind a credential manually", item.Alias))
			return "password", "", "", warnings
		}
		return "agent", "", "", nil
	}
	candidates := previewKeysForHost(plan, item)
	for _, keyItem := range candidates {
		if keyItem.Fingerprint == "" {
			continue
		}
		if id, ok := credIDByKeyFP[keyItem.Fingerprint]; ok {
			return "key", id, "", nil
		}
		if keyItem.Action == sshconfig.PlanSkipDuplicate {
			if id, ok := plan.existing.credIDByFP[keyItem.Fingerprint]; ok {
				return "key", id, "", nil
			}
		}
	}
	if len(candidates) > 0 {
		warnings = append(warnings, msg.Sprintf("The IdentityFile of host %q was not stored (skipped, or its fingerprint differs from a credential of the same name); it is referenced directly as a file, and if the private key has a passphrase, bind a credential", item.Alias))
		return "key", "", item.IdentityFiles[0], warnings
	}
	if len(item.IdentityFiles) > 0 {
		warnings = append(warnings, msg.Sprintf("The IdentityFile of host %q cannot be checked and is referenced directly as a file; if the private key has a passphrase, bind a credential", item.Alias))
		return "key", "", item.IdentityFiles[0], warnings
	}
	if item.AuthMethod == "password" {
		warnings = append(warnings, msg.Sprintf("Host %q uses password authentication; bind a credential manually", item.Alias))
		return "password", "", "", warnings
	}
	// Pasted config text names key files that were not read.
	if item.AuthMethod == "key" {
		warnings = append(warnings, msg.Sprintf("The key of host %q was not imported with the pasted config. Bind a credential manually.", item.Alias))
		return "key", "", "", warnings
	}
	// A multi-user server has no agent of the user's own: the asset asks for a password until a credential is bound.
	if p.multiUser || ipc.OwnerID(ctx) != "" {
		warnings = append(warnings, msg.Sprintf("The multi-user server does not support ssh-agent authentication. Host %q was set to password authentication; bind a credential.", item.Alias))
		return "password", "", "", warnings
	}
	return "agent", "", "", nil
}

func previewKeysForHost(plan *sshImportPlan, item *sshconfig.HostPreview) []*sshconfig.KeyPreview {
	var out []*sshconfig.KeyPreview
	for _, path := range item.IdentityFiles {
		for i := range plan.preview.Keys {
			key := &plan.preview.Keys[i]
			if key.Path == path || slices.Contains(key.AltPaths, path) {
				out = append(out, key)
				break
			}
		}
	}
	return out
}

func (p *sshImportPlanner) importHost(ctx context.Context, tx *gorm.DB, plan *sshImportPlan, item *sshconfig.HostPreview, credIDByKeyFP map[string]string, result *sshImportApplyDTO, groupID, tags *string) (string, error) {
	authKind, credID, keyPath, warnings := p.hostAuth(ctx, plan, item, credIDByKeyFP)
	result.Warnings = append(result.Warnings, warnings...)
	assetInput := store.AssetInput{
		GroupID:     groupID,
		Kind:        session.KindSSH,
		Name:        item.Alias,
		Host:        &item.Hostname,
		Username:    optionalString(item.Username),
		AuthKind:    optionalString(authKind),
		KeyPath:     optionalString(keyPath),
		CredID:      optionalString(credID),
		OptionsJSON: "{}",
	}
	if tags != nil {
		assetInput.Tags = *tags
	}
	if item.Port > 0 {
		port := int32(item.Port)
		assetInput.Port = &port
	}
	row, err := p.database.AssetCreateTx(ctx, tx, assetInput)
	if err != nil {
		return "", err
	}
	return row.ID, nil
}

func (p *sshImportPlanner) overwriteHost(ctx context.Context, tx *gorm.DB, plan *sshImportPlan, item *sshconfig.HostPreview, id string, credIDByKeyFP map[string]string, result *sshImportApplyDTO, groupID, tags *string) error {
	authKind, credID, keyPath, warnings := p.hostAuth(ctx, plan, item, credIDByKeyFP)
	result.Warnings = append(result.Warnings, warnings...)
	options := map[string]any{}
	if row, err := p.database.AssetGetTx(ctx, tx, id); err == nil {
		if err := json.Unmarshal(store.ParseJSONOr(row.OptionsJSON), &options); err != nil {
			options = map[string]any{}
		}
	}
	delete(options, "jumpAssetId")
	optionsJSON, err := json.Marshal(options)
	if err != nil {
		return err
	}
	patch := store.AssetPatch{
		Host:        store.Value(item.Hostname),
		Username:    optionalPatch(item.Username),
		AuthKind:    optionalPatch(authKind),
		KeyPath:     optionalPatch(keyPath),
		CredID:      optionalPatch(credID),
		OptionsJSON: sshImportStringPointer(string(optionsJSON)),
	}
	if groupID != nil {
		patch.GroupID = store.Value(*groupID)
	}
	if tags != nil {
		patch.Tags = tags
	}
	if item.Port > 0 {
		patch.Port = store.Value(int32(item.Port))
	}
	_, err = p.database.AssetUpdateCAS(ctx, tx, id, item.TargetUpdatedAt, patch)
	return err
}

// mapProxyJump stores the host's ProxyJump as asset jump links. For "ProxyJump b,c" the host jumps through c and c,
// which the preview requires to be created by this import without a jump of its own, through b. The chain is checked
// against what this import actually wrote before any link is stored, so a skipped hop never leaves a partial chain.
func (p *sshImportPlanner) mapProxyJump(ctx context.Context, tx *gorm.DB, item *sshconfig.HostPreview, assetID string, plan *sshImportPlan, assetIDByAlias, createdIDByAlias map[string]string, result *sshImportApplyDTO) error {
	hops := sshImportJumpHops(item.ProxyJump)
	if len(hops) == 0 {
		return nil
	}
	resolve := func(hop string) (string, bool) {
		target := strings.ToLower(hop)
		if id, ok := plan.existing.assetIDByName[target]; ok {
			return id, true
		}
		id, ok := assetIDByAlias[target]
		return id, ok
	}
	last := hops[len(hops)-1]
	jumpID, ok := resolve(last)
	if !ok {
		result.Warnings = append(result.Warnings, msg.Sprintf("The jump host %q of host %q could not be resolved; imported without a jump host", item.Alias, last))
		return nil
	}
	type link struct{ assetID, jumpID string }
	links := make([]link, 0, len(hops)-1)
	for k := len(hops) - 1; k >= 1; k-- {
		midID, created := createdIDByAlias[strings.ToLower(hops[k])]
		if !created {
			result.Warnings = append(result.Warnings, msg.Sprintf("Host %q was imported without a jump host: its multi-hop jump host %q was not created by this import", item.Alias, hops[k]))
			return nil
		}
		prevID, ok := resolve(hops[k-1])
		if !ok {
			result.Warnings = append(result.Warnings, msg.Sprintf("The jump host %q of host %q could not be resolved; imported without a jump host", item.Alias, hops[k-1]))
			return nil
		}
		links = append(links, link{assetID: midID, jumpID: prevID})
	}
	for _, l := range links {
		if err := p.setAssetJump(ctx, tx, l.assetID, l.jumpID); err != nil {
			return err
		}
	}
	return p.setAssetJump(ctx, tx, assetID, jumpID)
}

func (p *sshImportPlanner) setAssetJump(ctx context.Context, tx *gorm.DB, assetID, jumpID string) error {
	row, err := p.database.AssetGetTx(ctx, tx, assetID)
	if err != nil {
		return err
	}
	options := map[string]any{}
	if err := json.Unmarshal(store.ParseJSONOr(row.OptionsJSON), &options); err != nil {
		options = map[string]any{}
	}
	options["jumpAssetId"] = jumpID
	raw, err := json.Marshal(options)
	if err != nil {
		return err
	}
	value := string(raw)
	_, err = p.database.AssetUpdateCAS(ctx, tx, assetID, row.UpdatedAt, store.AssetPatch{OptionsJSON: &value})
	return err
}

func sshImportJumpHops(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "none") {
		return nil
	}
	fields := strings.Split(raw, ",")
	hops := make([]string, 0, len(fields))
	for _, field := range fields {
		hop := strings.TrimSpace(field)
		if at := strings.LastIndex(hop, "@"); at >= 0 {
			hop = hop[at+1:]
		}
		if strings.HasPrefix(hop, "[") {
			if end := strings.Index(hop, "]"); end > 0 {
				hop = hop[1:end]
			}
		} else if colon := strings.LastIndex(hop, ":"); colon > 0 {
			hop = hop[:colon]
		}
		if hop != "" {
			hops = append(hops, hop)
		}
	}
	return hops
}

func (p *sshImportPlanner) generateKey(ctx context.Context, input vaultGenerateKeyRequest) (generatedKeyDTO, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return generatedKeyDTO{}, ipc.BadParam(msg.Errorf("The key name cannot be empty"))
	}
	rows, err := p.database.CredentialList(ctx)
	if err != nil {
		return generatedKeyDTO{}, err
	}
	for _, row := range rows {
		if strings.EqualFold(row.Name, name) {
			return generatedKeyDTO{}, ipc.BadParam(msg.Errorf("A credential named %q already exists", row.Name))
		}
	}
	algorithm := keys.Algorithm(strings.TrimSpace(input.Algorithm))
	passphrase := normalizedPassphrase(&input.Passphrase)
	passphraseValue := ""
	if passphrase != nil {
		passphraseValue = *passphrase
	}
	pair, err := keys.Generate(keys.Options{
		Algorithm:  algorithm,
		Bits:       input.Bits,
		Passphrase: passphraseValue,
		Comment:    input.Comment,
	})
	if err != nil {
		return generatedKeyDTO{}, err
	}
	payload := vault.InlinePrivateKey(string(pair.PrivateKeyPEM), passphrase)
	id, err := putProductionCredential(ctx, p.vault, p.database, "", name, vault.KindPrivateKey, payload.Encode())
	if err != nil {
		return generatedKeyDTO{}, err
	}
	return generatedKeyDTO{
		ID:          id,
		Name:        name,
		Algorithm:   string(pair.Algorithm),
		Bits:        pair.Bits,
		Fingerprint: pair.Fingerprint,
		PublicKey:   pair.PublicKeyLine,
	}, nil
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func sshImportStringPointer(value string) *string { return &value }

func optionalPatch(value string) store.Optional[string] {
	if value == "" {
		return store.Null[string]()
	}
	return store.Value(value)
}
