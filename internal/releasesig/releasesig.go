// Package releasesig verifies Minisign signatures over release checksum manifests. It is shared by the desktop updater and
// the device agent, so it must depend on the standard library and x/crypto only (the agent is a fully static build).
package releasesig

import (
	"crypto/ed25519"
	"encoding/base64"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/crypto/blake2b"
)

const trustedCommentPrefix = "trusted comment: "

// EmbeddedPublicKey is the only ldflags injection point for the release signing key: release builds of the desktop and the
// agent set it with -ldflags -X github.com/Hello-CTF/NexTerm/internal/releasesig.EmbeddedPublicKey=<key>. Development builds leave it empty.
var EmbeddedPublicKey string

// PublicKey is a parsed Minisign Ed25519 public key.
type PublicKey struct {
	keyID [8]byte
	key   [ed25519.PublicKeySize]byte
}

// KeyID returns the 8-byte Minisign key identifier.
func (k PublicKey) KeyID() [8]byte { return k.keyID }

// ChecksumsTrustedComment is the trusted comment the release workflow signs SHA256SUMS with.
func ChecksumsTrustedComment(version string) string {
	return "NexTerm " + version + " SHA256SUMS"
}

// ParsePublicKey parses a bare base64 key or a full minisign.pub file.
func ParsePublicKey(encoded string) (PublicKey, error) {
	var publicKey PublicKey
	text := strings.TrimSpace(encoded)
	lines := strings.Split(text, "\n")
	encodedKey := text
	if len(lines) > 1 {
		if !strings.HasPrefix(lines[0], "untrusted comment:") {
			return publicKey, msg.Errorf("The public key is missing the untrusted comment line")
		}
		encodedKey = strings.TrimSpace(lines[1])
	}
	decoded, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		return publicKey, msg.Errorf("Failed to decode the public key from Base64: %w", err)
	}
	if len(decoded) != 42 {
		return publicKey, msg.Errorf("The public key length is %d; expected 42", len(decoded))
	}
	if string(decoded[:2]) != "Ed" {
		return publicKey, msg.Errorf("Unsupported public key algorithm %q", decoded[:2])
	}
	copy(publicKey.keyID[:], decoded[2:10])
	copy(publicKey.key[:], decoded[10:42])
	return publicKey, nil
}

// Verify checks a prehashed Minisign signature over message and requires its trusted comment to equal expectedTrustedComment.
func Verify(message, encodedSignature []byte, publicKey PublicKey, expectedTrustedComment string) error {
	lines := strings.Split(strings.TrimSpace(string(encodedSignature)), "\n")
	if len(lines) != 4 {
		return msg.Errorf("The signature should have 4 lines but has %d", len(lines))
	}
	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}
	if !strings.HasPrefix(lines[0], "untrusted comment:") {
		return msg.Errorf("The signature is missing the untrusted comment line")
	}
	signature, err := base64.StdEncoding.DecodeString(lines[1])
	if err != nil {
		return msg.Errorf("Failed to decode the Base64 signature: %w", err)
	}
	if len(signature) != 74 {
		return msg.Errorf("The signature length is %d; expected 74", len(signature))
	}
	if string(signature[:2]) != "ED" {
		return msg.Errorf("Only prehashed minisign signatures are supported")
	}
	if string(signature[2:10]) != string(publicKey.keyID[:]) {
		return msg.Errorf("The signature key ID does not match the trusted public key")
	}
	if !strings.HasPrefix(lines[2], trustedCommentPrefix) {
		return msg.Errorf("The signature is missing the trusted comment line")
	}
	globalSignature, err := base64.StdEncoding.DecodeString(lines[3])
	if err != nil {
		return msg.Errorf("Failed to decode the global signature from Base64: %w", err)
	}
	if len(globalSignature) != ed25519.SignatureSize {
		return msg.Errorf("The global signature length is %d; expected %d", len(globalSignature), ed25519.SignatureSize)
	}

	digest := blake2b.Sum512(message)
	if !ed25519.Verify(publicKey.key[:], digest[:], signature[10:74]) {
		return msg.Errorf("The file signature is invalid")
	}
	trustedComment := lines[2][len(trustedCommentPrefix):]
	globalMessage := make([]byte, 0, ed25519.SignatureSize+len(trustedComment))
	globalMessage = append(globalMessage, signature[10:74]...)
	globalMessage = append(globalMessage, trustedComment...)
	if !ed25519.Verify(publicKey.key[:], globalMessage, globalSignature) {
		return msg.Errorf("The global signature of the trusted comment is invalid")
	}
	if trustedComment != expectedTrustedComment {
		return msg.Errorf("The trusted comment %q does not match the target release %q", trustedComment, expectedTrustedComment)
	}
	return nil
}
