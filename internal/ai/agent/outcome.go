package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/cloudwego/eino/adk"
)

const RunStatusSuperseded = "superseded"

const editResendJobWait = 5 * time.Second

// maxIterationsError ends a run at the user's step limit. It is a pause, not a
// failure: the history so far is kept and the user can continue the conversation.
type maxIterationsError struct{ limit int }

func (e *maxIterationsError) Error() string {
	return msg.Sprintf("Reached the maximum steps per answer (%d); this answer is paused", e.limit)
}

type messageTruncateStore interface {
	MsgTruncateAfter(ctx context.Context, conversationID, messageID string) error
}

func (r *Runner) EditResend(ctx context.Context, conversationID, messageID string) error {
	if r.store == nil {
		return msg.New("AI conversation store is not configured")
	}
	truncater, ok := r.store.(messageTruncateStore)
	if !ok {
		return msg.New("The AI conversation store does not support message truncation")
	}
	unlock := r.lockConversation(conversationID)
	defer unlock()
	rows, targetIndex, err := r.editTarget(ctx, conversationID, messageID)
	if err != nil {
		return err
	}
	affected, err := r.editAffectedRuns(ctx, conversationID, rows, targetIndex)
	if err != nil {
		return err
	}
	if err := r.cancelAndWaitJobs(ctx, conversationID, affected); err != nil {
		return err
	}
	var errs []error
	for _, run := range affected {
		if err := r.supersedeRun(ctx, run.ID); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if editResendTestHook != nil {
		editResendTestHook()
	}
	if err := truncater.MsgTruncateAfter(ctx, conversationID, messageID); err != nil {
		return err
	}
	r.config.Tools.ForgetScreenReads(conversationID)
	return nil
}

var editResendTestHook func()

func (r *Runner) editTarget(ctx context.Context, conversationID, messageID string) ([]store.MessageRow, int, error) {
	rows, err := r.store.MsgList(ctx, conversationID)
	if err != nil {
		return nil, 0, err
	}
	for index, row := range rows {
		if row.ID != messageID {
			continue
		}
		var persisted historyRow
		if json.Unmarshal([]byte(row.ContentJSON), &persisted) != nil {
			return nil, 0, msg.New("The message content is corrupted")
		}
		if persisted.Role != "user" {
			return nil, 0, msg.New("Only user messages can be edited")
		}
		return rows, index, nil
	}
	return nil, 0, msg.New("The message does not exist")
}

func (r *Runner) editAffectedRuns(ctx context.Context, conversationID string, rows []store.MessageRow, targetIndex int) ([]store.RunRow, error) {
	if r.runs == nil {
		return nil, nil
	}
	runs, err := r.runs.RunList(ctx, conversationID, 0)
	if err != nil {
		return nil, err
	}
	anchor := make(map[string]int, len(runs))
	for index, row := range rows {
		var persisted historyRow
		if json.Unmarshal([]byte(row.ContentJSON), &persisted) != nil || persisted.JobID == "" {
			continue
		}
		if _, ok := anchor[persisted.JobID]; !ok {
			anchor[persisted.JobID] = index
		}
	}
	affected := make([]store.RunRow, 0, len(runs))
	for _, run := range runs {
		// An unfinished run, such as one restored after a restart and still
		// waiting for confirmation, is replaced as well: a new message cannot
		// start while it stays open.
		if run.FinishedAt == nil && (run.Status == store.RunStatusRunning || run.Status == store.RunStatusInterrupted) {
			affected = append(affected, run)
			continue
		}
		if index, ok := anchor[run.ID]; ok {
			if index >= targetIndex {
				affected = append(affected, run)
			}
			continue
		}
		// Historical runs without an anchor message fall back to creation time
		if run.CreatedAt > rows[targetIndex].CreatedAt {
			affected = append(affected, run)
		}
	}
	return affected, nil
}

func (r *Runner) cancelAndWaitJobs(ctx context.Context, conversationID string, affected []store.RunRow) error {
	ids := make([]string, 0, len(affected))
	seen := make(map[string]struct{}, len(affected))
	for _, run := range affected {
		ids = append(ids, run.ID)
		seen[run.ID] = struct{}{}
	}
	r.mu.Lock()
	for id, current := range r.jobs {
		if current.args.ConversationID != conversationID {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		ids = append(ids, id)
	}
	r.mu.Unlock()
	var errs []error
	for _, id := range ids {
		if r.lookupJob(id) == nil {
			continue
		}
		if err := r.Cancel(id); err != nil && !errors.Is(err, ErrJobNotFound) {
			errs = append(errs, msg.Errorf("Cancel AI task %s: %w", id, err))
		}
	}
	deadline := time.Now().Add(editResendJobWait)
	for {
		pending := ""
		for _, id := range ids {
			if r.lookupJob(id) != nil {
				pending = id
				break
			}
		}
		if pending == "" {
			return errors.Join(errs...)
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, msg.Errorf("Failed to wait for AI task %s to stop: %w", pending, err))
			return errors.Join(errs...)
		}
		if time.Now().After(deadline) {
			errs = append(errs, msg.Errorf("Timed out waiting for AI task %s to stop", pending))
			return errors.Join(errs...)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *Runner) supersedeRun(ctx context.Context, runID string) error {
	fresh, err := r.runs.RunGet(ctx, runID)
	if err != nil {
		return msg.Errorf("Read AI run %s: %w", runID, err)
	}
	var errs []error
	if fresh.FinishedAt == nil {
		if err := r.runs.RunFinishUsage(ctx, runID, RunStatusSuperseded, fresh.Answer, "", fresh.Turns, fresh.TokensIn, fresh.TokensOut, fresh.CacheCreationTokens, fresh.LatencyMS); err != nil {
			errs = append(errs, msg.Errorf("AI run %s was marked as replaced: %w", runID, err))
		}
	} else {
		if err := r.runs.RunUpdateStatus(ctx, runID, RunStatusSuperseded); err != nil {
			errs = append(errs, msg.Errorf("Update status of AI run %s: %w", runID, err))
		}
	}
	if _, err := r.hitl.Cancel(runID); err != nil && !errors.Is(err, hitl.ErrRunNotFound) && !errors.Is(err, hitl.ErrRunFinished) {
		errs = append(errs, msg.Errorf("Finish the interaction state of AI task %s: %w", runID, err))
	}
	if err := r.runs.HitlRunDelete(ctx, runID); err != nil {
		errs = append(errs, msg.Errorf("Clean up interaction records of AI task %s: %w", runID, err))
	}
	if deleter, ok := r.checkpoints.(adk.CheckPointDeleter); ok {
		if err := deleter.Delete(context.Background(), runID); err != nil {
			errs = append(errs, msg.Errorf("Clean up checkpoints of AI task %s: %w", runID, err))
		}
	}
	return errors.Join(errs...)
}
