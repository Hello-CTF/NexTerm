package e2ee

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	accountKeyVersion  = 1
	accountKeyChecksum = 2

	labelRecoverySeal = "nexterm/e2ee/recovery-seal/v1"
	labelRecoverySign = "nexterm/e2ee/recovery-sign/v1"
	labelResetToken   = "nexterm/e2ee/reset-token/v1"
	labelAccountCheck = "nexterm/e2ee/account-key-checksum/v1"
	labelResetHash    = "nexterm/e2ee/reset-token-hash/v1"
)

// ErrAccountKey reports an account key that was mistyped.
var ErrAccountKey = errors.New("e2ee: invalid account key")

// Crockford's alphabet has no I, L, O or U, so a handwritten copy has fewer look-alikes.
var accountKeyEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

func kem() hpke.KEM   { return hpke.MLKEM768X25519() }
func kdf() hpke.KDF   { return hpke.HKDFSHA256() }
func aead() hpke.AEAD { return hpke.AES256GCM() }

func derive(secret []byte, info string, context ...[]byte) []byte {
	label := []byte(info)
	for _, part := range context {
		label = append(label, 0)
		label = append(label, part...)
	}
	out, err := hkdf.Key(sha256.New, secret, nil, string(label), keySize)
	if err != nil {
		// The output length is a constant within HKDF's limit.
		panic(err)
	}
	return out
}

func labelledHash(label string, parts ...[]byte) (out [hashSize]byte) {
	h := sha256.New()
	h.Write([]byte(label))
	h.Write([]byte{0})
	for _, part := range parts {
		h.Write(part)
	}
	h.Sum(out[:0])
	return out
}

func random32() (out [32]byte) {
	// crypto/rand.Read never returns an error; it stops the program when the system has no randomness.
	_, _ = rand.Read(out[:])
	return out
}

// AccountKey is the key the user writes down. Devices use it to enrol and then forget it.
type AccountKey struct {
	redacted
	secret [keySize]byte
}

// redacted keeps the secrets of the type it is embedded in out of logs and error messages. fmt cannot use it for a value
// in an unexported field of another struct, so other packages hold these types by pointer.
type redacted struct{}

func (redacted) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("[secret]")) }

func NewAccountKey() *AccountKey { return &AccountKey{secret: random32()} }

// Text returns what the user saves: 14 groups of 4 characters.
func (k *AccountKey) Text() string {
	raw := append([]byte{accountKeyVersion}, k.secret[:]...)
	check := labelledHash(labelAccountCheck, raw)
	text := accountKeyEncoding.EncodeToString(append(raw, check[:accountKeyChecksum]...))
	var out strings.Builder
	for i := 0; i < len(text); i += 4 {
		if i > 0 {
			out.WriteByte('-')
		}
		out.WriteString(text[i : i+4])
	}
	return out.String()
}

// ParseAccountKey accepts any case, spaces and hyphens, and the letters people confuse with digits.
func ParseAccountKey(text string) (*AccountKey, error) {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r':
			return -1
		case r >= 'a' && r <= 'z':
			r -= 'a' - 'A'
		}
		switch r {
		case 'O':
			return '0'
		case 'I', 'L':
			return '1'
		}
		return r
	}, text)
	// The decoder ignores a single extra character, so the length is checked on the text.
	if len(clean) != accountKeyEncoding.EncodedLen(1+keySize+accountKeyChecksum) {
		return nil, ErrAccountKey
	}
	raw, err := accountKeyEncoding.DecodeString(clean)
	if err != nil {
		return nil, ErrAccountKey
	}
	body, check := raw[:1+keySize], raw[1+keySize:]
	want := labelledHash(labelAccountCheck, body)
	if subtle.ConstantTimeCompare(check, want[:accountKeyChecksum]) != 1 {
		return nil, ErrAccountKey
	}
	if body[0] != accountKeyVersion {
		return nil, ErrUnsupported
	}
	key := &AccountKey{}
	copy(key.secret[:], body[1:])
	return key, nil
}

// Wipe clears the key. Copies made by the caller, such as the formatted text, are not covered.
func (k *AccountKey) Wipe() { clear(k.secret[:]) }

// ResetToken lets the holder of the account key set a new login password. The server stores only ResetTokenHash,
// and must replace it in the same step as the account key, or the old key could still reset the password.
func (k *AccountKey) ResetToken() string {
	return hex.EncodeToString(derive(k.secret[:], labelResetToken))
}

// ResetTokenHash is what the server compares a presented token with.
func ResetTokenHash(token string) string {
	sum := labelledHash(labelResetHash, []byte(token))
	return hex.EncodeToString(sum[:])
}

func (k *AccountKey) recovery() (*keyPair, error) {
	return newKeyPair(derive(k.secret[:], labelRecoverySeal), derive(k.secret[:], labelRecoverySign))
}

// keyPair is a sealing key and a signing key that belong to the same party.
type keyPair struct {
	redacted
	sealSeed []byte
	signSeed []byte
	seal     hpke.PrivateKey
	sign     ed25519.PrivateKey
}

func newKeyPair(sealSeed, signSeed []byte) (*keyPair, error) {
	seal, err := kem().NewPrivateKey(sealSeed)
	if err != nil {
		return nil, err
	}
	return &keyPair{sealSeed: sealSeed, signSeed: signSeed, seal: seal, sign: ed25519.NewKeyFromSeed(signSeed)}, nil
}

func (p *keyPair) public() publicKeys {
	return publicKeys{seal: p.seal.PublicKey().Bytes(), sign: p.sign.Public().(ed25519.PublicKey)}
}
