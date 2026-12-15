package keys

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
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
			return nil, ipc.NewError(ipc.CodeBadParam, "生成密钥失败: Ed25519 密钥不支持设置 RSA 位数")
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
			return nil, ipc.NewError(ipc.CodeBadParam, fmt.Sprintf("生成密钥失败: 不支持的 ECDSA 位数 %d", bits))
		}
		signer, err = ecdsa.GenerateKey(curve, rand.Reader)
	case AlgorithmRSA:
		if bits == 0 {
			bits = DefaultRSABits
		}
		if bits != 3072 && bits != 4096 {
			return nil, ipc.NewError(ipc.CodeBadParam, fmt.Sprintf("生成密钥失败: 不支持的 RSA 位数 %d", bits))
		}
		signer, err = rsa.GenerateKey(rand.Reader, bits)
	default:
		return nil, ipc.NewError(ipc.CodeBadParam, fmt.Sprintf("生成密钥失败: 不支持的算法 %q", algorithm))
	}
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, "生成密钥失败: 底层密钥生成错误", err)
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
		return nil, ipc.WrapError(ipc.CodeCrypto, "生成密钥失败: 私钥编码错误", err)
	}
	publicKey, err := gossh.NewPublicKey(signer.Public())
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, "生成密钥失败: 公钥编码错误", err)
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
		return "", ipc.NewError(ipc.CodeBadParam, "生成密钥失败: 注释不是有效的 UTF-8 文本")
	}
	if utf8.RuneCountInString(comment) > MaxCommentLength {
		return "", ipc.NewError(ipc.CodeBadParam, fmt.Sprintf("生成密钥失败: 注释不能超过 %d 个字符", MaxCommentLength))
	}
	for _, r := range comment {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return "", ipc.NewError(ipc.CodeBadParam, "生成密钥失败: 注释不能包含换行或控制字符")
		}
	}
	return comment, nil
}
