package vault

import (
	"bytes"
	"encoding/hex"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The macOS Keychain envelope names the Keychain account that holds the DEK: every
// protected DEK has its own account under keychainAccountBase. This file is platform
// independent so the parsing can be tested everywhere.
const (
	keychainAccountBase    = "vault-dek-go"
	keychainVaultIDBytes   = 16
	keychainEnvelopePrefix = "nexterm-go:keychain:v2:"
)

var errKeychainEnvelope = errors.New("invalid keychain envelope")

// newKeychainEnvelope returns a fresh envelope and the account it refers to.
func newKeychainEnvelope(accountBase string) (envelope []byte, account string, err error) {
	raw := make([]byte, keychainVaultIDBytes)
	if err := randomBytes(raw); err != nil {
		return nil, "", err
	}
	id := hex.EncodeToString(raw)
	return []byte(keychainEnvelopePrefix + id), accountBase + "/" + id, nil
}

// parseKeychainEnvelope maps an envelope to its Keychain account. The id ends up in
// a `security -i` command line, so anything but the prefix followed by 32 lowercase
// hex characters is rejected.
func parseKeychainEnvelope(envelope []byte, accountBase string) (string, error) {
	if !bytes.HasPrefix(envelope, []byte(keychainEnvelopePrefix)) {
		return "", ipc.WrapError(ipc.CodeCrypto, msg.T("Encryption error: the Keychain data format is invalid"), errKeychainEnvelope)
	}
	id := envelope[len(keychainEnvelopePrefix):]
	if len(id) != keychainVaultIDBytes*2 {
		return "", ipc.WrapError(ipc.CodeCrypto, msg.T("Encryption error: the Keychain data format is invalid"), errKeychainEnvelope)
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", ipc.WrapError(ipc.CodeCrypto, msg.T("Encryption error: the Keychain data format is invalid"), errKeychainEnvelope)
		}
	}
	return accountBase + "/" + string(id), nil
}
