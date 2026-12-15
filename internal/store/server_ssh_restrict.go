package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// ServerSSHFields lists the SSH settings that make the server process run a command or read a
// server file. Multi-user servers reject them; the connector and the write path share this one list.
type ServerSSHFields struct {
	ProxyCommand string
	AgentSocket  string
	ForwardAgent bool
	AuthKind     string
	KeyPath      string
	CertPath     string
}

var serverSSHAlternatives = msg.T("Use a jump host or a SOCKS/HTTP proxy instead. For private keys, upload the key content or use a key from the credential vault.")

// RejectServerSSHFields returns an unsupported error naming the first restricted field that is set.
func RejectServerSSHFields(fields ServerSSHFields) error {
	reject := func(field, why string) error {
		return ipc.NewError(ipc.CodeUnsupported, msg.Sprintf("The multi-user server does not support the SSH option \"%s\": %s. %s", field, why, serverSSHAlternatives))
	}
	switch {
	case strings.TrimSpace(fields.ProxyCommand) != "":
		return reject(msg.T("proxy command proxyCommand"), msg.T("it would run commands on the server"))
	case fields.AgentSocket != "":
		return reject("Agent socket agentSocket", msg.T("it would let the server process read the SSH agent on the server"))
	case fields.ForwardAgent:
		return reject(msg.T("Agent forwarding forwardAgent"), msg.T("it would use the SSH agent on the server"))
	case fields.AuthKind == "agent":
		return reject(msg.T("Authentication method agent"), msg.T("it would use the server process's SSH agent"))
	case fields.KeyPath != "":
		return reject(msg.T("Private key path keyPath"), msg.T("it would read files on the server"))
	case fields.CertPath != "":
		return reject(msg.T("Certificate path certPath"), msg.T("it would read files on the server"))
	}
	return nil
}

// RejectServerSSHFile rejects a private-key credential that references a server file.
func RejectServerSSHFile() error {
	return ipc.NewError(ipc.CodeUnsupported, msg.Sprintf("The multi-user server does not support private key credentials that reference files on the server (they would read files on the server).%s", serverSSHAlternatives))
}

// serverSSHFieldsFromJSON reads the restricted fields from stored asset options. Non-object payloads
// carry none of them. The connector decodes options with encoding/json into a struct, which matches
// keys case-insensitively and lets the last duplicate win; to never disagree with it, every key that
// folds to a restricted name is inspected on its own and any restricted value counts, whatever its
// case or position. A value of the wrong type makes the connector fail before anything runs, so it
// carries nothing here.
func serverSSHFieldsFromJSON(raw string) ServerSSHFields {
	var options map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &options) != nil {
		return ServerSSHFields{}
	}
	var fields ServerSSHFields
	setText := func(target *string, value json.RawMessage) {
		var text string
		if json.Unmarshal(value, &text) == nil && *target == "" && text != "" {
			*target = text
		}
	}
	for key, value := range options {
		switch {
		case strings.EqualFold(key, "proxyCommand"):
			setText(&fields.ProxyCommand, value)
		case strings.EqualFold(key, "agentSocket"):
			setText(&fields.AgentSocket, value)
		case strings.EqualFold(key, "authKind"):
			var kind string
			if json.Unmarshal(value, &kind) == nil && kind == "agent" {
				fields.AuthKind = kind
			}
		case strings.EqualFold(key, "keyPath"):
			setText(&fields.KeyPath, value)
		case strings.EqualFold(key, "certPath"):
			setText(&fields.CertPath, value)
		case strings.EqualFold(key, "forwardAgent"):
			var forward bool
			if json.Unmarshal(value, &forward) == nil && forward {
				fields.ForwardAgent = true
			}
		}
	}
	return fields
}

func isSSHAssetKind(kind string) bool { return kind == "ssh" || kind == "docker" }

// checkServerSSHAssetInput validates a user-written asset on a multi-user server (owner in ctx).
// Desktop and --auth=off writes carry no owner and are left alone. Only the supplied values are
// checked, so legacy rows stay editable; the connector rejects them when they are used.
func checkServerSSHAssetInput(ctx context.Context, kind string, optionsJSON *string, authKind, keyPath *string) error {
	if ipc.OwnerID(ctx) == "" || !isSSHAssetKind(kind) {
		return nil
	}
	var fields ServerSSHFields
	if optionsJSON != nil {
		fields = serverSSHFieldsFromJSON(*optionsJSON)
	}
	if authKind != nil {
		fields.AuthKind = *authKind
	}
	if keyPath != nil {
		fields.KeyPath = strings.TrimSpace(*keyPath)
	}
	return RejectServerSSHFields(fields)
}

func checkServerSSHGroupDefaults(ctx context.Context, defaults GroupDefaults) error {
	if ipc.OwnerID(ctx) == "" {
		return nil
	}
	return RejectServerSSHFields(ServerSSHFields{AuthKind: defaults.AuthKind, KeyPath: strings.TrimSpace(defaults.KeyPath)})
}

func patchOptionalValue(value Optional[string]) *string {
	if !value.Set {
		return nil
	}
	return value.Value
}

// checkServerLocalAssetKind refuses new local-terminal assets for accounts: they would start a shell on the
// server. Existing rows stay editable (the kind cannot change) and the connector refuses to open them.
func checkServerLocalAssetKind(ctx context.Context, kind string) error {
	if kind == "local" && ipc.OwnerID(ctx) != "" {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The multi-user server does not support creating local terminal assets (they would start a shell on the server); use an SSH asset or a device instead"))
	}
	return nil
}

// ServerSSHAssetWarning explains why an asset written outside the user-facing validation (sync merge,
// bundle import) cannot connect on a multi-user server. It returns "" for desktop contexts, non-SSH
// kinds and assets without restricted settings.
func ServerSSHAssetWarning(ctx context.Context, row AssetRow) string {
	if ipc.OwnerID(ctx) == "" || !isSSHAssetKind(row.Kind) {
		return ""
	}
	fields := serverSSHFieldsFromJSON(row.OptionsJSON)
	if row.AuthKind != nil {
		fields.AuthKind = *row.AuthKind
	}
	if row.KeyPath != nil {
		fields.KeyPath = strings.TrimSpace(*row.KeyPath)
	}
	err := RejectServerSSHFields(fields)
	if err == nil {
		return ""
	}
	var appErr *ipc.Error
	message := err.Error()
	if errors.As(err, &appErr) {
		message = appErr.Message
	}
	return msg.Sprintf("Asset \"%s\" was saved but cannot be connected from the server: %s", row.Name, message)
}
