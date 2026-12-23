package e2ee

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"unicode/utf8"
)

const (
	magicDevice = "NXD1"
	magicMember = "NXR1"

	deviceIDSize  = 16
	sealPublicLen = 1216
	maxLabelBytes = 128
)

type publicKeys struct {
	seal []byte
	sign ed25519.PublicKey
}

func (p publicKeys) equal(other publicKeys) bool {
	return bytes.Equal(p.seal, other.seal) && bytes.Equal(p.sign, other.sign)
}

func (p publicKeys) encode(w *writer) {
	w.raw(p.seal)
	w.raw(p.sign)
}

func decodePublicKeys(r *reader) publicKeys {
	keys := publicKeys{seal: bytes.Clone(r.raw(sealPublicLen)), sign: bytes.Clone(r.raw(ed25519.PublicKeySize))}
	if r.err == nil {
		if _, err := kem().NewPublicKey(keys.seal); err != nil {
			r.fail(ErrMalformed)
		}
	}
	return keys
}

// Member is the public side of a device. The label is part of what members sign, so the server cannot swap the names
// of two devices to make the user remove the wrong one.
type Member struct {
	id    [deviceIDSize]byte
	Label string
	keys  publicKeys
}

func (m Member) ID() string { return hex.EncodeToString(m.id[:]) }

func (m Member) equal(other Member) bool {
	return m.id == other.id && m.Label == other.Label && m.keys.equal(other.keys)
}

func (m Member) encode(w *writer) {
	w.raw(m.id[:])
	w.bytes([]byte(m.Label))
	m.keys.encode(w)
}

func decodeMember(r *reader) (m Member) {
	copy(m.id[:], r.raw(deviceIDSize))
	m.Label = string(r.bytes(maxLabelBytes))
	if !utf8.ValidString(m.Label) {
		r.fail(ErrMalformed)
	}
	m.keys = decodePublicKeys(r)
	return m
}

// Marshal encodes the member for an approval request.
func (m Member) Marshal() []byte {
	w := newWriter(magicMember)
	m.encode(w)
	return w.buf
}

func ParseMember(data []byte) (Member, error) {
	r := newReader(data, magicMember)
	m := decodeMember(r)
	return m, r.done()
}

// Device holds the private keys of this device.
type Device struct {
	redacted
	id   [deviceIDSize]byte
	keys *keyPair
}

func NewDevice() (*Device, error) {
	seal, sign := random32(), random32()
	keys, err := newKeyPair(seal[:], sign[:])
	if err != nil {
		return nil, err
	}
	d := &Device{keys: keys}
	_, _ = rand.Read(d.id[:])
	return d, nil
}

func (d *Device) ID() string { return hex.EncodeToString(d.id[:]) }

// Member returns the public side under the given label, which is cut to the size the format allows.
func (d *Device) Member(label string) Member {
	label = string(bytes.ToValidUTF8([]byte(label), nil))
	for len(label) > maxLabelBytes {
		_, size := utf8.DecodeLastRuneInString(label)
		label = label[:len(label)-size]
	}
	return Member{id: d.id, Label: label, keys: d.keys.public()}
}

// Marshal encodes the private keys. The caller must keep the result in the vault.
func (d *Device) Marshal() []byte {
	w := newWriter(magicDevice)
	w.raw(d.id[:])
	w.raw(d.keys.sealSeed)
	w.raw(d.keys.signSeed)
	return w.buf
}

func ParseDevice(data []byte) (*Device, error) {
	r := newReader(data, magicDevice)
	d := &Device{}
	copy(d.id[:], r.raw(deviceIDSize))
	seal, sign := bytes.Clone(r.raw(keySize)), bytes.Clone(r.raw(keySize))
	if err := r.done(); err != nil {
		return nil, err
	}
	keys, err := newKeyPair(seal, sign)
	if err != nil {
		return nil, ErrMalformed
	}
	d.keys = keys
	return d, nil
}
