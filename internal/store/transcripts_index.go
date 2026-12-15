package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// transcriptBlockTS is one stored block's seq with its true maximum chunk
// timestamp.
type transcriptBlockTS struct {
	blockSeq int64
	maxTS    int64
}

// transcriptBlockMaxTimestamps computes the true maximum chunk timestamp
// per stored block for a batch of chunks, mirroring the encoder's block
// grouping (up to transcriptBlockMaxItems chunks or transcriptBlockMaxBytes
// raw bytes per block, in seq order).
func transcriptBlockMaxTimestamps(chunks []TranscriptChunkRow) []transcriptBlockTS {
	ordered := append([]TranscriptChunkRow(nil), chunks...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seq < ordered[j].Seq })
	blocks := make([]transcriptBlockTS, 0, (len(ordered)+transcriptBlockMaxItems-1)/transcriptBlockMaxItems)
	for start := 0; start < len(ordered); {
		end := start + 1
		maxTS := ordered[start].TS
		rawBytes := len(ordered[start].Data) + len(ordered[start].TabID)
		for end < len(ordered) && end-start < transcriptBlockMaxItems && rawBytes+len(ordered[end].Data)+len(ordered[end].TabID) <= transcriptBlockMaxBytes {
			rawBytes += len(ordered[end].Data) + len(ordered[end].TabID)
			if ordered[end].TS > maxTS {
				maxTS = ordered[end].TS
			}
			end++
		}
		blocks = append(blocks, transcriptBlockTS{blockSeq: ordered[end-1].Seq, maxTS: maxTS})
		start = end
	}
	return blocks
}

// decodeTranscriptBlockVerified decodes a stored block and verifies its
// stored timestamp matches its last chunk's timestamp; a mismatch means the
// row's timestamp metadata is corrupt and the block must not be trusted for
// time-indexed reads.
func decodeTranscriptBlockVerified(stored TranscriptChunkRow) ([]TranscriptChunkRow, error) {
	chunks, err := decodeTranscriptBlock(stored)
	if err != nil {
		return nil, err
	}
	if chunks[len(chunks)-1].TS != stored.TS {
		return nil, transcriptFormatError(fmt.Errorf("transcript block timestamp does not match its last chunk"))
	}
	return chunks, nil
}

// transcriptTSIndexStateUpsert records the index state after an append. Every
// append indexes the blocks it stores, so the index is always complete: a
// transcript's first append resets the state, and a later append keeps the
// existing row.
func (s *Store) transcriptTSIndexStateUpsert(ctx context.Context, tx *gorm.DB, transcriptID string, wasEmpty bool) error {
	state := &model.TranscriptTSIndex{
		TranscriptID:    transcriptID,
		VerifiedThrough: -1,
		Complete:        true,
		UpdatedAt:       ids.NowMS(),
		OwnerID:         ipc.OwnerID(ctx),
	}
	if wasEmpty {
		return tx.WithContext(ctx).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "transcript_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"complete", "updated_at", "owner_id", "verified_through"}),
		}).Create(state).Error
	}
	return tx.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "transcript_id"}},
		DoNothing: true,
	}).Create(state).Error
}

// transcriptTSIndexStateComplete marks the transcript's timestamp index
// complete after its content was fully (re)indexed; the verification
// watermark resets with the content generation and the rollback epoch
// increments, so a stale advance from before the replace is discarded
// instead of trusting rows no seek has checked.
func (s *Store) transcriptTSIndexStateComplete(ctx context.Context, tx *gorm.DB, transcriptID string) error {
	state := &model.TranscriptTSIndex{
		TranscriptID:    transcriptID,
		VerifiedThrough: -1,
		Revision:        0,
		Complete:        true,
		UpdatedAt:       ids.NowMS(),
		OwnerID:         ipc.OwnerID(ctx),
	}
	return tx.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "transcript_id"}},
		DoUpdates: clause.Set{
			{Column: clause.Column{Name: "complete"}, Value: true},
			{Column: clause.Column{Name: "updated_at"}, Value: ids.NowMS()},
			{Column: clause.Column{Name: "owner_id"}, Value: ipc.OwnerID(ctx)},
			{Column: clause.Column{Name: "verified_through"}, Value: -1},
			{Column: clause.Column{Name: "revision"}, Value: gorm.Expr("transcript_ts_index.revision + 1")},
		},
	}).Create(state).Error
}

// transcriptTSIndexState reads the transcript's index state in one
// snapshot-consistent round trip: the verification watermark and the
// rollback epoch the advance must compare against. found is false when no
// state row exists.
func (s *Store) transcriptTSIndexState(ctx context.Context, tx *gorm.DB, transcriptID string) (verified, revision int64, found bool, err error) {
	query := tx.WithContext(ctx).Model(&model.TranscriptTSIndex{}).
		Select("verified_through", "revision").
		Where("transcript_id = ?", transcriptID)
	if ownerID := ipc.OwnerID(ctx); ownerID != "" {
		query = query.Where("owner_id = ?", ownerID)
	}
	var state struct {
		VerifiedThrough int64
		Revision        int64
	}
	result := query.Scan(&state)
	if result.Error != nil {
		return 0, 0, false, dbError(result.Error)
	}
	if result.RowsAffected == 0 {
		return 0, 0, false, nil
	}
	return state.VerifiedThrough, state.Revision, true, nil
}

// transcriptTSIndexVerifiedThrough reads the seek-side verification
// watermark: blocks with seq <= watermark have had their decoded content
// verified against their index rows for the current content.
func (s *Store) transcriptTSIndexVerifiedThrough(ctx context.Context, tx *gorm.DB, transcriptID string) (int64, error) {
	verified, _, _, err := s.transcriptTSIndexState(ctx, tx, transcriptID)
	return verified, err
}

// transcriptTSIndexAdvanceVerifiedGen moves the verification watermark
// forward monotonically, guarded by the content generation and the
// rollback epoch the seek read in its snapshot: the advance runs in its
// own READ COMMITTED transaction so it sees the latest committed state,
// and it applies only while the transcript's current generation still
// matches and the epoch is unchanged — a replace that landed after the
// snapshot resets the watermark, and an early-seq append rolls it back
// (bumping the epoch); either way the stale advance is discarded (the
// caller reports the explicit retry state) instead of re-covering blocks
// the snapshot never verified. Another seek's legitimate forward advance
// leaves the epoch untouched and is honored, and an advance the watermark
// already covers is a no-op. A serialization or lock failure on the way
// is likewise an explicit retry, never an error page.
func (s *Store) transcriptTSIndexAdvanceVerifiedGen(ctx context.Context, transcriptID string, verified, gen, revision int64) (bool, error) {
	var currentGen, currentRevision int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.WithContext(ctx).Model(&model.TranscriptRow{}).
			Select("content_gen").
			Where("id = ?", transcriptID).
			Scan(&currentGen).Error; err != nil {
			return dbError(err)
		}
		if currentGen != gen {
			return nil
		}
		if err := tx.WithContext(ctx).Model(&model.TranscriptTSIndex{}).
			Select("revision").
			Where("transcript_id = ?", transcriptID).
			Scan(&currentRevision).Error; err != nil {
			return dbError(err)
		}
		if currentRevision != revision {
			return nil
		}
		result := tx.WithContext(ctx).Model(&model.TranscriptTSIndex{}).
			Where("transcript_id = ? AND (SELECT content_gen FROM transcript WHERE id = ?) = ? AND revision = ?", transcriptID, transcriptID, gen, revision).
			Updates(map[string]any{
				"verified_through": gorm.Expr("CASE WHEN verified_through < ? THEN ? ELSE verified_through END", verified, verified),
			})
		if result.Error != nil {
			return dbError(result.Error)
		}
		if result.RowsAffected == 0 {
			// MySQL and MariaDB count changed rows: the advance may have
			// been a no-op because the watermark already covered it. Re-read
			// the generation and the epoch to tell that apart from a
			// concurrent replace or rollback.
			if err := tx.WithContext(ctx).Model(&model.TranscriptRow{}).
				Select("content_gen").
				Where("id = ?", transcriptID).
				Scan(&currentGen).Error; err != nil {
				return dbError(err)
			}
			if currentGen != gen {
				return nil
			}
			if err := tx.WithContext(ctx).Model(&model.TranscriptTSIndex{}).
				Select("revision").
				Where("transcript_id = ?", transcriptID).
				Scan(&currentRevision).Error; err != nil {
				return dbError(err)
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		if isBusyErr(err) {
			return false, nil
		}
		return false, err
	}
	return currentGen == gen && currentRevision == revision, nil
}

// transcriptContentGen reads the transcript's content generation, the
// stamp every timestamp-index row must carry to be trusted for the current
// content.
func (s *Store) transcriptContentGen(ctx context.Context, tx *gorm.DB, transcriptID string) (int64, error) {
	var gen int64
	result := tx.WithContext(ctx).Model(&model.TranscriptRow{}).
		Select("content_gen").
		Where("id = ?", transcriptID).
		Scan(&gen)
	if result.Error != nil {
		return 0, dbError(result.Error)
	}
	if result.RowsAffected == 0 {
		return 0, notFound(msg.T("Session recording"))
	}
	return gen, nil
}

// transcriptIndexedBlockAtLeast returns the seq of the first indexed block
// whose maximum chunk timestamp reaches atMS; a block whose maximum is
// below the target provably holds no qualifying chunk under any timestamp
// order, so this eliminates every earlier block from the seek. Only rows
// stamped with the transcript's current content generation are trusted: a
// row written for an older generation is stale (a replace rebuilt the
// content) and must never eliminate current content.
func (s *Store) transcriptIndexedBlockAtLeast(ctx context.Context, tx *gorm.DB, transcriptID string, atMS, gen int64) (int64, bool, error) {
	query := tx.WithContext(ctx).Model(&model.TranscriptChunkTS{}).
		Select("block_seq").
		Where("transcript_id = ? AND max_ts >= ? AND gen = ?", transcriptID, atMS, gen).
		Order("block_seq").
		Limit(1)
	if ownerID := ipc.OwnerID(ctx); ownerID != "" {
		query = query.Where("owner_id = ?", ownerID)
	}
	var blockSeq int64
	result := query.Scan(&blockSeq)
	if result.Error != nil {
		return 0, false, dbError(result.Error)
	}
	if result.RowsAffected == 0 {
		return 0, false, nil
	}
	return blockSeq, true, nil
}

// transcriptTSIndexUpsertCurrent writes one block's timestamp-index row
// stamped with the given content generation. The guarded repair only
// overwrites an existing row when the incoming generation is newer: an
// older generation's late row can never overwrite the current generation's
// row, and a stale row left by a replace is repaired by the next
// current-generation write instead of blocking it forever.
func (s *Store) transcriptTSIndexUpsertCurrent(ctx context.Context, tx *gorm.DB, transcriptID string, blockSeq, maxTS, gen int64, ownerID string) error {
	row := &model.TranscriptChunkTS{TranscriptID: transcriptID, BlockSeq: blockSeq, MaxTS: maxTS, Gen: gen, OwnerID: ownerID}
	if err := tx.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "transcript_id"}, {Name: "block_seq"}},
		DoNothing: true,
	}).Create(row).Error; err != nil {
		return dbError(err)
	}
	return tx.WithContext(ctx).Model(&model.TranscriptChunkTS{}).
		Where("transcript_id = ? AND block_seq = ? AND gen < ?", transcriptID, blockSeq, gen).
		Updates(map[string]any{"max_ts": maxTS, "gen": gen, "owner_id": ownerID}).Error
}
