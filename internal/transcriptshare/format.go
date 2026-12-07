// Package transcriptshare defines the encrypted payload of a shared terminal history replay. The same format is
// implemented in TypeScript (src/features/sharing/transcriptShareFormat.ts); both are pinned by
// testdata/vector_v1.json.
//
// Envelope (the only bytes the server receives and stores):
//
//	"NXRS" | version u8 (1) | nonce [12] | AES-256-GCM(key, nonce, AAD, gzip(payload)) with its 16-byte tag
//
// AAD is the fixed string "nexterm-transcript-share-v1". The 32-byte key is generated per link and travels only in
// the URL fragment, base64url without padding.
//
// Payload (after decryption and gunzip):
//
//	"NXRP" | version u8 (1) | metaLen u32 BE | meta JSON | record*
//	record = kind u8 | ts f64 BE (Unix ms) | dataLen u32 BE | data
//
// Records carry only terminal output (kind 0) and resize (kind 2); keyboard input (kind 1) is never written, because
// input can carry passwords.
package transcriptshare

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

const (
	Version = 1
	AAD     = "nexterm-transcript-share-v1"

	KeyBytes   = 32
	NonceBytes = 12
	tagBytes   = 16

	// MaxEnvelopeBytes caps the uploaded ciphertext. The server rejects larger bodies and the clients stop
	// building a payload once it would exceed the cap.
	MaxEnvelopeBytes = 32 << 20
	// MaxPayloadBytes caps the decompressed payload a decoder accepts.
	MaxPayloadBytes = 512 << 20

	KindOutput = 0
	KindInput  = 1
	KindResize = 2

	envelopeHeaderBytes = 4 + 1 + NonceBytes
	recordHeaderBytes   = 1 + 8 + 4
	maxMetaBytes        = 64 << 10
)

var (
	envelopeMagic = []byte("NXRS")
	payloadMagic  = []byte("NXRP")

	// ErrTooLarge means the compressed payload would exceed MaxEnvelopeBytes.
	ErrTooLarge = errors.New("transcriptshare: payload exceeds the size limit")
	// ErrInvalid means the envelope or payload is malformed, or the key does not open it.
	ErrInvalid = errors.New("transcriptshare: invalid or undecryptable payload")
)

// Meta is the replay metadata: what the viewer shows about the recording and the terminal size before the first output.
type Meta struct {
	Title     string `json:"title,omitempty"`
	Host      string `json:"host,omitempty"`
	StartedAt int64  `json:"startedAt"`
	EndedAt   int64  `json:"endedAt,omitempty"`
	Cols      int    `json:"cols,omitempty"`
	Rows      int    `json:"rows,omitempty"`
}

type Record struct {
	Kind uint8
	TS   int64
	Data []byte
}

// MaxCompressedBytes is the largest compressed payload whose envelope fits MaxEnvelopeBytes.
const MaxCompressedBytes = MaxEnvelopeBytes - envelopeHeaderBytes - tagBytes

// PayloadWriter builds a compressed payload record by record. Records before the first output are held so a leading
// resize can fix Meta's initial size; Close writes them out.
type PayloadWriter struct {
	meta    Meta
	buffer  bytes.Buffer
	gzip    *gzip.Writer
	held    []Record
	started bool
	err     error
}

func NewPayloadWriter(meta Meta) *PayloadWriter {
	writer := &PayloadWriter{meta: meta}
	writer.gzip = gzip.NewWriter(&writer.buffer)
	return writer
}

// Add appends one transcript chunk. Input and unknown kinds are dropped.
func (w *PayloadWriter) Add(kind uint8, ts int64, data []byte) error {
	if w.err != nil {
		return w.err
	}
	if kind != KindOutput && kind != KindResize {
		return nil
	}
	record := Record{Kind: kind, TS: ts, Data: data}
	if !w.started {
		if kind == KindResize {
			w.held = append(w.held, Record{Kind: kind, TS: ts, Data: append([]byte(nil), data...)})
			return nil
		}
		if err := w.start(); err != nil {
			return err
		}
	}
	return w.writeRecord(record)
}

func (w *PayloadWriter) start() error {
	w.started = true
	if w.meta.Cols <= 0 || w.meta.Rows <= 0 {
		for _, record := range w.held {
			if cols, rows, ok := ParseResize(record.Data); ok {
				w.meta.Cols, w.meta.Rows = cols, rows
				break
			}
		}
	}
	meta, err := json.Marshal(w.meta)
	if err != nil {
		w.err = err
		return err
	}
	header := make([]byte, 0, 9+len(meta))
	header = append(header, payloadMagic...)
	header = append(header, Version)
	header = binary.BigEndian.AppendUint32(header, uint32(len(meta)))
	header = append(header, meta...)
	if err := w.write(header); err != nil {
		return err
	}
	held := w.held
	w.held = nil
	for _, record := range held {
		if err := w.writeRecord(record); err != nil {
			return err
		}
	}
	return nil
}

func (w *PayloadWriter) writeRecord(record Record) error {
	header := make([]byte, 0, recordHeaderBytes)
	header = append(header, record.Kind)
	header = binary.BigEndian.AppendUint64(header, math.Float64bits(float64(record.TS)))
	header = binary.BigEndian.AppendUint32(header, uint32(len(record.Data)))
	if err := w.write(header); err != nil {
		return err
	}
	return w.write(record.Data)
}

func (w *PayloadWriter) write(data []byte) error {
	if _, err := w.gzip.Write(data); err != nil {
		w.err = err
		return err
	}
	if w.buffer.Len() > MaxCompressedBytes {
		w.err = ErrTooLarge
		return ErrTooLarge
	}
	return nil
}

// Close finishes the payload and returns the compressed bytes.
func (w *PayloadWriter) Close() ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	if !w.started {
		if err := w.start(); err != nil {
			return nil, err
		}
	}
	if err := w.gzip.Close(); err != nil {
		return nil, err
	}
	if w.buffer.Len() > MaxCompressedBytes {
		return nil, ErrTooLarge
	}
	return w.buffer.Bytes(), nil
}

// NewKey returns a fresh random 256-bit key.
func NewKey() ([]byte, error) {
	key := make([]byte, KeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

// EncodeKey renders a key for the URL fragment.
func EncodeKey(key []byte) string { return base64.RawURLEncoding.EncodeToString(key) }

func DecodeKey(text string) ([]byte, error) {
	key, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(key) != KeyBytes {
		return nil, ErrInvalid
	}
	return key, nil
}

// Encrypt seals a compressed payload under key with a fresh random nonce.
func Encrypt(key, compressed []byte) ([]byte, error) {
	nonce := make([]byte, NonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return Seal(key, nonce, compressed)
}

// Seal builds the envelope with the given nonce; Encrypt is the entry point outside tests.
func Seal(key, nonce, compressed []byte) ([]byte, error) {
	if len(key) != KeyBytes || len(nonce) != NonceBytes {
		return nil, fmt.Errorf("transcriptshare: key must be %d bytes and nonce %d bytes", KeyBytes, NonceBytes)
	}
	if len(compressed) > MaxCompressedBytes {
		return nil, ErrTooLarge
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	envelope := make([]byte, 0, envelopeHeaderBytes+len(compressed)+tagBytes)
	envelope = append(envelope, envelopeMagic...)
	envelope = append(envelope, Version)
	envelope = append(envelope, nonce...)
	return aead.Seal(envelope, nonce, compressed, []byte(AAD)), nil
}

// Open verifies and decrypts an envelope, returning the compressed payload.
func Open(key, envelope []byte) ([]byte, error) {
	if len(key) != KeyBytes || len(envelope) < envelopeHeaderBytes+tagBytes ||
		!bytes.Equal(envelope[:4], envelopeMagic) || envelope[4] != Version {
		return nil, ErrInvalid
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, ErrInvalid
	}
	nonce := envelope[5:envelopeHeaderBytes]
	plain, err := aead.Open(nil, nonce, envelope[envelopeHeaderBytes:], []byte(AAD))
	if err != nil {
		return nil, ErrInvalid
	}
	return plain, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Decode decompresses and parses a payload.
func Decode(compressed []byte) (Meta, []Record, error) {
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return Meta{}, nil, ErrInvalid
	}
	payload, err := io.ReadAll(io.LimitReader(reader, MaxPayloadBytes+1))
	if err != nil || len(payload) > MaxPayloadBytes {
		return Meta{}, nil, ErrInvalid
	}
	if len(payload) < 9 || !bytes.Equal(payload[:4], payloadMagic) || payload[4] != Version {
		return Meta{}, nil, ErrInvalid
	}
	metaLen := int(binary.BigEndian.Uint32(payload[5:9]))
	if metaLen > maxMetaBytes || 9+metaLen > len(payload) {
		return Meta{}, nil, ErrInvalid
	}
	var meta Meta
	if err := json.Unmarshal(payload[9:9+metaLen], &meta); err != nil {
		return Meta{}, nil, ErrInvalid
	}
	var records []Record
	rest := payload[9+metaLen:]
	for len(rest) > 0 {
		if len(rest) < recordHeaderBytes {
			return Meta{}, nil, ErrInvalid
		}
		kind := rest[0]
		ts := math.Float64frombits(binary.BigEndian.Uint64(rest[1:9]))
		size := int(binary.BigEndian.Uint32(rest[9:13]))
		if size > len(rest)-recordHeaderBytes || math.IsNaN(ts) || math.IsInf(ts, 0) {
			return Meta{}, nil, ErrInvalid
		}
		records = append(records, Record{Kind: kind, TS: int64(ts), Data: rest[recordHeaderBytes : recordHeaderBytes+size]})
		rest = rest[recordHeaderBytes+size:]
	}
	return meta, records, nil
}

// ParseResize reads a resize chunk's {"cols","rows"} body.
func ParseResize(data []byte) (cols, rows int, ok bool) {
	var size struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if json.Unmarshal(data, &size) != nil || size.Cols <= 0 || size.Rows <= 0 {
		return 0, 0, false
	}
	return size.Cols, size.Rows, true
}
