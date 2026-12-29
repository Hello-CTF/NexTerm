package supervisor

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// ProtocolVersion is the only protocol a helper and its clients speak. Version
// 3 folded every capability earlier versions negotiated per feature (exec,
// metadata, compressed replay and output, runtime metadata, activity,
// create-then-attach, windowed input and output credit) into the baseline.
// Helpers of different versions listen on different endpoints, so a version 3
// helper never sees the sessions of an older one.
const ProtocolVersion = 3

const (
	maxFramePayload = 256 * 1024
	outputChunkSize = 32 * 1024
)

type frameType byte

const (
	frameHello frameType = 1 + iota
	frameHelloAck
	frameError
	frameCreate
	frameCreated
	frameList
	frameListed
	frameAttach
	frameAttached
	frameInput
	frameInputAck
	frameResize
	frameOK
	frameKill
	frameGetVersions
	frameVersions
	frameSetVersions
	frameDetach
	frameOutput
	frameExit
	frameFatal
	frameKillSession
	frameExecOutput
	frameRename
	frameRenamed
	frameReplayGzip
	// frameCredit carries the client's cumulative count of retired output
	// bytes (8-byte big-endian). It has no reply.
	frameCredit
	// frameOutputZstd is a live output chunk compressed per frame; see
	// output_zstd.go. Only sent to clients that asked for compressed output.
	frameOutputZstd
	// frameHistoryGap tells an attached client that the output between two
	// offsets (8-byte big-endian each) was dropped by the history limit
	// before it was streamed; the stream continues at the second offset.
	frameHistoryGap
	// frameReadHistory asks for recorded output without attaching
	// (readHistoryMsg); frameHistory answers with historyPayload.
	frameReadHistory
	frameHistory
	// frameState pushes an attached session's attention state (stateMsg)
	// after it changes, with the events since the previous push. The
	// attach reply carries the state at attach time.
	frameState
)

// Frames added after frameState carry explicit values so concurrent
// additions cannot shift each other.
const (
	// frameSetStateRules replaces the state rules of the connection's rule
	// owner (helloMsg.StateRulesOwner) with a StateRuleSet; the helper
	// persists and applies it and answers frameOK. It needs no attach.
	frameSetStateRules frameType = 33
	// frameStateSeen tells the helper that the attached client showed the
	// session's needs_me or just_finished state to its user (stateSeenMsg);
	// the helper answers frameOK and pushes the seen state to every client.
	frameStateSeen frameType = 34
	// frameSize pushes an attached session's terminal size (sizeMsg) after
	// another client resized it. Only connections whose hello set SizePush
	// receive it; an older peer neither asks for nor sends it.
	frameSize frameType = 35
	// frameKeepalive tells the helper that the client of a connection is
	// still there. It has no payload and no reply. A client sends it only to
	// a helper whose hello acknowledgement set KeepaliveMS.
	frameKeepalive frameType = 36
	// frameMetadata pushes an attached session's canonical title metadata
	// (metadataMsg) after it changes. Only connections whose hello set
	// MetadataPush receive it; an older peer neither asks for nor sends it.
	frameMetadata frameType = 37
)

// keepaliveTimeout is how long a helper waits for the next frame on a
// connection whose client promised keepalives before it drops the
// connection. A client whose SSH connection died without a close (a network
// change, a sleeping laptop, a NAT that forgot the flow) cannot say goodbye,
// and the target's sshd keeps the dead session and its bridge process until
// TCP gives up hours later; dropping the connection detaches the attachment
// and ends the bridge. A variable so tests can shorten it.
var keepaliveTimeout = 30 * time.Minute

// keepaliveInterval is how often a client sends frameKeepalive to a helper
// that drops silent connections after timeout.
func keepaliveInterval(timeout time.Duration) time.Duration {
	return max(timeout/6, 10*time.Millisecond)
}

// Every connection uses windowed input and credited output. The client may keep
// several frameInput frames in flight; the server acknowledges each one in
// order with an inputAckMsg that may carry an error, and delays the
// acknowledgement while the session's input queue is full instead of rejecting
// the frame. The server pauses streaming the recording once
// outputCreditWindow bytes are unretired; the client returns credit with
// frameCredit as its consumer reads.
const (
	// inputWindowBytes and inputWindowFrames bound the unacknowledged input a
	// client may have in flight; the server tolerates a small multiple of it.
	inputWindowBytes  = 1 << 20
	inputWindowFrames = 256
	// outputCreditWindow is the most unretired output the server streams ahead.
	outputCreditWindow = 4 << 20
	// outputCreditStep is how much the client retires before returning credit.
	outputCreditStep = outputCreditWindow / 8
)

const (
	serverInputMaxFrames = 4 * inputWindowFrames
	serverInputMaxBytes  = 4 * inputWindowBytes
)

// Exec output stream discriminators, the first byte of a frameExecOutput
// payload.
const (
	streamStdout byte = 1
	streamStderr byte = 2
)

type helloMsg struct {
	Version     int    `json:"version"`
	StateDigest string `json:"state_digest,omitempty"`
	// StateRulesOwner is the opaque key of the state rule owner the client
	// acts for. Sessions the connection creates are evaluated with that
	// owner's rules, and frameSetStateRules replaces them. Empty means no
	// rules: such sessions use none.
	StateRulesOwner string `json:"state_rules_owner,omitempty"`
	// CompressOutput is a client preference, not a capability: remote clients
	// ask for gzip replay batches and per-frame zstd live output, local clients
	// keep raw frames to save CPU.
	CompressOutput bool `json:"compress_output,omitempty"`
	// SizePush is sent by a client only: it understands frameSize. An older
	// helper ignores it and pushes nothing.
	SizePush bool `json:"size_push,omitempty"`
	// MetadataPush is sent by a client only: it understands frameMetadata.
	// An older helper ignores it and pushes nothing.
	MetadataPush bool `json:"metadata_push,omitempty"`
	// Keepalive is sent by a client only: it sends frameKeepalive on every
	// connection it keeps open when the helper's acknowledgement sets
	// KeepaliveMS. Only then does the helper drop the connection after
	// KeepaliveMS without a frame; an older peer neither asks nor drops.
	Keepalive bool `json:"keepalive,omitempty"`
	// KeepaliveMS is sent by the helper only: it accepts frameKeepalive and
	// drops a connection whose client set Keepalive after this many
	// milliseconds without a frame.
	KeepaliveMS int64 `json:"keepalive_ms,omitempty"`
	// Generation, Runtime and Activity are sent by the helper in its
	// acknowledgement. Generation identifies the helper process.
	Generation string `json:"generation,omitempty"`
	// Runtime is absent only when the helper could not hash its executable.
	Runtime  *RuntimeMetadata  `json:"runtime,omitempty"`
	Activity *ActivitySnapshot `json:"activity,omitempty"`
	// StartEnv is the SHELL and PATH digest the helper inherited when it started. It is additive: an
	// older helper omits it and a client ignores an absent or unknown field.
	StartEnv *StartEnv `json:"start_env,omitempty"`
	// SpawnedBy records who started the helper; additive like StartEnv.
	SpawnedBy string `json:"spawned_by,omitempty"`
	// ReplaceLegacy is sent by a client only: the consent token of a
	// same-protocol helper of an older build the user agreed to end. A device
	// bridge intercepts it and replaces that helper (ReplaceStaleHelperFrame);
	// a helper ignores it.
	ReplaceLegacy string `json:"replace_legacy,omitempty"`
	// StateRules is sent by the helper only, and is required in its
	// acknowledgement: the revision of the hello's rule owner's state rules
	// (empty for none or no owner).
	StateRules *stateRulesAck `json:"state_rules,omitempty"`
}

type createMsg struct {
	ID      string   `json:"id,omitempty"`
	Attempt string   `json:"attempt,omitempty"`
	Command []string `json:"command,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Env     []string `json:"env,omitempty"`
	Cols    uint32   `json:"cols,omitempty"`
	Rows    uint32   `json:"rows,omitempty"`
	// HistoryLimit bounds the session's recorded output; zero uses the
	// helper default.
	HistoryLimit uint64 `json:"history_limit,omitempty"`
	// Pty is nil or true for a PTY session; false requests a one-shot non-PTY
	// exec session.
	Pty *bool `json:"pty,omitempty"`
}

type attachMsg struct {
	ID                string `json:"id"`
	ExpectCreatedAt   int64  `json:"expect_created_at_unix_nano,omitempty"`
	ExpectIncarnation string `json:"expect_incarnation,omitempty"`
	// ExpectGeneration, when set, rejects the attach with
	// codeGenerationMismatch unless this helper process is the one the client
	// observed the session in.
	ExpectGeneration string `json:"expect_generation,omitempty"`
	// Offset is the absolute byte offset of the recording the client has
	// consumed; the server seeks there and resumes. An offset that was
	// dropped by the history limit resumes after the history base and the
	// reply reports truncated.
	Offset uint64 `json:"offset,omitempty"`
	// Tail requests a fresh open; see AttachOptions.
	Tail uint64 `json:"tail,omitempty"`
}

// attachedMsg answers frameAttach: the session info and where the stream
// starts.
type attachedMsg struct {
	Info
	Replay ReplayInfo `json:"replay"`
}

type readHistoryMsg struct {
	ID                string `json:"id"`
	ExpectCreatedAt   int64  `json:"expect_created_at_unix_nano"`
	ExpectIncarnation string `json:"expect_incarnation"`
	ExpectGeneration  string `json:"expect_generation,omitempty"`
	// Before is the exclusive end offset; at most MaxBytes before it are
	// returned.
	Before   uint64 `json:"before"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type killSessionMsg struct {
	ID                string `json:"id"`
	Attempt           string `json:"attempt,omitempty"`
	ExpectCreatedAt   int64  `json:"expect_created_at_unix_nano,omitempty"`
	ExpectIncarnation string `json:"expect_incarnation,omitempty"`
}

// resizeMsg and every frameInput carry the helper generation and session
// incarnation the client attached to; the helper rejects a mismatch instead of
// applying the request to another process or session.
type resizeMsg struct {
	Cols              uint32 `json:"cols"`
	Rows              uint32 `json:"rows"`
	ExpectGeneration  string `json:"expect_generation"`
	ExpectIncarnation string `json:"expect_incarnation"`
}

// sizeMsg is the payload of frameSize.
type sizeMsg struct {
	ID   string `json:"id"`
	Cols uint32 `json:"cols"`
	Rows uint32 `json:"rows"`
}

// metadataMsg is the payload of frameMetadata.
type metadataMsg struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	MetadataRevision uint64 `json:"metadata_revision"`
	TitleChangedAt   int64  `json:"title_changed_at,omitempty"`
}

// stateMsg is the payload of frameState.
type stateMsg struct {
	ID    string       `json:"id"`
	State SessionState `json:"state"`
}

// stateSeenMsg is the payload of frameStateSeen. Since identifies the state
// the user saw; a state that has changed since is left unseen.
type stateSeenMsg struct {
	Since time.Time `json:"since"`
}

type versionsMsg struct {
	Event uint64 `json:"event"`
	Grid  uint64 `json:"grid"`
}

type inputAckMsg struct {
	Written int `json:"written"`
	// Error is set when the frame was rejected; the stream's later writes
	// surface it.
	Error *errorMsg `json:"error,omitempty"`
}

type errorMsg struct {
	Code             string `json:"code"`
	Message          string `json:"message"`
	ID               string `json:"id,omitempty"`
	Title            string `json:"title,omitempty"`
	MetadataRevision uint64 `json:"metadata_revision,omitempty"`
	TitleChangedAt   int64  `json:"title_changed_at,omitempty"`
	// Version accompanies codeVersionMismatch: the protocol the rejecting
	// helper speaks. Helpers before version 3 leave it empty. With
	// codeLegacyHelper it is the protocol of the inspected helper.
	Version int `json:"version,omitempty"`
	// Legacy accompanies codeLegacyHelper: the helper of an older build that
	// a consented replacement found changed.
	Legacy *legacyErrorWire `json:"legacy,omitempty"`
	// Stage, Stopped, Forced and RolledBack accompany codeReplaceFailed.
	Stage      string `json:"stage,omitempty"`
	Stopped    bool   `json:"stopped,omitempty"`
	Forced     bool   `json:"forced,omitempty"`
	RolledBack bool   `json:"rolled_back,omitempty"`
}

type exitMsg struct {
	Code   *int   `json:"code,omitempty"`
	Signal string `json:"signal,omitempty"`
}

const (
	codeInternal           = "internal"
	codeNotFound           = "not_found"
	codeAlreadyExists      = "already_exists"
	codeIdentity           = "identity"
	codeMetadataConflict   = "metadata_conflict"
	codeExited             = "exited"
	codeInvalidInput       = "invalid_input"
	codeUnavailable        = "unavailable"
	codeClosed             = "closed"
	codeProtocol           = "protocol"
	codeVersionMismatch    = "version_mismatch"
	codeLegacyHelper       = "legacy_helper_running"
	codeReplaceFailed      = "helper_replace_failed"
	codeStateMismatch      = "state_mismatch"
	codeGenerationMismatch = "generation_mismatch"
	// codeStateSeenUnsupported is only sent for a state_seen request.
	codeStateSeenUnsupported = "state_seen_unsupported"
	codeUnsupported          = "unsupported"
	codeLimit                = "limit"
)

func errorCode(err error) string {
	switch {
	case errors.Is(err, ErrLimit):
		return codeLimit
	case errors.Is(err, ErrNotFound):
		return codeNotFound
	case errors.Is(err, ErrAlreadyExists):
		return codeAlreadyExists
	case errors.Is(err, ErrIdentity):
		return codeIdentity
	case errors.Is(err, ErrMetadataConflict):
		return codeMetadataConflict
	case errors.Is(err, ErrExited):
		return codeExited
	case errors.Is(err, ErrInvalidInput):
		return codeInvalidInput
	case errors.Is(err, ErrUnavailable):
		return codeUnavailable
	case errors.Is(err, ErrClosed):
		return codeClosed
	case errors.Is(err, ErrProtocol):
		return codeProtocol
	case errors.Is(err, ErrStateMismatch):
		return codeStateMismatch
	case errors.Is(err, ErrGenerationMismatch):
		return codeGenerationMismatch
	case errors.Is(err, ErrStateSeenUnsupported):
		return codeStateSeenUnsupported
	case errors.Is(err, ErrUnsupported):
		return codeUnsupported
	default:
		return codeInternal
	}
}

type wireError struct {
	error
}

func (e *wireError) Unwrap() error {
	return e.error
}

func errorMessage(err error) errorMsg {
	msg := errorMsg{Code: errorCode(err), Message: err.Error()}
	var conflict *MetadataConflictError
	if errors.As(err, &conflict) {
		msg.ID = conflict.Current.ID
		msg.Title = conflict.Current.Title
		msg.MetadataRevision = conflict.Current.MetadataRevision
		msg.TitleChangedAt = conflict.Current.TitleChangedAt
	}
	return msg
}

func codedError(code, message string) error {
	sentinel := errorSentinel(code)
	if message == "" {
		return &wireError{sentinel}
	}
	return &wireError{fmt.Errorf("%w: %s", sentinel, message)}
}

func decodedError(msg errorMsg) error {
	if msg.Code == codeVersionMismatch {
		return &wireError{versionMismatchError(msg.Version, msg.Message)}
	}
	if msg.Code == codeLegacyHelper {
		return &wireError{decodedLegacyError(msg)}
	}
	if msg.Code == codeReplaceFailed {
		return &wireError{&HelperReplaceError{Stage: ReplaceStage(msg.Stage), Stopped: msg.Stopped, Forced: msg.Forced, RolledBack: msg.RolledBack, Cause: errors.New(msg.Message)}}
	}
	if msg.Code == codeMetadataConflict {
		return &wireError{&MetadataConflictError{
			Current: Info{ID: msg.ID, Title: msg.Title, MetadataRevision: msg.MetadataRevision, TitleChangedAt: msg.TitleChangedAt},
			message: msg.Message,
		}}
	}
	return codedError(msg.Code, msg.Message)
}

func errorSentinel(code string) error {
	switch code {
	case codeNotFound:
		return ErrNotFound
	case codeAlreadyExists:
		return ErrAlreadyExists
	case codeIdentity:
		return ErrIdentity
	case codeMetadataConflict:
		return ErrMetadataConflict
	case codeExited:
		return ErrExited
	case codeInvalidInput:
		return ErrInvalidInput
	case codeUnavailable:
		return ErrUnavailable
	case codeClosed:
		return ErrClosed
	case codeProtocol:
		return ErrProtocol
	case codeVersionMismatch:
		return ErrVersionMismatch
	case codeStateMismatch:
		return ErrStateMismatch
	case codeGenerationMismatch:
		return ErrGenerationMismatch
	case codeStateSeenUnsupported:
		return ErrStateSeenUnsupported
	case codeUnsupported:
		return ErrUnsupported
	case codeLimit:
		return ErrLimit
	default:
		return fmt.Errorf("%w: remote error %q", ErrUnavailable, code)
	}
}

func writeFrame(writer io.Writer, kind frameType, payload []byte) error {
	var frames frameWriter
	return frames.write(writer, kind, nil, payload)
}

// frameWriter assembles each frame in one reused buffer; its owner
// serializes the writes.
type frameWriter struct {
	buf []byte
}

// write sends one frame whose payload is prefix followed by payload.
func (w *frameWriter) write(writer io.Writer, kind frameType, prefix, payload []byte) error {
	length := len(prefix) + len(payload)
	if length > maxFramePayload {
		return fmt.Errorf("%w: frame payload of %d bytes exceeds limit", ErrProtocol, length)
	}
	if cap(w.buf) < 5+length {
		w.buf = make([]byte, 0, 5+length)
	}
	frame := binary.BigEndian.AppendUint32(w.buf[:0], uint32(length))
	frame = append(frame, byte(kind))
	frame = append(frame, prefix...)
	frame = append(frame, payload...)
	w.buf = frame
	for len(frame) > 0 {
		count, err := writer.Write(frame)
		if err != nil {
			return err
		}
		frame = frame[count:]
	}
	return nil
}

func readFrame(reader io.Reader) (frameType, []byte, error) {
	var frames frameReader
	return frames.read(reader)
}

// frameReader keeps the frame header buffer of one read loop, so reading a
// frame allocates only its payload.
type frameReader struct {
	header [5]byte
}

func (r *frameReader) read(reader io.Reader) (frameType, []byte, error) {
	if _, err := io.ReadFull(reader, r.header[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(r.header[:4])
	if length > maxFramePayload {
		return 0, nil, fmt.Errorf("%w: frame payload of %d bytes exceeds limit", ErrProtocol, length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return 0, nil, err
	}
	return frameType(r.header[4]), payload, nil
}

func marshalFrame(kind frameType, message any) ([]byte, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("%w: encode frame: %v", ErrProtocol, err)
	}
	return payload, nil
}

func unmarshalFrame(payload []byte, message any) error {
	if err := json.Unmarshal(payload, message); err != nil {
		return fmt.Errorf("%w: malformed frame payload: %v", ErrProtocol, err)
	}
	return nil
}

func outputPayload(seq uint64, data []byte) []byte {
	payload := make([]byte, 8+len(data))
	binary.BigEndian.PutUint64(payload, seq)
	copy(payload[8:], data)
	return payload
}

func parseOutput(payload []byte) (seq uint64, data []byte, err error) {
	if len(payload) < 8 {
		return 0, nil, fmt.Errorf("%w: output frame of %d bytes is too short", ErrProtocol, len(payload))
	}
	return binary.BigEndian.Uint64(payload), payload[8:], nil
}

// maxInputHeader bounds the expectation header of a frameInput payload: two
// length-prefixed IDs.
const maxInputHeader = 2 * (1 + 255)

// maxInputData is the most input one frame carries.
const maxInputData = maxFramePayload - maxInputHeader

// inputPayload prefixes input data with the helper generation and session
// incarnation it is meant for, each as a one-byte length and the ID bytes.
func inputPayload(generation, incarnation string, data []byte) ([]byte, error) {
	if len(generation) > 255 || len(incarnation) > 255 {
		return nil, fmt.Errorf("%w: input expectation is too long", ErrInvalidInput)
	}
	payload := make([]byte, 0, 2+len(generation)+len(incarnation)+len(data))
	payload = append(payload, byte(len(generation)))
	payload = append(payload, generation...)
	payload = append(payload, byte(len(incarnation)))
	payload = append(payload, incarnation...)
	return append(payload, data...), nil
}

func parseInput(payload []byte) (generation, incarnation string, data []byte, err error) {
	fields := [2]string{}
	for index := range fields {
		if len(payload) < 1 || len(payload) < 1+int(payload[0]) {
			return "", "", nil, fmt.Errorf("%w: truncated input frame header", ErrProtocol)
		}
		size := int(payload[0])
		fields[index] = string(payload[1 : 1+size])
		payload = payload[1+size:]
	}
	return fields[0], fields[1], payload, nil
}

func gapPayload(from, to uint64) []byte {
	payload := make([]byte, 16)
	binary.BigEndian.PutUint64(payload, from)
	binary.BigEndian.PutUint64(payload[8:], to)
	return payload
}

func parseGap(payload []byte) (from, to uint64, err error) {
	if len(payload) != 16 {
		return 0, 0, fmt.Errorf("%w: history gap frame of %d bytes", ErrProtocol, len(payload))
	}
	from, to = binary.BigEndian.Uint64(payload), binary.BigEndian.Uint64(payload[8:])
	if to < from {
		return 0, 0, fmt.Errorf("%w: history gap runs backwards", ErrProtocol)
	}
	return from, to, nil
}

// historyPayload is a four-byte header length, the JSON HistoryChunk and the
// raw bytes.
func historyPayload(chunk HistoryChunk) ([]byte, error) {
	header, err := json.Marshal(chunk)
	if err != nil {
		return nil, fmt.Errorf("%w: encode history: %v", ErrProtocol, err)
	}
	payload := make([]byte, 4, 4+len(header)+len(chunk.Data))
	binary.BigEndian.PutUint32(payload, uint32(len(header)))
	payload = append(payload, header...)
	return append(payload, chunk.Data...), nil
}

func parseHistory(payload []byte) (HistoryChunk, error) {
	if len(payload) < 4 || uint64(len(payload)-4) < uint64(binary.BigEndian.Uint32(payload)) {
		return HistoryChunk{}, fmt.Errorf("%w: truncated history frame", ErrProtocol)
	}
	size := binary.BigEndian.Uint32(payload)
	var chunk HistoryChunk
	if err := unmarshalFrame(payload[4:4+size], &chunk); err != nil {
		return HistoryChunk{}, err
	}
	chunk.Data = append([]byte(nil), payload[4+size:]...)
	if chunk.Start > chunk.End || chunk.End-chunk.Start != uint64(len(chunk.Data)) || (chunk.HistoryBase > chunk.Start && len(chunk.Data) > 0) || chunk.End > chunk.HistoryNext {
		return HistoryChunk{}, fmt.Errorf("%w: inconsistent history frame", ErrProtocol)
	}
	return chunk, nil
}

func execOutputPayload(stream byte, data []byte) []byte {
	payload := make([]byte, 1+len(data))
	payload[0] = stream
	copy(payload[1:], data)
	return payload
}

func parseExecOutput(payload []byte) (stream byte, data []byte, err error) {
	if len(payload) < 1 {
		return 0, nil, fmt.Errorf("%w: exec output frame is empty", ErrProtocol)
	}
	return payload[0], payload[1:], nil
}

// versionMismatchError turns a helper's version rejection into the error that
// says which side needs upgrading. helperVersion is zero when the helper is
// older than version 3 and did not report its version.
func versionMismatchError(helperVersion int, message string) error {
	if helperVersion > ProtocolVersion {
		return fmt.Errorf("%w: the supervisor helper speaks protocol %d but this client only speaks protocol %d; update this client (%s)", ErrClientUpgradeRequired, helperVersion, ProtocolVersion, message)
	}
	spoken := "an older protocol"
	if helperVersion > 0 {
		spoken = fmt.Sprintf("protocol %d", helperVersion)
	}
	return fmt.Errorf("%w: the supervisor helper speaks %s but this client requires protocol %d; sessions of the older helper stay with it until it is upgraded (%s)", ErrHelperUpgradeRequired, spoken, ProtocolVersion, message)
}
