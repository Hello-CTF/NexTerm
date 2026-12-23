package e2ee

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// Device approval. The new device and the approving device exchange messages through the server, which may replace any
// of them. Two methods authenticate the exchange in both directions: the approver learns the genuine keys of the new
// device, and the new device learns a genuine point of the account's log.
//
//   - Secret: one device shows a QR code with a one-time secret, the other scans it. Both sides then authenticate their
//     message with that secret. It does not matter which device shows the code.
//   - Code: the new device commits to its keys before it sees the approver's random value, so nobody can search for keys
//     that give a wanted code. The user types the new device's code into the approver, and the approver's answer back
//     into the new device. The second code exists because the approver would otherwise reject an attack while the new
//     device goes on to trust the attacker's log.

const (
	codeDigits    = 8
	confirmDigits = 4
	codeAttempts  = 3

	labelPairJoin    = "nexterm/e2ee/pair-join/v1"
	labelPairApprove = "nexterm/e2ee/pair-approve/v1"
	labelPairCommit  = "nexterm/e2ee/pair-commit/v1"
	labelPairCode    = "nexterm/e2ee/pair-code/v1"
	labelPairConfirm = "nexterm/e2ee/pair-confirm/v1"
)

var (
	// ErrPairing reports a message that does not belong to this approval. The exchange must be restarted.
	ErrPairing = errors.New("e2ee: device approval failed verification")
	// ErrPairingCode reports a mistyped code; the user may try again until the attempts are used up.
	ErrPairingCode = errors.New("e2ee: the code does not match")
)

// lengthPrefixed joins variable-length parts without ambiguity.
func lengthPrefixed(parts ...[]byte) []byte {
	w := &writer{}
	for _, part := range parts {
		w.bytes(part)
	}
	return w.buf
}

func (p Point) bytes() []byte {
	w := &writer{}
	w.raw(p.Tag[:])
	w.u64(p.Length)
	w.raw(p.Head[:])
	return w.buf
}

// PairingSecret is the one-time value inside a QR code.
type PairingSecret [keySize]byte

func NewPairingSecret() PairingSecret { return random32() }

func (s PairingSecret) mac(label string, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, derive(s[:], label))
	h.Write(lengthPrefixed(parts...))
	return h.Sum(nil)
}

// JoinMAC authenticates the new device's keys to the approver.
func (s PairingSecret) JoinMAC(requestID string, m Member) []byte {
	return s.mac(labelPairJoin, []byte(requestID), m.Marshal())
}

func (s PairingSecret) VerifyJoin(requestID string, m Member, mac []byte) error {
	if !hmac.Equal(s.JoinMAC(requestID, m), mac) {
		return ErrPairing
	}
	return nil
}

// ApproveMAC authenticates the log point after the approval to the new device.
func (s PairingSecret) ApproveMAC(requestID string, m Member, p Point) []byte {
	return s.mac(labelPairApprove, []byte(requestID), m.Marshal(), p.bytes())
}

func (s PairingSecret) VerifyApprove(requestID string, m Member, p Point, mac []byte) error {
	if !hmac.Equal(s.ApproveMAC(requestID, m, p), mac) {
		return ErrPairing
	}
	return nil
}

// CodeOffer is the approver's answer to a commitment.
type CodeOffer struct {
	Nonce [hashSize]byte
	Point Point
}

// CodeReveal opens the new device's commitment.
type CodeReveal struct {
	Member Member
	Nonce  [hashSize]byte
}

func pairCommitment(requestID string, r CodeReveal) [hashSize]byte {
	return labelledHash(labelPairCommit, lengthPrefixed([]byte(requestID), r.Member.Marshal(), r.Nonce[:]))
}

func pairCodes(requestID string, r CodeReveal, o CodeOffer) (code, confirm string) {
	transcript := lengthPrefixed([]byte(requestID), r.Member.Marshal(), r.Nonce[:], o.Nonce[:], o.Point.bytes())
	digits := func(label string, count int, mod uint64) string {
		sum := labelledHash(label, transcript)
		return fmt.Sprintf("%0*d", count, binary.BigEndian.Uint64(sum[:8])%mod)
	}
	return digits(labelPairCode, codeDigits, 1e8), digits(labelPairConfirm, confirmDigits, 1e4)
}

func sameCode(want, typed string) bool {
	typed = strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, typed)
	return subtle.ConstantTimeCompare([]byte(want), []byte(typed)) == 1
}

// CodeJoiner is the new device's side. It answers one offer only; a second one would give the server a second guess.
type CodeJoiner struct {
	requestID string
	reveal    CodeReveal
	offer     *CodeOffer
	confirm   string
	attempts  int
}

// NewCodeJoiner returns the joiner and the commitment to send first.
func NewCodeJoiner(requestID string, m Member) (*CodeJoiner, [hashSize]byte) {
	j := &CodeJoiner{requestID: requestID, reveal: CodeReveal{Member: m}}
	_, _ = rand.Read(j.reveal.Nonce[:])
	return j, pairCommitment(requestID, j.reveal)
}

// Accept takes the approver's offer and returns the message to send and the code to show.
func (j *CodeJoiner) Accept(o CodeOffer) (CodeReveal, string, error) {
	if j.offer != nil {
		return CodeReveal{}, "", ErrPairing
	}
	j.offer = &o
	code, confirm := pairCodes(j.requestID, j.reveal, o)
	j.confirm = confirm
	return j.reveal, code, nil
}

// Confirm checks the code the approver shows after it accepted, and returns the log point that is now trusted.
func (j *CodeJoiner) Confirm(typed string) (Point, error) {
	if j.offer == nil || j.attempts >= codeAttempts {
		return Point{}, ErrPairing
	}
	j.attempts++
	if !sameCode(j.confirm, typed) {
		return Point{}, ErrPairingCode
	}
	return j.offer.Point, nil
}

// CodeApprover is the side of the device that is already a member.
type CodeApprover struct {
	requestID  string
	commitment [hashSize]byte
	offer      CodeOffer
	reveal     *CodeReveal
	attempts   int
}

func NewCodeApprover(requestID string, commitment [hashSize]byte, p Point) (*CodeApprover, CodeOffer) {
	a := &CodeApprover{requestID: requestID, commitment: commitment, offer: CodeOffer{Nonce: random32(), Point: p}}
	return a, a.offer
}

// Receive takes the opened commitment. The member is not trusted until Check succeeds.
func (a *CodeApprover) Receive(r CodeReveal) error {
	if a.reveal != nil || pairCommitment(a.requestID, r) != a.commitment {
		return ErrPairing
	}
	a.reveal = &r
	return nil
}

// Check compares the code the user typed. On success it returns the genuine member and the code to show for it.
func (a *CodeApprover) Check(typed string) (Member, string, error) {
	if a.reveal == nil || a.attempts >= codeAttempts {
		return Member{}, "", ErrPairing
	}
	a.attempts++
	code, confirm := pairCodes(a.requestID, *a.reveal, a.offer)
	if !sameCode(code, typed) {
		return Member{}, "", ErrPairingCode
	}
	return a.reveal.Member, confirm, nil
}

// VerifyJoined is the new device's last step: the log must pass through the point it learned during the approval and
// list exactly its own keys.
func (s *State) VerifyJoined(p Point, d *Device) error {
	if !s.Contains(p) {
		return ErrRollback
	}
	if !s.Has(d) {
		return ErrNotMember
	}
	return nil
}
