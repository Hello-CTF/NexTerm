package tools

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/execbatch"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func (r *Registry) transport(ctx context.Context, scope Scope) (base.Transport, error) {
	if r.deps.Transport == nil {
		return nil, msg.New("Session transport is not configured")
	}
	if scope.SessionID == "" {
		return nil, msg.New("The current AI scope has no sessionId")
	}
	return r.deps.Transport(ctx, scope.SessionID)
}

func (r *Registry) fileSystem(ctx context.Context, scope Scope) (base.FileSystem, error) {
	transport, err := r.transport(ctx, scope)
	if err != nil {
		return nil, err
	}
	files, ok := transport.(base.FileTransport)
	if !ok {
		return nil, msg.New("The current session does not support file operations")
	}
	return files.FileSystem(ctx)
}

func (r *Registry) execCommands(ctx context.Context, jobID string, scope Scope, call Call) Output {
	var args ExecCommandsArgs
	if err := decode(call.Args, &args); err != nil {
		return Fail(err)
	}
	if len(args.Commands) == 0 || len(args.Commands) > 20 {
		return Fail(invalid("%s", msg.T("commands must contain 1-20 commands")))
	}
	for _, command := range args.Commands {
		if strings.TrimSpace(command) == "" {
			return Fail(invalid("%s", msg.T("The command cannot be empty")))
		}
	}
	if args.Timeout == 0 {
		args.Timeout = 60
	}
	if args.Timeout < 1 || args.Timeout > 300 {
		return Fail(invalid("%s", msg.T("timeout must be between 1 and 300 seconds")))
	}
	if len(args.AssetIDs) > 0 || len(args.Tags) > 0 {
		return r.execCommandsBatch(ctx, jobID, call, args)
	}
	return r.execCommandsCurrent(ctx, scope, args)
}

func (r *Registry) execCommandsCurrent(ctx context.Context, scope Scope, args ExecCommandsArgs) Output {
	transport, err := r.transport(ctx, scope)
	if err != nil {
		return Fail(err)
	}
	timeout := time.Duration(args.Timeout) * time.Second
	var blocks []execBlock
	var summary execSummary
	truncated := false
	for index, command := range args.Commands {
		if err := ctx.Err(); err != nil {
			return Fail(err)
		}
		commandContext, cancel := context.WithTimeout(ctx, timeout)
		result, execErr := transport.Exec(commandContext, command, base.ExecOptions{Timeout: timeout, ExpectedGeneration: transport.Generation()})
		deadlineHit := errors.Is(commandContext.Err(), context.DeadlineExceeded)
		cancel()
		prefix := fmt.Sprintf("$ %s\n", command)
		block := execBlock{prefix: prefix, modelPrefix: prefix, stdout: result.Stdout, stderr: result.Stderr}
		var footer, modelFooter strings.Builder
		truncated = truncated || result.Truncated
		if result.ExitCode != nil {
			summary.exit(index, *result.ExitCode)
			fmt.Fprintf(&footer, "\n[exit_code=%d]\n", *result.ExitCode)
			fmt.Fprintf(&modelFooter, "\n[exit_code=%d]\n", *result.ExitCode)
		}
		stop := false
		if execErr != nil {
			if ctx.Err() != nil {
				return Fail(ctx.Err())
			}
			if errors.Is(execErr, context.DeadlineExceeded) || deadlineHit {
				// The command's own deadline expired while the run is still alive: keep what it and the earlier
				// commands printed, and do not start the rest, which may depend on it or contend with it while it runs.
				fmt.Fprintf(&footer, msg.T("\n[timed out (%d s); the command may still be running; exit code unknown]\n\n"), args.Timeout)
				fmt.Fprintf(&modelFooter, "\n[timeout after %ds; may still be running; exit code unknown]\n\n", args.Timeout)
				summary.timedOut, summary.timedOutIndex = true, index
				for _, skipped := range args.Commands[index+1:] {
					fmt.Fprintf(&footer, msg.T("$ %s\n[not run: an earlier command timed out]\n\n"), skipped)
					fmt.Fprintf(&modelFooter, msg.T("$ %s\n[not run: an earlier command timed out]\n\n"), skipped)
				}
				stop = true
			} else {
				if errors.Is(execErr, context.Canceled) {
					return Fail(execErr)
				}
				summary.exit(index, 1)
				summary.execFailed = true
				fmt.Fprintf(&footer, msg.T("\n[Execution failed: %v]\n"), execErr)
				fmt.Fprintf(&modelFooter, "\n[execution failed: %v]\n", execErr)
			}
		}
		if !stop {
			footer.WriteByte('\n')
			modelFooter.WriteByte('\n')
		}
		block.footer, block.modelFooter = footer.String(), modelFooter.String()
		blocks = append(blocks, block)
		if stop {
			break
		}
	}
	// Each command's output is capped on its own, so every header and exit code survives the combined cap.
	text, modelText, cut := renderExecBlocks(blocks)
	// The summary goes after the cap, so a long output never hides which command failed or timed out.
	note, modelNote := summary.notes(len(args.Commands), args.Timeout)
	text += note
	modelText += modelNote
	if summary.timedOut {
		exitCode := summary.exitCode
		if exitCode == 0 {
			exitCode = 1
		}
		return Output{Text: text, ModelText: modelText, ExitCode: exitCode, ExitUnknown: true, Truncated: truncated || cut, ExecFailed: true}
	}
	return Output{OK: true, Text: text, ModelText: modelText, ExitCode: summary.exitCode, Truncated: truncated || cut, ExecFailed: summary.execFailed}
}

// execSummary is what a sequential exec_commands run reports as a whole. Its exit code is the first non-zero exit in
// command order, so a later success never masks an earlier failure.
type execSummary struct {
	exitCode      int
	failedIndex   int
	execFailed    bool
	timedOut      bool
	timedOutIndex int
}

func (s *execSummary) exit(index, code int) {
	if code != 0 && s.exitCode == 0 {
		s.exitCode, s.failedIndex = code, index
	}
}

func (s execSummary) notes(total, timeoutSeconds int) (string, string) {
	var text, model strings.Builder
	if s.exitCode != 0 && total > 1 {
		fmt.Fprintf(&text, msg.T("[Command %d was the first to exit non-zero (%d); exitCode is the first non-zero exit code]\n"), s.failedIndex+1, s.exitCode)
		fmt.Fprintf(&model, "[command %d was the first to exit non-zero (exit code %d); exitCode reports the first non-zero exit code]\n", s.failedIndex+1, s.exitCode)
	}
	if s.timedOut {
		fmt.Fprintf(&text, msg.T("[Command %d timed out after %d s and may still be running; the %d commands after it were not run]\n"), s.timedOutIndex+1, timeoutSeconds, total-s.timedOutIndex-1)
		fmt.Fprintf(&model, "[command %d hit the %ds timeout and may still be running; the %d commands after it were not run]\n", s.timedOutIndex+1, timeoutSeconds, total-s.timedOutIndex-1)
	}
	return text.String(), model.String()
}

func normalizeExecTargetFilters(assetIDs, tags []string) ([]string, []string, error) {
	if len(assetIDs) > execbatch.MaxTargets || len(tags) > 32 {
		return nil, nil, invalid(msg.T("asset_ids allows at most %d entries and tags at most 32"), execbatch.MaxTargets)
	}
	normalize := func(values []string) ([]string, error) {
		result := make([]string, 0, len(values))
		seen := make(map[string]struct{}, len(values))
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				return nil, invalid("%s", msg.T("asset_ids/tags cannot contain empty values"))
			}
			if _, exists := seen[value]; exists {
				continue
			}
			seen[value] = struct{}{}
			result = append(result, value)
		}
		return result, nil
	}
	assets, err := normalize(assetIDs)
	if err != nil {
		return nil, nil, err
	}
	labels, err := normalize(tags)
	if err != nil {
		return nil, nil, err
	}
	return assets, labels, nil
}

func (r *Registry) execCommandsBatch(ctx context.Context, jobID string, call Call, args ExecCommandsArgs) Output {
	if (r.deps.ResolveExecTargets == nil && r.deps.ResolveExecTargetIdentities == nil) || r.deps.ExecBatch == nil {
		return Fail(msg.New("Multi-host execution is not configured"))
	}
	assetIDs, tags, err := normalizeExecTargetFilters(args.AssetIDs, args.Tags)
	if err != nil {
		return Fail(err)
	}
	identityNote := ""
	var targets ExecTargetSet
	if r.deps.ResolveExecTargetIdentities != nil {
		var identities []AssetIdentity
		targets, identities, err = r.deps.ResolveExecTargetIdentities(ctx, assetIDs, tags)
		if errors.Is(err, ErrAssetIdentityUnverifiable) {
			// A call already bound to identities must never degrade: the
			// bound identity requires an exact match, so an unverifiable
			// target fails closed instead of executing under the old
			// identity.
			if len(call.AssetIdentities) > 0 {
				return Fail(msg.Errorf("The identity of the target asset can no longer be verified and does not match the identity bound to the operation: %w", ErrAssetIdentityChanged))
			}
			// The batch's identity genuinely cannot be evidenced: it runs
			// unbound on the visibly unverifiable path — on the targets the
			// identity resolver itself resolved when it has them, else on the
			// plain resolver, never on a nil call.
			identityNote = msg.T("; the asset identity cannot be verified (identity resolution is not configured, so the operation is not bound to an asset identity)")
			if len(targets.IdentityExemptSessionIDs) > 0 && len(targets.IdentityBoundSessionIDs()) == 0 {
				identityNote = msg.T("; all targets are managed devices with no asset identity fingerprint, so the operation is not bound to an asset identity")
			}
			if len(targets.SessionIDs) == 0 {
				if r.deps.ResolveExecTargets == nil {
					return Fail(msg.New("The asset identity cannot be verified and multi-host target resolution is not configured"))
				}
				targets, err = r.deps.ResolveExecTargets(ctx, assetIDs, tags)
			} else {
				// The identity resolver's own targets carry the batch; the
				// verdict is consumed, not propagated as a failure.
				err = nil
			}
		}
		if err != nil {
			return Fail(err)
		}
		if identityNote == "" {
			// Validate the tool's own resolution first: exactly one complete
			// identity per target session, no duplicates, before anything else
			// runs.
			boundIDs := targets.IdentityBoundSessionIDs()
			if err := validateTargetIdentitySet(boundIDs, identities); err != nil {
				return Fail(err)
			}
			if len(targets.IdentityExemptSessionIDs) > 0 {
				identityNote = msg.T("; managed device targets have no asset identity fingerprint and are not identity-bound (other SSH targets are still checked for asset replacement)")
			}
			if len(call.AssetIdentities) > 0 {
				// The pre-resolved identities bound to the operation key stay a
				// separate sequence: validate them independently and require
				// both sequences to agree per index and as multisets.
				if err := validateBoundTargetIdentities(boundIDs, identities, call.AssetIdentities); err != nil {
					return Fail(err)
				}
			}
			// Re-validate every target's currently bound identity at execution
			// time: a replaced asset never receives the mutation and the old
			// result is never attributed to it.
			if failure, checkErr := r.validateExecutionTargetIdentities(ctx, boundIDs, identities); checkErr != nil {
				return failure
			}
		}
	} else {
		identityNote = msg.T("; the asset identity cannot be verified (identity resolution is not configured, so the operation is not bound to an asset identity)")
		targets, err = r.deps.ResolveExecTargets(ctx, assetIDs, tags)
		if err != nil {
			return Fail(err)
		}
	}
	if len(targets.SessionIDs) == 0 || len(targets.SessionIDs) > execbatch.MaxTargets {
		return Fail(invalid(msg.T("Multi-host targets must contain 1-%d connected SSH or device sessions"), execbatch.MaxTargets))
	}
	seen := make(map[string]struct{}, len(targets.SessionIDs))
	for _, sessionID := range targets.SessionIDs {
		if strings.TrimSpace(sessionID) == "" {
			return Fail(invalid("%s", msg.T("The multi-host targets contain an empty session ID")))
		}
		if _, exists := seen[sessionID]; exists {
			return Fail(invalid(msg.T("The multi-host targets contain a duplicate session ID %s"), sessionID))
		}
		seen[sessionID] = struct{}{}
	}
	if len(call.ProductionConfirmations) != 0 && len(call.ProductionConfirmations) != len(args.Commands) {
		return Fail(invalid("%s", msg.T("The number of production confirmations does not match the number of commands")))
	}
	if targets.Production && len(call.ProductionConfirmations) == 0 {
		return r.prepareExecBatchProduction(ctx, jobID, call, args, targets)
	}

	var blocks []execBlock
	exitCode := 0
	truncated := false
	execFailed := false
	failedIndex, failedAsset := 0, ""
	var timedOutAssets []string
	timedOutIndex := 0
	// appendFooter adds text to the last block, or starts a body-less block when there is none.
	appendFooter := func(text, model string) {
		if len(blocks) == 0 {
			blocks = append(blocks, execBlock{})
		}
		last := &blocks[len(blocks)-1]
		last.footer += text
		last.modelFooter += model
	}
	for index, command := range args.Commands {
		if err := ctx.Err(); err != nil {
			return Fail(err)
		}
		request := execBatchRequest(jobID, call, args, targets, command, index)
		if len(call.ProductionConfirmations) > 0 {
			request.ProductionConfirmation = &call.ProductionConfirmations[index]
		}
		batch, execErr := r.deps.ExecBatch(ctx, request)
		if execErr != nil {
			if ctx.Err() != nil {
				return Fail(ctx.Err())
			}
			failure := msg.Sprintf("\nCommand %d was not executed: %v\n", index+1, execErr)
			if index > 0 {
				failure += msg.T("The earlier commands have already run; they were not retried from the start. Check the state of each host before deciding what to do next.\n")
			}
			appendFooter(failure, failure)
			text, modelText, cut := renderExecBlocks(blocks)
			return Output{Text: text, ModelText: modelText, ExitCode: 1, Truncated: truncated || cut, ExecFailed: true}
		}
		header := fmt.Sprintf("$ %s\n", command)
		if len(batch.Results) == 0 {
			blocks = append(blocks, execBlock{prefix: header, modelPrefix: header})
		}
		for resultIndex, result := range batch.Results {
			prefix := fmt.Sprintf("[asset_id=%s session_id=%s status=%s]\n", result.AssetID, result.SessionID, result.Status)
			if resultIndex == 0 {
				prefix = header + prefix
			}
			truncated = truncated || result.Truncated
			block := execBlock{prefix: prefix, modelPrefix: prefix, stdout: result.Stdout, stderr: result.Stderr}
			var footer, modelFooter strings.Builder
			if result.ExitCode != nil {
				fmt.Fprintf(&footer, "\n[exit_code=%d]\n", *result.ExitCode)
				fmt.Fprintf(&modelFooter, "\n[exit_code=%d]\n", *result.ExitCode)
			}
			recordFailure := func(code int) {
				if exitCode == 0 && code != 0 {
					exitCode, failedIndex, failedAsset = code, index, result.AssetID
				}
			}
			if result.ExitCode != nil {
				recordFailure(*result.ExitCode)
			}
			if result.Status == execbatch.StatusTimeout {
				// The target's deadline expired while the run is alive: the output it printed so far is kept and
				// the remaining commands are not sent to any target.
				fmt.Fprintf(&footer, msg.T("\n[timed out (%d s); the command may still be running; exit code unknown]\n"), args.Timeout)
				fmt.Fprintf(&modelFooter, "\n[timeout after %ds; may still be running; exit code unknown]\n", args.Timeout)
				timedOutAssets = append(timedOutAssets, result.AssetID)
				timedOutIndex = index
			} else if result.Status == execbatch.StatusSkipped {
				// The target cannot run a POSIX command (a Windows host); nothing was sent to it.
				fmt.Fprintf(&footer, msg.T("\n[Skipped, not run: %s]\n"), result.Error)
				fmt.Fprintf(&modelFooter, "\n[skipped, not run: %s]\n", result.Error)
			} else if result.Error != "" {
				fmt.Fprintf(&footer, msg.T("\n[Execution failed: %s]\n"), result.Error)
				fmt.Fprintf(&modelFooter, "\n[execution failed: %s]\n", result.Error)
			}
			if result.Status != execbatch.StatusSuccess {
				recordFailure(1)
				if result.Status != execbatch.StatusExitError {
					execFailed = true
				}
			}
			footer.WriteString("\n")
			modelFooter.WriteString("\n")
			block.footer, block.modelFooter = footer.String(), modelFooter.String()
			blocks = append(blocks, block)
		}
		if len(timedOutAssets) > 0 {
			for _, skipped := range args.Commands[index+1:] {
				appendFooter(msg.Sprintf("$ %s\n[not run: an earlier command timed out]\n\n", skipped), fmt.Sprintf("$ %s\n[not run: an earlier command timed out]\n\n", skipped))
			}
			break
		}
	}
	// Each target's output is capped on its own, so every header and exit code survives the combined cap.
	text, modelText, cut := renderExecBlocks(blocks)
	// The summary goes after the cap, so a long output never hides which command failed or timed out.
	if exitCode != 0 && (len(args.Commands) > 1 || len(targets.SessionIDs) > 1) {
		text += msg.Sprintf("[Command %d on asset_id=%s was the first to exit non-zero (%d); exitCode is the first non-zero exit code]\n", failedIndex+1, failedAsset, exitCode)
		modelText += fmt.Sprintf("[command %d on asset_id=%s was the first to exit non-zero (exit code %d); exitCode reports the first non-zero exit code]\n", failedIndex+1, failedAsset, exitCode)
	}
	if len(timedOutAssets) > 0 {
		skipped := len(args.Commands) - timedOutIndex - 1
		assets := strings.Join(timedOutAssets, ", ")
		text += msg.Sprintf("[Command %d on %s timed out after %d s and may still be running; the %d commands after it were not run on any host]\n", timedOutIndex+1, assets, args.Timeout, skipped)
		modelText += fmt.Sprintf("[command %d hit the %ds timeout on %s and may still be running; the %d commands after it were not run on any host]\n", timedOutIndex+1, args.Timeout, assets, skipped)
		return Output{Text: text + identityNote, ModelText: modelText, ExitCode: exitCode, ExitUnknown: true, Truncated: truncated || cut, ExecFailed: true, Notes: identityNote}
	}
	return Output{OK: true, Text: text + identityNote, ModelText: modelText, ExitCode: exitCode, Truncated: truncated || cut, ExecFailed: execFailed, Notes: identityNote}
}

func (r *Registry) prepareExecBatchProduction(ctx context.Context, jobID string, call Call, args ExecCommandsArgs, targets ExecTargetSet) Output {
	challenge := &ExecBatchProductionChallenge{Confirmations: make([]execbatch.ProductionConfirmation, len(args.Commands))}
	for index, command := range args.Commands {
		request := execBatchRequest(jobID, call, args, targets, command, index)
		_, err := r.deps.ExecBatch(ctx, request)
		var required *execbatch.ConfirmationRequiredError
		if !errors.As(err, &required) {
			if err != nil {
				return Fail(msg.Errorf("The production confirmation pre-check failed: %w", err))
			}
			return Fail(msg.New("The production targets changed during the confirmation pre-check, so the execution state is uncertain. Check the state of each host; nothing was retried automatically."))
		}
		challenge.Confirmations[index] = execbatch.ProductionConfirmation{
			Confirmed: true, TargetSetHash: required.TargetSetHash, CommandHash: required.CommandHash,
		}
		if index == 0 {
			challenge.Detail = required.IPCDetail()
		}
	}
	deviceNote := ""
	if len(targets.IdentityExemptSessionIDs) > 0 {
		deviceNote = msg.T("; managed devices have no environment label and are treated as production, so every host requires typed confirmation")
	}
	return Output{
		Text:     msg.Sprintf("Multi-host execution in a production environment requires confirmation (%d targets, %d commands)%s. No commands have been run.", len(targets.SessionIDs), len(args.Commands), deviceNote),
		ExitCode: 1, ProductionChallenge: challenge,
	}
}

func execBatchRequest(jobID string, call Call, args ExecCommandsArgs, targets ExecTargetSet, command string, index int) execbatch.Request {
	callID := call.OriginID
	if callID == "" {
		callID = call.ID
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", jobID, callID, index)))
	return execbatch.Request{
		BatchID: fmt.Sprintf("ai-%x", sum[:16]), SessionIDs: targets.SessionIDs, Command: command,
		TimeoutMS: int64(args.Timeout) * 1000,
	}
}

func (r *Registry) readFile(ctx context.Context, jobID string, scope Scope, raw []byte) Output {
	var args struct {
		Path     string `json:"path"`
		MaxBytes int64  `json:"max_bytes"`
		Offset   int    `json:"offset"`
		Limit    int    `json:"limit"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if strings.TrimSpace(args.Path) == "" {
		return Fail(invalid("%s", msg.T("path cannot be empty")))
	}
	if args.MaxBytes == 0 {
		args.MaxBytes = 120 << 10
	}
	if args.MaxBytes < 1 || args.MaxBytes > 2<<20 {
		return Fail(invalid("%s", msg.T("max_bytes must be between 1 byte and 2 MiB")))
	}
	if args.Offset == 0 {
		args.Offset = 1
	}
	if args.Limit == 0 {
		args.Limit = MaxOutputLines
	}
	if args.Offset < 1 || args.Limit < 1 || args.Limit > maxReadFileLines {
		return Fail(invalid(msg.T("offset must start at 1 and limit must be 1-%d lines"), maxReadFileLines))
	}
	files, err := r.fileSystem(ctx, scope)
	if err != nil {
		return Fail(err)
	}
	readCtx, cancel := context.WithTimeout(ctx, fileToolTimeout)
	defer cancel()
	content, readErr := files.ReadFile(readCtx, args.Path, args.MaxBytes)
	if readErr != nil {
		if failure, timedOut := toolTimeout(ctx, readCtx, "read_file", fileToolTimeout); timedOut {
			return failure
		}
		exists, existsErr := files.Exists(readCtx, args.Path)
		if existsErr == nil && !exists {
			r.state(jobID).rememberRead(targetKey(scope, args.Path), fileVersion{Exists: false})
		}
		return Fail(readErr)
	}
	// The version covers the whole file, whichever line range is shown.
	r.state(jobID).rememberRead(targetKey(scope, args.Path), versionOf(content))
	return readFileWindow(strings.ToValidUTF8(string(content), "�"), args.Offset, args.Limit)
}

// maxReadFileLines bounds one read_file range; MaxOutputBytes still caps the bytes shown.
const maxReadFileLines = 2000

// fileToolTimeout bounds read_file, list_dir and the lookups of write_file and edit_file, so a remote file system that
// stops answering fails the call instead of holding it until the run is canceled. The writes themselves are bounded
// by fileWriteTimeout.
var fileToolTimeout = 60 * time.Second

// toolTimeout reports whether the tool's own deadline (not the run's cancellation) ended the call, and the failure
// to return for it.
func toolTimeout(runCtx, toolCtx context.Context, tool string, timeout time.Duration) (Output, bool) {
	if err := toolTimeoutError(runCtx, toolCtx, tool, timeout); err != nil {
		return Fail(err), true
	}
	return Output{}, false
}

// toolTimeoutError is toolTimeout's failure as an error, nil when the tool's own deadline did not end the call.
func toolTimeoutError(runCtx, toolCtx context.Context, tool string, timeout time.Duration) error {
	if runCtx.Err() != nil || !errors.Is(toolCtx.Err(), context.DeadlineExceeded) {
		return nil
	}
	return msg.Errorf("%s timed out (%d s): the remote side did not respond in time, so waiting stopped", tool, int(timeout/time.Second))
}

// readFileWindow shows lines offset..offset+limit-1 (1-based) of a file read in full. A whole file that fits keeps
// the exact content with no footer; any other range ends with a footer naming the lines shown, the total, and the
// arguments that read the next range.
func readFileWindow(content string, offset, limit int) Output {
	lines := strings.SplitAfter(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	total := len(lines)
	if total == 0 && offset == 1 {
		return Output{OK: true, Text: content}
	}
	if offset > total {
		text := msg.Sprintf("[The file has %d lines; offset=%d is past the end]", total, offset)
		model := fmt.Sprintf("[the file has %d lines; offset=%d is past the end]", total, offset)
		return Output{OK: true, Text: text, ModelText: model}
	}
	end := offset - 1 + limit
	if end > total {
		end = total
	}
	var shown strings.Builder
	last := offset - 1
	longLine := false
	for index := offset - 1; index < end; index++ {
		line := lines[index]
		if shown.Len()+len(line) > MaxOutputBytes {
			if index == offset-1 {
				// A single line larger than the byte cap is shown up to the cap.
				cut := MaxOutputBytes
				for cut > 0 && !utf8.ValidString(line[:cut]) {
					cut--
				}
				shown.WriteString(line[:cut])
				last = index + 1
				longLine = true
			}
			break
		}
		shown.WriteString(line)
		last = index + 1
	}
	text := shown.String()
	if offset == 1 && last == total && !longLine {
		return Output{OK: true, Text: text}
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	model := text
	switch {
	case longLine:
		text += msg.Sprintf("[Output truncated: line %d is longer than %d bytes, only its start is shown; the file has %d lines]", last, MaxOutputBytes, total)
		model += fmt.Sprintf("[output truncated: line %d exceeds %d bytes and only its start is shown; the file has %d lines]", last, MaxOutputBytes, total)
	default:
		text += msg.Sprintf("[Showing lines %d-%d of %d]", offset, last, total)
		model += fmt.Sprintf("[showing lines %d-%d of %d]", offset, last, total)
	}
	if last < total {
		text += msg.Sprintf("\n[Output truncated: pass offset=%d limit=%d to continue reading]", last+1, limit)
		model += fmt.Sprintf("\n[output truncated: to continue, call read_file with offset=%d limit=%d]", last+1, limit)
	}
	return Output{OK: true, Text: text, ModelText: model, Truncated: last < total || longLine}
}

// ReadRefFile reads file content for @-reference injection, reusing read_file's read guard
// (default 120 KiB limit); no version registration. Display-layer truncation is the caller's job.
func (r *Registry) ReadRefFile(ctx context.Context, scope Scope, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", invalid("%s", msg.T("path cannot be empty"))
	}
	files, err := r.fileSystem(ctx, scope)
	if err != nil {
		return "", err
	}
	content, err := files.ReadFile(ctx, path, 120<<10)
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(content), "�"), nil
}

func (r *Registry) listDir(ctx context.Context, scope Scope, raw []byte) Output {
	var args struct {
		Path string `json:"path"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if strings.TrimSpace(args.Path) == "" {
		return Fail(invalid("%s", msg.T("path cannot be empty")))
	}
	files, err := r.fileSystem(ctx, scope)
	if err != nil {
		return Fail(err)
	}
	listCtx, cancel := context.WithTimeout(ctx, fileToolTimeout)
	defer cancel()
	entries, err := files.List(listCtx, args.Path)
	if err != nil {
		if failure, timedOut := toolTimeout(ctx, listCtx, "list_dir", fileToolTimeout); timedOut {
			return failure
		}
		return Fail(err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	truncated := len(entries) > 500
	if truncated {
		entries = entries[:500]
	}
	var output strings.Builder
	for _, entry := range entries {
		kind := "-"
		if entry.Kind == base.FileDirectory {
			kind = "d"
		}
		fmt.Fprintf(&output, "%s %10d %s\n", kind, entry.Size, entry.Name)
	}
	return Output{OK: true, Text: output.String(), Truncated: truncated}
}

func (s *sessionTerminal) TabSession(ctx context.Context, tabID string) (string, error) {
	tab, err := s.manager.TabFor(sessionRequestContext(ctx), tabID)
	if err != nil {
		return "", err
	}
	return tab.SessionID, nil
}

// hasTabSessionResolver reports whether any tab-session identity resolver is
// available: the request-scoped TabSessionTerminal capability or the legacy
// Dependencies.TabSession hook. Cursor binding treats both as resolvers.
func (r *Registry) hasTabSessionResolver() bool {
	if _, ok := r.deps.Terminal.(TabSessionTerminal); ok {
		return true
	}
	return r.deps.TabSession != nil
}

func (r *Registry) tabSession(ctx context.Context, tabID string) (string, error) {
	if terminal, ok := r.deps.Terminal.(TabSessionTerminal); ok {
		return terminal.TabSession(ctx, tabID)
	}
	if r.deps.TabSession == nil {
		return "", nil
	}
	if _, authenticated := ipc.UserIDFromContext(ctx); authenticated && r.deps.Terminal != nil {
		if _, err := r.deps.Terminal.Snapshot(ctx, tabID); err != nil {
			return "", err
		}
	}
	return r.deps.TabSession(tabID), nil
}

// errConsoleTabRequired is returned when a console call names no terminal: the
// console has no current tab to default to.
var errConsoleTabRequired = msg.New("The AI console has no default terminal; specify one with tab_id (a handle returned by terminal_list or terminal_create)")

// resolveConsoleTab resolves an explicit terminal target in the console scope.
// There is no scope session to compare against, so the only boundary is the
// request-scoped session lookup: a tab the caller's owner context cannot see
// resolves as gone. Handles additionally verify the tab still belongs to the
// session they were issued for.
func (r *Registry) resolveConsoleTab(ctx context.Context, requested string) (string, error) {
	if requested == "" {
		return "", errConsoleTabRequired
	}
	if r.deps.Terminal == nil {
		return "", msg.New("The terminal service is not configured")
	}
	resolver, ok := r.deps.Terminal.(TabSessionTerminal)
	if !ok {
		return "", msg.New("The terminal service does not support resolving a session by tab")
	}
	if strings.HasPrefix(requested, "t/") {
		handle, err := ParseTerminalHandle(requested)
		if err != nil {
			return "", err
		}
		return r.resolveHandle(ctx, handle)
	}
	sessionID, err := resolver.TabSession(ctx, requested)
	if err != nil {
		if errors.Is(err, session.ErrTabNotFound) {
			return "", ErrTerminalGone
		}
		return "", err
	}
	if sessionID == "" {
		return "", ErrTerminalGone
	}
	return requested, nil
}

func (r *Registry) resolveTab(ctx context.Context, jobID string, scope Scope, requested string) (string, error) {
	if scope.Console() {
		return r.resolveConsoleTab(ctx, requested)
	}
	_, requestScoped := r.deps.Terminal.(TabSessionTerminal)
	hasResolver := requestScoped || r.deps.TabSession != nil
	if requested != "" && requested != scope.TabID {
		if createdSessionID, created := r.state(jobID).createdTab(requested); created {
			if hasResolver {
				sessionID, err := r.tabSession(ctx, requested)
				if err != nil {
					if errors.Is(err, session.ErrTabNotFound) {
						return "", ErrTerminalGone
					}
					return "", err
				}
				// An empty identity is a verified absence, the same contract
				// as handle resolution — never a cross-scope verdict.
				if sessionID == "" {
					return "", ErrTerminalGone
				}
				if sessionID != createdSessionID {
					return "", ErrCrossScope
				}
			}
			if r.deps.Terminal == nil {
				return "", msg.New("The terminal service is not configured")
			}
			return requested, nil
		}
		// Handles are the stable reference form emitted by terminal_list and
		// terminal_create. Resolving one verifies the tab still exists and
		// still belongs to the issuing session (gone/replaced are distinct
		// failures); it never widens scope beyond the current session or
		// tabs this job created.
		if strings.HasPrefix(requested, "t/") {
			handle, err := ParseTerminalHandle(requested)
			if err != nil {
				return "", err
			}
			tabID, err := r.resolveHandle(ctx, handle)
			if err != nil {
				return "", err
			}
			if handle.SessionID != scope.SessionID {
				if _, created := r.state(jobID).createdTab(tabID); !created {
					return "", ErrCrossScope
				}
			}
			if r.deps.Terminal == nil {
				return "", msg.New("The terminal service is not configured")
			}
			return tabID, nil
		}
		return "", ErrCrossScope
	}
	if scope.TabID == "" {
		return "", msg.New("The current AI scope has no tabId")
	}
	if hasResolver && scope.SessionID != "" {
		sessionID, err := r.tabSession(ctx, scope.TabID)
		if err != nil {
			if errors.Is(err, session.ErrTabNotFound) {
				return "", ErrTerminalGone
			}
			return "", err
		}
		// An empty identity from either resolver is a verified absence, the
		// same contract as handle resolution — never a cross-scope verdict.
		if sessionID == "" {
			return "", ErrTerminalGone
		}
		if sessionID != scope.SessionID {
			return "", ErrCrossScope
		}
	}
	if r.deps.Terminal == nil {
		return "", msg.New("The terminal service is not configured")
	}
	return scope.TabID, nil
}

// commandState reads the tab's OSC 133 command lifecycle snapshot when the
// terminal tracks it, and the zero state otherwise.
func (r *Registry) commandState(ctx context.Context, tabID string) (CommandState, error) {
	if terminal, ok := r.deps.Terminal.(CommandStateTerminal); ok {
		return terminal.CommandState(ctx, tabID)
	}
	return CommandState{}, nil
}

func (r *Registry) readScreen(ctx context.Context, jobID string, scope Scope, raw []byte) Output {
	var args struct {
		TabID        string `json:"tab_id"`
		SinceSeq     uint64 `json:"since_seq"`
		MaxBytes     int64  `json:"max_bytes"`
		Cursor       string `json:"cursor"`
		HistoryLines int    `json:"history_lines"`
		Unwrap       bool   `json:"unwrap"`
		Full         bool   `json:"full"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if args.Full && (args.SinceSeq > 0 || args.Cursor != "" || args.HistoryLines > 0) {
		return Fail(invalid("%s", msg.T("full only reads the current screen and cannot be combined with since_seq, cursor, or history_lines")))
	}
	if args.HistoryLines > 0 && (args.SinceSeq > 0 || args.Cursor != "" || args.MaxBytes != 0) {
		return Fail(invalid("%s", msg.T("history_lines cannot be combined with since_seq, cursor or max_bytes; drop history_lines to page by sequence")))
	}
	if args.MaxBytes == 0 {
		args.MaxBytes = defaultDiffBytes
	}
	if args.MaxBytes < 1 || args.MaxBytes > MaxOutputBytes {
		return Fail(invalid(msg.T("max_bytes must be between 1 and %d bytes"), MaxOutputBytes))
	}
	if args.HistoryLines < 0 || args.HistoryLines > diffHistoryLines {
		return Fail(invalid(msg.T("history_lines must be between 0 and %d"), diffHistoryLines))
	}
	if args.Cursor != "" && args.SinceSeq > 0 {
		return Fail(invalid("%s", msg.T("cursor and since_seq cannot be used together")))
	}
	tabID, err := r.resolveReadableTab(ctx, jobID, scope, args.TabID)
	if err != nil {
		return Fail(err)
	}
	if args.HistoryLines > 0 {
		return r.readScreenHistory(ctx, tabID, args.HistoryLines, args.Unwrap)
	}
	if args.Cursor != "" {
		cursor, err := decodeScreenCursor(args.Cursor)
		if err != nil {
			return Fail(err)
		}
		if cursor.TabID != tabID {
			return Fail(invalid(msg.T("The cursor belongs to terminal %s and cannot be used for terminal %s"), cursor.TabID, tabID))
		}
		hasResolver := r.hasTabSessionResolver()
		if cursor.SessionID == "" && hasResolver {
			return Fail(msg.Errorf("The cursor has no session binding, so the source terminal cannot be confirmed. Read again with since_seq=%d.", cursor.Seq))
		}
		if cursor.SessionID != "" {
			sessionID, sessionErr := r.tabSession(ctx, tabID)
			if sessionErr != nil {
				if errors.Is(sessionErr, session.ErrTabNotFound) {
					return Fail(ErrTerminalGone)
				}
				return Fail(sessionErr)
			}
			if sessionID != cursor.SessionID {
				return Fail(msg.Errorf("The terminal session identity for the cursor has changed. Read again with since_seq=%d (the raw stream is replayed in full at the current size).", cursor.Seq))
			}
		}
		// The cursor read must confirm the current geometry: resizing changes
		// how the raw stream renders into lines, and an unconfirmed geometry
		// must fail closed with the recovery anchor, never render at defaults.
		// The one validated geometry is then reused for the whole read.
		screen, snapshotErr := r.deps.Terminal.Snapshot(ctx, tabID)
		if snapshotErr != nil {
			return Fail(msg.Errorf("Unable to confirm the terminal geometry (snapshot failed: %v). Read again with since_seq=%d (the raw stream is replayed in full at the current size).", snapshotErr, cursor.Seq))
		}
		if screen.Cols != cursor.Cols || screen.Rows != cursor.Rows {
			return Fail(msg.Errorf("The terminal was resized from %dx%d to %dx%d, so the cursor is invalid. Read again with since_seq=%d (the raw stream is replayed in full at the new size).",
				cursor.Cols, cursor.Rows, screen.Cols, screen.Rows, cursor.Seq))
		}
		return r.readScreenSince(ctx, tabID, cursor.Seq, int(args.MaxBytes), args.Unwrap, screen.Cols, screen.Rows)
	}
	if args.SinceSeq > 0 {
		cols, rows := 80, 24
		if screen, snapshotErr := r.deps.Terminal.Snapshot(ctx, tabID); snapshotErr == nil {
			cols, rows = screen.Cols, screen.Rows
		}
		return r.readScreenSince(ctx, tabID, args.SinceSeq, int(args.MaxBytes), args.Unwrap, cols, rows)
	}
	screen, err := r.deps.Terminal.Snapshot(ctx, tabID)
	if err != nil {
		return Fail(err)
	}
	state, stateErr := r.commandState(ctx, tabID)
	r.observeArbitrationInput(jobID, tabID, screen, stateErr == nil && state.Running)
	header := r.screenIdentityHeader(ctx, tabID) +
		msg.Sprintf("Cursor (%d, %d), idle %dms, screen number %d", screen.CursorRow, screen.CursorCol, screen.IdleMS, screen.Seq)
	if screen.AltScreen {
		header += ", AltScreen"
	}
	if stateErr == nil && state.Sequence > 0 {
		status := msg.T("Idle")
		if state.Running {
			status = msg.T("Running")
		}
		line := msg.Sprintf("Command status: %s, number %d", status, state.Sequence)
		if state.HasLastExitCode {
			line += msg.Sprintf(", last exit code %d", state.LastExitCode)
		}
		header += "\n" + line
	}
	previous, seen := r.swapScreenRead(ctx, jobID, tabID, screenRead{seq: screen.Seq, cols: screen.Cols, rows: screen.Rows, alt: screen.AltScreen})
	// A full-screen program redraws its whole screen, so its screen is its state. On a normal screen the lines above
	// the prompt are earlier commands the model already read: a repeat read in the same buffer and geometry returns
	// only what was printed since.
	if !args.Full && !screen.AltScreen && seen && !previous.alt && previous.cols == screen.Cols && previous.rows == screen.Rows && previous.seq <= screen.Seq {
		if text, ok := r.screenChangesSince(ctx, tabID, previous.seq, screen, args.Unwrap); ok {
			return OK(header + "\n" + text)
		}
	}
	lines := strings.Split(strings.ReplaceAll(screen.Text, "\r\n", "\n"), "\n")
	if !screen.AltScreen {
		// Rows below the last output of a normal screen are empty; a full-screen layout keeps its rows.
		for len(lines) > 1 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
	}
	if args.Unwrap {
		lines = unwrapLines(lines, screen.Cols)
	}
	return OK(header + "\n" + strings.Join(lines, "\n"))
}

// screenChangesSince renders a normal screen's output after the previous read's
// sequence. It reports false (the caller shows the whole screen) when that
// output is gone from the buffer or too long for one page, so nothing the model
// has not seen is skipped.
func (r *Registry) screenChangesSince(ctx context.Context, tabID string, since uint64, screen Screen, unwrap bool) (string, bool) {
	if since == screen.Seq {
		note := msg.Sprintf("No new output since the last read (screen sequence %d); pass full=true for the whole screen", since)
		if lines, row, ok := screenInputLines(screen); ok {
			note += msg.Sprintf("\nCurrent line:\n%s", lines[row])
		}
		return note, true
	}
	data, start, latest, err := r.outputSince(ctx, tabID, since, defaultDiffBytes)
	if err != nil || start != since || start+uint64(len(data)) < latest {
		return "", false
	}
	lines := renderOutputDiff(data, screen.Cols, screen.Rows)
	if unwrap {
		lines = unwrapLines(lines, screen.Cols)
	}
	text, _, truncated := capHeadTail(strings.Join(lines, "\n"))
	if truncated {
		return "", false
	}
	return msg.Sprintf("New output since the last read (screen sequence %d); pass full=true for the whole screen\n%s", since, text), true
}

// screenIdentityHeader renders the per-tab identity lines (title, kind, cwd,
// handle) when the terminal exposes them; it degrades to empty otherwise.
func (r *Registry) screenIdentityHeader(ctx context.Context, tabID string) string {
	detail := r.tabDetail(ctx, tabID)
	if detail == (TabDetail{}) {
		return ""
	}
	line := msg.T("Terminal")
	if detail.Title != "" {
		line += fmt.Sprintf(" %q", detail.Title)
	}
	if detail.Kind != "" {
		line += " kind=" + detail.Kind
	}
	if detail.CWD != "" {
		line += fmt.Sprintf(" cwd=%q", detail.CWD)
	}
	if detail.SessionID != "" {
		line += " handle=" + TerminalHandle{TabID: tabID, SessionID: detail.SessionID}.String()
	}
	return line + "\n"
}

// readScreenHistory returns up to maxLines rendered scrollback lines
// directly above the visible screen, replayed from a bounded raw tail
// window. It reports the exact raw anchors of the window and the earliest
// retained sequence, so a reader needing more can continue forward with
// since_seq reads from earliest_seq.
func (r *Registry) readScreenHistory(ctx context.Context, tabID string, maxLines int, unwrap bool) Output {
	cols, rows := 80, 24
	if screen, snapshotErr := r.deps.Terminal.Snapshot(ctx, tabID); snapshotErr == nil {
		cols, rows = screen.Cols, screen.Rows
	}
	_, earliest, latest, err := r.outputSince(ctx, tabID, 0, 1)
	if err != nil {
		return Fail(err)
	}
	from := uint64(0)
	if latest > historyScanBytes {
		from = latest - historyScanBytes
	}
	data, start, windowLatest, err := r.outputSince(ctx, tabID, from, historyScanBytes)
	if err != nil {
		return Fail(err)
	}
	rendered, _ := renderOutputDiffSplit(data, cols, rows, diffHistoryLines)
	scrollback := rendered
	if len(scrollback) > maxLines {
		scrollback = scrollback[len(scrollback)-maxLines:]
	}
	evicted := start > from || earliest > 0
	header := msg.Sprintf("History %d lines (original window %d → %d, screen number %d)", len(scrollback), start, windowLatest, latest)
	if evicted {
		header += msg.T("; earlier output has been evicted")
	}
	header += msg.Sprintf("; for the full history, page backward with since_seq=%d", earliest)
	lines := scrollback
	if unwrap {
		lines = unwrapLines(lines, cols)
	}
	text, _, truncated := capHeadTail(strings.Join(lines, "\n"))
	if truncated {
		header += msg.T("; this page's rendering was truncated. Read again with a smaller history_lines")
	}
	return Output{OK: true, Text: header + "\n" + text, Truncated: truncated}
}

// readScreenSince returns only the output produced after the anchor sequence,
// bounded by maxBytes. The caller supplies the geometry: cursor reads pass the
// one validated geometry, plain anchored reads pass their snapshot geometry or
// the 80x24 default. The header carries the exact continuation anchor
// (start+len(data)) plus an opaque cursor bound to that geometry and the tab's
// session identity, so the next page neither repeats nor skips output, plus
// explicit expired-anchor and render-truncation recovery notes.
func (r *Registry) readScreenSince(ctx context.Context, tabID string, sinceSeq uint64, maxBytes int, unwrap bool, cols, rows int) Output {
	data, start, latest, err := r.outputSince(ctx, tabID, sinceSeq, maxBytes)
	if err != nil {
		return Fail(err)
	}
	if err := anchorBeyondLatest(sinceSeq, latest); err != nil {
		return Fail(err)
	}
	lines := renderOutputDiff(data, cols, rows)
	if unwrap {
		lines = unwrapLines(lines, cols)
	}
	next := start + uint64(len(data))
	header := msg.Sprintf("New output (numbers %d → %d, latest %d)", start, next, latest)
	if start > sinceSeq {
		header += msg.T("; the anchor has expired, so the earliest retained output was read instead")
	}
	more := next < latest
	if more {
		header += msg.Sprintf("; there is unread output. The next page is since_seq=%d", next)
		// An identity resolver that exists but fails or yields an empty
		// identity must never produce an unbound cursor; the page still
		// continues with the plain anchor.
		hasResolver := r.hasTabSessionResolver()
		sessionID, sessionErr := r.tabSession(ctx, tabID)
		if hasResolver && (sessionErr != nil || sessionID == "") {
			header += msg.T("; identity resolution failed or returned an empty identity, so no cursor is provided this time. Page with since_seq.")
		} else if cursor := encodeScreenCursor(screenCursor{Version: 1, Kind: "raw", Seq: next, TabID: tabID, SessionID: sessionID, Cols: cols, Rows: rows}); cursor != "" {
			header += msg.Sprintf(" or cursor=%s", cursor)
		}
	}
	text, _, truncated := capHeadTail(strings.Join(lines, "\n"))
	if truncated {
		header += msg.Sprintf("; this page's rendering was truncated. Read again with since_seq=%d and a smaller max_bytes", start)
	}
	return Output{OK: true, Text: header + "\n" + text, Truncated: truncated || more}
}

const (
	defaultSubmitDelayMS = 150
	maxSubmitDelayMS     = 10_000
)

// sendKeysArgs is the decoded argument set of send_keys, shared between the
// tool handler and the post-write input-baseline refresh.
type sendKeysArgs struct {
	Keys          string `json:"keys"`
	Enter         bool   `json:"enter"`
	WaitMS        int    `json:"wait_ms"`
	TabID         string `json:"tab_id"`
	Paste         bool   `json:"paste"`
	SubmitDelayMS int    `json:"submit_delay_ms"`
	Force         bool   `json:"force"`
	AllowControl  bool   `json:"allow_control"`
}

func (r *Registry) sendKeys(ctx context.Context, jobID string, scope Scope, call Call) Output {
	var args sendKeysArgs
	if err := decode(call.Args, &args); err != nil {
		return Fail(err)
	}
	if args.WaitMS < 0 || args.WaitMS > maxSendKeysWaitMS {
		return Fail(invalid(msg.T("wait_ms must be between 0 and %d milliseconds"), maxSendKeysWaitMS))
	}
	if args.SubmitDelayMS < 0 || args.SubmitDelayMS > maxSubmitDelayMS {
		return Fail(invalid(msg.T("submit_delay_ms must be between 0 and %d milliseconds"), maxSubmitDelayMS))
	}
	if args.SubmitDelayMS > 0 && (!args.Paste || !args.Enter) {
		return Fail(invalid("%s", msg.T("submit_delay_ms applies only to paste submission (paste=true and enter=true)")))
	}
	if args.Paste {
		if err := validatePasteText(args.Keys, args.AllowControl); err != nil {
			return Fail(err)
		}
	}
	tabID, err := r.resolveTab(ctx, jobID, scope, args.TabID)
	if err != nil {
		return Fail(err)
	}
	if err := r.takeoverWriteError(tabID); err != nil {
		return Fail(err)
	}
	var encoded []byte
	if !args.Paste {
		encoded, err = EncodeKeys(args.Keys, args.Enter)
		if err != nil {
			return Fail(err)
		}
	}
	// User-input arbitration: refuse to write when the shell input line
	// changed after this job last observed it, unless the call forces
	// through with full knowledge. Screens without a comparable input line
	// (a running command, the alternate screen, program output) are not
	// checked. A failed snapshot degrades to an explicit note instead of
	// silently skipping the check.
	screen, snapshotErr := r.deps.Terminal.Snapshot(ctx, tabID)
	before, err := r.commandState(ctx, tabID)
	if err != nil {
		return Fail(err)
	}
	arbitrationNote := ""
	buffered, cursor, predictable := "", 0, false
	if snapshotErr != nil {
		arbitrationNote = msg.T("; the terminal input state could not be verified (snapshot failed), so the input was written directly")
	} else {
		buffered, cursor, predictable = arbitrationInput(screen, before.Running)
		if predictable && r.state(jobID).pendingInput(tabID, buffered, cursor) {
			if !args.Force {
				return Fail(ErrUserInputPending)
			}
			arbitrationNote = msg.T("; force=true: written even though the terminal had new input")
		}
	}
	// Mode-aware newline guard: with bracketed-paste off, the real encoder
	// maps LF to CR, so a paste containing newlines would submit even with
	// enter=false. The guard must match the actual terminal mode, and a
	// failed snapshot fails closed (mode unconfirmed).
	if args.Paste && strings.Contains(args.Keys, "\n") && (snapshotErr != nil || !screen.BracketedPaste) {
		return Fail(invalid("%s", msg.T("Bracketed paste is not enabled in the current terminal, so newlines in the paste would be encoded as carriage returns and submitted early; split it into multiple send_keys calls (or enable bracketed paste and try again)")))
	}
	sameLockSubmit := true
	literalGuarded := false
	if _, ok := r.deps.Terminal.(PasteLiteralTerminal); ok {
		literalGuarded = true
	}
	// The write phase is bounded so a terminal that stops accepting input
	// (a stalled channel or a write gate held behind one) fails this call
	// instead of hanging the run; the submit delay is added on top.
	writeBudget := sendKeysWriteTimeout
	if args.Paste && args.Enter {
		writeBudget += sendKeysSubmitDelay(args)
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, writeBudget)
	defer cancelWrite()
	if args.Paste {
		delay := sendKeysSubmitDelay(args)
		if submitter, ok := r.deps.Terminal.(PasteSubmitTerminal); ok {
			// The same-lock implementer owns the in-lock literal-newline guard.
			literalGuarded = true
			err = submitter.WritePasteSubmit(writeCtx, tabID, args.Keys, args.Enter, delay)
			if err != nil && args.Enter && !errors.Is(err, session.ErrPasteGuarded) && !errors.Is(err, session.ErrUnsupported) && !errors.Is(err, session.ErrTabNotFound) {
				// The paste block may already be written while the Enter
				// never left — a write failure, a mode flip, a close, or a
				// cancellation during the submit delay all land here. The
				// caller must verify the screen instead of retrying blindly;
				// the operation ID on the failure marks the uncertainty.
				err = msg.Errorf("The paste and Enter are submitted under the same write lock, so the paste block may have been written while Enter was not sent; check the screen and do not blindly resend: %w", err)
			}
		} else {
			sameLockSubmit = false
			err = r.writePasteSplit(writeCtx, tabID, args.Keys, args.Enter, delay)
		}
	} else {
		err = r.deps.Terminal.Write(writeCtx, tabID, encoded)
	}
	if err != nil && ctx.Err() == nil && errors.Is(writeCtx.Err(), context.DeadlineExceeded) {
		err = msg.Errorf("Sending keys timed out: the terminal did not accept input within %s and may be unresponsive; the keys may still arrive later, so read the screen before deciding whether to retry: %w", writeBudget, err)
	}
	if err != nil {
		// The write was initiated: its outcome is uncertain, so the failure
		// carries the same operation ID as a success would.
		result := Fail(err)
		result.OperationID = operationID(jobID, call.ID, "send_keys")
		return result
	}
	if r.deps.Audit != nil {
		_ = r.deps.Audit(context.WithoutCancel(ctx), AuditEntry{SessionID: scope.SessionID, AssetID: scope.AssetID, Kind: "takeover", Payload: map[string]any{"keys": "<redacted>", "enter": args.Enter, "paste": args.Paste, "tab": tabID}})
	}
	r.observePostWriteInput(jobID, tabID, buffered, cursor, predictable, args, encoded)
	var proofScreen Screen
	var proofErr error
	if args.Paste {
		proofScreen, proofErr = r.deps.Terminal.Snapshot(ctx, tabID)
	}
	// The anchor is the sequence read before the write, so output the keys
	// produce immediately can never land before it.
	anchor := ""
	if snapshotErr == nil && screen.Seq > 0 {
		anchor = msg.Sprintf(" (screen sequence %d)", screen.Seq)
	}
	var result Output
	if args.WaitMS == 0 {
		result = OK(msg.Sprintf("Sent%s", anchor))
	} else if _, ok := r.deps.Terminal.(CommandStateTerminal); !ok {
		result = OK(msg.Sprintf("Sent%s; this terminal does not support OSC 133 command tracking, so whether the command finished cannot be confirmed. Use wait_for to check for new output.", anchor))
	} else {
		result = r.waitCommandFinish(ctx, tabID, before, args.WaitMS)
	}
	if args.Paste {
		result = withSubmissionProof(proofScreen, proofErr, result)
		if note := pasteLiteralNote(args.Keys); note != "" {
			result.Text += note
			result.Notes += note
		}
	}
	if !sameLockSubmit && args.Paste && args.Enter {
		result.Notes += "; paste and Enter were written as separate writes (terminal lacks the combined paste-submit lock); user input could interleave between them"
		result.Text += msg.T("; paste and Enter are written separately, so user input may be inserted between them")
	}
	if args.Paste && !literalGuarded {
		result.Notes += "; paste mode guard is a pre-write snapshot only; the terminal has no write-lock guarded literal paste, so an on→off mode flip during the write window is not covered"
		result.Text += msg.T("; the paste mode guard is only a snapshot taken before writing, and the terminal provides no literal guard under the write lock, so the on-to-off switch window is not covered")
	}
	result.Notes += arbitrationNote
	result.Text += arbitrationNote
	result.OperationID = operationID(jobID, call.ID, "send_keys")
	return result
}

// writePasteSplit is the fallback when the terminal cannot hold one write
// lock across the paste block, the submit delay, and the Enter key. The
// paste part prefers the write-lock guarded literal capability; the
// intermediate failure states are reported explicitly so the caller never
// blindly retries a partially submitted paste.
func (r *Registry) writePasteSplit(ctx context.Context, tabID, text string, enter bool, delay time.Duration) error {
	if literal, ok := r.deps.Terminal.(PasteLiteralTerminal); ok {
		if err := literal.WritePasteLiteral(ctx, tabID, text); err != nil {
			return err
		}
	} else {
		terminal, ok := r.deps.Terminal.(PasteTerminal)
		if !ok {
			return msg.New("This terminal does not support atomic paste writes")
		}
		if err := terminal.WritePaste(ctx, tabID, text); err != nil {
			return err
		}
	}
	if !enter {
		return nil
	}
	timer := time.NewTimer(delay)
	select {
	case <-ctx.Done():
		_ = timer.Stop()
		return msg.Errorf("The paste block was written but Enter was not sent; check the screen and do not blindly resend: %w", ctx.Err())
	case <-timer.C:
	}
	if err := r.deps.Terminal.Write(ctx, tabID, []byte("\r")); err != nil {
		return msg.Errorf("The paste block was written but sending Enter failed; check the screen and do not blindly resend: %w", err)
	}
	return nil
}

// observePostWriteInput refreshes the job's input baseline after its own
// write: deterministic text/paste writes predict the resulting buffer, and
// unpredictable control keys fall back to the live post-write screen so new
// user input still trips the next arbitration check.
func (r *Registry) observePostWriteInput(jobID, tabID, buffered string, cursor int, predictable bool, args sendKeysArgs, encoded []byte) {
	state := r.state(jobID)
	if predictable {
		if args.Paste {
			if args.Enter {
				state.observeInput(tabID, "", 0)
				return
			}
			if predicted, predictedCursor, ok := predictedInput(buffered, cursor, []byte(args.Keys)); ok {
				state.observeInput(tabID, predicted, predictedCursor)
				return
			}
		} else if predicted, predictedCursor, ok := predictedInput(buffered, cursor, encoded); ok {
			state.observeInput(tabID, predicted, predictedCursor)
			return
		}
	}
	ctx := context.Background()
	if screen, err := r.deps.Terminal.Snapshot(ctx, tabID); err == nil {
		commandState, stateErr := r.commandState(ctx, tabID)
		r.observeArbitrationInput(jobID, tabID, screen, stateErr == nil && commandState.Running)
	}
}

func withSubmissionProof(screen Screen, snapshotErr error, result Output) Output {
	result.WriteConfirmed = true
	result.Notes = "write_confirmed acknowledges the terminal input writes only; submitted_seq is the post-write terminal output sequence anchor, not proof that the remote application accepted a turn"
	if snapshotErr == nil {
		seq := screen.Seq
		result.SubmittedSeq = &seq
		result.Text += fmt.Sprintf(" (submitted_seq=%d)", seq)
	} else {
		result.Text += msg.T("; the underlying input write was confirmed, but the output sequence is unavailable")
		result.Notes += "; the output sequence could not be read after the acknowledged writes"
	}
	result.Text += msg.T("; submitted_seq is the terminal output sequence anchor after the write and does not mean the remote program has accepted the input")
	return result
}

// takeoverWriteError refuses a chat-agent terminal write while a takeover
// owns the tab, so the two never type into the same input line at once.
func (r *Registry) takeoverWriteError(tabID string) error {
	if r.deps.TakeoverActive != nil && r.deps.TakeoverActive(tabID) {
		return ErrTakeoverActive
	}
	return nil
}

// anchorBeyondLatest rejects an output anchor newer than the tab's latest
// sequence: the stream would clamp it and silently read nothing.
func anchorBeyondLatest(sinceSeq, latest uint64) error {
	if sinceSeq > latest {
		return invalid(msg.T("since_seq=%d is beyond this terminal's latest sequence %d; it may be an anchor from another terminal, so call read_screen first to get this terminal's screen sequence"), sinceSeq, latest)
	}
	return nil
}

func (r *Registry) terminalCreate(ctx context.Context, jobID string, scope Scope, call Call) Output {
	var args struct {
		Title      string `json:"title"`
		Command    string `json:"command"`
		Background bool   `json:"background"`
		AssetID    string `json:"asset_id"`
		Connect    bool   `json:"connect"`
		SessionID  string `json:"session_id"`
		Durable    string `json:"durable"`
		WaitMS     *int   `json:"durable_wait_ms"`
	}
	if err := decode(call.Args, &args); err != nil {
		return Fail(err)
	}
	durableMode, err := normalizeDurableMode(args.Durable, args.WaitMS)
	if err != nil {
		return Fail(err)
	}
	if err := checkTerminalCreateTarget(scope, args.AssetID, args.SessionID); err != nil {
		return Fail(err)
	}
	// The Create capability is checked before any connection is initiated: a
	// missing capability never burns a connector call or leaves an unreported
	// residual session behind.
	terminal, ok := r.deps.Terminal.(CreateTerminal)
	if !ok {
		return Fail(msg.New("The terminal service is not configured"))
	}
	sessionID := scope.SessionID
	if args.SessionID != "" {
		sessionID = args.SessionID
	}
	connected := false
	operation := operationID(jobID, call.ID, "terminal_create")
	identityNote := ""
	if args.AssetID != "" {
		if strings.TrimSpace(args.AssetID) != args.AssetID {
			return Fail(invalid("%s", msg.T("asset_id cannot contain leading or trailing whitespace")))
		}
		if r.deps.ResolveAssetSession == nil && r.deps.ResolveAssetSessionIdentity == nil {
			return Fail(msg.New("Creating terminals by asset is not configured"))
		}
		var identity AssetIdentity
		if call.ConnectedSessionID != "" {
			// The pre-key connect already established and verified this exact
			// session: reuse it directly and re-verify that precise session,
			// never resolving or connecting a second time within the call.
			sessionID = call.ConnectedSessionID
			connected = true
			if len(call.AssetIdentities) > 0 {
				identity = call.AssetIdentities[0]
			}
			if failure, checkErr := r.validateExecutionAssetIdentity(ctx, sessionID, identity, call.AssetIdentities); checkErr != nil {
				failure.Text += msg.Sprintf("; the established session session_id=%s was kept as a leftover resource (not cleaned up automatically)", sessionID)
				failure.OperationID = operation
				return failure
			}
		} else {
			resolved, resolvedIdentity, resolveErr := r.resolveAssetSessionForCreate(ctx, args.AssetID, &identityNote)
			identity = resolvedIdentity
			if len(call.AssetIdentities) > 0 {
				// The pre-resolved identity bound to the operation key is
				// authoritative for validation; the tool's own resolution only
				// supplies the session target. A bound identity also means the
				// operation is verifiable, so no unverifiable note applies.
				identity = call.AssetIdentities[0]
				identityNote = ""
			}
			if resolveErr != nil {
				// Connecting is an uncertain mutation that leaves a residual
				// session behind, so it happens only on explicit opt-in and only
				// for an explicit not-connected verdict; forbidden, unsupported,
				// and transient resolver failures propagate untouched.
				if !args.Connect || !errors.Is(resolveErr, ErrNoLiveSession) {
					return Fail(resolveErr)
				}
				// When the operation already binds an identity, the reconnect
				// must land on that exact identity: a reconfigured asset fails
				// closed with the residual session and operation ID visible.
				var bound AssetIdentity
				if len(call.AssetIdentities) > 0 {
					bound = call.AssetIdentities[0]
				}
				connectedID, connectedIdentity, failure := r.connectAssetSession(ctx, jobID, call, args.AssetID, resolveErr, bound, len(call.AssetIdentities) > 0)
				if failure != nil {
					return *failure
				}
				sessionID = connectedID
				connected = true
				if len(call.AssetIdentities) == 0 {
					call.AssetIdentities = []AssetIdentity{connectedIdentity}
				}
			} else {
				sessionID = resolved
				// Re-validate the resolved identity at execution time: the
				// session's bound identity must match, and so must the identity
				// bound to the operation key. A replaced asset never receives the
				// mutation and the old result is never attributed to it.
				if failure, checkErr := r.validateExecutionAssetIdentity(ctx, sessionID, identity, call.AssetIdentities); checkErr != nil {
					return failure
				}
			}
		}
	}
	if sessionID == "" {
		return Fail(msg.New("The current AI scope has no sessionId"))
	}
	creation, err := r.createWithDurable(ctx, terminal, sessionID, CreateTerminalOptions{Title: args.Title, Command: args.Command}, durableMode, args.WaitMS)
	created := creation.created
	if err != nil {
		failure := Fail(err)
		// The connect may have happened before the outcome key was computed
		// (recorded path) or right here; either way the residual session is
		// named.
		residualSession := call.ConnectedSessionID
		if connected {
			residualSession = sessionID
		}
		if residualSession != "" {
			failure.Text = msg.Sprintf("Failed to create the tab: %v. The established connection session_id=%s was kept as a leftover resource (not cleaned up automatically). Check the terminal and connection state before deciding what to do next.", err, residualSession)
		}
		// The create was initiated: its outcome is uncertain, so the failure
		// carries the same operation ID as a success would.
		failure.OperationID = operation
		return failure
	}
	r.state(jobID).rememberCreatedTab(created.TabID, sessionID)
	handle := TerminalHandle{TabID: created.TabID, SessionID: sessionID}.String()
	detail := fmt.Sprintf("tab_id=%s", created.TabID)
	if args.AssetID != "" {
		detail += fmt.Sprintf(", asset_id=%s", args.AssetID)
	}
	if connected || call.ConnectedSessionID != "" {
		detail += msg.Sprintf(", and a new connection session_id=%s was established", sessionID)
	}
	if created.Title != "" {
		detail += msg.Sprintf(", titled \"%s\"", created.Title)
	}
	detail += ", handle=" + handle
	if args.Command != "" {
		detail += msg.T(", and the start command was sent")
	}
	detail += durableSummary(creation)
	if durableMode == DurableModeOff && created.Durable {
		detail += msg.T(", note: durable=off was requested, but the session layer still created a persistent terminal")
	}
	createdTab := &CreatedTerminal{TabID: created.TabID, SessionID: sessionID, Title: created.Title, Handle: handle}
	if args.Background {
		// The background branch deliberately omits the public Terminal field
		// (the tab opens detached); CreatedTab still carries the identity
		// for the durable outcome record so replays and result queries can
		// restore it.
		return Output{OK: true, Text: msg.Sprintf("Created a detached terminal in the background (%s); AI can work in it, and the user can take over in \"Background sessions\"%s", detail, identityNote), OperationID: operation, Notes: identityNote, CreatedTab: createdTab}
	}
	return Output{OK: true, Text: msg.Sprintf("Created a terminal tab and showed it in the foreground (%s); AI is working in it, and the user can take over input at any time%s", detail, identityNote), OperationID: operation, Notes: identityNote,
		Terminal: createdTab, CreatedTab: createdTab}
}

// resolveAssetSessionForCreate resolves the asset's live session, preferring
// the identity-aware resolver so the operation can bind to and re-validate
// the immutable asset identity. When the identity genuinely cannot be
// evidenced (device or inline session), the session the identity resolver
// itself resolved carries the operation with the unverifiable note; a
// resolver that resolved nothing and no configured plain resolver produce a
// visible error, never a nil call.
func (r *Registry) resolveAssetSessionForCreate(ctx context.Context, assetID string, identityNote *string) (string, AssetIdentity, error) {
	if r.deps.ResolveAssetSessionIdentity != nil {
		sessionID, identity, err := r.deps.ResolveAssetSessionIdentity(ctx, assetID)
		if err == nil || !errors.Is(err, ErrAssetIdentityUnverifiable) {
			return sessionID, identity, err
		}
		if sessionID != "" {
			*identityNote = msg.T("; the asset identity cannot be verified (the target session has no asset identity proof, so the operation is not bound to an asset identity)")
			return sessionID, AssetIdentity{}, nil
		}
	}
	if r.deps.ResolveAssetSession == nil {
		return "", AssetIdentity{}, msg.New("The asset identity cannot be verified and asset session resolution is not configured")
	}
	*identityNote = msg.T("; the asset identity cannot be verified (identity resolution is not configured, so the operation is not bound to an asset identity)")
	sessionID, err := r.deps.ResolveAssetSession(ctx, assetID)
	return sessionID, AssetIdentity{}, err
}

// validateExecutionAssetIdentity re-validates the resolved identity at
// execution time: the session's bound identity must match the resolved
// identity, and the pre-resolved identity bound to the operation key must
// match too. A replaced asset fails closed instead of receiving the
// mutation or the old result. An unevidenced resolved identity (the
// unverifiable path) has nothing to compare against: the operation carries
// its unverifiable mark and no mismatch is invented — but a bound identity
// still requires an exact match, so an operation recorded against a
// specific identity never lands on an unverifiable session.
func (r *Registry) validateExecutionAssetIdentity(ctx context.Context, sessionID string, resolved AssetIdentity, bound []AssetIdentity) (Output, error) {
	if checker, ok := r.deps.Terminal.(SessionAssetIdentityResolver); ok && resolved.AssetID != "" && resolved.ConfigFingerprint != "" {
		boundIdentity, err := checker.SessionAssetIdentity(ctx, sessionID)
		if err != nil {
			return Fail(msg.Errorf("Asset identity verification failed: %w", err)), err
		}
		if boundIdentity != resolved {
			return Fail(msg.Errorf("The asset was replaced between resolution and execution (%s -> %s); nothing was run", resolved.AssetID, boundIdentity.AssetID)), ErrAssetIdentityChanged
		}
	}
	if len(bound) > 0 && bound[0] != resolved {
		return Fail(msg.New("The asset was replaced between recording and running the operation; nothing was run")), ErrAssetIdentityChanged
	}
	return Output{}, nil
}

// connectedSessionAssetIdentity fetches the connected session's identity and
// requires a complete, non-empty identity (asset ID plus config fingerprint)
// naming the requested asset: a connector that attached a different asset, a
// same-ID session on a different configuration, or a session whose identity
// cannot be read fails closed instead of creating a tab on the wrong one.
// When the operation already carries a bound identity, the connected
// identity must match it in full.
func (r *Registry) connectedSessionAssetIdentity(ctx context.Context, sessionID, assetID string, bound AssetIdentity, hasBound bool) (AssetIdentity, error) {
	checker, ok := r.deps.Terminal.(SessionAssetIdentityResolver)
	if !ok {
		return AssetIdentity{}, msg.Errorf("The asset identity cannot be verified (the terminal does not support reading the session identity): %w", ErrAssetIdentityChanged)
	}
	identity, err := checker.SessionAssetIdentity(ctx, sessionID)
	if err != nil {
		return AssetIdentity{}, msg.Errorf("Asset identity verification failed: %w", err)
	}
	if identity.AssetID == "" || identity.ConfigFingerprint == "" {
		return AssetIdentity{}, msg.Errorf("The asset identity of the session established by the connection is incomplete (asset_id=%q): %w", identity.AssetID, ErrAssetIdentityChanged)
	}
	if identity.AssetID != assetID {
		return AssetIdentity{}, msg.Errorf("The session established by the connection belongs to asset %s, not the requested %s: %w", identity.AssetID, assetID, ErrAssetIdentityChanged)
	}
	if hasBound && identity != bound {
		return AssetIdentity{}, msg.Errorf("The identity of the session established by the connection (%s@%s) does not match the identity bound to the operation (%s@%s): %w",
			identity.AssetID, identity.ConfigFingerprint, bound.AssetID, bound.ConfigFingerprint, ErrAssetIdentityChanged)
	}
	return identity, nil
}

// connectAssetSession establishes a new session for assetID after an
// explicit ErrNoLiveSession verdict with the connect=true opt-in, and
// verifies the connected session's complete identity before any create
// proceeds. The connected session ID is returned on every path — success,
// connect error with a partial session, and identity failure — so the
// caller can name the residual and the durable ledger can persist it the
// moment the connect returns. A missing Create capability or connector
// never burns a connect.
func (r *Registry) connectAssetSession(ctx context.Context, jobID string, call Call, assetID string, resolveErr error, bound AssetIdentity, hasBound bool) (string, AssetIdentity, *Output) {
	if _, ok := r.deps.Terminal.(CreateTerminal); !ok {
		failure := Fail(msg.New("The terminal service is not configured"))
		return "", AssetIdentity{}, &failure
	}
	if r.deps.AssetConnector == nil {
		failure := Fail(msg.Errorf("Failed to resolve the asset session: %v. The current environment does not support AI connecting to hosts automatically.", resolveErr))
		return "", AssetIdentity{}, &failure
	}
	connectedID, connectErr := r.deps.AssetConnector.ConnectAsset(ctx, assetID)
	if connectedID != "" {
		// Persist the progress residual the moment the connect returns —
		// before identity verification and the create — so a crash before
		// the final completion still leaves the residual recoverable.
		if err := r.progressDurableConnectResidual(ctx, jobID, call, connectedID); err != nil {
			failure := Fail(msg.Errorf("The connection was established (session_id=%s), but writing the execution record failed: %w. The established session was kept as a leftover resource (not cleaned up automatically).", connectedID, err))
			failure.OperationID = operationID(jobID, call.ID, "terminal_create")
			return connectedID, AssetIdentity{}, &failure
		}
	}
	if connectErr != nil {
		failure := Fail(msg.Errorf("Failed to resolve the asset session: %v. Failed to establish a new connection: %w", resolveErr, connectErr))
		if connectedID != "" {
			failure.Text += msg.Sprintf("; the established session session_id=%s was kept as a leftover resource (not cleaned up automatically)", connectedID)
		}
		failure.OperationID = operationID(jobID, call.ID, "terminal_create")
		return connectedID, AssetIdentity{}, &failure
	}
	identity, identityErr := r.connectedSessionAssetIdentity(ctx, connectedID, assetID, bound, hasBound)
	if identityErr != nil {
		failure := Fail(identityErr)
		failure.Text += msg.Sprintf("; the established session session_id=%s was kept as a leftover resource (not cleaned up automatically)", connectedID)
		failure.OperationID = operationID(jobID, call.ID, "terminal_create")
		return connectedID, AssetIdentity{}, &failure
	}
	return connectedID, identity, nil
}

// progressDurableConnectResidual persists the attempt's progress residual on
// the durable ledger the moment a connect returns, before identity
// verification and the create. It only runs for recorded operations, whose
// claim row exists; non-recorded calls have no claim to update. The write
// runs on a detached context with a bounded timeout: the connect may have
// outlived the caller's patience, but the residual must still land.
func (r *Registry) progressDurableConnectResidual(ctx context.Context, jobID string, call Call, sessionID string) error {
	if r.deps.DurableOutcomes == nil || sessionID == "" || r.deps.Outcome == nil || call.AuthorizationID == "" {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), durableOutcomeWriteTimeout)
	defer cancel()
	return r.deps.DurableOutcomes.ProgressOutcome(writeCtx, operationID(jobID, call.ID, "terminal_create"), sessionID)
}

// validateTargetIdentitySet requires exactly one complete identity per
// target session, with at least one target and no duplicate identities: a
// missing, extra, empty, or repeated identity fails closed with zero
// execution. It validates a single resolution sequence — the pre-resolved
// set bound to the operation key and the tool's own execution resolution
// each go through it independently.
func validateTargetIdentitySet(sessionIDs []string, identities []AssetIdentity) error {
	if len(sessionIDs) == 0 {
		return msg.Errorf("The target resolved to nothing: %w", ErrAssetIdentityChanged)
	}
	if len(identities) != len(sessionIDs) {
		return msg.Errorf("The number of target identities does not match the number of sessions (%d sessions, %d identities): %w", len(sessionIDs), len(identities), ErrAssetIdentityChanged)
	}
	seen := make(map[AssetIdentity]struct{}, len(identities))
	for index, identity := range identities {
		if identity.AssetID == "" || identity.ConfigFingerprint == "" {
			return msg.Errorf("The asset identity of target %s is empty: %w", sessionIDs[index], ErrAssetIdentityChanged)
		}
		if _, exists := seen[identity]; exists {
			return msg.Errorf("Duplicate target asset identity (%s@%s): %w", identity.AssetID, identity.ConfigFingerprint, ErrAssetIdentityChanged)
		}
		seen[identity] = struct{}{}
	}
	return nil
}

// validateBoundTargetIdentities requires the identity sequence bound to the
// operation key to carry exactly one complete identity per target session
// and to agree with the tool's own resolution per index and as independent
// multisets. The two sequences stay separate so a mismatch can never be
// masked by comparing a slice with itself.
func validateBoundTargetIdentities(sessionIDs []string, resolved, bound []AssetIdentity) error {
	if len(bound) != len(sessionIDs) {
		return msg.Errorf("The number of operation binding identities does not match the number of sessions (%d sessions, %d identities): %w", len(sessionIDs), len(bound), ErrAssetIdentityChanged)
	}
	for index, identity := range bound {
		if identity.AssetID == "" || identity.ConfigFingerprint == "" {
			return msg.Errorf("The operation binding identity %s is empty: %w", sessionIDs[index], ErrAssetIdentityChanged)
		}
		if identity != resolved[index] {
			return msg.Errorf("The target asset was replaced between recording and running the operation (%s -> %s): %w", bound[index].AssetID, resolved[index].AssetID, ErrAssetIdentityChanged)
		}
	}
	if !assetIdentitySetsEqual(bound, resolved) {
		return msg.Errorf("The target asset was replaced between recording and running the operation: %w", ErrAssetIdentityChanged)
	}
	return nil
}

// validateExecutionTargetIdentities re-validates each target session's
// currently bound identity at execution time: a session rebound to a
// different asset since resolution fails closed instead of receiving the
// mutation.
func (r *Registry) validateExecutionTargetIdentities(ctx context.Context, sessionIDs []string, resolved []AssetIdentity) (Output, error) {
	if checker, ok := r.deps.Terminal.(SessionAssetIdentityResolver); ok {
		for index, sessionID := range sessionIDs {
			boundIdentity, err := checker.SessionAssetIdentity(ctx, sessionID)
			if err != nil {
				return Fail(msg.Errorf("Asset identity verification failed: %w", err)), err
			}
			if boundIdentity != resolved[index] {
				return Fail(msg.Errorf("The target asset was replaced between resolution and execution (%s -> %s); nothing was run", resolved[index].AssetID, boundIdentity.AssetID)), ErrAssetIdentityChanged
			}
		}
	}
	return Output{}, nil
}

// assetIdentitySetsEqual compares two identity sets as multisets: every
// identity appears the same number of times on both sides.
func assetIdentitySetsEqual(a, b []AssetIdentity) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[AssetIdentity]int, len(a))
	for _, identity := range a {
		counts[identity]++
	}
	for _, identity := range b {
		counts[identity]--
	}
	for _, count := range counts {
		if count != 0 {
			return false
		}
	}
	return true
}

func (r *Registry) terminalRename(ctx context.Context, jobID string, scope Scope, raw []byte) Output {
	var args struct {
		TabID string `json:"tab_id"`
		Title string `json:"title"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	// AI renames are custom titles exactly like manual renames, but a blank
	// title (which clears the custom title for a manual rename) is rejected so
	// the assistant never silently discards a title the user chose.
	if strings.TrimSpace(args.Title) == "" {
		return Fail(msg.New("title cannot be empty"))
	}
	tabID, err := r.resolveTab(ctx, jobID, scope, args.TabID)
	if err != nil {
		return Fail(err)
	}
	terminal, ok := r.deps.Terminal.(RenameTerminal)
	if !ok {
		return Fail(msg.New("The terminal service is not configured"))
	}
	if err := terminal.Rename(ctx, tabID, args.Title); err != nil {
		return Fail(err)
	}
	return OK(msg.Sprintf("Renamed terminal tab %s to \"%s\"", tabID, args.Title))
}

// sendKeysWriteTimeout bounds the write phase of one send_keys call (gate
// wait plus channel write).
var sendKeysWriteTimeout = 20 * time.Second

func sendKeysSubmitDelay(args sendKeysArgs) time.Duration {
	if args.SubmitDelayMS > 0 {
		return time.Duration(args.SubmitDelayMS) * time.Millisecond
	}
	return time.Duration(defaultSubmitDelayMS) * time.Millisecond
}

const (
	maxSendKeysWaitMS = 10_000
	busyReturnGraceMS = 1_500
	commandTailLines  = 10
)

// waitCommandFinish polls the tab command state after a send_keys write until
// the newly started command finishes, the wait budget expires, or the
// pre-existing busy state resolves. A pre-write Sequence of 0 is not evidence
// of missing OSC 133 support (a fresh shell has not run its first command
// yet), so the wait budget is always honored and only the outcome is
// reported. The exit code shown is always bound to the command this wait
// observed finish, never to an earlier one.
func (r *Registry) waitCommandFinish(ctx context.Context, tabID string, before CommandState, waitMS int) Output {
	waitContext, cancel := context.WithTimeout(ctx, time.Duration(waitMS)*time.Millisecond)
	defer cancel()
	if before.Running {
		return r.waitBusyClear(ctx, waitContext, tabID, before.Sequence)
	}
	for {
		if err := ctx.Err(); err != nil {
			return Fail(err)
		}
		state, err := r.commandState(waitContext, tabID)
		if err != nil {
			return Fail(err)
		}
		if state.Sequence > before.Sequence && !state.Running {
			return r.commandFinishOutput(ctx, tabID, state, before.Sequence+1, msg.T("Command completed"))
		}
		if waitContext.Err() != nil {
			if state.Running || state.Sequence > before.Sequence {
				return r.commandFinishOutput(ctx, tabID, state, before.Sequence+1, msg.T("Wait ended; the command is still running"))
			}
			headline := msg.T("Wait ended; no new command start was observed")
			if before.Sequence == 0 {
				headline += msg.T(" (the terminal may not support OSC 133, so the result is unverified)")
			} else {
				headline += msg.T(" (expected if the text was sent without pressing Enter)")
			}
			return r.commandFinishOutput(ctx, tabID, state, before.Sequence+1, headline)
		}
		select {
		case <-waitContext.Done():
		case <-time.After(r.deps.pollInterval()):
		}
	}
}

// waitBusyClear handles a write that landed while a command was already
// running: it returns as soon as that command finishes, or after a short
// grace period with an explicit busy note instead of burning the full wait.
// The busy command's own sequence is the minimum for exit-code attribution.
func (r *Registry) waitBusyClear(ctx, waitContext context.Context, tabID string, busySeq uint64) Output {
	grace, cancel := context.WithTimeout(waitContext, busyReturnGraceMS*time.Millisecond)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return Fail(err)
		}
		state, err := r.commandState(grace, tabID)
		if err != nil {
			return Fail(err)
		}
		if !state.Running {
			return r.commandFinishOutput(ctx, tabID, state, busySeq, msg.T("A command was already running when sending, and it has now ended"))
		}
		if grace.Err() != nil {
			return r.commandFinishOutput(ctx, tabID, state, busySeq, msg.T("A command was already running before sending, and it is still running (this keystroke went to that program)"))
		}
		select {
		case <-grace.Done():
		case <-time.After(r.deps.pollInterval()):
		}
	}
}

// commandFinishOutput renders the wait outcome. The exit code is reported
// only when the state's code is bound to a command at or after minExitSeq
// (the tracker stamps the sequence of the command whose 133;D carried the
// code); otherwise the result is explicitly exit-unknown and must not be
// recorded or replayed as exit 0.
func (r *Registry) commandFinishOutput(ctx context.Context, tabID string, state CommandState, minExitSeq uint64, headline string) Output {
	screen, err := r.deps.Terminal.Snapshot(ctx, tabID)
	if err != nil {
		return Fail(err)
	}
	text := headline
	output := Output{OK: true, Text: text}
	if state.HasLastExitCode && state.ExitCodeSequence >= minExitSeq {
		text += msg.Sprintf(", exit code %d", state.LastExitCode)
		output.ExitCode = state.LastExitCode
	} else {
		output.ExitUnknown = true
	}
	text += msg.Sprintf("\nCommand number %d, screen number %d\nEnd of screen:\n%s", state.Sequence, screen.Seq, tailText(screen, commandTailLines))
	output.Text = text
	return output
}

func tailText(screen Screen, maxLines int) string {
	lines := screen.Tail
	if len(lines) == 0 {
		lines = strings.Split(screen.Text, "\n")
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func (r *Registry) waitFor(ctx context.Context, jobID string, scope Scope, raw []byte, maximumSeconds int) Output {
	var args struct {
		Pattern   *string  `json:"pattern"`
		TimeoutMS int64    `json:"timeout_ms"`
		SinceSeq  uint64   `json:"since_seq"`
		TabID     string   `json:"tab_id"`
		QuietMS   int64    `json:"quiet_ms"`
		TabIDs    []string `json:"tab_ids"`
		Mode      string   `json:"mode"`
		Lines     int      `json:"lines"`
	}
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	if args.TimeoutMS == 0 {
		args.TimeoutMS = 10_000
	}
	if args.TimeoutMS < 1 || args.TimeoutMS > int64(maximumSeconds)*1000 {
		return Fail(invalid(msg.T("timeout_ms is out of the 1-%d millisecond range"), maximumSeconds*1000))
	}
	if args.QuietMS < 0 || args.QuietMS > int64(maximumSeconds)*1000 {
		return Fail(invalid(msg.T("quiet_ms is out of the 0-%d millisecond range"), maximumSeconds*1000))
	}
	if args.Lines < 0 || args.Lines > maxWaitLines {
		return Fail(invalid(msg.T("lines must be between 0 and %d"), maxWaitLines))
	}
	if args.Mode != "" && args.Mode != "any" && args.Mode != "all" {
		return Fail(invalid("%s", msg.T("mode must be any or all")))
	}
	if (args.Pattern == nil || *args.Pattern == "") && args.QuietMS == 0 && args.Lines == 0 {
		return Fail(invalid("%s", msg.T("pattern cannot be empty; it can be omitted only when quiet_ms or lines is greater than 0")))
	}
	if args.TabID != "" && len(args.TabIDs) > 0 {
		return Fail(invalid("%s", msg.T("tab_id and tab_ids cannot be used together")))
	}
	if len(args.TabIDs) == 1 {
		args.TabID = args.TabIDs[0]
		args.TabIDs = nil
	}
	pattern := ""
	if args.Pattern != nil {
		pattern = *args.Pattern
	}
	regex, err := CompileWaitPattern(pattern)
	if err != nil {
		return Fail(invalid(msg.T("Invalid regular expression: %v"), err))
	}
	// Every step, tab resolution included, runs under the wait deadline so
	// the call always ends with its structured outcome within timeout_ms.
	waitContext, cancel := context.WithTimeout(ctx, time.Duration(args.TimeoutMS)*time.Millisecond)
	defer cancel()
	if args.Lines > 0 || len(args.TabIDs) > 1 {
		mode := args.Mode
		if mode == "" {
			mode = "all"
		}
		tabIDs := args.TabIDs
		if len(tabIDs) == 0 {
			tabIDs = []string{args.TabID}
		}
		var matcher *regexp.Regexp
		if pattern != "" {
			matcher = regex
		}
		result := r.waitForTabs(waitContext, jobID, scope, tabIDs, matcher, pattern, args.Lines, args.QuietMS, mode, args.SinceSeq)
		if matcher != nil && result.Wait != nil {
			result.Notes += "; the pattern was matched only against output produced after each tab's anchor, not against text already on screen"
			result.Text += msg.T("; pattern matches only new output after each tab's anchor, not what is already on screen")
		}
		return result
	}
	tabID, err := r.waitResolveTab(waitContext, jobID, scope, args.TabID)
	if err != nil {
		if waitContext.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			return legacyWaitTimeoutOutput(args.TabID, nil, Screen{})
		}
		return Fail(err)
	}
	if args.QuietMS > 0 {
		if _, ok := r.deps.Terminal.(WaitSnapshotTerminal); !ok {
			return Fail(msg.New("This terminal does not support synchronous quiet snapshots"))
		}
	}
	if args.SinceSeq > 0 {
		return r.waitForNewOutput(waitContext, tabID, regex, pattern, args.SinceSeq, args.QuietMS)
	}
	ticker := time.NewTicker(r.deps.pollInterval())
	defer ticker.Stop()
	var lastTail []string
	var lastScreen Screen
	for {
		screen, snapshotErr := r.waitSnapshot(waitContext, tabID, args.QuietMS > 0)
		if snapshotErr != nil {
			// The wait budget exhausted mid-snapshot is the wait's own
			// timeout: surface the structured timeout output with the last
			// observed screen, not a raw context error.
			if waitContext.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				return legacyWaitTimeoutOutput(tabID, lastTail, lastScreen)
			}
			return Fail(snapshotErr)
		}
		tail := screen.Tail
		if len(tail) == 0 {
			tail = strings.Split(screen.Text, "\n")
		}
		if len(tail) > 30 {
			tail = tail[len(tail)-30:]
		}
		lastTail, lastScreen = tail, screen
		if MatchWaitLines(regex, tail) && (args.QuietMS == 0 || screen.IdleMS >= args.QuietMS) {
			output := OK(waitSatisfiedText(pattern, screen.IdleMS, args.QuietMS))
			output.Wait = &WaitOutcome{Mode: "single", Satisfied: true, Tabs: []WaitTabOutcome{{
				TabID: tabID, Matched: true, IdleMS: screen.IdleMS, ToSeq: screen.Seq, Note: msg.T("Matched from the end of the visible screen; no output anchor"),
			}}}
			return output
		}
		select {
		case <-waitContext.Done():
			if ctx.Err() != nil {
				return Fail(ctx.Err())
			}
			return legacyWaitTimeoutOutput(tabID, tail, screen)
		case <-ticker.C:
		}
	}
}

func legacyWaitTimeoutOutput(tabID string, tail []string, screen Screen) Output {
	if len(tail) > 10 {
		tail = tail[len(tail)-10:]
	}
	return Output{Text: msg.Sprintf("Wait timed out. Recent output:\n%s", strings.Join(tail, "\n")), ExitCode: 1,
		Wait: &WaitOutcome{Mode: "single", TimedOut: true, Tabs: []WaitTabOutcome{{
			TabID: tabID, IdleMS: screen.IdleMS, ToSeq: screen.Seq, Note: msg.T("Matched from the end of the visible screen; no output anchor"),
		}}}}
}

func waitSatisfiedText(pattern string, idleMS, quietMS int64) string {
	if quietMS == 0 {
		return msg.T("Pattern appeared")
	}
	if pattern == "" {
		return msg.Sprintf("The terminal has been quiet for %dms (required: %dms)", idleMS, quietMS)
	}
	return msg.Sprintf("Pattern appeared, and the terminal has been quiet for %dms (required: %dms)", idleMS, quietMS)
}

// waitSnapshot reads the wait target's screen, bounded by ctx even when the
// terminal read itself blocks.
func (r *Registry) waitSnapshot(ctx context.Context, tabID string, synchronized bool) (Screen, error) {
	return boundedCall(ctx, func() (Screen, error) {
		if synchronized {
			return r.deps.Terminal.(WaitSnapshotTerminal).WaitSnapshot(ctx, tabID)
		}
		return r.deps.Terminal.Snapshot(ctx, tabID)
	})
}

// waitOutputSince reads output after seq for a wait, bounded by ctx.
func (r *Registry) waitOutputSince(ctx context.Context, tabID string, seq uint64, maxBytes int) ([]byte, uint64, uint64, error) {
	type page struct {
		data          []byte
		start, latest uint64
	}
	result, err := boundedCall(ctx, func() (page, error) {
		data, start, latest, err := r.outputSince(ctx, tabID, seq, maxBytes)
		return page{data: data, start: start, latest: latest}, err
	})
	return result.data, result.start, result.latest, err
}

// waitResolveTab resolves a wait target, bounded by ctx.
func (r *Registry) waitResolveTab(ctx context.Context, jobID string, scope Scope, requested string) (string, error) {
	return boundedCall(ctx, func() (string, error) {
		return r.resolveReadableTab(ctx, jobID, scope, requested)
	})
}

// waitForNewOutput matches only output produced after the anchor sequence, so
// content that was already on screen can never false-match. The scan cursor
// advances through the new output in bounded windows, carrying an overlap so
// patterns spanning a window seam still match; every byte after the anchor is
// scanned at least once (evicted bytes are flagged in the timeout output).
func (r *Registry) waitForNewOutput(waitContext context.Context, tabID string, regex *regexp.Regexp, pattern string, sinceSeq uint64, quietMS int64) Output {
	cols, rows := 80, 24
	if screen, err := r.waitSnapshot(waitContext, tabID, quietMS > 0); err == nil {
		cols, rows = screen.Cols, screen.Rows
	}
	ticker := time.NewTicker(r.deps.pollInterval())
	defer ticker.Stop()
	scanPos := sinceSeq
	var carry []byte
	var recent []string
	gap := false
	matched := false
	toSeq := sinceSeq
	first := true
	for {
		data, start, latest, err := r.waitOutputSince(waitContext, tabID, scanPos, waitScanBytes)
		if err != nil {
			if waitContext.Err() != context.DeadlineExceeded {
				return Fail(err)
			}
			data, start, latest = nil, scanPos, toSeq
		} else if first {
			if err := anchorBeyondLatest(sinceSeq, latest); err != nil {
				return Fail(err)
			}
			first = false
		}
		toSeq = latest
		if start > scanPos {
			gap = true
		}
		window := append(carry, data...)
		rendered := renderOutputDiff(window, cols, rows)
		matched = matched || MatchWaitLines(regex, rendered)
		if matched && quietMS == 0 {
			output := OK(msg.Sprintf("Pattern appeared (new output, screen sequence %d)", latest))
			output.Wait = &WaitOutcome{Mode: "single", Satisfied: true, Tabs: []WaitTabOutcome{{
				TabID: tabID, Matched: true, FromSeq: sinceSeq, ToSeq: latest,
			}}}
			return output
		}
		if matched && quietMS > 0 {
			screen, snapshotErr := r.waitSnapshot(waitContext, tabID, quietMS > 0)
			if snapshotErr != nil && waitContext.Err() != context.DeadlineExceeded {
				return Fail(snapshotErr)
			}
			if snapshotErr == nil && screen.IdleMS >= quietMS {
				output := OK(msg.Sprintf("%s (new output, screen number %d)", waitSatisfiedText(pattern, screen.IdleMS, quietMS), latest))
				output.Wait = &WaitOutcome{Mode: "single", Satisfied: true, Tabs: []WaitTabOutcome{{
					TabID: tabID, Matched: true, IdleMS: screen.IdleMS, FromSeq: sinceSeq, ToSeq: latest,
				}}}
				return output
			}
		}
		if len(data) > 0 {
			recent = rendered
			keep := waitScanOverlap
			if keep > len(window) {
				keep = len(window)
			}
			carry = append(carry[:0], window[len(window)-keep:]...)
			scanPos = start + uint64(len(data))
		}
		select {
		case <-waitContext.Done():
			if waitContext.Err() == context.DeadlineExceeded {
				shown := recent
				if len(shown) > 10 {
					shown = shown[len(shown)-10:]
				}
				text := msg.Sprintf("Wait timed out; new output after anchor %d", sinceSeq)
				if gap {
					text += msg.T(" (some output has been evicted)")
				}
				note := ""
				if gap {
					note = msg.T("Some output has been evicted")
				}
				return Output{Text: text + ":\n" + strings.Join(shown, "\n"), ExitCode: 1,
					Wait: &WaitOutcome{Mode: "single", TimedOut: true, Tabs: []WaitTabOutcome{{
						TabID: tabID, FromSeq: sinceSeq, ToSeq: toSeq, Note: note,
					}}}}
			}
			return Fail(waitContext.Err())
		case <-ticker.C:
		}
	}
}
