package e2ee

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"
)

const (
	labelSessionSign = "nexterm/e2ee/login-session/v1"
	labelFingerprint = "nexterm/e2ee/device-fingerprint/v1"

	fingerprintGroups = 3
)

// sessionStatement binds the device to one login session of one account on a server. It opens and proves nothing else.
func (s *State) sessionStatement(id [deviceIDSize]byte, userID, sessionID string) []byte {
	return signed(labelSessionSign, lengthPrefixed(s.tag[:], id[:], []byte(userID), []byte(sessionID)))
}

// SignSession states that this device uses a login session. The server chose the session id, so the statement counts for
// that server's own records only.
func (s *State) SignSession(d *Device, userID, sessionID string) ([]byte, error) {
	if !s.Has(d) {
		return nil, ErrNotMember
	}
	return ed25519.Sign(d.keys.sign, s.sessionStatement(d.id, userID, sessionID)), nil
}

// VerifySession checks the statement against the current members.
func (s *State) VerifySession(deviceID, userID, sessionID string, signature []byte) bool {
	for _, m := range s.last.members {
		if m.ID() == deviceID {
			return ed25519.Verify(m.keys.sign, s.sessionStatement(m.id, userID, sessionID), signature)
		}
	}
	return false
}

// Removed reports whether the log once listed the device and no longer does. A removed id cannot return.
func (s *State) Removed(deviceID string) bool {
	id, err := hex.DecodeString(deviceID)
	if err != nil || len(id) != deviceIDSize || !s.used[string(id)] {
		return false
	}
	_, member := s.member([deviceIDSize]byte(id))
	return !member
}

// AddedAt is when a device was added, in Unix milliseconds, or 0 for an unknown one. The signer of the entry vouches for it:
// the server cannot change it, but it is only as right as the clock of the device that signed.
func (s *State) AddedAt(deviceID string) int64 { return s.added[deviceID] }

// Fingerprint is a short form of the device's id and keys for people to compare on two screens while a device is being
// approved. All 12 characters have to be compared. 60 bits are enough there, because an attacker has only the few minutes
// of the approval to find keys with the same fingerprint. It must not be presented as a permanent identity: against a
// device that has been listed for long, an attacker has unlimited time.
func (m Member) Fingerprint() string {
	w := &writer{}
	w.raw(m.id[:])
	m.keys.encode(w)
	sum := labelledHash(labelFingerprint, w.buf)
	text := accountKeyEncoding.EncodeToString(sum[:8])
	groups := make([]string, fingerprintGroups)
	for i := range groups {
		groups[i] = text[4*i : 4*i+4]
	}
	return strings.Join(groups, "-")
}
