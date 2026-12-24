package e2ee

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/bits"
	"slices"
	"unicode/utf8"
)

const (
	magicObject = "NXE1"
	magicInner  = "NXI1"

	objectHeader = magicSize + 1 + 4

	maxKindBytes = 64
	maxIDBytes   = 128

	labelObjectKey = "nexterm/e2ee/object-key/v1"
	labelObjectAAD = "nexterm/e2ee/object/v1"
	labelWireID    = "nexterm/e2ee/wire-id/v1"
)

var (
	// ErrUnknownEpoch reports an object of an epoch this keyring does not have; the caller should refresh the log.
	ErrUnknownEpoch = errors.New("e2ee: object uses an unknown epoch")
	// ErrObject reports an object that does not authenticate.
	ErrObject = errors.New("e2ee: object does not decrypt")
)

// Object is one synced item. The kind travels inside the ciphertext, so a build can carry kinds it does not know.
type Object struct {
	Kind    string
	ID      string
	Content []byte
}

// WireID hides an object id from the server. It stays the same for the life of the log, across epochs, because a new id
// key would mean uploading every object again. A removed device can therefore still recognize ids it guesses.
func (k *Keyring) WireID(id string) string {
	mac := hmac.New(sha256.New, derive(k.idKey[:], labelWireID, k.tag[:]))
	mac.Write([]byte(id))
	return hex.EncodeToString(mac.Sum(nil))
}

func (k *Keyring) objectKey(epoch uint32) ([]byte, bool) {
	key, ok := k.epochs[epoch]
	if !ok {
		return nil, false
	}
	return derive(key[:], labelObjectKey, k.tag[:]), true
}

func (k *Keyring) objectAAD(header []byte, wireID string) []byte {
	return slices.Concat([]byte(labelObjectAAD), []byte{0}, k.tag[:], header, []byte(wireID))
}

// Seal encrypts an object under the current epoch.
func (k *Keyring) Seal(o Object) (wireID string, blob []byte, err error) {
	if o.Kind == "" || len(o.Kind) > maxKindBytes || !utf8.ValidString(o.Kind) || o.ID == "" || len(o.ID) > maxIDBytes ||
		!utf8.ValidString(o.ID) || uint64(len(o.Content)) >= 1<<31 {
		return "", nil, ErrMalformed
	}
	inner := newWriter(magicInner)
	inner.bytes([]byte(o.Kind))
	inner.bytes([]byte(o.ID))
	inner.buf = slices.Grow(inner.buf, paddedSize(len(inner.buf)+4+len(o.Content))-len(inner.buf))
	inner.bytes(o.Content)
	inner.buf = append(inner.buf, make([]byte, paddedSize(len(inner.buf))-len(inner.buf))...)

	header := newWriter(magicObject)
	header.u32(k.epoch)
	wireID = k.WireID(o.ID)
	key, _ := k.objectKey(k.epoch)
	return wireID, slices.Concat(header.buf, sealBox(key, inner.buf, k.objectAAD(header.buf, wireID))), nil
}

// ObjectEpoch reads the epoch of a sealed object without opening it. A blob sealed before a device was removed must be
// sealed again instead of uploaded, or the removed device could read it.
func ObjectEpoch(blob []byte) (uint32, error) {
	r := newReader(blob, magicObject)
	epoch := r.u32()
	return epoch, r.err
}

// Open decrypts an object that the server returned under wireID. The caller must have compared the blob's hash with the
// verified manifest's list: a removed device still has the keys of older epochs and can make blobs that open.
func (k *Keyring) Open(wireID string, blob []byte) (Object, error) {
	epoch, err := ObjectEpoch(blob)
	if err != nil {
		return Object{}, err
	}
	key, ok := k.objectKey(epoch)
	if !ok {
		return Object{}, ErrUnknownEpoch
	}
	plain, err := openBox(key, blob[objectHeader:], k.objectAAD(blob[:objectHeader], wireID))
	if err != nil {
		return Object{}, ErrObject
	}
	r := newReader(plain, magicInner)
	o := Object{Kind: string(r.bytes(maxKindBytes)), ID: string(r.bytes(maxIDBytes))}
	o.Content = r.bytes(len(plain))
	if r.err != nil {
		return Object{}, r.err
	}
	if slices.ContainsFunc(r.buf, func(b byte) bool { return b != 0 }) || len(plain) != paddedSize(len(plain)-len(r.buf)) {
		return Object{}, ErrMalformed
	}
	if k.WireID(o.ID) != wireID {
		return Object{}, ErrObject
	}
	return o, nil
}

// paddedSize rounds up to a Padmé size: at most 12% more, and the size reveals only O(log log n) bits. Small objects
// all share one size.
func paddedSize(n int) int {
	const floor = 256
	if n <= floor {
		return floor
	}
	exponent := bits.Len(uint(n)) - 1
	mask := 1<<(exponent-bits.Len(uint(exponent))) - 1
	return (n + mask) &^ mask
}
