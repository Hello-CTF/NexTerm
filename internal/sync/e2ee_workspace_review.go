package sync

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/kube"
)

// What the user decides about is read here from the checked content, in full, and compared with everything this device
// knows, see workspaceKnown. A malicious server can plant an item with any value.

const (
	maxWorkspaceNameRunes  = 200
	maxWorkspaceValueRunes = 4000
)

// maxWorkspaceQuestions is how many items one answer may ask about. Tests lower it.
var maxWorkspaceQuestions = 20000

// workspacePlainOptions are the options of a host, and the fields of a connection template, that neither run anything nor
// lower a check. Every other one acts, also one that a later version adds and one that is spelled in another case, which a
// reader of JSON can still take for the real one.
var workspacePlainOptions = map[string]bool{
	// where the connection goes and who signs in
	"password": true, "certPath": true, "proxy": true, "jumpAssetId": true, "viaAssetId": true, "deviceId": true, "userId": true,
	"connectTimeout": true, "requestTimeoutMs": true, "auth": true, "domain": true, "kerberosRealm": true, "kerberosKdc": true,
	"kerberosSpn": true, "promptPassword": true, "database": true,
	// a stricter check, or what a check compares with
	"strictHostKey": true, "tls": true,
	// how it looks and behaves in the app
	"icon": true, "encoding": true, "terminalMode": true, "localEcho": true, "sendCrlf": true, "width": true, "height": true, "h264": true,
	"viewOnly": true, "commandAsCtrl": true, "clipboard": true, "clipboardAutoSync": true, "fileChannel": true, "backupBeforeOverwrite": true,
	"pasteUploadDir": true, "pasteTerminalDir": true, "pasteNoRandomDir": true, "wakeMac": true, "wakeBroadcast": true, "wakePort": true,
	"context": true, "namespace": true, "apiPath": true, "inventory": true,
}

// workspaceTemplateFields are plain in a connection template and unknown in the options of a host.
var workspaceTemplateFields = map[string]bool{
	"id": true, "name": true, "kind": true, "host": true, "port": true, "username": true, "authKind": true, "keyPath": true, "credId": true,
	"keyOrigin": true, "vaultCredId": true,
}

// workspaceSwitches are known options that do nothing while they are off. With an own certificate authority or another
// name to check, a proxy can pose as the host.
var workspaceSwitches = map[string]bool{
	"proxyCommand": true, "startupCommand": true, "initialCommand": true, "shell": true, "shellArgs": true, "env": true, "envText": true,
	"agentSocket": true, "forwardAgent": true, "autoAcceptUnknownHost": true, "acceptInvalidCerts": true, "insecureSkipVerify": true,
	"legacyTLS": true, "aiRead": true, "caCert": true, "caData": true, "caFile": true, "serverName": true, "tlsServerName": true,
}

// workspaceFieldNames are the names that the interface knows, for the values it shows in one line.
var workspaceFieldNames = map[string]string{
	"kind": "type", "provider": "type", "host": "address", "baseUrl": "address", "username": "user", "defaultUsername": "user",
	"credId": "credential", "vaultCredId": "credential", "defaultCredId": "credential",
	"jumpAssetId": "jumpHost", "viaAssetId": "jumpHost", "defaultJumpAssetId": "jumpHost",
}

var workspaceSecretFields = map[string]bool{"secret": true, "apiKey": true, "password": true}

// contentField is one value of an object. key tells it from the others, name is what the interface gets.
type contentField struct {
	key, name string
	value     json.RawMessage
	option    bool // of a host
}

// contentFields returns every value of an object apart from its id and its time. Of a preference that is a list it is the
// one entry the object holds.
func contentFields(kind string, payload []byte) (fields []contentField) {
	add := func(prefix string, values map[string]json.RawMessage, option bool) {
		for _, key := range slices.Sorted(maps.Keys(values)) {
			name := cmp.Or(workspaceFieldNames[key], key)
			if option && (workspaceTemplateFields[key] || slices.Contains([]string{"type", "address", "user", "credential", "jumpHost"}, key)) {
				name = "options." + key // an option must not look like the address of the host
			}
			fields = append(fields, contentField{prefix + key, name, values[key], option})
		}
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(payload, &values) != nil {
		return nil
	}
	if kind == KindPreference {
		entry := listEntry(payload)
		var parts map[string]json.RawMessage
		if json.Unmarshal(entry, &parts) == nil && parts != nil {
			add("", parts, false)
		} else {
			fields = append(fields, contentField{key: "value", name: "value", value: entry})
		}
		return fields
	}
	for _, key := range []string{"id", "updatedAt", "addedAt"} {
		delete(values, key)
	}
	var options map[string]json.RawMessage
	if kind == KindAsset {
		var text string
		if json.Unmarshal(values["optionsJson"], &text) == nil && json.Unmarshal([]byte(cmp.Or(text, "{}")), &options) == nil {
			delete(values, "optionsJson")
		}
	}
	if kind == KindAsset {
		options = withDefaults(values["kind"], options)
	}
	add("", values, false)
	add("options.", options, true)
	return fields
}

// withDefaults adds the options that matter for the decision and mean something else than off while they are absent.
func withDefaults(kind json.RawMessage, options map[string]json.RawMessage) map[string]json.RawMessage {
	var name string
	_ = json.Unmarshal(kind, &name)
	key, value := "", ""
	switch name {
	case "winrm":
		key, value = "tls", "false"
	case "rdp", "vnc":
		key, value = "clipboard", "true"
	}
	if _, set := options[key]; key == "" || set {
		return options
	}
	all := map[string]json.RawMessage{key: json.RawMessage(value)}
	maps.Copy(all, options)
	return all
}

// listEntry is the value of a preference, or the value of its entry when it is a list with one.
func listEntry(payload []byte) json.RawMessage {
	preference := preferenceOf(payload)
	if entries, ok := orderedListEntries(preference.Key, preference.Value); workspaceOrderedList(preference.Key) && ok && len(entries) == 1 {
		return entries[0].raw
	}
	if account.PreferenceKeyMerged(preference.Key) {
		if set, ok := account.ParseMergedPreference(preference.Key, preference.Value); ok && len(set.Items) == 1 && len(set.Items[0].Value) > 0 {
			return set.Items[0].Value
		}
	}
	return preference.Value
}

// plainText shows a value as it is stored, without the password of a proxy.
func plainText(raw json.RawMessage) string {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if len(raw) == 0 || decoder.Decode(&value) != nil {
		return string(raw)
	}
	switch text := value.(type) {
	case string:
		return shownText(text)
	case map[string]any:
		if password, _ := text["password"].(string); password != "" { // of a proxy
			text["password"] = "xxxxx"
			if shown, err := json.Marshal(text); err == nil {
				return string(shown)
			}
		}
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return string(raw)
	}
	return compact.String()
}

// shownText hides the password in an address. An empty text stays visible.
func shownText(text string) string {
	if text == "" {
		return `""`
	}
	if address, err := url.Parse(text); err == nil && address.User != nil && address.Host != "" {
		return address.Redacted()
	}
	return text
}

// switchedOff reports whether a value is absent, empty, false or 0.
func switchedOff(raw json.RawMessage) bool {
	return len(raw) == 0 || slices.Contains([]string{"null", "false", "0", `""`, "[]", "{}"}, string(bytes.TrimSpace(raw)))
}

func cutText(text string, limit int) (string, bool) {
	count := 0
	for index := range text {
		if count == limit {
			return text[:index], true
		}
		count++
	}
	return text, false
}

// optionActs reports whether an option of a host, or a field of a connection template, needs a look at itself.
func optionActs(key string, value json.RawMessage, template bool) bool {
	switch {
	case workspaceSwitches[key]:
		return !switchedOff(value)
	case key == "tls":
		return !checkedTLS(value)
	case key == "auth":
		var auth string
		return json.Unmarshal(value, &auth) != nil || strings.EqualFold(strings.TrimSpace(auth), "basic")
	}
	return !workspacePlainOptions[key] && !(template && workspaceTemplateFields[key])
}

// checkedTLS reports whether the TLS setting of a host encrypts and checks the other side.
func checkedTLS(raw json.RawMessage) bool {
	var on bool
	if json.Unmarshal(raw, &on) == nil {
		return on
	}
	var options map[string]json.RawMessage
	if json.Unmarshal(raw, &options) != nil {
		return false
	}
	for key, value := range options {
		var mode string
		switch key {
		case "insecureSkipVerify", "serverName", "caFile":
			if !switchedOff(value) {
				return false
			}
		case "mode":
			if json.Unmarshal(value, &mode) != nil || !slices.Contains([]string{"", "require", "required", "verify-full"}, strings.ToLower(strings.TrimSpace(mode))) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// workspaceReview returns the review of an item, or nil when nothing in it needs one.
func workspaceReview(item E2EEWorkspacePageItem, known *workspaceKnown) *E2EEWorkspaceReview {
	review := &E2EEWorkspaceReview{E2EEWorkspaceItemRef: item.E2EEWorkspaceItemRef, Content: workspaceContent(item.Objects)}
	for _, object := range item.Objects {
		fields, target := reviewFields(object, known)
		review.Fields = append(review.Fields, fields...)
		if target {
			review.Level = E2EEWorkspaceTarget
		}
	}
	review.Name, review.NameCut, review.NameExists = known.nameOf(item.Objects)
	if review.NameExists || slices.ContainsFunc(review.Fields, func(field E2EEWorkspaceReviewField) bool { return field.Acts }) {
		review.Level = E2EEWorkspaceActs
	}
	if review.Level == "" {
		return nil
	}
	slices.SortStableFunc(review.Fields, func(a, b E2EEWorkspaceReviewField) int {
		if a.Acts == b.Acts {
			return 0
		} else if a.Acts {
			return -1
		}
		return 1
	})
	return review
}

// reviewFields returns all values of an object. target is set when it brings an address together with a
// credential, or the key of a host that nobody has checked.
func reviewFields(object E2EEWorkspaceObject, known *workspaceKnown) (fields []E2EEWorkspaceReviewField, target bool) {
	content := contentFields(object.Kind, object.Payload)
	template := object.Kind == KindPreference && preferenceOf(object.Payload).Key == "explorer.connectTemplates"
	var rule stateRuleObject
	var skill skillObject
	switch object.Kind {
	case KindAIProfile, KindVoiceProfile:
		target = true // prompts and speech go there
	case KindKnownHost: // nobody would be asked about the key at the first connection
		var key knownHostObject
		target = json.Unmarshal(object.Payload, &key) != nil || !known.trustsHost(key)
	case KindStateRule:
		_ = json.Unmarshal(object.Payload, &rule)
	case KindSkill:
		_ = json.Unmarshal(object.Payload, &skill)
	}
	for _, value := range content {
		used, acts, name := !switchedOff(value.value), false, strings.TrimPrefix(value.key, "options.")
		switch {
		case value.option, template:
			acts = optionActs(name, value.value, template)
			// A remote desktop shares the clipboard unless it is turned off.
			target = target || name == "clipboard" && string(bytes.TrimSpace(value.value)) != "false"
			target = target || used && slices.Contains([]string{"password", "certPath", "vaultCredId", "credId", "keyPath"}, name)
		case object.Kind == KindAsset:
			target = target || used && (value.key == "credId" || value.key == "keyPath" || value.key == "groupId" && known.groupHasDefaults(object.Payload))
		case object.Kind == KindGroup:
			target = target || used && strings.HasPrefix(value.key, "default")
		case object.Kind == KindStateRule: // an enabled rule works at once
			acts = rule.Enabled && used && slices.Contains([]string{"pattern", "state", "keys"}, value.key)
		case object.Kind == KindSkill: // of the app: the user relies on what it says
			acts = skills.IsBuiltin(skill.Name) && used && value.key != "name"
		}
		field := E2EEWorkspaceReviewField{Field: value.name, Acts: acts, Secret: used && workspaceSecretFields[name]}
		if !field.Secret {
			field.Text, field.InTransfer, field.Missing = known.text(value)
			field.Text, field.Cut = cutText(field.Text, maxWorkspaceValueRunes)
		}
		field.Field, _ = cutText(field.Field, maxWorkspaceNameRunes)
		fields = append(fields, field)
	}
	if object.Kind == KindCredential {
		var credential credentialObject
		_ = json.Unmarshal(object.Payload, &credential)
		for _, found := range kube.KubeconfigTargets(credential.Secret) {
			field := E2EEWorkspaceReviewField{Field: found.Name, Acts: found.Acts}
			field.Text, field.Cut = cutText(shownText(found.Text), maxWorkspaceValueRunes)
			fields, target = append(fields, field), true
		}
	}
	return fields, target
}

// conflictFields compares two objects, each value of either one. Without another one it returns all values.
func conflictFields(kind string, server []byte, otherKind string, other []byte, known *workspaceKnown) []E2EEWorkspaceConflictField {
	result := []E2EEWorkspaceConflictField{}
	ours := map[string]contentField{}
	if len(other) > 0 {
		for _, field := range contentFields(otherKind, other) {
			if !undecided(field) {
				ours[field.key] = field
			}
		}
	}
	add := func(first, second contentField) {
		field := E2EEWorkspaceConflictField{Field: cmp.Or(first.name, second.name)}
		key := cmp.Or(first.key, second.key)
		text := func(value contentField) (shown string) {
			if len(value.value) > 0 {
				shown, _, _ = known.text(value)
			}
			return shown
		}
		one, two := text(first), text(second)
		if one == two && strings.HasSuffix(key, "Id") { // two entries with one name
			one, two = plainText(first.value), plainText(second.value)
		}
		// Otherwise equal texts differ in a password that is not shown.
		field.Secret = workspaceSecretFields[strings.TrimPrefix(key, "options.")] && !(switchedOff(first.value) && switchedOff(second.value)) || one == two
		if !field.Secret {
			// The first difference has to be in what is shown.
			from := commonStart(one, two)
			field.Server, field.ServerCut = cutFrom(one, from)
			field.Account, field.AccountCut = cutFrom(two, from)
		}
		field.Field, _ = cutText(field.Field, maxWorkspaceNameRunes)
		result = append(result, field)
	}
	for _, field := range contentFields(kind, server) {
		if undecided(field) {
			continue
		}
		held, found := ours[field.key]
		delete(ours, field.key)
		if !found || !sameValue(field.value, held.value) {
			add(field, held)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(ours)) {
		add(contentField{}, ours[key])
	}
	return result
}

// undecided reports whether a conflict leaves the field out.
func undecided(field contentField) bool {
	return workspaceBookkeeping[field.key] || field.key == "deletedAt"
}

func sameValue(a, b json.RawMessage) bool {
	read := func(raw json.RawMessage) (value any, ok bool) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		return value, decoder.Decode(&value) == nil
	}
	first, ok := read(a)
	second, both := read(b)
	return ok && both && reflect.DeepEqual(first, second)
}

// commonStart returns where the shown part of two long texts starts: a little before the first difference.
func commonStart(a, b string) int {
	first, second := []rune(a), []rune(b)
	if max(len(first), len(second)) <= maxWorkspaceValueRunes {
		return 0
	}
	same := 0
	for same < min(len(first), len(second)) && first[same] == second[same] {
		same++
	}
	if same < maxWorkspaceValueRunes/2 {
		return 0
	}
	return same - 100
}

func cutFrom(text string, from int) (string, bool) {
	runes := []rune(text)
	shown, cut := cutText(string(runes[min(from, len(runes)):]), maxWorkspaceValueRunes)
	return shown, cut || from > 0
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
	known     workspaceKnown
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
