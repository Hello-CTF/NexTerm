package transcriptshare

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateVector = flag.Bool("update-transcriptshare-vector", false, "regenerate testdata/vector_v1.json")

const vectorPath = "testdata/vector_v1.json"

// vectorFile is shared with src/test/features/transcriptShareFormat.test.ts: the TypeScript implementation must
// produce the same envelope from the same key, nonce and plaintext, and decode the Go-built fixture.
type vectorFile struct {
	AAD       string        `json:"aad"`
	Key       string        `json:"key"`
	Nonce     string        `json:"nonce"`
	Plaintext string        `json:"plaintext"`
	Envelope  string        `json:"envelope"`
	Fixture   vectorFixture `json:"fixture"`
}

type vectorFixture struct {
	Envelope string         `json:"envelope"`
	Meta     Meta           `json:"meta"`
	Records  []vectorRecord `json:"records"`
}

type vectorRecord struct {
	Kind uint8  `json:"kind"`
	TS   int64  `json:"ts"`
	Data string `json:"data"`
}

var fixtureChunks = []Record{
	{Kind: KindResize, TS: 1_700_000_000_000, Data: []byte(`{"cols":100,"rows":30}`)},
	{Kind: KindInput, TS: 1_700_000_000_100, Data: []byte("hunter2\r")},
	{Kind: KindOutput, TS: 1_700_000_000_200, Data: []byte("hello \x1b[31mworld\x1b[0m\r\n")},
	{Kind: KindResize, TS: 1_700_000_000_500, Data: []byte(`{"cols":120,"rows":40}`)},
	{Kind: KindInput, TS: 1_700_000_000_600, Data: []byte("exit\r")},
	{Kind: KindOutput, TS: 1_700_000_001_500, Data: []byte("done\r\n")},
}

func buildFixture(t *testing.T) []byte {
	t.Helper()
	writer := NewPayloadWriter(Meta{Title: "build", Host: "web-1", StartedAt: 1_700_000_000_000, EndedAt: 1_700_000_002_000})
	for _, chunk := range fixtureChunks {
		if err := writer.Add(chunk.Kind, chunk.TS, chunk.Data); err != nil {
			t.Fatal(err)
		}
	}
	compressed, err := writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	return compressed
}

func TestPayloadDropsInputAndKeepsOutputAndResize(t *testing.T) {
	meta, records, err := Decode(buildFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Cols != 100 || meta.Rows != 30 || meta.Title != "build" || meta.Host != "web-1" {
		t.Fatalf("meta = %+v", meta)
	}
	if len(records) != 4 {
		t.Fatalf("records = %d, want 4 (input dropped)", len(records))
	}
	for _, record := range records {
		if record.Kind == KindInput || bytes.Contains(record.Data, []byte("hunter2")) {
			t.Fatalf("input leaked into the payload: %+v", record)
		}
	}
	if string(records[1].Data) != "hello \x1b[31mworld\x1b[0m\r\n" || records[1].TS != 1_700_000_000_200 {
		t.Fatalf("output record = %+v", records[1])
	}
}

func TestEncryptRoundTripAndWrongKey(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	compressed := buildFixture(t)
	envelope, err := Encrypt(key, compressed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(envelope, []byte("world")) {
		t.Fatal("envelope carries plaintext")
	}
	opened, err := Open(key, envelope)
	if err != nil || !bytes.Equal(opened, compressed) {
		t.Fatalf("round trip failed: %v", err)
	}
	other, _ := NewKey()
	if _, err := Open(other, envelope); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong key err = %v", err)
	}
	tampered := append([]byte(nil), envelope...)
	tampered[len(tampered)-1] ^= 1
	if _, err := Open(key, tampered); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered err = %v", err)
	}
	decoded, err := DecodeKey(EncodeKey(key))
	if err != nil || !bytes.Equal(decoded, key) {
		t.Fatal("key encoding round trip failed")
	}
	if _, err := DecodeKey("short"); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestPayloadWriterRejectsOversize(t *testing.T) {
	writer := NewPayloadWriter(Meta{StartedAt: 1})
	// Random bytes do not compress, so 1 MiB chunks overrun the cap well within 64 chunks.
	random := make([]byte, 1<<20)
	var err error
	for i := 0; i < 64 && err == nil; i++ {
		if _, readErr := rand.Read(random); readErr != nil {
			t.Fatal(readErr)
		}
		err = writer.Add(KindOutput, int64(i), random)
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize err = %v, want ErrTooLarge", err)
	}
	if _, err := writer.Close(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("close after oversize err = %v", err)
	}
}

func TestDecodeRejectsMalformed(t *testing.T) {
	if _, _, err := Decode([]byte("not gzip")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestCrossLanguageVector(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, KeyBytes)
	nonce, _ := hex.DecodeString("000102030405060708090a0b")
	plaintext := []byte("nexterm transcript share vector")
	envelope, err := Seal(key, nonce, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	fixtureNonce, _ := hex.DecodeString("0b0a09080706050403020100")
	path := filepath.FromSlash(vectorPath)
	if *updateVector {
		fixtureEnvelope, err := Seal(key, fixtureNonce, buildFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		meta, records, err := Decode(buildFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		file := vectorFile{
			AAD: AAD, Key: EncodeKey(key), Nonce: hex.EncodeToString(nonce),
			Plaintext: hex.EncodeToString(plaintext), Envelope: hex.EncodeToString(envelope),
			Fixture: vectorFixture{Envelope: base64.StdEncoding.EncodeToString(fixtureEnvelope), Meta: meta},
		}
		for _, record := range records {
			file.Fixture.Records = append(file.Fixture.Records, vectorRecord{Kind: record.Kind, TS: record.TS, Data: base64.StdEncoding.EncodeToString(record.Data)})
		}
		encoded, err := json.MarshalIndent(file, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read vector (regenerate with -update-transcriptshare-vector): %v", err)
	}
	var file vectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.AAD != AAD || file.Envelope != hex.EncodeToString(envelope) {
		t.Fatal("envelope does not match the shared vector")
	}
	fixtureEnvelope, err := base64.StdEncoding.DecodeString(file.Fixture.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := Open(key, fixtureEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	meta, records, err := Decode(compressed)
	if err != nil {
		t.Fatal(err)
	}
	if meta != file.Fixture.Meta || len(records) != len(file.Fixture.Records) {
		t.Fatalf("fixture meta/records mismatch: %+v %d", meta, len(records))
	}
	for i, record := range records {
		want := file.Fixture.Records[i]
		if record.Kind != want.Kind || record.TS != want.TS || base64.StdEncoding.EncodeToString(record.Data) != want.Data {
			t.Fatalf("fixture record %d = %+v, want %+v", i, record, want)
		}
	}
}
