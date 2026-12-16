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
	"sync/atomic"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	// helmRequestBudget bounds the decompressed bytes one request reads across all of its releases.
	helmRequestBudget = 64 << 20
	// helmMaxObjectBytes bounds the storage object response; the API server stores objects of at most about 1.5 MiB.
	helmMaxObjectBytes = 8 << 20
	// helmMaxField bounds a field a summary keeps, such as the chart metadata.
	helmMaxField = 1 << 20
)

var (
	errHelmBudget  = ipc.NewError(ipc.CodeIO, msg.T("The Helm releases are too large to read at once; choose a namespace or a single release"))
	errHelmField   = ipc.NewError(ipc.CodeIO, msg.T("A field of the Helm release is too large"))
	errHelmNotJSON = ipc.NewError(ipc.CodeIO, msg.T("The Helm release is not in Helm's storage format"))
)

// helmBudget counts the decompressed bytes of one request.
type helmBudget struct{ left atomic.Int64 }

func newHelmBudget() *helmBudget {
	budget := &helmBudget{}
	budget.left.Store(helmRequestBudget)
	return budget
}

// budgetReader reads a decompressed release: at most helmMaxDecoded bytes of it, and no more than the request has
// left.
type budgetReader struct {
	reader io.Reader
	budget *helmBudget
	read   int64
}

func (r *budgetReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += int64(n)
	// The bytes past a limit are withheld, so a reader that stops early still sees the error.
	if r.read > helmMaxDecoded {
		return 0, errHelmTooLarge
	}
	if r.budget != nil && r.budget.left.Add(-int64(n)) < 0 {
		return 0, errHelmBudget
	}
	return n, err
}

// helmStream opens the JSON of a stored release: base64 of the gzip-compressed JSON, or of the plain JSON that old
// Helm versions wrote.
func helmStream(text string, budget *helmBudget) (io.Reader, func(), error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, nil, helmDecodeError(err)
	}
	if !bytes.HasPrefix(raw, gzipMagic) {
		return &budgetReader{reader: bytes.NewReader(raw), budget: budget}, func() {}, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, helmDecodeError(err)
	}
	return &budgetReader{reader: reader, budget: budget}, func() { _ = reader.Close() }, nil
}

// decodeHelmRelease reads a whole release; the decompressed size and the JSON nesting are bounded.
func decodeHelmRelease(text string, budget *helmBudget) (helmRecord, error) {
	stream, done, err := helmStream(text, budget)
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

// decodeHelmHead reads only the info and chart metadata of a release, streaming: the manifest, templates, files
// and values are skipped without being kept, and reading stops once both are found (Helm writes them first).
func decodeHelmHead(text string, budget *helmBudget) (helmHead, error) {
	stream, done, err := helmStream(text, budget)
	if err != nil {
		return helmHead{}, err
	}
	defer done()
	scan := &jsonScan{r: bufio.NewReaderSize(stream, 32<<10)}
	var head helmHead
	var haveInfo, haveChart bool
	first, err := scan.nonSpace()
	if err != nil {
		return helmHead{}, decodeFailure(err)
	}
	err = scan.object(first, func(key string, first byte) (bool, error) {
		switch key {
		case "info":
			haveInfo = true
			return haveChart, scan.object(first, func(key string, first byte) (bool, error) {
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
			return haveInfo, scan.object(first, func(key string, first byte) (bool, error) {
				if key != "metadata" {
					return false, scan.value(first, nil, 0)
				}
				// The rest of the chart is skipped unless the info was read already, so the walk stays in step.
				return haveInfo, scan.capture(first, &head.Chart)
			})
		default:
			return false, scan.value(first, nil, 0)
		}
	})
	if err != nil {
		return helmHead{}, decodeFailure(err)
	}
	return head, nil
}

// jsonScan walks JSON from a reader without keeping the values it skips.
type jsonScan struct {
	r     *bufio.Reader
	depth int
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
	inString, escaped := false, false
	b := first
	for {
		if out != nil {
			if out.Len() >= limit {
				return errHelmField
			}
			out.WriteByte(b)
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
					return nil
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
				return nil
			}
		case depth == 0:
			next, err := s.r.Peek(1)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if c := next[0]; c == ',' || c == '}' || c == ']' || c == ' ' || c == '\n' || c == '\r' || c == '\t' {
				return nil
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
	var buffer bytes.Buffer
	if err := s.value(first, &buffer, helmMaxField); err != nil {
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
