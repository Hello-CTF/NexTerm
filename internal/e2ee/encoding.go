package e2ee

import (
	"encoding/binary"
	"errors"
)

const (
	// suite1 is HPKE with MLKEM768-X25519, HKDF-SHA256 and AES-256-GCM, plus Ed25519 and SHA-256.
	suite1 byte = 1

	hashSize  = 32
	keySize   = 32
	magicSize = 4
)

var (
	// ErrMalformed reports bytes that no encoder of this package wrote.
	ErrMalformed = errors.New("e2ee: malformed data")
	// ErrUnsupported reports data written by a newer version.
	ErrUnsupported = errors.New("e2ee: unsupported format version")
)

type writer struct{ buf []byte }

func newWriter(magic string) *writer {
	w := &writer{buf: make([]byte, 0, 512)}
	w.raw([]byte(magic))
	w.u8(suite1)
	return w
}

func (w *writer) raw(b []byte) { w.buf = append(w.buf, b...) }
func (w *writer) u8(v byte)    { w.buf = append(w.buf, v) }
func (w *writer) u32(v uint32) { w.buf = binary.BigEndian.AppendUint32(w.buf, v) }
func (w *writer) u64(v uint64) { w.buf = binary.BigEndian.AppendUint64(w.buf, v) }

func (w *writer) bytes(b []byte) {
	w.u32(uint32(len(b)))
	w.raw(b)
}

// reader keeps the first error, so callers read a whole structure and check once.
type reader struct {
	buf []byte
	err error
}

func newReader(data []byte, magic string) *reader {
	r := &reader{buf: data}
	if string(r.raw(magicSize)) != magic {
		r.fail(ErrMalformed)
	}
	if r.u8() != suite1 {
		r.fail(ErrUnsupported)
	}
	return r
}

func (r *reader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.buf = nil
}

func (r *reader) raw(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || len(r.buf) < n {
		r.fail(ErrMalformed)
		return nil
	}
	out := r.buf[:n:n]
	r.buf = r.buf[n:]
	return out
}

func (r *reader) u8() byte {
	if b := r.raw(1); b != nil {
		return b[0]
	}
	return 0
}

func (r *reader) u32() uint32 {
	if b := r.raw(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (r *reader) u64() uint64 {
	if b := r.raw(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (r *reader) array32() (out [32]byte) {
	copy(out[:], r.raw(32))
	return out
}

func (r *reader) bytes(limit int) []byte {
	n := r.u32()
	if r.err == nil && uint64(n) > uint64(limit) {
		r.fail(ErrMalformed)
	}
	return r.raw(int(n))
}

// done reports the first error, or leftover bytes.
func (r *reader) done() error {
	if r.err == nil && len(r.buf) != 0 {
		r.fail(ErrMalformed)
	}
	return r.err
}
