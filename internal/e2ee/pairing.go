package e2ee

import (
	"crypto/hmac"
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

	magicInvite  = "NXQ1"
	magicJoin    = "NXJ1"
	magicApprove = "NXA1"
	magicCommit  = "NXC1"
	magicOffer   = "NXO1"
	magicReveal  = "NXV1"

	invitePrefix      = "NXPAIR"
	maxRequestIDBytes = 64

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

func (p Point) encode(w *writer) {
	w.raw(p.Tag[:])
	w.u64(p.Length)
	w.raw(p.Head[:])
}

func decodePoint(r *reader) Point {
	return Point{Tag: r.array32(), Length: r.u64(), Head: r.array32()}
}

func (p Point) bytes() []byte {
	w := &writer{}
	p.encode(w)
	return w.buf
}

// Invite is the content of an approval QR code. It must not be put into a link: another app could open it.
type Invite struct {
	redacted
	RequestID string
	secret    [keySize]byte
}

func NewInvite(requestID string) *Invite { return &Invite{RequestID: requestID, secret: random32()} }

// Text returns the text of the QR code. It uses only characters of the compact alphanumeric QR mode.
func (v *Invite) Text() string {
	w := newWriter(magicInvite)
	w.bytes([]byte(v.RequestID))
	w.raw(v.secret[:])
	return invitePrefix + accountKeyEncoding.EncodeToString(w.buf)
}

func ParseInvite(text string) (*Invite, error) {
	encoded, ok := strings.CutPrefix(text, invitePrefix)
	if !ok {
		return nil, ErrMalformed
	}
	data, err := accountKeyEncoding.DecodeString(encoded)
	if err != nil {
		return nil, ErrMalformed
	}
	r := newReader(data, magicInvite)
	v := &Invite{RequestID: string(r.bytes(maxRequestIDBytes)), secret: r.array32()}
	if err := r.done(); err != nil {
		return nil, err
	}
	if v.Text() != text {
		return nil, ErrMalformed
	}
	return v, nil
}

func (v *Invite) mac(label string, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, derive(v.secret[:], label))
	h.Write(lengthPrefixed(append([][]byte{[]byte(v.RequestID)}, parts...)...))
	return h.Sum(nil)
}

// Join is the new device's message: its public keys, authenticated to the approver.
func (v *Invite) Join(m Member) []byte {
	w := newWriter(magicJoin)
	m.encode(w)
	w.raw(v.mac(labelPairJoin, m.Marshal()))
	return w.buf
}

// OpenJoin returns the genuine member. The user must still confirm it: somebody may have photographed the code.
func (v *Invite) OpenJoin(data []byte) (Member, error) {
	r := newReader(data, magicJoin)
	m := decodeMember(r)
	mac := r.raw(sha256.Size)
	if err := r.done(); err != nil {
		return Member{}, err
	}
	if !hmac.Equal(v.mac(labelPairJoin, m.Marshal()), mac) {
		return Member{}, ErrPairing
	}
	return m, nil
}

// Approve is the approver's message: the log point after it added the member.
func (v *Invite) Approve(m Member, p Point) []byte {
	w := newWriter(magicApprove)
	p.encode(w)
	w.raw(v.mac(labelPairApprove, m.Marshal(), p.bytes()))
	return w.buf
}

// OpenApprove returns the log point that the new device can now trust; see State.VerifyJoined.
func (v *Invite) OpenApprove(m Member, data []byte) (Point, error) {
	r := newReader(data, magicApprove)
	p := decodePoint(r)
	mac := r.raw(sha256.Size)
	if err := r.done(); err != nil {
		return Point{}, err
	}
	if !hmac.Equal(v.mac(labelPairApprove, m.Marshal(), p.bytes()), mac) {
		return Point{}, ErrPairing
	}
	return p, nil
}

type codeOffer struct {
	nonce [hashSize]byte
	point Point
}

type codeReveal struct {
	member Member
	nonce  [hashSize]byte
}

func pairCommitment(requestID string, r codeReveal) [hashSize]byte {
	return labelledHash(labelPairCommit, lengthPrefixed([]byte(requestID), r.member.Marshal(), r.nonce[:]))
}

func pairCodes(requestID string, r codeReveal, o codeOffer) (code, confirm string) {
	transcript := lengthPrefixed([]byte(requestID), r.member.Marshal(), r.nonce[:], o.nonce[:], o.point.bytes())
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
	reveal    codeReveal
	point     Point
	answered  bool
	confirm   string
	attempts  int
}

// NewCodeJoiner returns the joiner and the commitment to send first.
func NewCodeJoiner(requestID string, m Member) (*CodeJoiner, []byte) {
	j := &CodeJoiner{requestID: requestID, reveal: codeReveal{member: m, nonce: random32()}}
	commitment := pairCommitment(requestID, j.reveal)
	w := newWriter(magicCommit)
	w.raw(commitment[:])
	return j, w.buf
}

// Accept takes the approver's offer and returns the message to send and the code to show.
func (j *CodeJoiner) Accept(offer []byte) (reveal []byte, code string, err error) {
	if j.answered {
		return nil, "", ErrPairing
	}
	r := newReader(offer, magicOffer)
	o := codeOffer{nonce: r.array32(), point: decodePoint(r)}
	if err := r.done(); err != nil {
		return nil, "", err
	}
	j.answered, j.point = true, o.point
	code, j.confirm = pairCodes(j.requestID, j.reveal, o)
	w := newWriter(magicReveal)
	j.reveal.member.encode(w)
	w.raw(j.reveal.nonce[:])
	return w.buf, code, nil
}

// Confirm checks the code the approver shows after it accepted, and returns the log point that is now trusted.
func (j *CodeJoiner) Confirm(typed string) (Point, error) {
	if !j.answered || j.attempts >= codeAttempts {
		return Point{}, ErrPairing
	}
	j.attempts++
	if !sameCode(j.confirm, typed) {
		return Point{}, ErrPairingCode
	}
	return j.point, nil
}

// CodeApprover is the side of the device that is already a member.
type CodeApprover struct {
	requestID  string
	commitment [hashSize]byte
	offer      codeOffer
	reveal     *codeReveal
	attempts   int
}

// NewCodeApprover answers a commitment. Every answer gives the server one guess in 10^8, so the caller must create an
// approver only when the user asks for it, one at a time, and never answer waiting requests on its own: a server that
// gets answers for free could collect them until one gives the code the user is about to type.
func NewCodeApprover(requestID string, commitment []byte, p Point) (*CodeApprover, []byte, error) {
	r := newReader(commitment, magicCommit)
	a := &CodeApprover{requestID: requestID, commitment: r.array32(), offer: codeOffer{nonce: random32(), point: p}}
	if err := r.done(); err != nil {
		return nil, nil, err
	}
	w := newWriter(magicOffer)
	w.raw(a.offer.nonce[:])
	p.encode(w)
	return a, w.buf, nil
}

// Receive takes the opened commitment. The member is not trusted until Check succeeds.
func (a *CodeApprover) Receive(reveal []byte) error {
	r := newReader(reveal, magicReveal)
	opened := codeReveal{member: decodeMember(r), nonce: r.array32()}
	if err := r.done(); err != nil {
		return err
	}
	if a.reveal != nil || pairCommitment(a.requestID, opened) != a.commitment {
		return ErrPairing
	}
	a.reveal = &opened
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
	return a.reveal.member, confirm, nil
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
