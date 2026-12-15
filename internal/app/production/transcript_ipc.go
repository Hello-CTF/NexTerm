package production

import (
	"context"
	"encoding/base64"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type transcriptSummaryDTO struct {
	ID             string `json:"id"`
	SessionID      string `json:"sessionId"`
	AssetID        string `json:"assetId"`
	AssetName      string `json:"assetName"`
	AssetKind      string `json:"assetKind"`
	TabTitle       string `json:"tabTitle,omitempty"`
	AssetDeleted   bool   `json:"assetDeleted"`
	StartedAt      int64  `json:"startedAt"`
	EndedAt        *int64 `json:"endedAt"`
	Bytes          int64  `json:"bytes"`
	StoredBytes    int64  `json:"storedBytes"`
	Chunks         int64  `json:"chunks"`
	Truncated      bool   `json:"truncated"`
	Active         bool   `json:"active"`
	SyncOptIn      bool   `json:"syncOptIn"`
	ContentOmitted bool   `json:"contentOmitted"`
	Starred        bool   `json:"starred"`
}

type transcriptListRequest struct {
	AssetID string `json:"assetId"`
	// StarredOnly lists every starred transcript of the asset instead of the most recent ones.
	StarredOnly bool `json:"starredOnly"`
}

type transcriptReadRequest struct {
	ID       string `json:"id"`
	AfterSeq int64  `json:"afterSeq"`
	MaxBytes int    `json:"maxBytes"`
}

type transcriptChunkDTO struct {
	Seq        int64  `json:"seq"`
	TabID      string `json:"tabId"`
	TS         int64  `json:"ts"`
	Kind       int    `json:"kind"`
	DataBase64 string `json:"dataBase64"`
}

type transcriptReadResult struct {
	Chunks     []transcriptChunkDTO `json:"chunks"`
	NextSeq    int64                `json:"nextSeq"`
	Done       bool                 `json:"done"`
	TotalBytes int64                `json:"totalBytes"`
}

// transcriptKeyframeDTO is a seek keyframe built while the transcript was
// recorded: State, written into a fresh terminal of Cols x Rows, rebuilds
// the replay after every chunk before NextSeq.
type transcriptKeyframeDTO struct {
	NextSeq int64  `json:"nextSeq"`
	TS      int64  `json:"ts"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	State   string `json:"state"`
}

type transcriptSearchRequest struct {
	ID    string `json:"id"`
	Query string `json:"query"`
}

type transcriptMatchDTO struct {
	Seq     int64  `json:"seq"`
	TS      int64  `json:"ts"`
	Preview string `json:"preview"`
}

// transcriptSearchResult reports matches plus whether the search stopped
// before the end of the transcript. TruncatedReason is "matches" when the
// match cap was reached and "scan_limit" when the scan budget ran out.
type transcriptSearchResult struct {
	Matches         []transcriptMatchDTO `json:"matches"`
	Truncated       bool                 `json:"truncated"`
	TruncatedReason string               `json:"truncatedReason,omitempty"`
}

type transcriptIDRequest struct {
	ID string `json:"id"`
}

type transcriptHostDTO struct {
	AssetID       string `json:"assetId"`
	AssetName     string `json:"assetName"`
	AssetKind     string `json:"assetKind"`
	AssetDeleted  bool   `json:"assetDeleted"`
	Transcripts   int64  `json:"transcripts"`
	LastStartedAt int64  `json:"lastStartedAt"`
}

func (s *terminalCommandService) registerTranscripts(dispatcher *ipc.Dispatcher) error {
	// archives tracks the running batch exports by the caller's task id, so transcript_export_archive_cancel can stop one,
	// also when the cancel arrives before the export started.
	archives := newFSTransferRegistry()
	archiveProgress := newTranscriptArchiveProgressRegistry()
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "transcript_hosts", func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]transcriptHostDTO, error) {
				rows, err := s.database.TranscriptHosts(ctx)
				if err != nil {
					return nil, err
				}
				result := make([]transcriptHostDTO, 0, len(rows))
				for _, row := range rows {
					result = append(result, transcriptHostDTO{
						AssetID:       row.AssetID,
						AssetName:     row.AssetName,
						AssetKind:     row.AssetKind,
						AssetDeleted:  row.AssetDeleted,
						Transcripts:   row.Transcripts,
						LastStartedAt: row.LastStartedAt,
					})
				}
				return result, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_list", func(ctx context.Context, _ *ipc.Call, input transcriptListRequest) ([]transcriptSummaryDTO, error) {
				if err := ensureTranscriptAssetID(input.AssetID); err != nil {
					return nil, err
				}
				var rows []store.TranscriptRow
				var err error
				if input.StarredOnly {
					rows, err = s.database.TranscriptListStarredByAsset(ctx, input.AssetID)
				} else {
					rows, err = s.database.TranscriptListByAsset(ctx, input.AssetID, 0)
				}
				if err != nil {
					return nil, err
				}
				assetDeleted := s.assetDeleted(ctx, input.AssetID)
				result := make([]transcriptSummaryDTO, 0, len(rows))
				for _, row := range rows {
					result = append(result, s.transcriptSummary(ctx, row, assetDeleted))
				}
				return result, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_keyframes", func(ctx context.Context, _ *ipc.Call, input transcriptIDRequest) ([]transcriptKeyframeDTO, error) {
				if err := store.EnsureID(input.ID); err != nil {
					return nil, err
				}
				frames, err := s.database.TranscriptKeyframes(ctx, input.ID)
				if err != nil {
					return nil, err
				}
				result := make([]transcriptKeyframeDTO, 0, len(frames))
				for _, frame := range frames {
					result = append(result, transcriptKeyframeDTO{NextSeq: frame.NextSeq, TS: frame.TS, Cols: frame.Cols, Rows: frame.Rows, State: frame.State})
				}
				return result, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_read", func(ctx context.Context, _ *ipc.Call, input transcriptReadRequest) (transcriptReadResult, error) {
				if err := store.EnsureID(input.ID); err != nil {
					return transcriptReadResult{}, err
				}
				row, err := s.database.TranscriptGet(ctx, input.ID)
				if err != nil {
					return transcriptReadResult{}, err
				}
				chunks, err := s.database.TranscriptChunks(ctx, input.ID, input.AfterSeq, input.MaxBytes)
				if err != nil {
					return transcriptReadResult{}, err
				}
				result := transcriptReadResult{
					Chunks:     make([]transcriptChunkDTO, 0, len(chunks)),
					NextSeq:    input.AfterSeq,
					TotalBytes: row.Bytes,
				}
				for _, chunk := range chunks {
					result.Chunks = append(result.Chunks, transcriptChunkDTO{
						Seq:        chunk.Seq,
						TabID:      chunk.TabID,
						TS:         chunk.TS,
						Kind:       chunk.Kind,
						DataBase64: base64.StdEncoding.EncodeToString(chunk.Data),
					})
					result.NextSeq = chunk.Seq + 1
				}
				result.Done = result.NextSeq >= row.Chunks
				return result, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_search", func(ctx context.Context, _ *ipc.Call, input transcriptSearchRequest) (transcriptSearchResult, error) {
				if err := store.EnsureID(input.ID); err != nil {
					return transcriptSearchResult{}, err
				}
				if input.Query == "" {
					return transcriptSearchResult{}, ipc.BadParam(errTranscriptEmptyQuery{})
				}
				if _, err := s.database.TranscriptGet(ctx, input.ID); err != nil {
					return transcriptSearchResult{}, err
				}
				found, err := s.database.TranscriptSearchLimited(ctx, input.ID, []byte(input.Query), 0, 0)
				if err != nil {
					return transcriptSearchResult{}, err
				}
				result := make([]transcriptMatchDTO, 0, len(found.Matches))
				for _, match := range found.Matches {
					result = append(result, transcriptMatchDTO{
						Seq:     match.Seq,
						TS:      match.TS,
						Preview: string(match.Preview),
					})
				}
				out := transcriptSearchResult{Matches: result, Truncated: found.Truncated()}
				switch {
				case found.MatchesFull:
					out.TruncatedReason = "matches"
				case found.ScanLimited:
					out.TruncatedReason = "scan_limit"
				}
				return out, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_export_cast", func(ctx context.Context, _ *ipc.Call, input transcriptExportCastRequest) (transcriptExportCastResult, error) {
				return s.exportTranscriptCast(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_export_text", func(ctx context.Context, _ *ipc.Call, input transcriptExportTextRequest) (transcriptExportTextResult, error) {
				return s.exportTranscriptText(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_export_archive", func(ctx context.Context, _ *ipc.Call, input transcriptExportArchiveRequest) (transcriptExportArchiveResult, error) {
				return s.runTranscriptArchive(ctx, archives, archiveProgress, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_export_archive_progress", func(ctx context.Context, _ *ipc.Call, input transcriptArchiveTaskRequest) (transcriptArchiveProgress, error) {
				if err := ensureTranscriptArchiveTaskID(input.TaskID); err != nil {
					return transcriptArchiveProgress{}, err
				}
				return archiveProgress.get(ctx, input.TaskID), nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_export_archive_cancel", func(ctx context.Context, _ *ipc.Call, input transcriptArchiveTaskRequest) (bool, error) {
				if err := ensureTranscriptArchiveTaskID(input.TaskID); err != nil {
					return false, err
				}
				return archives.cancel(ctx, input.TaskID, "")
			})
		},
		func() error {
			return ipc.Register(dispatcher, "transcript_delete", func(ctx context.Context, _ *ipc.Call, input transcriptIDRequest) (any, error) {
				if err := store.EnsureID(input.ID); err != nil {
					return nil, err
				}
				return nil, s.database.TranscriptDelete(ctx, input.ID)
			})
		},
	}
	registrations = append(registrations,
		func() error { return s.registerSearch(dispatcher) },
		func() error { return s.registerTranscriptCleanup(dispatcher) },
	)
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

type errTranscriptEmptyQuery struct{}

func (errTranscriptEmptyQuery) Error() string { return "transcript search query is empty" }

// Device session transcripts are recorded under the pseudo asset id device/<deviceId>, which is not an asset
// table record (see session_connect_device), so the ULID rule is applied to the embedded device id instead.
func ensureTranscriptAssetID(assetID string) error {
	if deviceID, ok := strings.CutPrefix(assetID, "device/"); ok {
		if !ids.Valid(deviceID) {
			return ipc.BadParam(msg.Errorf("ID has an invalid format"))
		}
		return nil
	}
	return store.EnsureID(assetID)
}

func (s *terminalCommandService) assetDeleted(ctx context.Context, assetID string) bool {
	// Device pseudo assets are not asset table records; a missing AssetGet row must not flag them as deleted.
	if strings.HasPrefix(assetID, "device/") {
		return false
	}
	row, err := s.database.AssetGet(ctx, assetID)
	if err != nil {
		return true
	}
	return row.DeletedAt != nil
}

func (s *terminalCommandService) transcriptSummary(ctx context.Context, row store.TranscriptRow, assetDeleted bool) transcriptSummaryDTO {
	active := s.transcriptActive(row)
	return transcriptSummaryDTO{
		ID:             row.ID,
		SessionID:      row.SessionID,
		AssetID:        row.AssetID,
		AssetName:      row.AssetName,
		AssetKind:      row.AssetKind,
		TabTitle:       row.TabTitle,
		AssetDeleted:   assetDeleted,
		StartedAt:      row.StartedAt,
		EndedAt:        row.EndedAt,
		Bytes:          row.Bytes,
		StoredBytes:    row.StoredBytes,
		Chunks:         row.Chunks,
		Truncated:      row.Truncated,
		Active:         active,
		SyncOptIn:      row.SyncOptIn,
		ContentOmitted: row.ContentOmitted,
		Starred:        row.Starred,
	}
}
