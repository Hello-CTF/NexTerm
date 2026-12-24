package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
)

// Some values of an object act on their own once the user opens it: a command that runs on this computer or on a host,
// or a check that no longer happens. The user wrote most of them, so they are not lost, but the server could have planted
// one. A transfer copies such an item only after the user has seen these values and agreed to them.

// workspacePlainOptions are the options of a host, and the fields of a connection template, that do nothing of the kind.
// The user has to agree to every other one, also to one that is added later.
var workspacePlainOptions = map[string]bool{
	// where the connection goes and who signs in
	"host": true, "port": true, "username": true, "authKind": true, "keyPath": true, "credId": true, "password": true, "certPath": true,
	"proxy": true, "jumpAssetId": true, "viaAssetId": true, "deviceId": true, "userId": true, "connectTimeout": true, "requestTimeoutMs": true,
	"auth": true, "domain": true, "kerberosRealm": true, "kerberosKdc": true, "kerberosSpn": true, "promptPassword": true, "database": true,
	// a stricter check, or what a check compares with
	"strictHostKey": true, "tls": true, "mode": true, "serverName": true, "tlsServerName": true, "caCert": true, "caData": true, "caFile": true,
	// how it looks and behaves in the app
	"icon": true, "encoding": true, "terminalMode": true, "localEcho": true, "sendCrlf": true, "width": true, "height": true, "h264": true,
	"viewOnly": true, "commandAsCtrl": true, "clipboard": true, "clipboardAutoSync": true, "fileChannel": true, "backupBeforeOverwrite": true,
	"pasteUploadDir": true, "pasteTerminalDir": true, "pasteNoRandomDir": true, "wakeMac": true, "wakeBroadcast": true, "wakePort": true,
	"context": true, "namespace": true, "apiPath": true, "inventory": true,
	// connection templates only
	"name": true, "kind": true, "keyOrigin": true, "vaultCredId": true,
}

// workspaceReviewFields returns the values of an item that need the consent of the user.
func workspaceReviewFields(objects []E2EEWorkspaceObject) (fields []E2EEWorkspaceReviewField) {
	add := func(name, text string) {
		if text != "" {
			fields = append(fields, E2EEWorkspaceReviewField{Field: name, Text: text})
		}
	}
	for _, object := range objects {
		switch object.Kind {
		case KindAsset:
			var asset assetObject
			_ = json.Unmarshal(object.Payload, &asset)
			reviewOptions("", []byte(asset.OptionsJSON), add)
		case KindPreference:
			if theirs, _, ok := mergedLists(object.Payload, object.Payload); ok && preferenceOf(object.Payload).Key == "explorer.connectTemplates" {
				for _, entry := range theirs.Live() {
					reviewOptions("", entry.Value, add)
				}
			}
		case KindStateRule:
			// An enabled rule works at once: it decides what the app says about a session, and can offer to type something.
			var rule stateRuleObject
			if json.Unmarshal(object.Payload, &rule) == nil && rule.Enabled {
				add("pattern", rule.Pattern)
				add("state", rule.State)
				add("keys", rule.Keys)
			}
		case KindSkill:
			// A skill of the app that says something else, or that is off, changes what the user already relies on.
			var skill skillObject
			if json.Unmarshal(object.Payload, &skill) != nil || !skills.IsBuiltin(skill.Name) {
				continue
			}
			if skill.Description != nil {
				add("description", *skill.Description)
			}
			if skill.Body != nil {
				add("body", *skill.Body)
			}
			if skill.Disabled {
				add("disabled", "true")
			}
		}
	}
	return fields
}

func reviewOptions(prefix string, raw []byte, add func(name, text string)) {
	var options map[string]json.RawMessage
	if json.Unmarshal(raw, &options) != nil {
		return // acceptWorkspaceObjects refuses options that are no object
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		value := options[name]
		if workspacePlainOptions[name] && (name != "mode" || fullTLSMode(value)) {
			if name != "inventory" && bytes.HasPrefix(bytes.TrimSpace(value), []byte("{")) {
				reviewOptions(prefix+name+".", value, add)
			}
			continue
		}
		add(prefix+name, reviewText(value))
	}
}

// fullTLSMode reports whether the TLS mode of a database keeps the check of the certificate.
func fullTLSMode(value json.RawMessage) bool {
	var mode string
	return json.Unmarshal(value, &mode) == nil && slices.Contains([]string{"", "require", "required", "verify-full"}, strings.ToLower(strings.TrimSpace(mode)))
}

// reviewText shows a value as the user wrote it. A value that switches nothing on is empty.
func reviewText(raw json.RawMessage) string {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return string(raw)
	}
	switch value := value.(type) {
	case nil:
		return ""
	case string:
		return value
	case bool:
		if !value {
			return ""
		}
	case json.Number:
		if value.String() == "0" {
			return ""
		}
	case []any:
		if len(value) == 0 {
			return ""
		}
	case map[string]any:
		if len(value) == 0 {
			return ""
		}
	}
	return string(raw)
}

// workspaceContent names what the objects of an item hold. This device computes it, so the server cannot show one content
// for the consent and send another one under the same hash later.
func workspaceContent(objects []E2EEWorkspaceObject) string {
	hash := sha256.New()
	for _, object := range objects {
		for _, part := range [][]byte{[]byte(object.ID), []byte(object.Kind), object.Payload} {
			hashWorkspaceField(hash, "object", part)
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// transferChoices is what the user decided for one transfer, and what the transfer remembers between its pages.
type transferChoices struct {
	useServer map[E2EEWorkspaceItemRef]bool
	approved  map[E2EEWorkspaceItemRef]string
	keys      accountHostKeys
}

func newTransferChoices(request E2EEWorkspaceTransferRequest) *transferChoices {
	choices := &transferChoices{useServer: map[E2EEWorkspaceItemRef]bool{}, approved: map[E2EEWorkspaceItemRef]string{}}
	for _, ref := range request.UseServer {
		choices.useServer[ref] = true
	}
	for _, approval := range request.Approve {
		choices.approved[approval.E2EEWorkspaceItemRef] = approval.Content
	}
	return choices
}

// accountHostKeys are the host keys the account trusts. A device trusts one key per host, port and key type whatever its
// id is, and the newer one wins, so another id must not hide that the server names another key.
type accountHostKeys struct {
	read  map[string][32]byte        // the version of each object that was looked at, by wire id
	keys  map[string]knownHostObject // by wire id
	added map[string]bool            // the ids this transfer brought: a host may have several keys on the server
}

func sameHost(a, b knownHostObject) bool {
	return strings.EqualFold(strings.TrimSpace(a.Host), strings.TrimSpace(b.Host)) && a.Port == b.Port
}

// load brings the keys up to date with the verified list of the account. The server sees no kinds, so everything that is
// new since the last time has to be opened once.
func (k *accountHostKeys) load(ctx context.Context, a *encryptedAccount) error {
	if k.read == nil {
		k.read, k.keys, k.added = map[string][32]byte{}, map[string]knownHostObject{}, map[string]bool{}
	}
	if a.refs == nil {
		if err := a.loadRefs(ctx); err != nil {
			return err
		}
	}
	for wire := range k.read {
		if _, listed := a.refs[wire]; !listed {
			delete(k.read, wire)
			delete(k.keys, wire)
		}
	}
	// Recordings are large, and this device knows its own.
	var recordings []string
	if err := a.engine.store.GORM().WithContext(ctx).Table("transcript").Pluck("id", &recordings).Error; err != nil {
		return syncDBError(err)
	}
	skip := map[string]bool{}
	for _, id := range recordings {
		skip[a.keys.WireID(id)] = true
	}
	var changed []string
	for wire, ref := range a.refs {
		if seen, ok := k.read[wire]; !skip[wire] && (!ok || seen != ref.hash) {
			changed = append(changed, wireAliasPrefix+wire)
		}
	}
	slices.Sort(changed)
	for part := range slices.Chunk(changed, 500) {
		objects, err := pullAccount(ctx, a, part)
		if err != nil {
			return err
		}
		for alias, object := range objects {
			wire := a.wireID(alias)
			delete(k.keys, wire)
			var key knownHostObject
			if object.kind == KindKnownHost && json.Unmarshal(object.plaintext, &key) == nil {
				k.keys[wire] = key
			}
			k.read[wire] = a.refs[wire].hash
		}
	}
	return nil
}

// find returns the key of the account that has the place of another one, and whether the account trusted any key of the
// host before this transfer. planned are the keys of the page that is being put together.
func (k *accountHostKeys) find(key knownHostObject, planned []knownHostObject) (same *knownHostObject, known bool) {
	for _, other := range k.keys {
		if !sameHost(other, key) {
			continue
		}
		known = known || !k.added[other.ID]
		if other.KeyType == key.KeyType && (same == nil || other.AddedAt > same.AddedAt) {
			same = &other
		}
	}
	for _, other := range planned {
		if sameHost(other, key) && other.KeyType == key.KeyType {
			same = &other
		}
	}
	return same, known
}

func hostKeyText(payload []byte) string {
	var key knownHostObject
	if json.Unmarshal(payload, &key) != nil {
		return ""
	}
	return key.KeyType + " " + key.Fingerprint
}
