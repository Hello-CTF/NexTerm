package vault

import (
	"context"
	"encoding/base64"
	"strings"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func (v *Vault) EncryptSecret(ctx context.Context, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	dek, err := v.currentDEK(ctx)
	if err != nil {
		return "", err
	}
	defer dek.destroy()
	nonce, blob, err := seal(dek, []byte(plaintext), secretAAD)
	if err != nil {
		return "", err
	}
	return store.SecretEnvelopePrefix + base64.StdEncoding.EncodeToString(append(nonce, blob...)), nil
}

func (v *Vault) DecryptSecret(ctx context.Context, envelope string) (string, error) {
	if !strings.HasPrefix(envelope, store.SecretEnvelopePrefix) {
		return "", ipc.NewError(ipc.CodeDecrypt, msg.T("Credential decryption failed: not a ciphertext envelope"))
	}
	raw, err := base64.StdEncoding.DecodeString(envelope[len(store.SecretEnvelopePrefix):])
	if err != nil {
		return "", ipc.WrapError(ipc.CodeDecrypt, msg.T("Credential decryption failed: failed to decode the envelope"), err)
	}
	if len(raw) <= nonceLength {
		return "", ipc.NewError(ipc.CodeDecrypt, msg.T("Credential decryption failed: invalid envelope length"))
	}
	dek, err := v.currentDEK(ctx)
	if err != nil {
		return "", err
	}
	defer dek.destroy()
	plaintext, err := open(dek, raw[:nonceLength], raw[nonceLength:], secretAAD)
	if err != nil {
		return "", err
	}
	result := string(plaintext)
	if !utf8.Valid(plaintext) {
		result = string([]rune(result))
	}
	for i := range plaintext {
		plaintext[i] = 0
	}
	return result, nil
}
