package tools

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/fs/conditional"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func (r *Registry) prepareFile(ctx context.Context, jobID string, scope Scope, call Call) (*preparedChange, *Preview, error) {
	var args struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := decode(call.Args, &args); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(args.Path) == "" {
		return nil, nil, invalid("%s", msg.T("path cannot be empty"))
	}
	files, err := r.fileSystem(ctx, scope)
	if err != nil {
		return nil, nil, err
	}
	key := targetKey(scope, args.Path)
	registered, ok := r.state(jobID).readVersion(key)
	if !ok {
		return nil, nil, ErrReadRequired
	}
	// These are lookups: a timeout changes nothing.
	lookupCtx, cancel := context.WithTimeout(ctx, fileToolTimeout)
	defer cancel()
	change := &preparedChange{path: args.Path, key: key, version: registered}
	if !registered.Exists {
		exists, err := files.Exists(lookupCtx, args.Path)
		if err != nil {
			if timeout := toolTimeoutError(ctx, lookupCtx, call.Name, fileToolTimeout); timeout != nil {
				return nil, nil, timeout
			}
			return nil, nil, err
		}
		if exists {
			return nil, nil, ErrFileChanged
		}
		if call.Name == "edit_file" {
			return nil, nil, msg.New("Cannot edit a file that does not exist")
		}
		change.before = fileState{known: true, missing: true}
		change.after = args.Content
	} else {
		content, err := files.ReadFile(lookupCtx, args.Path, 2<<20)
		if err != nil {
			if timeout := toolTimeoutError(ctx, lookupCtx, call.Name, fileToolTimeout); timeout != nil {
				return nil, nil, timeout
			}
			return nil, nil, err
		}
		if versionOf(content) != registered {
			return nil, nil, ErrFileChanged
		}
		if !utf8.Valid(content) {
			return nil, nil, msg.New("Cannot overwrite a non-UTF-8 or binary file")
		}
		before := string(content)
		change.before = fileState{known: true, content: before}
		switch call.Name {
		case "write_file":
			change.after = args.Content
		case "edit_file":
			if args.OldString == "" || args.OldString == args.NewString {
				return nil, nil, invalid("%s", msg.T("old_string must be non-empty and different from new_string"))
			}
			count := strings.Count(before, args.OldString)
			if count == 0 || count > 1 && !args.ReplaceAll {
				return nil, nil, msg.Errorf("old_string matches %d places; exactly 1 is required, or enable replace_all", count)
			}
			change.replacements = count
			if args.ReplaceAll {
				change.after = strings.ReplaceAll(before, args.OldString, args.NewString)
			} else {
				change.after = strings.Replace(before, args.OldString, args.NewString, 1)
			}
		}
	}
	var preview *Preview
	if change.before.known && change.after != change.before.content && len(change.before.content) <= MaxDiffBytes && len(change.after) <= MaxDiffBytes && len(change.before.content)+len(change.after) <= MaxPreviewSize {
		kind := "modify"
		if change.before.missing {
			kind = "create"
		}
		preview = &Preview{Path: change.path, Before: change.before.content, After: change.after, Kind: kind}
	}
	return change, preview, nil
}

// fileWriteTimeout bounds the write phase of write_file and edit_file, after which the remote side is treated as hung.
// The content is at most a few MiB (edits read at most 2 MiB) and a write is a handful of round trips plus a sync and
// a rename, which a slow but working link or a busy network mount finishes well within it. It is twice
// fileToolTimeout because a write also waits for the remote sync and commit, and a write cut short mid-step reports an
// unknown outcome the model has to settle by reading the file again.
var fileWriteTimeout = 120 * time.Second

const (
	writeCreateSemantics  = "atomic_no_clobber_create"
	writeReplaceSemantics = "non_cas_overwrite"
)

func writeSemanticsForChange(change *preparedChange) string {
	if change.create {
		return writeCreateSemantics
	}
	return writeReplaceSemantics
}

func (r *Registry) writePrepared(ctx context.Context, jobID string, scope Scope, call Call, preparation *Preparation) Output {
	if preparation == nil || preparation.change == nil {
		if stored, ok := r.state(jobID).preparation(call.ID); ok {
			preparation = &Preparation{change: stored}
		}
	}
	if preparation == nil || preparation.change == nil {
		return Fail(msg.New("The pre-write diff was not prepared. Call the tool again."))
	}
	change := preparation.change
	files, err := r.fileSystem(ctx, scope)
	if err != nil {
		return Fail(err)
	}
	if _, ok := r.state(jobID).readVersion(change.key); !ok {
		return Fail(ErrReadRequired)
	}
	lookupCtx, cancelLookup := context.WithTimeout(ctx, fileToolTimeout)
	defer cancelLookup()
	exists, err := files.Exists(lookupCtx, change.path)
	if err != nil {
		if failure, timedOut := toolTimeout(ctx, lookupCtx, call.Name, fileToolTimeout); timedOut {
			return failure
		}
		return Fail(err)
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, fileWriteTimeout)
	defer cancelWrite()
	change.create = !change.version.Exists || !exists
	var writeErr error
	if change.create {
		if !change.version.Exists && exists {
			return Fail(ErrFileChanged)
		}
		writer, ok := any(files).(conditional.Writer)
		if !ok {
			return Fail(msg.Errorf("The current file service does not support safe conditional creation: %w", base.ErrUnsupported))
		}
		if err := ctx.Err(); err != nil {
			return Fail(err)
		}
		writeErr = writer.WriteFileVersion(writeCtx, change.path, []byte(change.after), false, conditional.Absent())
	} else {
		if err := ctx.Err(); err != nil {
			return Fail(err)
		}
		change.backup = r.deps.BackupBeforeOverwrite != nil && r.deps.BackupBeforeOverwrite(ctx, scope)
		writeErr = files.WriteFile(writeCtx, change.path, []byte(change.after), change.backup)
	}
	if writeErr != nil {
		if errors.Is(writeErr, base.ErrWriteOutcomeUnknown) {
			return r.unknownWriteOutcome(ctx, jobID, change, writeErr)
		}
		// An SFTP write that returns its context's error rather than an unknown outcome stopped before modifying the
		// file; other backends promise less, so the version is dropped and the next write re-reads the file.
		if failure, timedOut := toolTimeout(ctx, writeCtx, call.Name, fileWriteTimeout); timedOut {
			r.state(jobID).forgetRead(change.key)
			return failure
		}
		if errors.Is(writeErr, conditional.ErrVersionMismatch) {
			return Fail(ErrFileChanged)
		}
		if errors.Is(writeErr, conditional.ErrCommitIndeterminate) {
			return r.reconcileIndeterminateWrite(ctx, jobID, scope, call, change, writeErr)
		}
		return Fail(writeErr)
	}
	return r.completeWrite(ctx, jobID, scope, call, change, "committed")
}

// unknownWriteOutcome reports a write that stopped waiting during a mutating step. The remote side may still apply it,
// so it is neither a failure nor a cancellation, and reading the file back now could not settle it either, because the
// late step may still commit after the read. The read version is dropped, so the next write_file or edit_file of the
// path requires a fresh read_file.
func (r *Registry) unknownWriteOutcome(ctx context.Context, jobID string, change *preparedChange, writeErr error) Output {
	r.state(jobID).forgetRead(change.key)
	var result Output
	var unknown *base.WriteOutcomeUnknownError
	if ctx.Err() != nil || errors.As(writeErr, &unknown) && errors.Is(unknown.Reason, context.Canceled) {
		result = Fail(msg.Errorf("The result of writing %s is unknown: the run was canceled before the remote side answered the write step, so waiting stopped, but the step may still be running remotely; the file may or may not have been written or replaced. Use read_file to check its current content before deciding whether to retry", change.path))
	} else {
		result = Fail(msg.Errorf("The result of writing %s is unknown: the remote side did not answer the write step within %d s, so waiting stopped, but the step may still be running remotely; the file may or may not have been written or replaced. Use read_file to check its current content before deciding whether to retry", change.path, int(fileWriteTimeout/time.Second)))
	}
	result.OutcomeUnknown = true
	return result
}

func (r *Registry) reconcileIndeterminateWrite(ctx context.Context, jobID string, scope Scope, call Call, change *preparedChange, writeErr error) Output {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	files, err := r.fileSystem(readCtx, scope)
	if err != nil {
		return Fail(msg.Errorf("%w; failed to resolve the file service to confirm the result: %v", writeErr, err))
	}
	after, err := files.ReadFile(readCtx, change.path, 2<<20)
	if err != nil {
		return Fail(msg.Errorf("%w; failed to read the target to confirm the result: %v", writeErr, err))
	}
	if !utf8.Valid(after) || string(after) != change.after {
		return Fail(msg.Errorf("%w; the target content does not match this write; not retried", writeErr))
	}
	return r.completeWrite(ctx, jobID, scope, call, change, "indeterminate_content_confirmed")
}

func (r *Registry) completeWrite(ctx context.Context, jobID string, scope Scope, call Call, change *preparedChange, outcome string) Output {
	semantics := writeSemanticsForChange(change)
	r.state(jobID).rememberRead(change.key, versionOf([]byte(change.after)))
	var result Output
	backupNote := msg.T("The original file was not backed up (backup before overwrite is not enabled for the asset)")
	if change.backup {
		backupNote = msg.T("The original file was backed up as .nexterm-bak")
	}
	if change.create {
		result = OK(msg.Sprintf("Created %s (%d bytes, atomic write)", change.path, len(change.after)))
	} else if call.Name == "edit_file" {
		result = OK(msg.Sprintf("Edited %s (%d replacements, %s; non-transactional overwrite that may overwrite external changes made after confirmation)", change.path, change.replacements, backupNote))
	} else {
		result = OK(msg.Sprintf("Wrote %s (%d bytes, %s; non-transactional overwrite that may overwrite external changes made after confirmation)", change.path, len(change.after), backupNote))
	}
	if outcome == "indeterminate_content_confirmed" {
		result.Text += msg.T(" (the raw write result is uncertain and was not retried)")
	}
	payload := map[string]any{"path": change.path, "writeSemantics": semantics, "outcome": outcome}
	if !change.create {
		payload["backup"] = change.backup
	}
	if call.Name == "edit_file" {
		payload["replacements"] = change.replacements
	} else {
		payload["bytes"] = len(change.after)
	}
	afterCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	files, err := r.fileSystem(afterCtx, scope)
	if err == nil {
		after, readErr := files.ReadFile(afterCtx, change.path, MaxDiffBytes)
		if readErr == nil && utf8.Valid(after) && change.before.known {
			actual := string(after)
			if actual != change.before.content && len(change.before.content)+len(actual) <= MaxPreviewSize {
				result.Change = &Change{ID: call.ID, Path: change.path, SessionID: scope.SessionID, Before: change.before.content, After: actual}
			}
			r.state(jobID).rememberRead(change.key, versionOf(after))
		}
	}
	if r.deps.Audit != nil {
		_ = r.deps.Audit(context.WithoutCancel(ctx), AuditEntry{SessionID: scope.SessionID, AssetID: scope.AssetID, Kind: call.Name, Payload: payload})
	}
	return result
}
