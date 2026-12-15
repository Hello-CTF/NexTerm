package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"io"
	"runtime"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/crypto/argon2"
)

const (
	DEKLength   = 32
	nonceLength = 12
)

var (
	dekAAD             = []byte("nexterm/go/dek/v1")
	userDEKAAD         = []byte("nexterm/go/user-dek/v1")
	userDEKRecoveryAAD = []byte("nexterm/go/user-dek-recovery/v1")
	credentialAAD      = []byte("nexterm/go/credential/v1")
	secretAAD          = []byte("nexterm/go/secret/v1")
	keyCheckAAD        = []byte("nexterm/go/key-check/v1")
	keyCheckPlaintext  = []byte("nexterm key check v1")
)

type secretKey struct {
	bytes [DEKLength]byte
}

func readRandom(reader io.Reader, buffer []byte) error {
	if _, err := io.ReadFull(reader, buffer); err != nil {
		clear(buffer)
		return ipc.WrapError(ipc.CodeCrypto, msg.T("Encryption error: failed to generate secure random numbers"), err)
	}
	return nil
}

func randomBytes(buffer []byte) error {
	return readRandom(rand.Reader, buffer)
}

func generateKey() (*secretKey, error) {
	key := &secretKey{}
	if err := randomBytes(key.bytes[:]); err != nil {
		key.destroy()
		return nil, err
	}
	return key, nil
}

func (k *secretKey) clone() *secretKey {
	if k == nil {
		return nil
	}
	clone := &secretKey{}
	copy(clone.bytes[:], k.bytes[:])
	return clone
}

func (k *secretKey) destroy() {
	if k == nil {
		return
	}
	for i := range k.bytes {
		k.bytes[i] = 0
	}
	runtime.KeepAlive(k)
}

func deriveMasterKey(password string, salt []byte) (*secretKey, error) {
	if len(salt) < 16 {
		return nil, ipc.NewError(ipc.CodeCrypto, msg.T("Encryption error: the salt is too short"))
	}
	// The master key records no parameters, so the cost must stay fixed for
	// the whole process; it only differs inside an opted-in test binary.
	params := PasswordArgon2()
	key := &secretKey{}
	copy(key.bytes[:], argon2.IDKey([]byte(password), salt, params.Time, params.MemoryKiB, params.Threads, DEKLength))
	return key, nil
}

func newAEAD(key *secretKey) (cipher.AEAD, error) {
	if key == nil {
		return nil, ipc.NewError(ipc.CodeCrypto, msg.T("Encryption error: the key does not exist"))
	}
	block, err := aes.NewCipher(key.bytes[:])
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.Sprintf("Encryption error: %s", err.Error()), err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.Sprintf("Encryption error: %s", err.Error()), err)
	}
	return aead, nil
}

func seal(key *secretKey, plaintext, aad []byte) ([]byte, []byte, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, nonceLength)
	if err := randomBytes(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, aead.Seal(nil, nonce, plaintext, aad), nil
}

func open(key *secretKey, nonce, ciphertext, aad []byte) ([]byte, error) {
	if len(nonce) != nonceLength {
		return nil, ipc.NewError(ipc.CodeDecrypt, msg.T("Credential decryption failed: invalid nonce length"))
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeDecrypt, msg.T("Credential decryption failed (key mismatch or corrupted data)"), err)
	}
	return plaintext, nil
}

func sealDEK(kek, dek *secretKey) ([]byte, error) {
	nonce, ciphertext, err := seal(kek, dek.bytes[:], dekAAD)
	if err != nil {
		return nil, err
	}
	return append(nonce, ciphertext...), nil
}

func openDEK(kek *secretKey, envelope []byte) (*secretKey, error) {
	if len(envelope) != nonceLength+DEKLength+16 {
		return nil, ipc.NewError(ipc.CodeDecrypt, msg.T("Credential decryption failed: invalid key envelope length"))
	}
	plaintext, err := open(kek, envelope[:nonceLength], envelope[nonceLength:], dekAAD)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeBadMasterPass, msg.T("Incorrect protection password"), err)
	}
	dek := &secretKey{}
	copy(dek.bytes[:], plaintext)
	for i := range plaintext {
		plaintext[i] = 0
	}
	return dek, nil
}

func sealCredential(dek *secretKey, plaintext []byte) ([]byte, []byte, error) {
	return seal(dek, plaintext, credentialAAD)
}

func openCredential(dek *secretKey, nonce, blob []byte) ([]byte, error) {
	plaintext, err := open(dek, nonce, blob, credentialAAD)
	if err != nil {
		return nil, err
	}
	if len(plaintext) == 0 {
		return []byte{}, nil
	}
	return plaintext, nil
}

func decodeDEK(plaintext []byte) (*secretKey, error) {
	if len(plaintext) != DEKLength {
		return nil, ipc.NewError(ipc.CodeDecrypt, msg.Sprintf("Credential decryption failed: key length is %d, expected %d", len(plaintext), DEKLength))
	}
	dek := &secretKey{}
	copy(dek.bytes[:], plaintext)
	return dek, nil
}

// sealKeyCheck returns base64(nonce || AES-GCM(dek, constant)) so a later unlock can
// tell a mismatching DEK apart from a damaged ciphertext.
func sealKeyCheck(dek *secretKey) (string, error) {
	nonce, ciphertext, err := seal(dek, keyCheckPlaintext, keyCheckAAD)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(append(nonce, ciphertext...)), nil
}

func verifyKeyCheck(dek *secretKey, raw string) error {
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(decoded) <= nonceLength {
		return ipc.NewError(ipc.CodeCrypto, msg.T("Encryption error: the key check value is corrupted"))
	}
	plaintext, err := open(dek, decoded[:nonceLength], decoded[nonceLength:], keyCheckAAD)
	if err != nil {
		return err
	}
	if !bytes.Equal(plaintext, keyCheckPlaintext) {
		return ipc.NewError(ipc.CodeCrypto, msg.T("Encryption error: the key check value does not match"))
	}
	return nil
}
