package e2ee

import (
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
)

const (
	magicManifest = "NXM1"
	magicPin      = "NXP1"

	// MaxManifestBytes bounds a manifest, whose size is fixed.
	MaxManifestBytes = 512

	labelManifestSign = "nexterm/e2ee/manifest/v1"
	labelManifestHash = "nexterm/e2ee/manifest-hash/v1"
	labelManifestRoot = "nexterm/e2ee/manifest-root/v1"
)

var (
	// ErrInvalidManifest reports a manifest that no current member signed for the current epoch.
	ErrInvalidManifest = errors.New("e2ee: invalid manifest")
	// ErrObjectSet reports a list of objects that differs from the signed one.
	ErrObjectSet = errors.New("e2ee: objects differ from the signed list")
	// ErrRollback reports a server state older than, or different from, one this device has already seen.
	ErrRollback = errors.New("e2ee: the server returned an older or different state")
)

// BlobRef is one stored object as the server lists it.
type BlobRef struct {
	WireID string
	Hash   [hashSize]byte
}

func BlobHash(blob []byte) [hashSize]byte { return sha256.Sum256(blob) }

// Manifest is the verified, signed summary of all objects of an account.
type Manifest struct {
	Version uint64
	Count   uint64
	Signer  string
	epoch   uint32
	log     Point
	root    [hashSize]byte
	hash    [hashSize]byte
}

func objectRoot(refs []BlobRef) ([hashSize]byte, error) {
	sorted := slices.Clone(refs)
	slices.SortFunc(sorted, func(a, b BlobRef) int { return cmp.Compare(a.WireID, b.WireID) })
	h := sha256.New()
	h.Write([]byte(labelManifestRoot))
	h.Write([]byte{0})
	for i, ref := range sorted {
		id, err := hex.DecodeString(ref.WireID)
		if err != nil || len(id) != hashSize || hex.EncodeToString(id) != ref.WireID {
			return [hashSize]byte{}, ErrObjectSet
		}
		if i > 0 && sorted[i-1].WireID == ref.WireID {
			return [hashSize]byte{}, ErrObjectSet
		}
		h.Write(id)
		h.Write(ref.Hash[:])
	}
	return [hashSize]byte(h.Sum(nil)), nil
}

// SignManifest signs the complete list of objects as the successor of the newest state this device has accepted, which
// is nil for the first manifest. Building on the pin instead of the server's answer keeps the version rising when a
// restored server is filled again.
func (s *State) SignManifest(d *Device, previous *Pin, refs []BlobRef) ([]byte, *Manifest, error) {
	if !s.Has(d) {
		return nil, nil, ErrNotMember
	}
	root, err := objectRoot(refs)
	if err != nil {
		return nil, nil, err
	}
	version, previousHash := uint64(1), [hashSize]byte{}
	if previous != nil {
		version, previousHash = previous.manifestVersion+1, previous.manifestHash
	}
	point := s.Point()
	w := newWriter(magicManifest)
	w.raw(s.tag[:])
	w.u64(version)
	w.raw(previousHash[:])
	w.u32(s.last.epoch)
	w.u64(point.Length)
	w.raw(point.Head[:])
	w.u64(uint64(len(refs)))
	w.raw(root[:])
	w.raw(d.id[:])
	data := append(w.buf, ed25519.Sign(d.keys.sign, signed(labelManifestSign, w.buf))...)
	m, err := s.VerifyManifest(data)
	return data, m, err
}

// VerifyManifest accepts only manifests that a current member signed in the current epoch. A removed device could
// otherwise keep signing together with a dishonest server.
func (s *State) VerifyManifest(data []byte) (*Manifest, error) {
	r := newReader(data, magicManifest)
	m := &Manifest{}
	m.log.Tag = r.array32()
	m.Version = r.u64()
	previousHash := r.array32()
	m.epoch = r.u32()
	m.log.Length = r.u64()
	m.log.Head = r.array32()
	m.Count = r.u64()
	m.root = r.array32()
	var signer [deviceIDSize]byte
	copy(signer[:], r.raw(deviceIDSize))
	body := data[:len(data)-len(r.buf)]
	signature := r.raw(ed25519.SignatureSize)
	if err := r.done(); err != nil {
		return nil, err
	}
	i, ok := s.member(signer)
	switch {
	case !ok, m.epoch != s.last.epoch, !s.Contains(m.log), m.log.Length <= s.rekeyed:
		return nil, ErrInvalidManifest
	case m.Version == 0, (m.Version == 1) != (previousHash == [hashSize]byte{}):
		return nil, ErrInvalidManifest
	case !ed25519.Verify(s.last.members[i].keys.sign, signed(labelManifestSign, body), signature):
		return nil, ErrInvalidManifest
	}
	m.Signer = s.last.members[i].ID()
	m.hash = labelledHash(labelManifestHash, data)
	return m, nil
}

// Check compares the server's complete list with the signed one. Each downloaded blob must then match its own hash.
func (m *Manifest) Check(refs []BlobRef) error {
	root, err := objectRoot(refs)
	if err != nil {
		return err
	}
	if uint64(len(refs)) != m.Count || root != m.root {
		return ErrObjectSet
	}
	return nil
}

// Pin is the newest server state this device has accepted. It must be stored durably before anything is applied.
type Pin struct {
	log             Point
	manifestVersion uint64
	manifestHash    [hashSize]byte
}

// NewPin trusts a state for the first time. When a device was approved, the caller must have checked the state against
// the point it received during the approval.
func NewPin(s *State, m *Manifest) Pin {
	return Pin{log: s.Point(), manifestVersion: m.Version, manifestHash: m.hash}
}

// Advance returns the pin for a newer state, or ErrRollback. A disabled log needs no manifest.
func (p Pin) Advance(s *State, m *Manifest) (Pin, error) {
	if !s.Contains(p.log) {
		return p, ErrRollback
	}
	if m == nil {
		if !s.disabled {
			return p, ErrInvalidManifest
		}
		p.log = s.Point()
		return p, nil
	}
	if m.Version < p.manifestVersion || (m.Version == p.manifestVersion && m.hash != p.manifestHash) {
		return p, ErrRollback
	}
	return NewPin(s, m), nil
}

func (p Pin) Marshal() []byte {
	w := newWriter(magicPin)
	w.raw(p.log.Tag[:])
	w.u64(p.log.Length)
	w.raw(p.log.Head[:])
	w.u64(p.manifestVersion)
	w.raw(p.manifestHash[:])
	return w.buf
}

func ParsePin(data []byte) (Pin, error) {
	r := newReader(data, magicPin)
	p := Pin{log: Point{Tag: r.array32(), Length: r.u64(), Head: r.array32()}, manifestVersion: r.u64(), manifestHash: r.array32()}
	return p, r.done()
}
