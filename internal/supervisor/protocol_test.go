package supervisor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	var buffer bytes.Buffer
	payload := []byte(`{"version":1}`)
	if err := writeFrame(&buffer, frameHello, payload); err != nil {
		t.Fatal(err)
	}
	kind, received, err := readFrame(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	if kind != frameHello || !bytes.Equal(received, payload) {
		t.Fatalf("round trip = %d, %q", kind, received)
	}
}

// The reused frame buffer and the split output payload keep the wire format:
// a 4-byte big-endian length, the kind, then the payload.
func TestFrameWriterWireFormat(t *testing.T) {
	var frames frameWriter
	var reader frameReader
	var wire bytes.Buffer
	big := bytes.Repeat([]byte("x"), 4096)
	if err := frames.write(&wire, frameOutput, []byte{0, 0, 0, 0, 0, 0, 0, 7}, big); err != nil {
		t.Fatal(err)
	}
	if err := frames.write(&wire, frameOutput, []byte{0, 0, 0, 0, 0, 0, 0x10, 0x07}, []byte("ab")); err != nil {
		t.Fatal(err)
	}
	if err := frames.write(&wire, frameKeepalive, nil, nil); err != nil {
		t.Fatal(err)
	}
	encoded := wire.Bytes()
	if want := append([]byte{0, 0, 0x10, 0x08, byte(frameOutput), 0, 0, 0, 0, 0, 0, 0, 7}, big...); !bytes.Equal(encoded[:len(want)], want) {
		t.Fatalf("first frame = % x", encoded[:13])
	}
	encoded = encoded[5+8+len(big):]
	if want := []byte{0, 0, 0, 10, byte(frameOutput), 0, 0, 0, 0, 0, 0, 0x10, 0x07, 'a', 'b', 0, 0, 0, 0, byte(frameKeepalive)}; !bytes.Equal(encoded, want) {
		t.Fatalf("later frames = % x, want % x", encoded, want)
	}

	var plain bytes.Buffer
	if err := writeFrame(&plain, frameOutput, outputPayload(4103, []byte("ab"))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain.Bytes(), encoded[:15]) {
		t.Fatalf("writeFrame = % x; want the frameWriter bytes % x", plain.Bytes(), encoded[:15])
	}
	for _, want := range []struct {
		kind frameType
		seq  uint64
		data []byte
	}{{frameOutput, 7, big}, {frameOutput, 4103, []byte("ab")}, {frameKeepalive, 0, nil}} {
		kind, payload, err := reader.read(&wire)
		if err != nil {
			t.Fatal(err)
		}
		if kind != want.kind {
			t.Fatalf("kind = %d, want %d", kind, want.kind)
		}
		if kind != frameOutput {
			if len(payload) != 0 {
				t.Fatalf("keepalive payload = % x", payload)
			}
			continue
		}
		seq, data, err := parseOutput(payload)
		if err != nil || seq != want.seq || !bytes.Equal(data, want.data) {
			t.Fatalf("output = %d, %d bytes, %v; want %d, %d bytes", seq, len(data), err, want.seq, len(want.data))
		}
	}
}

func TestReadFrameRejectsOversize(t *testing.T) {
	header := make([]byte, 5)
	binary.BigEndian.PutUint32(header, maxFramePayload+1)
	header[4] = byte(frameInput)
	_, _, err := readFrame(bytes.NewReader(header))
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("oversize read = %v, want ErrProtocol", err)
	}
}

func TestWriteFrameRejectsOversize(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeFrame(&buffer, frameInput, make([]byte, maxFramePayload+1)); !errors.Is(err, ErrProtocol) {
		t.Fatalf("oversize write = %v, want ErrProtocol", err)
	}
}

func TestUnmarshalFrameRejectsMalformed(t *testing.T) {
	var msg helloMsg
	if err := unmarshalFrame([]byte("{not-json"), &msg); !errors.Is(err, ErrProtocol) {
		t.Fatalf("malformed payload = %v, want ErrProtocol", err)
	}
}

func TestOutputPayloadRoundTrip(t *testing.T) {
	payload := outputPayload(42, []byte("data"))
	seq, data, err := parseOutput(payload)
	if err != nil {
		t.Fatal(err)
	}
	if seq != 42 || string(data) != "data" {
		t.Fatalf("parse = %d, %q", seq, data)
	}
	if _, _, err := parseOutput([]byte{1, 2, 3}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("short output frame = %v, want ErrProtocol", err)
	}
}

func TestExecOutputPayloadRoundTrip(t *testing.T) {
	payload := execOutputPayload(streamStderr, []byte("data"))
	stream, data, err := parseExecOutput(payload)
	if err != nil {
		t.Fatal(err)
	}
	if stream != streamStderr || string(data) != "data" {
		t.Fatalf("parse = %d, %q", stream, data)
	}
	if _, _, err := parseExecOutput(nil); !errors.Is(err, ErrProtocol) {
		t.Fatalf("empty exec output frame = %v, want ErrProtocol", err)
	}
}

func TestErrorCodeMapping(t *testing.T) {
	pairs := map[string]error{
		codeNotFound:         ErrNotFound,
		codeAlreadyExists:    ErrAlreadyExists,
		codeIdentity:         ErrIdentity,
		codeMetadataConflict: ErrMetadataConflict,
		codeExited:           ErrExited,
		codeInvalidInput:     ErrInvalidInput,
		codeUnavailable:      ErrUnavailable,
		codeClosed:           ErrClosed,
		codeProtocol:         ErrProtocol,
	}
	for code, sentinel := range pairs {
		if got := errorCode(sentinel); got != code {
			t.Fatalf("errorCode(%v) = %q, want %q", sentinel, got, code)
		}
		if !errors.Is(codedError(code, "detail"), sentinel) {
			t.Fatalf("codedError(%q) does not map to %v", code, sentinel)
		}
	}
	if got := errorCode(codedError(codeVersionMismatch, "v2")); got != codeProtocol {
		t.Fatalf("version mismatch maps to %q, want %q", got, codeProtocol)
	}
}

// A version rejection names the side that must upgrade. Helpers before
// protocol 3 report no version, which means the helper is the older side.
func TestVersionMismatchNamesTheSideToUpgrade(t *testing.T) {
	tests := []struct {
		name    string
		msg     errorMsg
		want    error
		wantNot error
	}{
		{"older helper without version", errorMsg{Code: codeVersionMismatch, Message: "protocol version 3 is not supported"}, ErrHelperUpgradeRequired, ErrClientUpgradeRequired},
		{"older helper with version", errorMsg{Code: codeVersionMismatch, Message: "older", Version: ProtocolVersion - 1}, ErrHelperUpgradeRequired, ErrClientUpgradeRequired},
		{"newer helper", errorMsg{Code: codeVersionMismatch, Message: "newer", Version: ProtocolVersion + 1}, ErrClientUpgradeRequired, ErrHelperUpgradeRequired},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := decodedError(test.msg)
			if !errors.Is(err, test.want) || errors.Is(err, test.wantNot) {
				t.Fatalf("decodedError = %v, want %v only", err, test.want)
			}
			if !errors.Is(err, ErrVersionMismatch) || !errors.Is(err, ErrProtocol) {
				t.Fatalf("decodedError = %v, want a protocol version mismatch", err)
			}
			if !strings.Contains(err.Error(), test.msg.Message) {
				t.Fatalf("decodedError = %v, lost the helper's message %q", err, test.msg.Message)
			}
		})
	}
}

func TestMetadataConflictErrorWireRoundTrip(t *testing.T) {
	original := &MetadataConflictError{Current: Info{ID: "session", Title: "current", MetadataRevision: 7}}
	msg := errorMessage(original)
	if msg.Code != codeMetadataConflict || msg.Title != "current" || msg.MetadataRevision != 7 {
		t.Fatalf("conflict message = %+v", msg)
	}
	err := decodedError(msg)
	var conflict *MetadataConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, ErrMetadataConflict) {
		t.Fatalf("decoded conflict = %v", err)
	}
	if conflict.Current.Title != "current" || conflict.Current.MetadataRevision != 7 {
		t.Fatalf("decoded current metadata = %+v", conflict.Current)
	}
}

// Frame numbers are wire values: helpers and clients of different builds
// must agree on every one. 33 is reserved for frameSetStateRules (B10).
func TestFrameNumbersArePinned(t *testing.T) {
	frames := []struct {
		frame frameType
		want  byte
	}{
		{frameHello, 1}, {frameHelloAck, 2}, {frameError, 3}, {frameCreate, 4}, {frameCreated, 5},
		{frameList, 6}, {frameListed, 7}, {frameAttach, 8}, {frameAttached, 9}, {frameInput, 10},
		{frameInputAck, 11}, {frameResize, 12}, {frameOK, 13}, {frameKill, 14}, {frameGetVersions, 15},
		{frameVersions, 16}, {frameSetVersions, 17}, {frameDetach, 18}, {frameOutput, 19}, {frameExit, 20},
		{frameFatal, 21}, {frameKillSession, 22}, {frameExecOutput, 23}, {frameRename, 24}, {frameRenamed, 25},
		{frameReplayGzip, 26}, {frameCredit, 27}, {frameOutputZstd, 28}, {frameHistoryGap, 29},
		{frameReadHistory, 30}, {frameHistory, 31}, {frameState, 32}, {frameSetStateRules, 33}, {frameStateSeen, 34},
		{frameSize, 35}, {frameKeepalive, 36}, {frameMetadata, 37},
	}
	for _, entry := range frames {
		if byte(entry.frame) != entry.want {
			t.Errorf("frame value %d, want %d", entry.frame, entry.want)
		}
	}
}
