package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/klauspost/compress/zstd"
)

const (
	transcriptStoredBlockKind = -1
	transcriptBlockMaxItems   = 256
	transcriptBlockMaxBytes   = 4 << 20
	transcriptBlockMaxDecoded = 96 << 20

	// transcriptBlockMaxHeader bounds the magic, item count, and per-item
	// varints on top of the payload bytes limited by transcriptBlockMaxDecoded.
	transcriptBlockMaxHeader = 4 + (transcriptBlockMaxItems+1)*5*binary.MaxVarintLen64
)

var transcriptBlockMagic = []byte("NXT1")

// EncodeAll and DecodeAll are safe for concurrent use and reuse their single
// codec state across all Ps, unlike a sync.Pool whose per-P slots miss under
// concurrent transcript flushes.
var (
	transcriptBlockEncoder, _ = zstd.NewWriter(nil, zstd.WithWindowSize(1<<20), zstd.WithEncoderConcurrency(1))
	transcriptBlockDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(transcriptBlockMaxDecoded+transcriptBlockMaxHeader))
)

func encodeTranscriptChunks(chunks []TranscriptChunkRow) ([]TranscriptChunkRow, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	ordered := append([]TranscriptChunkRow(nil), chunks...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seq < ordered[j].Seq })
	for index := 1; index < len(ordered); index++ {
		if ordered[index].Seq == ordered[index-1].Seq {
			return nil, badParam(fmt.Errorf("transcript chunk sequence numbers must be unique"))
		}
	}

	var blocks []TranscriptChunkRow
	for start := 0; start < len(ordered); {
		end := start + 1
		rawBytes := len(ordered[start].Data) + len(ordered[start].TabID)
		if rawBytes > transcriptBlockMaxDecoded {
			return nil, badParam(fmt.Errorf("transcript chunk exceeds the maximum decodable size"))
		}
		for end < len(ordered) && end-start < transcriptBlockMaxItems && rawBytes+len(ordered[end].Data)+len(ordered[end].TabID) <= transcriptBlockMaxBytes {
			rawBytes += len(ordered[end].Data) + len(ordered[end].TabID)
			end++
		}
		data, err := encodeTranscriptBlock(ordered[start:end])
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, TranscriptChunkRow{
			Seq: ordered[end-1].Seq, TS: ordered[end-1].TS, Kind: transcriptStoredBlockKind, Data: data,
		})
		start = end
	}
	return blocks, nil
}

func encodeTranscriptBlock(chunks []TranscriptChunkRow) ([]byte, error) {
	size := len(transcriptBlockMagic) + binary.MaxVarintLen64
	for _, chunk := range chunks {
		size += 5*binary.MaxVarintLen64 + len(chunk.TabID) + len(chunk.Data)
	}
	raw := make([]byte, 0, size)
	raw = append(raw, transcriptBlockMagic...)
	raw = binary.AppendUvarint(raw, uint64(len(chunks)))
	for _, chunk := range chunks {
		raw = binary.AppendVarint(raw, chunk.Seq)
		raw = binary.AppendVarint(raw, chunk.TS)
		raw = binary.AppendVarint(raw, int64(chunk.Kind))
		raw = binary.AppendUvarint(raw, uint64(len(chunk.TabID)))
		raw = append(raw, chunk.TabID...)
		raw = binary.AppendUvarint(raw, uint64(len(chunk.Data)))
		raw = append(raw, chunk.Data...)
	}
	return transcriptBlockEncoder.EncodeAll(raw, nil), nil
}

func decodeTranscriptBlock(stored TranscriptChunkRow) ([]TranscriptChunkRow, error) {
	if stored.Kind != transcriptStoredBlockKind {
		return nil, transcriptFormatError(nil)
	}
	raw, err := transcriptBlockDecoder.DecodeAll(stored.Data, nil)
	if err != nil {
		return nil, transcriptFormatError(err)
	}
	if len(raw) < len(transcriptBlockMagic) {
		return nil, transcriptFormatError(io.ErrUnexpectedEOF)
	}
	if !bytes.Equal(raw[:len(transcriptBlockMagic)], transcriptBlockMagic) {
		return nil, transcriptFormatError(nil)
	}
	rest := raw[len(transcriptBlockMagic):]
	count, n := binary.Uvarint(rest)
	if n <= 0 {
		return nil, transcriptFormatError(transcriptVarintError(n))
	}
	rest = rest[n:]
	if count == 0 || count > transcriptBlockMaxItems {
		return nil, transcriptFormatError(nil)
	}
	chunks := make([]TranscriptChunkRow, 0, int(count))
	decodedBytes := 0
	for index := 0; index < int(count); index++ {
		seq, n := binary.Varint(rest)
		if n <= 0 {
			return nil, transcriptFormatError(transcriptVarintError(n))
		}
		rest = rest[n:]
		ts, n := binary.Varint(rest)
		if n <= 0 {
			return nil, transcriptFormatError(transcriptVarintError(n))
		}
		rest = rest[n:]
		kind, n := binary.Varint(rest)
		if n <= 0 {
			return nil, transcriptFormatError(transcriptVarintError(n))
		}
		rest = rest[n:]
		tabLength, n := binary.Uvarint(rest)
		if n <= 0 {
			return nil, transcriptFormatError(transcriptVarintError(n))
		}
		rest = rest[n:]
		if tabLength > uint64(transcriptBlockMaxDecoded-decodedBytes) {
			return nil, transcriptFormatError(nil)
		}
		if tabLength > uint64(len(rest)) {
			return nil, transcriptFormatError(io.ErrUnexpectedEOF)
		}
		tab := rest[:int(tabLength)]
		rest = rest[int(tabLength):]
		decodedBytes += len(tab)
		dataLength, n := binary.Uvarint(rest)
		if n <= 0 {
			return nil, transcriptFormatError(transcriptVarintError(n))
		}
		rest = rest[n:]
		if dataLength > uint64(transcriptBlockMaxDecoded-decodedBytes) {
			return nil, transcriptFormatError(nil)
		}
		if dataLength > uint64(len(rest)) {
			return nil, transcriptFormatError(io.ErrUnexpectedEOF)
		}
		data := bytes.Clone(rest[:int(dataLength)])
		rest = rest[int(dataLength):]
		decodedBytes += len(data)
		if index > 0 && seq <= chunks[index-1].Seq {
			return nil, transcriptFormatError(fmt.Errorf("transcript chunk sequence is not increasing"))
		}
		chunks = append(chunks, TranscriptChunkRow{
			TranscriptID: stored.TranscriptID, Seq: seq, TabID: string(tab), TS: ts,
			Kind: int(kind), Data: data, OwnerID: stored.OwnerID,
		})
	}
	if chunks[len(chunks)-1].Seq != stored.Seq {
		return nil, transcriptFormatError(fmt.Errorf("transcript block sequence does not match its index"))
	}
	if len(rest) != 0 {
		return nil, transcriptFormatError(fmt.Errorf("transcript block has trailing data"))
	}
	return chunks, nil
}

func transcriptVarintError(n int) error {
	if n == 0 {
		return io.ErrUnexpectedEOF
	}
	return errors.New("binary: varint overflows a 64-bit integer")
}

// ErrTranscriptFormat marks a stored transcript block that cannot be decoded: a raw chunk written before
// compression, or damaged data.
var ErrTranscriptFormat = errors.New("transcript block format")

func transcriptFormatError(err error) error {
	message := msg.T("The session recording format is unsupported or the data is corrupted")
	if err == nil {
		return ipc.WrapError(ipc.CodeUnsupported, message, ErrTranscriptFormat)
	}
	return ipc.WrapError(ipc.CodeUnsupported, message, errors.Join(ErrTranscriptFormat, err))
}
