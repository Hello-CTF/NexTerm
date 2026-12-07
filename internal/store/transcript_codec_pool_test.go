package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func codecChunks(tag string, count int) []TranscriptChunkRow {
	chunks := make([]TranscriptChunkRow, count)
	for index := range chunks {
		chunks[index] = TranscriptChunkRow{
			Seq: int64(index + 1), TS: int64(1000 + index), Kind: 1, TabID: "tab-" + tag,
			Data: []byte(fmt.Sprintf("%s line %d\r\n", tag, index)),
		}
	}
	return chunks
}

func TestTranscriptBlockEncodersAreReusedWithoutMixingData(t *testing.T) {
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := 0; round < 25; round++ {
				tag := fmt.Sprintf("w%d-r%d", worker, round)
				want := codecChunks(tag, 20)
				blocks, err := encodeTranscriptChunks(want)
				if err != nil || len(blocks) != 1 {
					t.Errorf("%s: encode = %d blocks, %v", tag, len(blocks), err)
					return
				}
				got, err := decodeTranscriptBlock(blocks[0])
				if err != nil {
					t.Error(err)
					return
				}
				if len(got) != len(want) {
					t.Errorf("%s: decoded %d chunks, want %d", tag, len(got), len(want))
					return
				}
				for index := range want {
					if got[index].Seq != want[index].Seq || !bytes.Equal(got[index].Data, want[index].Data) || got[index].TabID != want[index].TabID {
						t.Errorf("%s: chunk %d differs after a reused encoder: %+v", tag, index, got[index])
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
}

// Building a zstd encoder per block allocated over a megabyte each time; the shared EncodeAll encoder keeps a flush cheap.
func TestTranscriptBlockEncodingDoesNotAllocateAnEncoderPerBlock(t *testing.T) {
	chunks := codecChunks("alloc", 10)
	if _, err := encodeTranscriptBlock(chunks); err != nil {
		t.Fatal(err)
	}
	const rounds = 50
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for round := 0; round < rounds; round++ {
		if _, err := encodeTranscriptBlock(chunks); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)
	if perBlock := (after.TotalAlloc - before.TotalAlloc) / rounds; perBlock > 64<<10 {
		t.Fatalf("encoding a small block allocated %d bytes on average; the encoder must be reused", perBlock)
	}
}

// legacyTranscriptBlockPayload builds the pre-EncodeAll NXT1 wire payload with streaming varint writes.
func legacyTranscriptBlockPayload(t *testing.T, chunks []TranscriptChunkRow) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write(transcriptBlockMagic)
	var scratch [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(scratch[:], uint64(len(chunks)))
	buf.Write(scratch[:n])
	for _, chunk := range chunks {
		for _, v := range []int64{chunk.Seq, chunk.TS, int64(chunk.Kind)} {
			n := binary.PutVarint(scratch[:], v)
			buf.Write(scratch[:n])
		}
		n := binary.PutUvarint(scratch[:], uint64(len(chunk.TabID)))
		buf.Write(scratch[:n])
		buf.WriteString(chunk.TabID)
		n = binary.PutUvarint(scratch[:], uint64(len(chunk.Data)))
		buf.Write(scratch[:n])
		buf.Write(chunk.Data)
	}
	return buf.Bytes()
}

func TestTranscriptBlockWireFormatCompatibility(t *testing.T) {
	chunks := []TranscriptChunkRow{
		{Seq: 0, TS: 1700000000000, Kind: TranscriptChunkKindResize, TabID: "tab-a", Data: []byte(`{"cols":80,"rows":24}`)},
		{Seq: 7, TS: 1700000000001, Kind: TranscriptChunkKindOutput, TabID: "tab-a", Data: []byte("hello 世界\r\n")},
		{Seq: 300, TS: 1700000000002, Kind: TranscriptChunkKindInput, TabID: "tab-b", Data: nil},
	}
	wantRaw := legacyTranscriptBlockPayload(t, chunks)

	stored, err := encodeTranscriptBlock(chunks)
	if err != nil {
		t.Fatal(err)
	}
	streamReader, err := zstd.NewReader(bytes.NewReader(stored), zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	gotRaw, err := io.ReadAll(streamReader)
	streamReader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRaw, wantRaw) {
		t.Fatalf("NXT1 wire payload changed:\ngot  %x\nwant %x", gotRaw, wantRaw)
	}

	var legacyCompressed bytes.Buffer
	legacyWriter, err := zstd.NewWriter(&legacyCompressed, zstd.WithWindowSize(1<<20), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyWriter.Write(wantRaw); err != nil {
		t.Fatal(err)
	}
	if err := legacyWriter.Close(); err != nil {
		t.Fatal(err)
	}
	legacyBlock := TranscriptChunkRow{
		TranscriptID: "tr-1", OwnerID: "owner-1", Seq: chunks[len(chunks)-1].Seq,
		Kind: transcriptStoredBlockKind, Data: legacyCompressed.Bytes(),
	}
	decoded, err := decodeTranscriptBlock(legacyBlock)
	if err != nil {
		t.Fatalf("decode legacy streaming block: %v", err)
	}
	if len(decoded) != len(chunks) {
		t.Fatalf("decoded %d chunks, want %d", len(decoded), len(chunks))
	}
	for i, want := range chunks {
		got := decoded[i]
		if got.TranscriptID != "tr-1" || got.OwnerID != "owner-1" || got.Seq != want.Seq || got.TS != want.TS ||
			got.Kind != want.Kind || got.TabID != want.TabID || !bytes.Equal(got.Data, want.Data) {
			t.Fatalf("chunk %d = %+v, want %+v", i, got, want)
		}
	}
}

func TestDecodeTranscriptBlockRejectsMalformedPayloads(t *testing.T) {
	compressRaw := func(raw []byte) []byte {
		return transcriptBlockEncoder.EncodeAll(raw, nil)
	}
	validRaw := legacyTranscriptBlockPayload(t, []TranscriptChunkRow{
		{Seq: 1, TS: 10, Kind: 0, TabID: "t", Data: []byte("a")},
		{Seq: 2, TS: 11, Kind: 0, TabID: "t", Data: []byte("b")},
	})
	oversizedTab := append([]byte(nil), transcriptBlockMagic...)
	oversizedTab = binary.AppendUvarint(oversizedTab, 1)
	oversizedTab = binary.AppendVarint(oversizedTab, 1)
	oversizedTab = binary.AppendVarint(oversizedTab, 10)
	oversizedTab = binary.AppendVarint(oversizedTab, 0)
	oversizedTab = binary.AppendUvarint(oversizedTab, uint64(transcriptBlockMaxDecoded+1))

	truncatedData := append([]byte(nil), transcriptBlockMagic...)
	truncatedData = binary.AppendUvarint(truncatedData, 1)
	truncatedData = binary.AppendVarint(truncatedData, 1)
	truncatedData = binary.AppendVarint(truncatedData, 10)
	truncatedData = binary.AppendVarint(truncatedData, 0)
	truncatedData = binary.AppendUvarint(truncatedData, 0)
	truncatedData = binary.AppendUvarint(truncatedData, 100)
	truncatedData = append(truncatedData, 'x')

	cases := map[string][]byte{
		"bad zstd":           []byte("not-zstd"),
		"short magic":        compressRaw([]byte("NX")),
		"bad magic":          compressRaw([]byte("BAD!\x01")),
		"zero count":         compressRaw(append([]byte("NXT1"), 0)),
		"too many items":     compressRaw(binary.AppendUvarint([]byte("NXT1"), transcriptBlockMaxItems+1)),
		"truncated varint":   compressRaw(append([]byte("NXT1"), 0x80)),
		"overflowing varint": compressRaw(append([]byte("NXT1"), 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f)),
		"oversized tab":      compressRaw(oversizedTab),
		"truncated data":     compressRaw(truncatedData),
		"trailing bytes":     compressRaw(append(append([]byte(nil), validRaw...), 0)),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := decodeTranscriptBlock(TranscriptChunkRow{Seq: 2, Kind: transcriptStoredBlockKind, Data: data})
			if !errors.Is(err, ErrTranscriptFormat) {
				t.Fatalf("err = %v, want ErrTranscriptFormat", err)
			}
		})
	}
}
