// Package helperbundle carries the standalone SSH helpers inside the mobile apps. Desktop and server packages ship
// them as files beside the executable; a mobile package cannot (an iOS bundle may not contain foreign executables,
// and Android has no files beside the app), so all of them travel as one compressed blob. The helpers are data for
// remote hosts: they are unpacked without an executable bit and never run on the phone.
//
// A bundle is a header line with the lengths of the two parts, a JSON index and one zstd stream with the helpers
// one after another, in index order. The stream is shared because the helpers have most of their content in common.
package helperbundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

var (
	// ErrMissing means the app was built without a bundle.
	ErrMissing = errors.New("the app contains no helper bundle")
	// ErrNotIncluded means the bundle holds no helper of that name.
	ErrNotIncluded = errors.New("helper is not in the bundle")
	// ErrCorrupt means the bundle or a helper in it does not match its recorded lengths or digests.
	ErrCorrupt = errors.New("helper bundle is damaged")
)

const (
	schemaVersion = 1
	// windowSize bounds the memory of the decoder. Helpers of one architecture are neighbours, so a larger window
	// saves only about 2%.
	windowSize    = 8 << 20
	maxHelperSize = 64 << 20
	headerLength  = len("NEXTERM-HELPER-BUNDLE/1 0000000000 0000000000\n")
)

var headerPattern = regexp.MustCompile(`NEXTERM-HELPER-BUNDLE/1 (\d{10}) (\d{10})\n`)

// Names lists the helpers a complete bundle holds, in stream order: neighbours of one architecture compress best.
func Names() []string {
	return []string{
		"nexterm-helper-darwin-amd64",
		"nexterm-helper-linux-amd64",
		"nexterm-helper-windows-amd64.exe",
		"nexterm-helper-darwin-arm64",
		"nexterm-helper-linux-arm64",
		"nexterm-helper-windows-arm64.exe",
		"nexterm-helper-linux-armv7",
		"nexterm-helper-linux-loong64",
		"nexterm-helper-linux-riscv64",
	}
}

// Index describes the content of a bundle.
type Index struct {
	Schema  int      `json:"schema"`
	Version string   `json:"version"`
	Commit  string   `json:"commit"`
	Helpers []Helper `json:"helpers"`
}

// Helper is one binary of a bundle.
type Helper struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Bundle is a parsed bundle; its helpers are decompressed only when read.
type Bundle struct {
	Index   Index
	id      string
	payload string
}

// Write stores the helpers, given by name, as a complete bundle. The same input yields the same bytes.
func Write(w io.Writer, version, commit string, helpers map[string][]byte) error {
	index := Index{Schema: schemaVersion, Version: version, Commit: commit}
	var payload strings.Builder
	encoder, err := zstd.NewWriter(&payload, zstd.WithEncoderLevel(zstd.SpeedBestCompression),
		zstd.WithWindowSize(windowSize), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	for _, name := range Names() {
		content := helpers[name]
		if len(content) == 0 || len(content) > maxHelperSize {
			return fmt.Errorf("helper %s is missing, empty or too large", name)
		}
		index.Helpers = append(index.Helpers, Helper{Name: name, Size: int64(len(content)), SHA256: digest(content)})
		if _, err := encoder.Write(content); err != nil {
			return err
		}
	}
	if len(helpers) != len(index.Helpers) {
		return fmt.Errorf("got %d helpers, want exactly %s", len(helpers), strings.Join(Names(), ", "))
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	encoded, err := json.Marshal(index)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "NEXTERM-HELPER-BUNDLE/1 %010d %010d\n%s%s", len(encoded), payload.Len(), encoded, payload.String())
	return err
}

// Parse reads the index of a bundle.
func Parse(data string) (*Bundle, error) {
	if data == "" {
		return nil, ErrMissing
	}
	match := headerPattern.FindStringSubmatch(data[:min(len(data), headerLength)])
	if match == nil {
		return nil, fmt.Errorf("%w: no header", ErrCorrupt)
	}
	indexLength, _ := strconv.Atoi(match[1])
	payloadLength, _ := strconv.Atoi(match[2])
	if len(data) != headerLength+indexLength+payloadLength {
		return nil, fmt.Errorf("%w: %d bytes, the header declares %d", ErrCorrupt, len(data), headerLength+indexLength+payloadLength)
	}
	encoded := data[headerLength : headerLength+indexLength]
	bundle := &Bundle{id: digest([]byte(encoded))[:16], payload: data[headerLength+indexLength:]}
	if err := json.Unmarshal([]byte(encoded), &bundle.Index); err != nil {
		return nil, fmt.Errorf("%w: index: %v", ErrCorrupt, err)
	}
	if bundle.Index.Schema != schemaVersion {
		return nil, fmt.Errorf("%w: unsupported schema %d", ErrCorrupt, bundle.Index.Schema)
	}
	for _, helper := range bundle.Index.Helpers {
		if !slices.Contains(Names(), helper.Name) || helper.Size <= 0 || helper.Size > maxHelperSize {
			return nil, fmt.Errorf("%w: invalid index entry %q", ErrCorrupt, helper.Name)
		}
	}
	return bundle, nil
}

// Find returns the only bundle embedded in a binary.
func Find(binary []byte) (*Bundle, error) {
	matches := headerPattern.FindAllSubmatchIndex(binary, -1)
	if len(matches) == 0 {
		return nil, ErrMissing
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("%w: found %d bundles", ErrCorrupt, len(matches))
	}
	match := matches[0]
	indexLength, _ := strconv.Atoi(string(binary[match[2]:match[3]]))
	payloadLength, _ := strconv.Atoi(string(binary[match[4]:match[5]]))
	end := match[1] + indexLength + payloadLength
	if end > len(binary) {
		return nil, fmt.Errorf("%w: truncated", ErrCorrupt)
	}
	return Parse(string(binary[match[0]:end]))
}

// Verify decompresses every helper and checks that the bundle is complete and matches its index.
func (b *Bundle) Verify() error {
	var names []string
	for _, helper := range b.Index.Helpers {
		names = append(names, helper.Name)
	}
	if !slices.Equal(names, Names()) {
		return fmt.Errorf("%w: it holds %s, want %s", ErrCorrupt, strings.Join(names, ", "), strings.Join(Names(), ", "))
	}
	return b.read(func(Helper, []byte) bool { return true })
}

// helper returns the verified content of one helper.
func (b *Bundle) helper(name string) (content []byte, err error) {
	err = b.read(func(helper Helper, data []byte) bool {
		if helper.Name == name {
			content = data
		}
		return content == nil
	}, name)
	return content, err
}

// read decompresses the helpers in order and passes them to visit until it returns false. With only, the others
// are skipped without keeping or checking their content.
func (b *Bundle) read(visit func(Helper, []byte) bool, only ...string) error {
	decoder, err := zstd.NewReader(strings.NewReader(b.payload), zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(windowSize))
	if err != nil {
		return err
	}
	defer decoder.Close()
	for _, helper := range b.Index.Helpers {
		if len(only) > 0 && !slices.Contains(only, helper.Name) {
			if _, err := io.CopyN(io.Discard, decoder, helper.Size); err != nil {
				return fmt.Errorf("%w: %s: %v", ErrCorrupt, helper.Name, err)
			}
			continue
		}
		content := make([]byte, helper.Size)
		if _, err := io.ReadFull(decoder, content); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrCorrupt, helper.Name, err)
		}
		if actual := digest(content); actual != helper.SHA256 {
			return fmt.Errorf("%w: %s has SHA-256 %s, want %s", ErrCorrupt, helper.Name, actual, helper.SHA256)
		}
		if !visit(helper, content) {
			return nil
		}
	}
	return nil
}

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
