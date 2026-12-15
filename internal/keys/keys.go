package keys

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	gossh "golang.org/x/crypto/ssh"
)

type Algorithm string

const (
	AlgorithmEd25519 Algorithm = "ed25519"
	AlgorithmECDSA   Algorithm = "ecdsa"
	AlgorithmRSA     Algorithm = "rsa"
)

const (
	DefaultRSABits   = 4096
	DefaultECDSABits = 384
	// MaxCommentLength bounds the comment carried in the authorized_keys line.
	MaxCommentLength = 128
)

// defaultPrivateKeyComment is the comment the private key carried before
// comments became configurable; an empty comment keeps it.
const defaultPrivateKeyComment = "nexterm"

type Options struct {
	Algorithm Algorithm
	// Bits selects the RSA modulus size (3072 or 4096) or the ECDSA curve
	// (256, 384 or 521). Zero picks the algorithm default; Ed25519 rejects it.
	Bits       int
	Passphrase string
	Comment    string
}

type KeyPair struct {
	Algorithm     Algorithm
	Bits          int
	PrivateKeyPEM []byte
	PublicKeyLine string
	Fingerprint   string
}

func Generate(opts Options) (*KeyPair, error) {
	algorithm := opts.Algorithm
	if algorithm == "" {
		// ECDSA P-384 meets the CNSA 2.0 classical floor.
		algorithm = AlgorithmECDSA
	}
	comment, err := normalizeComment(opts.Comment)
	if err != nil {
		return nil, err
	}
	var (
		signer crypto.Signer
		bits   = opts.Bits
	)
	switch algorithm {
	case AlgorithmEd25519:
		if bits != 0 {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Failed to generate the key: Ed25519 keys do not support setting the RSA bit length"))
		}
		_, signer, err = ed25519.GenerateKey(rand.Reader)
	case AlgorithmECDSA:
		if bits == 0 {
			bits = DefaultECDSABits
		}
		var curve elliptic.Curve
		switch bits {
		case 256:
			curve = elliptic.P256()
		case 384:
			curve = elliptic.P384()
		case 521:
			curve = elliptic.P521()
		default:
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to generate key: unsupported ECDSA size %d", bits))
		}
		signer, err = ecdsa.GenerateKey(curve, rand.Reader)
	case AlgorithmRSA:
		if bits == 0 {
			bits = DefaultRSABits
		}
		if bits != 3072 && bits != 4096 {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to generate the key: unsupported RSA bit length %d", bits))
		}
		signer, err = rsa.GenerateKey(rand.Reader, bits)
	default:
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to generate the key: unsupported algorithm %q", algorithm))
	}
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.T("Failed to generate the key: underlying key generation error"), err)
	}

	privateComment := comment
	if privateComment == "" {
		privateComment = defaultPrivateKeyComment
	}
	var block *pem.Block
	if opts.Passphrase == "" {
		block, err = gossh.MarshalPrivateKey(signer, privateComment)
	} else {
		block, err = gossh.MarshalPrivateKeyWithPassphrase(signer, privateComment, []byte(opts.Passphrase))
	}
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.T("Failed to generate the key: private key encoding error"), err)
	}
	publicKey, err := gossh.NewPublicKey(signer.Public())
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.T("Failed to generate the key: public key encoding error"), err)
	}
	line := strings.TrimSpace(string(gossh.MarshalAuthorizedKey(publicKey)))
	if comment != "" {
		line += " " + comment
	}
	return &KeyPair{
		Algorithm:     algorithm,
		Bits:          bits,
		PrivateKeyPEM: pem.EncodeToMemory(block),
		PublicKeyLine: line,
		Fingerprint:   gossh.FingerprintSHA256(publicKey),
	}, nil
}

// normalizeComment trims the comment and rejects line breaks and other
// control characters, which would split the authorized_keys line users paste.
func normalizeComment(raw string) (string, error) {
	comment := strings.TrimSpace(raw)
	if !utf8.ValidString(comment) {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("Failed to generate key: the comment is not valid UTF-8 text"))
	}
	if utf8.RuneCountInString(comment) > MaxCommentLength {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Failed to generate key: the comment cannot exceed %d characters", MaxCommentLength))
	}
	for _, r := range comment {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return "", ipc.NewError(ipc.CodeBadParam, msg.T("Failed to generate key: the comment cannot contain line breaks or control characters"))
		}
	}
	return comment, nil
}
