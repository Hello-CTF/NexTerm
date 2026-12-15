package keys

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	gossh "golang.org/x/crypto/ssh"
)

func parseAuthorized(t *testing.T, line string) gossh.PublicKey {
	t.Helper()
	pub, _, _, rest, err := gossh.ParseAuthorizedKey([]byte(line + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(rest))) != 0 {
		t.Fatal("unexpected trailing data after authorized_keys line")
	}
	return pub
}

func assertPairConsistent(t *testing.T, pair *KeyPair, wantType string) gossh.PublicKey {
	t.Helper()
	signer, err := gossh.ParsePrivateKey(pair.PrivateKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pub := parseAuthorized(t, pair.PublicKeyLine)
	if pub.Type() != wantType {
		t.Fatalf("public key type = %q, want %q", pub.Type(), wantType)
	}
	if string(signer.PublicKey().Marshal()) != string(pub.Marshal()) {
		t.Fatal("authorized_keys line does not match private key")
	}
	if pair.Fingerprint != gossh.FingerprintSHA256(pub) {
		t.Fatal("fingerprint does not match public key")
	}
	return pub
}

func TestGenerateAlgorithms(t *testing.T) {
	cases := []struct {
		name     string
		opts     Options
		wantType string
	}{
		{"default ecdsa p-384", Options{}, "ecdsa-sha2-nistp384"},
		{"explicit ed25519", Options{Algorithm: AlgorithmEd25519}, "ssh-ed25519"},
		{"default rsa bits", Options{Algorithm: AlgorithmRSA}, "ssh-rsa"},
		{"explicit rsa 4096", Options{Algorithm: AlgorithmRSA, Bits: 4096}, "ssh-rsa"},
		{"rsa 3072", Options{Algorithm: AlgorithmRSA, Bits: 3072}, "ssh-rsa"},
		{"default ecdsa", Options{Algorithm: AlgorithmECDSA}, "ecdsa-sha2-nistp384"},
		{"ecdsa 256", Options{Algorithm: AlgorithmECDSA, Bits: 256}, "ecdsa-sha2-nistp256"},
		{"ecdsa 384", Options{Algorithm: AlgorithmECDSA, Bits: 384}, "ecdsa-sha2-nistp384"},
		{"ecdsa 521", Options{Algorithm: AlgorithmECDSA, Bits: 521}, "ecdsa-sha2-nistp521"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pair, err := Generate(tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			assertPairConsistent(t, pair, tc.wantType)
			raw, err := gossh.ParseRawPrivateKey(pair.PrivateKeyPEM)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.wantType {
			case "ssh-ed25519":
				if _, ok := raw.(*ed25519.PrivateKey); !ok {
					t.Fatalf("raw key type = %T, want *ed25519.PrivateKey", raw)
				}
			case "ssh-rsa":
				rsaKey, ok := raw.(*rsa.PrivateKey)
				if !ok {
					t.Fatalf("raw key type = %T, want *rsa.PrivateKey", raw)
				}
				if rsaKey.N.BitLen() != pair.Bits {
					t.Fatalf("RSA modulus bits = %d, want %d", rsaKey.N.BitLen(), pair.Bits)
				}
				if want := tc.opts.Bits; want != 0 && pair.Bits != want {
					t.Fatalf("pair bits = %d, want %d", pair.Bits, want)
				}
			default:
				ecKey, ok := raw.(*ecdsa.PrivateKey)
				if !ok {
					t.Fatalf("raw key type = %T, want *ecdsa.PrivateKey", raw)
				}
				if ecKey.Curve.Params().BitSize != pair.Bits {
					t.Fatalf("ECDSA curve bits = %d, want %d", ecKey.Curve.Params().BitSize, pair.Bits)
				}
			}
		})
	}
}

func TestGeneratePassphraseRoundtrip(t *testing.T) {
	const passphrase = "correct horse battery staple"
	pair, err := Generate(Options{Algorithm: AlgorithmEd25519, Passphrase: passphrase})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gossh.ParsePrivateKey(pair.PrivateKeyPEM); err == nil {
		t.Fatal("unencrypted parse of passphrase-protected key unexpectedly succeeded")
	}
	if _, err := gossh.ParsePrivateKeyWithPassphrase(pair.PrivateKeyPEM, []byte("wrong passphrase")); err == nil {
		t.Fatal("wrong passphrase unexpectedly succeeded")
	}
	signer, err := gossh.ParsePrivateKeyWithPassphrase(pair.PrivateKeyPEM, []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	pub := parseAuthorized(t, pair.PublicKeyLine)
	if string(signer.PublicKey().Marshal()) != string(pub.Marshal()) {
		t.Fatal("authorized_keys line does not match decrypted private key")
	}
	if pair.Fingerprint != gossh.FingerprintSHA256(pub) {
		t.Fatal("fingerprint does not match public key")
	}
}

func TestGenerateInvalidOptions(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{"unknown algorithm", Options{Algorithm: "dsa"}},
		{"rsa 2048", Options{Algorithm: AlgorithmRSA, Bits: 2048}},
		{"rsa 8192", Options{Algorithm: AlgorithmRSA, Bits: 8192}},
		{"negative rsa bits", Options{Algorithm: AlgorithmRSA, Bits: -1}},
		{"ed25519 with bits", Options{Algorithm: AlgorithmEd25519, Bits: DefaultRSABits}},
		{"ecdsa 224", Options{Algorithm: AlgorithmECDSA, Bits: 224}},
		{"ecdsa with rsa bits", Options{Algorithm: AlgorithmECDSA, Bits: 4096}},
		{"comment with newline", Options{Comment: "me@host\nssh-ed25519 AAAA attacker"}},
		{"comment with carriage return", Options{Comment: "me\rhost"}},
		{"comment with tab", Options{Comment: "me\thost"}},
		{"comment with line separator", Options{Comment: "me\u2028host"}},
		{"comment too long", Options{Comment: strings.Repeat("x", MaxCommentLength+1)}},
		{"comment invalid utf8", Options{Comment: "me\xffhost"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pair, err := Generate(tc.opts)
			if err == nil {
				t.Fatal("invalid options unexpectedly succeeded")
			}
			if pair != nil {
				t.Fatal("key pair returned alongside error")
			}
			var appErr *ipc.Error
			if !errors.As(err, &appErr) || appErr.Code != ipc.CodeBadParam {
				t.Fatalf("error = %v, want ipc bad_param error", err)
			}
		})
	}
}

func TestGenerateComment(t *testing.T) {
	pair, err := Generate(Options{Algorithm: AlgorithmEd25519, Comment: "  deploy@ci box  "})
	if err != nil {
		t.Fatal(err)
	}
	pub, comment, _, rest, err := gossh.ParseAuthorizedKey([]byte(pair.PublicKeyLine + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if comment != "deploy@ci box" || len(strings.TrimSpace(string(rest))) != 0 {
		t.Fatalf("comment = %q, rest = %q", comment, rest)
	}
	if pair.Fingerprint != gossh.FingerprintSHA256(pub) {
		t.Fatal("fingerprint does not match public key")
	}
	if strings.Count(pair.PublicKeyLine, "\n") != 0 {
		t.Fatal("public key line spans multiple lines")
	}

	plain, err := Generate(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if fields := strings.Fields(plain.PublicKeyLine); len(fields) != 2 {
		t.Fatalf("public key line without comment = %q, want type and key only", plain.PublicKeyLine)
	}
}

func TestGenerateNoFileArtifacts(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	variants := []Options{
		{},
		{Algorithm: AlgorithmRSA},
		{Algorithm: AlgorithmEd25519, Passphrase: "synthetic test passphrase"},
	}
	for _, opts := range variants {
		if _, err := Generate(opts); err != nil {
			t.Fatal(err)
		}
	}
	var files []string
	err := filepath.WalkDir(tmp, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("Generate created file-system artifacts: %v", files)
	}
}
