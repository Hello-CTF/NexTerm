package kube

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	// helmRequestBudget bounds the bytes one list or history request keeps from its releases' JSON: each row may
	// capture its share, at least helmRowMin and at most helmMaxField. What a row skips is bounded by helmMaxDecoded.
	helmRequestBudget = 64 << 20
	helmRowMin        = 64 << 10
	// helmHeadReserve is the part of a row's share the values may not take.
	helmHeadReserve = 16 << 10
	// helmMaxObjectBytes bounds the storage object response; the API server stores objects of at most about 1.5 MiB.
	helmMaxObjectBytes = 8 << 20
	// helmMaxField bounds a field a summary keeps, such as the chart metadata.
	helmMaxField = 1 << 20
)

var (
	errHelmField   = ipc.NewError(ipc.CodeIO, msg.T("A field of the Helm release is too large"))
	errHelmNotJSON = ipc.NewError(ipc.CodeIO, msg.T("The Helm release is not in Helm's storage format"))
)

// helmRowAllowance is the share of the request budget each of rows rows may capture. It depends only on the row
// count, so whether a row fits never depends on the order the rows are read in.
func helmRowAllowance(rows int) int {
	return min(max(helmRequestBudget/max(rows, 1), helmRowMin), helmMaxField)
}

// limitReader reads at most helmMaxDecoded decompressed bytes of a release.
type limitReader struct {
	reader io.Reader
	read   int64
}

func (r *limitReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += int64(n)
	// The bytes past the limit are withheld, so a reader that stops early still sees the error.
	if r.read > helmMaxDecoded {
		return 0, errHelmTooLarge
	}
	return n, err
}

// helmStream opens the JSON of a stored release: base64 of the gzip-compressed JSON, or of the plain JSON that old
// Helm versions wrote.
func helmStream(text string) (io.Reader, func(), error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, nil, helmDecodeError(err)
	}
	if !bytes.HasPrefix(raw, gzipMagic) {
		return &limitReader{reader: bytes.NewReader(raw)}, func() {}, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, helmDecodeError(err)
	}
	return &limitReader{reader: reader}, func() { _ = reader.Close() }, nil
}

// decodeHelmRelease reads a whole release; the decompressed size and the JSON nesting are bounded.
func decodeHelmRelease(text string) (helmRecord, error) {
	stream, done, err := helmStream(text)
	if err != nil {
		return helmRecord{}, err
	}
	defer done()
	raw, err := io.ReadAll(stream)
	if err != nil {
		return helmRecord{}, decodeFailure(err)
	}
	if !jsonDepthWithin(raw, helmMaxDepth) {
		return helmRecord{}, errHelmTooDeep
	}
	var record helmRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return helmRecord{}, helmDecodeError(err)
	}
	return record, nil
}

func decodeFailure(err error) error {
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		return err
	}
	return helmDecodeError(err)
}

// helmHead is what a list or history row needs of a release.
type helmHead struct {
	Info struct {
		LastDeployed string `json:"last_deployed"`
		Description  string `json:"description"`
		Status       string `json:"status"`
	}
	Chart struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		AppVersion string `json:"appVersion"`
	}
}

// decodeHelmHead reads only the info, the chart metadata and the user-supplied values of a release, streaming: the
// manifest, templates, files and chart values are skipped without being kept, and reading stops at the first other
// member after the info and the chart (Helm writes name, info, chart and config first). The values only serve to
// scrub the description and are dropped. What the walk keeps is bounded by allowance; values past it leave only the
// pattern scrub for the description.
func decodeHelmHead(text string, allowance int) (helmHead, error) {
	stream, done, err := helmStream(text)
	if err != nil {
		return helmHead{}, err
	}
	defer done()
	scan := &jsonScan{r: bufio.NewReaderSize(stream, 32<<10), allowance: allowance}
	var head helmHead
	var haveInfo, haveChart, haveConfig bool
	var config any
	configRead := false
	first, err := scan.nonSpace()
	if err != nil {
		return helmHead{}, decodeFailure(err)
	}
	err = scan.object(first, func(key string, first byte) (bool, error) {
		switch key {
		case "info":
			haveInfo = true
			return haveChart && haveConfig, scan.object(first, func(key string, first byte) (bool, error) {
				var target *string
				switch key {
				case "last_deployed":
					target = &head.Info.LastDeployed
				case "description":
					target = &head.Info.Description
				case "status":
					target = &head.Info.Status
				default:
					return false, scan.value(first, nil, 0)
				}
				return false, scan.capture(first, target)
			})
		case "chart":
			haveChart = true
			return haveInfo && haveConfig, scan.object(first, func(key string, first byte) (bool, error) {
				if key != "metadata" {
					return false, scan.value(first, nil, 0)
				}
				// The rest of the chart is skipped unless everything else was read already.
				return haveInfo && haveConfig, scan.capture(first, &head.Chart)
			})
		case "config":
			haveConfig = true
			// The values leave room for the info and the chart metadata, which may come after them.
			err := scan.captureWithin(first, &config, scan.allowance-helmHeadReserve)
			if errors.Is(err, errHelmField) {
				err = nil
			} else if err == nil {
				configRead = true
			}
			return haveInfo && haveChart, err
		default:
			// Helm leaves config out when the user supplied no values, so once the info and the chart are read any
			// other member, such as the manifest, ends the walk without being read.
			if haveInfo && haveChart {
				return true, nil
			}
			return false, scan.value(first, nil, 0)
		}
	})
	if err != nil {
		return helmHead{}, decodeFailure(err)
	}
	// Values too large to read leave only the pattern scrub for the description.
	hidden := map[string]bool{}
	if configRead {
		redactValues(config, hidden)
	}
	head.Info.Description = newScrubber(hidden)(head.Info.Description)
	return head, nil
}

// jsonScan walks JSON from a reader without keeping the values it skips.
type jsonScan struct {
	r     *bufio.Reader
	depth int
	// allowance is what captures may still keep, in bytes.
	allowance int
}

func (s *jsonScan) nonSpace() (byte, error) {
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return 0, err
		}
		if b != ' ' && b != '\n' && b != '\r' && b != '\t' {
			return b, nil
		}
	}
}

// value reads one JSON value starting at first, copying it into out when out is set (at most limit bytes).
func (s *jsonScan) value(first byte, out *bytes.Buffer, limit int) error {
	depth := 0
	inString, escaped, over := false, false, false
	// A value past the limit is read to its end, so the walk stays in step, and then reported.
	finish := func() error {
		if over {
			return errHelmField
		}
		return nil
	}
	b := first
	for {
		if out != nil {
			if out.Len() >= limit {
				over, out = true, nil
			} else {
				out.WriteByte(b)
			}
		}
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
				if depth == 0 {
					return finish()
				}
			}
		case b == '"':
			inString = true
		case b == '{' || b == '[':
			depth++
			if s.depth+depth > helmMaxDepth {
				return errHelmTooDeep
			}
		case b == '}' || b == ']':
			depth--
			if depth <= 0 {
				return finish()
			}
		case depth == 0:
			next, err := s.r.Peek(1)
			if errors.Is(err, io.EOF) {
				return finish()
			}
			if err != nil {
				return err
			}
			if c := next[0]; c == ',' || c == '}' || c == ']' || c == ' ' || c == '\n' || c == '\r' || c == '\t' {
				return finish()
			}
		}
		var err error
		if b, err = s.r.ReadByte(); err != nil {
			return err
		}
	}
}

// capture reads one value of at most helmMaxField bytes into target.
func (s *jsonScan) capture(first byte, target any) error {
	return s.captureWithin(first, target, s.allowance)
}

// captureWithin captures like capture, keeping at most limit bytes.
func (s *jsonScan) captureWithin(first byte, target any, limit int) error {
	var buffer bytes.Buffer
	err := s.value(first, &buffer, max(0, min(helmMaxField, s.allowance, limit)))
	s.allowance -= buffer.Len()
	if err != nil {
		return err
	}
	if err := json.Unmarshal(buffer.Bytes(), target); err != nil {
		return errHelmNotJSON
	}
	return nil
}

// object walks the members of an object starting at first; handle reads or skips each value and stops the walk by
// returning true.
func (s *jsonScan) object(first byte, handle func(key string, first byte) (bool, error)) error {
	if first == 'n' {
		return s.value(first, nil, 0)
	}
	if first != '{' {
		return errHelmNotJSON
	}
	s.depth++
	if s.depth > helmMaxDepth {
		return errHelmTooDeep
	}
	defer func() { s.depth-- }()
	for {
		b, err := s.nonSpace()
		if err != nil {
			return err
		}
		switch b {
		case '}':
			return nil
		case ',':
			continue
		case '"':
		default:
			return errHelmNotJSON
		}
		var key string
		if err := s.capture(b, &key); err != nil {
			return err
		}
		if b, err = s.nonSpace(); err != nil {
			return err
		}
		if b != ':' {
			return errHelmNotJSON
		}
		if b, err = s.nonSpace(); err != nil {
			return err
		}
		stop, err := handle(key, b)
		if err != nil || stop {
			return err
		}
	}
}
