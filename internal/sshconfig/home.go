package sshconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// DefaultSSHHome returns the default ~/.ssh directory, or "" when the home
// directory cannot be determined.
func DefaultSSHHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ssh")
}

// ScannedKey describes a supported private key file discovered in an SSH home
// directory. It never carries key material. AltPaths lists additional paths
// inside the scanned directory that resolve to the same key (symlink alias or
// target), so config IdentityFile entries pointing at either name bind to the
// same credential.
type ScannedKey struct {
	Path        string
	AltPaths    []string
	Name        string
	Fingerprint string
	KeyType     string
	Encrypted   bool
}

// homeNonKeyNames are well-known ~/.ssh entries that are never private keys
// and are skipped without a diagnostic.
var homeNonKeyNames = map[string]bool{
	"config":           true,
	"known_hosts":      true,
	"known_hosts.old":  true,
	"ssh_known_hosts":  true,
	"authorized_keys":  true,
	"authorized_keys2": true,
	"environment":      true,
	"rc":               true,
}

// ScanHome scans dir (normally ~/.ssh) for supported private keys. Only
// regular files directly inside dir are considered; symlinks are followed
// only when they resolve back inside dir. Public keys, well-known non-key
// files and anything that does not parse as a supported private key are
// skipped. File contents are read only to compute fingerprints and never
// appear in results or diagnostics.
func ScanHome(dir string, limits Limits) ([]ScannedKey, []Diagnostic, error) {
	limits = withDefaultLimits(limits)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var (
		keys             []ScannedKey
		diagnostics      []Diagnostic
		keyIdxByResolved = map[string]int{}
		inspected        = 0
		truncated        = false
	)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".pub") || homeNonKeyNames[name] {
			continue
		}
		path := filepath.Join(dir, name)
		resolved, isSymlink, ok := resolveHomeEntry(dir, path, &diagnostics)
		if !ok {
			continue
		}
		if idx, dup := keyIdxByResolved[resolved]; dup {
			keys[idx].AltPaths = append(keys[idx].AltPaths, path)
			continue
		}
		if inspected >= limits.MaxFiles {
			if !truncated {
				truncated = true
				diagnostics = append(diagnostics, Diagnostic{
					Code:    "limit-truncated",
					Source:  dir,
					Message: fmt.Sprintf("目录条目数量超过上限 %d", limits.MaxFiles),
				})
			}
			break
		}
		inspected++
		if len(keys) >= limits.MaxKeys {
			if !truncated {
				truncated = true
				diagnostics = append(diagnostics, Diagnostic{
					Code:    "limit-truncated",
					Source:  dir,
					Message: fmt.Sprintf("密钥数量超过上限 %d", limits.MaxKeys),
				})
			}
			break
		}
		key, code, message := inspectHomeKey(path, name)
		if code != "" {
			diagnostics = append(diagnostics, Diagnostic{Code: code, Source: path, Message: message})
			continue
		}
		if isSymlink {
			key.AltPaths = append(key.AltPaths, resolved)
		}
		keyIdxByResolved[resolved] = len(keys)
		keys = append(keys, key)
	}
	return keys, diagnostics, nil
}

// resolveHomeEntry applies the strict path checks for one directory entry and
// reports whether it should be inspected as a key candidate. resolved is the
// target path in the scanned directory's original form, used for dedupe;
// isSymlink marks entries reached via a symlink.
func resolveHomeEntry(dir, path string, diagnostics *[]Diagnostic) (resolved string, isSymlink, ok bool) {
	info, err := os.Lstat(path)
	if err != nil {
		*diagnostics = append(*diagnostics, Diagnostic{Code: "key-unreadable", Source: path, Message: "文件无法检查"})
		return "", false, false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			*diagnostics = append(*diagnostics, Diagnostic{Code: "symlink-unresolved", Source: path, Message: "无法解析符号链接的目标"})
			return "", false, false
		}
		rel, ok := homePathRel(dir, target)
		if !ok {
			*diagnostics = append(*diagnostics, Diagnostic{Code: "symlink-escape", Source: path, Message: "符号链接指向扫描目录之外"})
			return "", false, false
		}
		resolved = filepath.Join(dir, rel)
		isSymlink = true
	} else {
		if !info.Mode().IsRegular() {
			return "", false, false
		}
		resolved = path
	}
	target, err := os.Stat(resolved)
	if err != nil || !target.Mode().IsRegular() {
		return "", false, false
	}
	return resolved, isSymlink, true
}

// inspectHomeKey reads one candidate file and classifies it. A non-empty code
// means the file is skipped with that diagnostic.
func inspectHomeKey(path, name string) (ScannedKey, string, string) {
	data, err := readKeyFileBounded(path)
	if err != nil {
		return ScannedKey{}, "key-unreadable", "文件超过大小上限或无法读取"
	}
	fingerprint, keyType, encrypted, ferr := fingerprintKeyMaterial(data)
	if ferr == nil {
		if !supportedHomeKeyType(keyType) {
			return ScannedKey{}, "unsupported-key-type", fmt.Sprintf("密钥类型 %q 暂不支持导入", keyType)
		}
		return ScannedKey{Path: path, Name: name, Fingerprint: fingerprint, KeyType: keyType, Encrypted: encrypted}, "", ""
	}
	if !encrypted {
		return ScannedKey{}, "unsupported-file", "不是受支持的私钥，已跳过"
	}
	pub, err := parsePublicKeySibling(path)
	if err != nil {
		return ScannedKey{}, "encrypted-key-unreadable", "加密私钥缺少可读取的公钥部分或同名 .pub 文件，无法计算指纹，已跳过"
	}
	if !supportedHomeKeyType(pub.Type()) {
		return ScannedKey{}, "unsupported-key-type", fmt.Sprintf("密钥类型 %q 暂不支持导入", pub.Type())
	}
	return ScannedKey{Path: path, Name: name, Fingerprint: ssh.FingerprintSHA256(pub), KeyType: pub.Type(), Encrypted: true}, "", ""
}

func parsePublicKeySibling(path string) (ssh.PublicKey, error) {
	data, err := readKeyFileBounded(path + ".pub")
	if err != nil {
		return nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(data)
	return pub, err
}

func supportedHomeKeyType(keyType string) bool {
	switch keyType {
	case "ssh-rsa", "ssh-ed25519", "sk-ssh-ed25519@openssh.com":
		return true
	}
	return strings.HasPrefix(keyType, "ecdsa-sha2-") || strings.HasPrefix(keyType, "sk-ecdsa-sha2-")
}

func homePathRel(base, target string) (string, bool) {
	base = canonicalHomePath(base)
	target = canonicalHomePath(target)
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func canonicalHomePath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return resolved
}

// PreviewHome scans an SSH home directory (normally ~/.ssh) for private keys
// and, when a config file is present, maps Host/IdentityFile entries onto the
// scanned keys so hosts and keys share the same conflict and duplicate rules
// as the other import sources. Private key material is never retained.
func PreviewHome(dir string, existing []ExistingAsset, existingKeys []ExistingKey, limits Limits) (*ImportPreview, error) {
	limits = withDefaultLimits(limits)
	preview := &ImportPreview{Source: "ssh-home"}
	scanned, diagnostics, err := ScanHome(dir, limits)
	if err != nil {
		if os.IsNotExist(err) {
			preview.Diagnostics = append(preview.Diagnostics, Diagnostic{Code: "home-missing", Source: dir, Message: "SSH 目录不存在"})
			return preview, nil
		}
		return nil, fmt.Errorf("sshconfig: scan %s: %w", dir, err)
	}
	preview.Diagnostics = append(preview.Diagnostics, diagnostics...)

	var hosts []Host
	configPath := filepath.Join(dir, "config")
	if _, err := os.Stat(configPath); err == nil {
		parseLimits := limits
		parseLimits.GenerateJumpHosts = true
		result, err := Parse(configPath, parseLimits)
		if err != nil {
			preview.Diagnostics = append(preview.Diagnostics, Diagnostic{Code: "config-unparsed", Source: configPath, Message: "SSH 配置文件无法解析，其中的主机未导入"})
		} else {
			hosts = result.Hosts
			preview.Diagnostics = append(preview.Diagnostics, result.Diagnostics...)
			preview.Truncated = result.Truncated
		}
	}

	existingByName, existingByEndpoint := indexExistingAssets(existing)
	batchNames := map[string]endpoint{}
	batchEndpoints := map[endpoint]string{}
	hostPreviews := make([]HostPreview, 0, len(hosts))
	reportedIdentities := map[string]bool{}
	for _, host := range hosts {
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
			Source:        host.Source,
			Action:        PlanAdd,
			Warnings:      slices.Clone(host.Warnings),
		}
		if len(item.IdentityFiles) > 0 {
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
		hostPreviews = append(hostPreviews, item)
	}
	validateProxyJumps(hostPreviews, existing)
	preview.Hosts = hostPreviews

	existingKeyByName, existingFPNames := indexExistingKeys(existingKeys)
	seenFingerprints := map[string]bool{}
	batchKeyNames := map[string]bool{}
	keyPreviews := make([]KeyPreview, 0, len(scanned))
	for _, key := range scanned {
		item := KeyPreview{
			Aliases:     []string{key.Name},
			Fingerprint: key.Fingerprint,
			KeyType:     key.KeyType,
			Path:        key.Path,
			AltPaths:    key.AltPaths,
			Source:      "ssh-home",
			Action:      PlanAdd,
			Encrypted:   key.Encrypted,
		}
		if key.Encrypted {
			item.Warnings = append(item.Warnings, "私钥受口令保护，将作为文件引用导入；请绑定凭据以提供口令")
		}
		decideKeyAction(&item, seenFingerprints, existingKeyByName, existingFPNames, batchKeyNames)
		seenFingerprints[item.Fingerprint] = true
		batchKeyNames[strings.ToLower(key.Name)] = true
		keyPreviews = append(keyPreviews, item)
	}
	preview.Keys = keyPreviews
	return preview, nil
}
