package e2ee

import (
	"bytes"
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
	// ErrRollback reports a server state that does not continue the one this device has already seen.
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
	root    [hashSize]byte
}

// manifestFields is a decoded manifest whose signature has not been checked.
type manifestFields struct {
	Manifest
	previous  [hashSize]byte
	epoch     uint32
	log       Point
	signer    [deviceIDSize]byte
	body      []byte
	signature []byte
}

func manifestHash(data []byte) [hashSize]byte { return labelledHash(labelManifestHash, data) }

func parseManifest(data []byte) (*manifestFields, error) {
	r := newReader(data, magicManifest)
	m := &manifestFields{}
	m.log.Tag = r.array32()
	m.Version = r.u64()
	m.previous = r.array32()
	m.epoch = r.u32()
	m.log.Length = r.u64()
	m.log.Head = r.array32()
	m.Count = r.u64()
	m.root = r.array32()
	copy(m.signer[:], r.raw(deviceIDSize))
	m.body = data[:len(data)-len(r.buf)]
	m.signature = r.raw(ed25519.SignatureSize)
	if r.err == nil && (m.Version == 0 || (m.Version == 1) != (m.previous == [hashSize]byte{})) {
		r.fail(ErrMalformed)
	}
	return m, r.done()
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
// restored server is filled again. The returned pin may be stored only after the server accepted the manifest.
func (s *State) SignManifest(d *Device, previous *Pin, refs []BlobRef) ([]byte, Pin, error) {
	switch {
	case s.disabled:
		return nil, Pin{}, ErrDisabled
	case !s.Has(d):
		return nil, Pin{}, ErrNotMember
	case previous != nil && !s.Contains(previous.log):
		return nil, Pin{}, ErrRollback
	}
	root, err := objectRoot(refs)
	if err != nil {
		return nil, Pin{}, err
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
	pin, _, err := s.Trust(data)
	return data, pin, err
}

// VerifyManifest accepts only manifests that a current member signed in the current epoch. A removed device could
// otherwise keep signing together with a dishonest server.
func (s *State) VerifyManifest(data []byte) (*Manifest, error) {
	m, err := parseManifest(data)
	if err != nil {
		return nil, err
	}
	i, ok := s.member(m.signer)
	switch {
	case !ok, m.epoch != s.last.epoch, !s.Contains(m.log), m.log.Length <= s.rekeyed:
		return nil, ErrInvalidManifest
	case !ed25519.Verify(s.last.members[i].keys.sign, signed(labelManifestSign, m.body), m.signature):
		return nil, ErrInvalidManifest
	}
	m.Signer = s.last.members[i].ID()
	return &m.Manifest, nil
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

// Trust pins a state without comparing it with anything known before. It is only for a device that enrols with the typed
// account key, after MatchesAccountKey. An approved device starts from the pin it was given, see Pin.Join.
func (s *State) Trust(manifest []byte) (Pin, *Manifest, error) {
	if s.disabled {
		return Pin{}, nil, ErrDisabled
	}
	m, err := s.VerifyManifest(manifest)
	if err != nil {
		return Pin{}, nil, err
	}
	return Pin{log: s.Point(), manifestVersion: m.Version, manifestHash: manifestHash(manifest)}, m, nil
}

// Version is the version of the newest accepted manifest. The caller asks the server for every manifest after it.
func (p Pin) Version() uint64 { return p.manifestVersion }

// Chain follows manifests from a known one to the newest, page by page. Each must name its predecessor: a higher version
// alone would let the server show two devices different histories and later continue with one of them, dropping the
// changes of the other.
type Chain struct {
	log     Point
	version uint64
	hash    [hashSize]byte
	last    []byte
	err     error
}

// Chain starts from the pinned manifest.
func (p Pin) Chain() *Chain {
	return &Chain{log: p.log, version: p.manifestVersion, hash: p.manifestHash}
}

// ChainAfter starts from a manifest that the caller has verified and stored before, such as the newest one on the
// server. Its signature is not checked again. A client starts from its pin instead.
func ChainAfter(manifest []byte) (*Chain, error) {
	m, err := parseManifest(manifest)
	if err != nil {
		return nil, err
	}
	return &Chain{log: m.log, version: m.Version, hash: manifestHash(manifest)}, nil
}

// Add takes the next manifest. The first one may also be the known one again, when nothing changed. After an error the
// chain stays broken.
func (c *Chain) Add(manifest []byte) error {
	if c.err == nil {
		c.err = c.add(manifest)
	}
	return c.err
}

func (c *Chain) add(manifest []byte) error {
	hash := manifestHash(manifest)
	if c.last == nil && hash == c.hash {
		c.last = bytes.Clone(manifest)
		return nil
	}
	m, err := parseManifest(manifest)
	if err != nil {
		return err
	}
	if m.log.Tag != c.log.Tag || m.Version-1 != c.version || m.previous != c.hash {
		return ErrRollback
	}
	c.version, c.hash, c.last = m.Version, hash, bytes.Clone(manifest)
	return nil
}

// Finish checks the newest manifest against the state. The earlier ones need no check of their own: its signature covers
// them, and their signers may have been removed since.
func (c *Chain) Finish(s *State) (Pin, *Manifest, error) {
	if c.err != nil {
		return Pin{}, nil, c.err
	}
	if c.last == nil || !s.Contains(c.log) {
		return Pin{}, nil, ErrRollback
	}
	return s.Trust(c.last)
}

// Advance follows the manifests after the pin, or the pinned one again, and returns the new pin. On an error the old pin
// stays valid.
func (p Pin) Advance(s *State, manifests [][]byte) (Pin, *Manifest, error) {
	c := p.Chain()
	for _, manifest := range manifests {
		if err := c.Add(manifest); err != nil {
			return p, nil, err
		}
	}
	next, m, err := c.Finish(s)
	if err != nil {
		return p, nil, err
	}
	return next, m, nil
}

// Join is the last step of a device that was approved: the account must continue the approver's pin and list exactly the
// keys of this device.
func (p Pin) Join(s *State, d *Device, manifests [][]byte) (Pin, *Manifest, error) {
	next, m, err := p.Advance(s, manifests)
	if err != nil {
		return p, nil, err
	}
	if !s.Has(d) {
		return p, nil, ErrNotMember
	}
	return next, m, nil
}

// AcceptRestored pins a server that was restored from a backup, after the user confirmed it. The key log must still
// continue the known one, so the confirmation cannot be used to switch to another account.
func (p Pin) AcceptRestored(s *State, manifest []byte) (Pin, *Manifest, error) {
	if !s.Contains(p.log) {
		return p, nil, ErrRollback
	}
	next, m, err := s.Trust(manifest)
	if err != nil {
		return p, nil, err
	}
	return next, m, nil
}

// CheckDisabled reports whether the log continues the pinned one and turned encryption off. A device that was removed
// may have signed this together with the server if the pin is older than the removal, so the user must confirm it.
func (p Pin) CheckDisabled(s *State) error {
	if !s.Contains(p.log) || !s.disabled {
		return ErrRollback
	}
	return nil
}

func (p Pin) encode(w *writer) {
	w.raw(p.log.Tag[:])
	w.u64(p.log.Length)
	w.raw(p.log.Head[:])
	w.u64(p.manifestVersion)
	w.raw(p.manifestHash[:])
}

func decodePin(r *reader) Pin {
	return Pin{log: Point{Tag: r.array32(), Length: r.u64(), Head: r.array32()}, manifestVersion: r.u64(), manifestHash: r.array32()}
}

func (p Pin) Marshal() []byte {
	w := newWriter(magicPin)
	p.encode(w)
	return w.buf
}

func ParsePin(data []byte) (Pin, error) {
	r := newReader(data, magicPin)
	p := decodePin(r)
	return p, r.done()
}
