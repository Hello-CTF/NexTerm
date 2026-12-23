package production

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fs/conditional"
	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	sshfs "github.com/Hello-CTF/NexTerm/internal/fs/ssh"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const fsReadDefaultMaxBytes = 8 << 20

const (
	fsRangeReadDefaultMaxBytes = 256 << 10
	fsRangeReadMaxBytes        = 4 << 20
)

// StagedBlobResolver resolves the relative path (id/name) in a blob Stage/Reserve response to a server-side staged
// file path; satisfied by *server.BlobStore and injected only in the server-side assembly. On desktop it is nil,
// and localPath values of fs_upload/fs_download etc. are real local paths chosen by the user via system dialogs, used as-is.
type StagedBlobResolver interface {
	ResolveStagedPath(rel, userID string) (string, error)
	// ReserveStagedWrite grants and holds the byte budget for a server-side write into a resolved staged path until
	// release is called, or returns a user-facing error when the owner's staging quota or the disk threshold leaves
	// no room. A positive size is all the write needs; without one it may grow to whatever is left.
	ReserveStagedWrite(path, userID string, size int64) (budget int64, release func(), err error)
}

// resolveStagedLocalPath resolves localPath as a staged reference to a server staged file in the server-side assembly.
// No real local paths exist on the browser side, so absolute paths are refused, keeping /rpc from becoming an arbitrary
// server file read/write channel; resolution failures are treated as nonexistent, never falling back to CWD-relative paths.
func resolveStagedLocalPath(ctx context.Context, staged StagedBlobResolver, path string) (string, error) {
	if staged == nil {
		if resolved, ok, err := platform.MobileDownloadPath(path); ok {
			if err != nil {
				return "", ipc.NewError(ipc.CodeInternal, msg.Sprintf("Unable to create the app download directory: %s", err.Error()))
			}
			return resolved, nil
		}
		return path, nil
	}
	if filepath.IsAbs(path) {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("Argument error: a local path in web mode must be a staged reference"))
	}
	userID, _ := ipc.UserIDFromContext(ctx)
	resolved, err := staged.ResolveStagedPath(path, userID)
	if err != nil {
		return "", ipc.NewError(ipc.CodeNotFound, msg.T("The staged file does not exist or has expired")).WithDetail(map[string]any{
			"resource": "local_staging", "reason": "staged_not_found",
		})
	}
	return resolved, nil
}

// resolveStagedWriteTarget resolves a path the server is about to write to and returns its byte budget with the
// release of that budget, which the caller must call once the write is over; release is always non-nil and safe to
// call more than once. A zero budget means unlimited, which is always the case on desktop where the path is the
// user's own choice.
func resolveStagedWriteTarget(ctx context.Context, staged StagedBlobResolver, path string) (string, int64, func(), error) {
	resolved, err := resolveStagedLocalPath(ctx, staged, path)
	if err != nil {
		return resolved, 0, func() {}, err
	}
	limit, release, err := reserveStagedWrite(ctx, staged, resolved, 0)
	if err != nil {
		return "", 0, release, err
	}
	return resolved, limit, release, nil
}

// reserveStagedWrite is the second half of resolveStagedWriteTarget, for a write whose size is known only after its
// target is resolved.
func reserveStagedWrite(ctx context.Context, staged StagedBlobResolver, resolved string, size int64) (int64, func(), error) {
	if staged == nil {
		return 0, func() {}, nil
	}
	userID, _ := ipc.UserIDFromContext(ctx)
	limit, release, err := staged.ReserveStagedWrite(resolved, userID, size)
	if err != nil {
		return 0, func() {}, ipc.WrapError(ipc.CodeIO, err.Error(), err).WithDetail(map[string]any{
			"resource": "local_staging", "reason": "staging_quota",
		})
	}
	if release == nil {
		release = func() {}
	}
	return limit, release, nil
}

type fsTransferAttemptState uint8

const (
	fsTransferAttemptRunning fsTransferAttemptState = iota
	fsTransferAttemptCancelPending
	fsTransferAttemptEnded
	fsTransferAttemptRetention = 30 * time.Minute
	fsTransferExpiryRecheck    = time.Minute
)

type fsTransferAttemptKey struct {
	owner     string
	taskID    string
	attemptID string
}

type fsTransferCancellation struct {
	state     fsTransferAttemptState
	cancel    context.CancelFunc
	updatedAt time.Time
	inFlight  int
	timer     *time.Timer
	onExpire  func()
}

type fsTransferRegistry struct {
	mu       sync.Mutex
	attempts map[fsTransferAttemptKey]*fsTransferCancellation
	partials *fsPartialRegistry
}

func newFSTransferRegistry() *fsTransferRegistry {
	return &fsTransferRegistry{attempts: make(map[fsTransferAttemptKey]*fsTransferCancellation)}
}

func (r *fsTransferRegistry) pruneLocked(now time.Time) []func() {
	var expired []func()
	for key, entry := range r.attempts {
		if now.Sub(entry.updatedAt) < fsTransferAttemptRetention || (entry.state == fsTransferAttemptRunning && entry.inFlight > 0) {
			continue
		}
		delete(r.attempts, key)
		if entry.timer != nil {
			entry.timer.Stop()
		}
		if entry.cancel != nil {
			entry.cancel()
		}
		if entry.onExpire != nil {
			expired = append(expired, entry.onExpire)
		}
	}
	return expired
}

func runFSExpirations(expired []func()) {
	for _, expire := range expired {
		expire()
	}
}

func (r *fsTransferRegistry) scheduleLocked(key fsTransferAttemptKey, entry *fsTransferCancellation) {
	if entry.timer != nil {
		entry.timer.Stop()
	}
	delay := time.Until(entry.updatedAt.Add(fsTransferAttemptRetention))
	if delay < 0 {
		delay = 0
	}
	entry.timer = time.AfterFunc(delay, func() { r.expire(key, entry) })
}

func (r *fsTransferRegistry) expire(key fsTransferAttemptKey, entry *fsTransferCancellation) {
	r.mu.Lock()
	if r.attempts[key] != entry {
		r.mu.Unlock()
		return
	}
	if time.Since(entry.updatedAt) < fsTransferAttemptRetention {
		r.scheduleLocked(key, entry)
		r.mu.Unlock()
		return
	}
	if entry.state == fsTransferAttemptRunning && entry.inFlight > 0 {
		if entry.timer != nil {
			entry.timer.Stop()
		}
		entry.timer = time.AfterFunc(fsTransferExpiryRecheck, func() { r.expire(key, entry) })
		r.mu.Unlock()
		return
	}
	delete(r.attempts, key)
	if entry.timer != nil {
		entry.timer.Stop()
	}
	onExpire := entry.onExpire
	if entry.cancel != nil {
		entry.cancel()
	}
	r.mu.Unlock()
	if onExpire != nil {
		onExpire()
	}
}

func (r *fsTransferRegistry) touch(ctx context.Context, taskID, attemptID string) {
	key := fsTransferAttemptKey{owner: ipc.OwnerID(ctx), taskID: taskID, attemptID: attemptID}
	r.mu.Lock()
	if entry := r.attempts[key]; entry != nil && entry.state == fsTransferAttemptRunning {
		entry.updatedAt = time.Now()
		r.scheduleLocked(key, entry)
	}
	r.mu.Unlock()
}

func (r *fsTransferRegistry) enter(ctx context.Context, taskID, attemptID string) func() {
	key := fsTransferAttemptKey{owner: ipc.OwnerID(ctx), taskID: taskID, attemptID: attemptID}
	r.mu.Lock()
	if entry := r.attempts[key]; entry != nil && entry.state == fsTransferAttemptRunning {
		entry.inFlight++
		entry.updatedAt = time.Now()
		r.scheduleLocked(key, entry)
	}
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() { r.leave(ctx, taskID, attemptID) })
	}
}

func (r *fsTransferRegistry) leave(ctx context.Context, taskID, attemptID string) {
	key := fsTransferAttemptKey{owner: ipc.OwnerID(ctx), taskID: taskID, attemptID: attemptID}
	r.mu.Lock()
	if entry := r.attempts[key]; entry != nil && entry.state == fsTransferAttemptRunning && entry.inFlight > 0 {
		entry.inFlight--
		entry.updatedAt = time.Now()
		r.scheduleLocked(key, entry)
	}
	r.mu.Unlock()
}

func (r *fsTransferRegistry) close() {
	r.mu.Lock()
	for key, entry := range r.attempts {
		delete(r.attempts, key)
		if entry.timer != nil {
			entry.timer.Stop()
		}
		if entry.cancel != nil {
			entry.cancel()
		}
	}
	r.mu.Unlock()
	if r.partials != nil {
		r.partials.close()
	}
}

func (r *fsTransferRegistry) begin(ctx context.Context, taskID, attemptID string) (context.Context, string, func(), error) {
	return r.beginWithExpiry(ctx, taskID, attemptID, nil)
}

func (r *fsTransferRegistry) beginWithExpiry(ctx context.Context, taskID, attemptID string, onExpire func()) (context.Context, string, func(), error) {
	if taskID == "" {
		taskID = ids.New()
	}
	if attemptID == "" {
		attemptID = taskID
	}
	key := fsTransferAttemptKey{owner: ipc.OwnerID(ctx), taskID: taskID, attemptID: attemptID}
	now := time.Now()
	r.mu.Lock()
	expired := r.pruneLocked(now)
	defer func() {
		r.mu.Unlock()
		runFSExpirations(expired)
	}()
	if existing := r.attempts[key]; existing != nil {
		switch existing.state {
		case fsTransferAttemptCancelPending:
			existing.state = fsTransferAttemptEnded
			existing.updatedAt = now
			r.scheduleLocked(key, existing)
			return nil, "", nil, context.Canceled
		case fsTransferAttemptRunning:
			return nil, "", nil, ipc.NewError(ipc.Code("conflict"), msg.T("The file transfer task attempt is running"))
		default:
			return nil, "", nil, ipc.NewError(ipc.Code("conflict"), msg.T("The file transfer task attempt has ended"))
		}
	}
	transferCtx, cancel := context.WithCancel(ctx)
	entry := &fsTransferCancellation{state: fsTransferAttemptRunning, cancel: cancel, updatedAt: now, onExpire: onExpire, inFlight: 1}
	r.attempts[key] = entry
	r.scheduleLocked(key, entry)
	finish := func() {
		r.mu.Lock()
		if current := r.attempts[key]; current == entry && current.state == fsTransferAttemptRunning {
			current.state = fsTransferAttemptEnded
			current.inFlight = 0
			current.updatedAt = time.Now()
			r.scheduleLocked(key, current)
		}
		r.mu.Unlock()
		cancel()
	}
	return transferCtx, taskID, finish, nil
}

func (r *fsTransferRegistry) cancelLegacyLocked(owner, taskID string, now time.Time) (bool, error) {
	found := false
	ended := false
	for key, entry := range r.attempts {
		if key.owner != owner || key.taskID != taskID {
			continue
		}
		switch entry.state {
		case fsTransferAttemptRunning:
			if entry.cancel != nil {
				entry.cancel()
			}
			found = true
		case fsTransferAttemptCancelPending:
			found = true
		default:
			ended = true
		}
	}
	if found {
		return true, nil
	}
	if ended {
		return false, nil
	}
	for other := range r.attempts {
		if other.taskID == taskID {
			return false, ipc.NewError(ipc.CodeForbidden, msg.T("Cannot cancel another account's file transfer"))
		}
	}
	key := fsTransferAttemptKey{owner: owner, taskID: taskID, attemptID: taskID}
	r.attempts[key] = &fsTransferCancellation{state: fsTransferAttemptCancelPending, updatedAt: now}
	r.scheduleLocked(key, r.attempts[key])
	return true, nil
}

func (r *fsTransferRegistry) cancel(ctx context.Context, taskID, attemptID string) (bool, error) {
	if taskID == "" {
		return false, ipc.BadParam(msg.New("taskId cannot be empty"))
	}
	owner := ipc.OwnerID(ctx)
	now := time.Now()
	r.mu.Lock()
	expired := r.pruneLocked(now)
	defer func() {
		r.mu.Unlock()
		runFSExpirations(expired)
	}()
	if attemptID == "" {
		return r.cancelLegacyLocked(owner, taskID, now)
	}
	key := fsTransferAttemptKey{owner: owner, taskID: taskID, attemptID: attemptID}
	entry := r.attempts[key]
	if entry != nil {
		switch entry.state {
		case fsTransferAttemptRunning:
			if entry.cancel != nil {
				entry.cancel()
			}
			return true, nil
		case fsTransferAttemptCancelPending:
			return true, nil
		default:
			return false, nil
		}
	}
	for other := range r.attempts {
		if other.taskID == taskID && other.attemptID == attemptID {
			return false, ipc.NewError(ipc.CodeForbidden, msg.T("Cannot cancel another account's file transfer"))
		}
	}
	// A pending entry is a tombstone for a cancel RPC that wins the race with begin.
	r.attempts[key] = &fsTransferCancellation{state: fsTransferAttemptCancelPending, updatedAt: now}
	r.scheduleLocked(key, r.attempts[key])
	return true, nil
}

type fsRequest struct {
	SessionID     string `json:"sessionId"`
	Path          string `json:"path"`
	MaxBytes      int64  `json:"maxBytes"`
	Offset        int64  `json:"offset"`
	ContentBase64 string `json:"contentBase64"`
	Backup        bool   `json:"backup"`
	From          string `json:"from"`
	To            string `json:"to"`
	IsDir         bool   `json:"isDir"`
	Mode          uint32 `json:"mode"`
	Algo          string `json:"algo"`
	LocalPath     string `json:"localPath"`
	RemotePath    string `json:"remotePath"`
	TaskID        string `json:"taskId"`
	AttemptID     string `json:"attemptId"`
	Resume        bool   `json:"resume"`
	// ExpectedSize and ExpectedSHA256 make fs_write conditional: the file is
	// replaced only while it still has this size and SHA-256 digest.
	ExpectedSize   *int64 `json:"expectedSize,omitempty"`
	ExpectedSHA256 string `json:"expectedSha256,omitempty"`
}

type fsCancelRequest struct {
	TaskID    string `json:"taskId"`
	AttemptID string `json:"attemptId,omitempty"`
}

type fsTransferDiscardRequest struct {
	TaskID string `json:"taskId"`
}

type fsEntryDTO struct {
	Name          string  `json:"name"`
	Path          string  `json:"path"`
	Kind          string  `json:"kind"`
	Size          int64   `json:"size"`
	Mode          string  `json:"mode"`
	Owner         *string `json:"owner"`
	Group         *string `json:"group"`
	Mtime         int64   `json:"mtime"`
	SymlinkTarget *string `json:"symlinkTarget"`
	// TargetKind is "dir", "file" or "other" for a symlink whose target resolved, and omitted otherwise.
	TargetKind string `json:"targetKind,omitempty"`
	Hidden     bool   `json:"hidden,omitempty"`
}

type fsCapabilitiesDTO struct {
	// Chmod is "posix", "readonly" (Windows read-only attribute only) or "none".
	Chmod           string `json:"chmod"`
	Pack            bool   `json:"pack"`
	Extract         bool   `json:"extract"`
	CaseInsensitive bool   `json:"caseInsensitive"`
}

type fsRootDTO struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}

type fsRootsDTO struct {
	PathStyle    string             `json:"pathStyle"`
	Roots        []fsRootDTO        `json:"roots"`
	HomePath     *string            `json:"homePath"`
	Supported    bool               `json:"supported"`
	Capabilities *fsCapabilitiesDTO `json:"capabilities,omitempty"`
	// Channel names the protocol serving the files; ChannelReason says why an
	// SSH host uses SFTP although the helper file channel is enabled.
	Channel       string `json:"channel,omitempty"`
	ChannelReason string `json:"channelReason,omitempty"`
}

type fsReadDTO struct {
	Path          string `json:"path"`
	Size          int    `json:"size"`
	ContentBase64 string `json:"contentBase64"`
}

type fsRangeReadDTO struct {
	Path          string `json:"path"`
	Offset        int64  `json:"offset"`
	Size          int64  `json:"size"`
	ContentBase64 string `json:"contentBase64"`
	Truncated     bool   `json:"truncated"`
}

type rangeReadProvider interface {
	ReadRange(context.Context, string, int64, int64) ([]byte, int64, error)
}

// readRange uses the filesystem's own range read, or a seek on its streaming reader, so every file service that can
// read a file can also serve the viewers and the editor's probe.
func readRange(ctx context.Context, filesystem base.FileSystem, path string, offset, maxBytes int64) ([]byte, int64, error) {
	if provider, ok := filesystem.(rangeReadProvider); ok {
		return provider.ReadRange(ctx, path, offset, maxBytes)
	}
	reader, err := filesystem.OpenRead(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	defer reader.Close()
	size := reader.Size()
	if offset >= size {
		return []byte{}, size, nil
	}
	if offset > 0 {
		seeker, ok := reader.(io.Seeker)
		if !ok {
			if _, err := io.CopyN(io.Discard, reader, offset); err != nil {
				return nil, 0, err
			}
		} else if _, err := seeker.Seek(offset, io.SeekStart); err != nil {
			return nil, 0, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes))
	if err != nil {
		return nil, 0, err
	}
	return data, size, ctx.Err()
}

type sshPackDownloader interface {
	PackDownload(context.Context, string, string, sshfs.TransferOptions) (int64, error)
}

type sshExtractor interface {
	Extract(context.Context, string) (string, error)
}

func registerFSCommands(dispatcher *ipc.Dispatcher, sessions *session.Manager, staged StagedBlobResolver, uploadRegistries ...*fsChunkUploadRegistry) error {
	return registerFSCommandsWithAssets(dispatcher, sessions, staged, nil, uploadRegistries...)
}

// currentAssetOptions returns the stored options of an asset as they are now, which can differ from the snapshot a
// connected session carries when the asset was edited after connecting.
type currentAssetOptions func(ctx context.Context, assetID string) (any, bool)

func registerFSCommandsWithAssets(dispatcher *ipc.Dispatcher, sessions *session.Manager, staged StagedBlobResolver, assetOptions currentAssetOptions, uploadRegistries ...*fsChunkUploadRegistry) error {
	filesystem := func(ctx context.Context, sessionID string) (base.FileSystem, string, error) {
		transport, err := sessions.TransportFor(productionSessionRequestContext(ctx), sessionID)
		if err != nil {
			return nil, "", err
		}
		provider, ok := transport.(base.FileTransport)
		if !ok {
			return nil, transport.Kind(), base.ErrUnsupported
		}
		remote, err := provider.FileSystem(ctx)
		if err != nil {
			return nil, transport.Kind(), err
		}
		return remote, transport.Kind(), nil
	}
	transfers := newFSTransferRegistry()
	partials := newFSPartialRegistry(filesystem)
	transfers.partials = partials
	uploads := newFSChunkUploadRegistry()
	if len(uploadRegistries) > 0 && uploadRegistries[0] != nil {
		uploads = uploadRegistries[0]
	}
	partials.staging = uploads.downloadStaging
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "fs_roots", func(ctx context.Context, _ *ipc.Call, input fsRequest) (fsRootsDTO, error) {
				result := fsRootsDTO{PathStyle: string(base.PathStyleUnknown), Roots: make([]fsRootDTO, 0)}
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return fsRootsDTO{}, fsIPCError(kind, err)
				}
				result.Capabilities = productionFSCapabilities(base.FileCapabilities{})
				if transport, err := sessions.TransportFor(productionSessionRequestContext(ctx), input.SessionID); err == nil {
					result.Channel, result.ChannelReason = fileChannelStatus(ctx, filesystem, transport)
				}
				provider, ok := filesystem.(base.RootsProvider)
				if !ok {
					return result, nil
				}
				roots, err := awaitHost(ctx, filesystem, false, provider.Roots)
				if errors.Is(err, base.ErrUnsupported) {
					return result, nil
				}
				if err != nil {
					return fsRootsDTO{}, fsIPCError(kind, err)
				}
				result.PathStyle = string(roots.PathStyle)
				if result.PathStyle == "" {
					result.PathStyle = string(base.PathStyleUnknown)
				}
				result.HomePath = nullableProductionString(roots.HomePath)
				result.Supported = roots.Supported
				result.Capabilities = productionFSCapabilities(roots.Capabilities)
				result.Roots = make([]fsRootDTO, len(roots.Roots))
				for index, root := range roots.Roots {
					result.Roots[index] = fsRootDTO{Path: root.Path, Label: root.Label}
				}
				return result, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_list", func(ctx context.Context, _ *ipc.Call, input fsRequest) ([]fsEntryDTO, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return nil, fsIPCError(kind, err)
				}
				entries, err := awaitHost(ctx, filesystem, false, func(ctx context.Context) ([]base.FileEntry, error) {
					return filesystem.List(ctx, input.Path)
				})
				result := make([]fsEntryDTO, len(entries))
				for index, entry := range entries {
					result[index] = productionFSEntry(entry)
				}
				return result, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_read", func(ctx context.Context, _ *ipc.Call, input fsRequest) (fsReadDTO, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return fsReadDTO{}, fsIPCError(kind, err)
				}
				maxBytes := input.MaxBytes
				if maxBytes == 0 {
					maxBytes = fsReadDefaultMaxBytes
				}
				data, err := filesystem.ReadFile(ctx, input.Path, maxBytes)
				return fsReadDTO{Path: input.Path, Size: len(data), ContentBase64: base64.StdEncoding.EncodeToString(data)}, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_read_range", func(ctx context.Context, _ *ipc.Call, input fsRequest) (fsRangeReadDTO, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return fsRangeReadDTO{}, fsIPCError(kind, err)
				}
				if input.Offset < 0 {
					return fsRangeReadDTO{}, ipc.BadParam(msg.Errorf("offset cannot be negative"))
				}
				maxBytes := input.MaxBytes
				if maxBytes == 0 {
					maxBytes = fsRangeReadDefaultMaxBytes
				}
				if maxBytes < 0 || maxBytes > fsRangeReadMaxBytes {
					return fsRangeReadDTO{}, ipc.BadParam(msg.Errorf("maxBytes must be between 1 and %d bytes", fsRangeReadMaxBytes))
				}
				data, size, err := readRange(ctx, filesystem, input.Path, input.Offset, maxBytes)
				return fsRangeReadDTO{
					Path:          input.Path,
					Offset:        input.Offset,
					Size:          size,
					ContentBase64: base64.StdEncoding.EncodeToString(data),
					Truncated:     input.Offset+int64(len(data)) < size,
				}, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "fs_write", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				data, err := base64.StdEncoding.DecodeString(input.ContentBase64)
				if err != nil {
					return nil, ipc.BadParam(msg.Errorf("The file content is not valid Base64: %w", err))
				}
				transferCtx, _, finish, err := transfers.begin(ctx, input.TaskID, input.AttemptID)
				if err != nil {
					return nil, fsIPCError("", err)
				}
				defer finish()
				filesystem, kind, err := filesystem(transferCtx, input.SessionID)
				if err != nil {
					return nil, fsIPCError(kind, err)
				}
				if input.ExpectedSHA256 != "" || input.ExpectedSize != nil {
					return nil, fsIPCError(kind, writeFileExpected(transferCtx, filesystem, input, data))
				}
				return nil, fsIPCError(kind, filesystem.WriteFile(transferCtx, input.Path, data, input.Backup))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_create", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return nil, fsIPCError(kind, err)
				}
				return nil, createFileIPCError(kind, awaitChange(ctx, filesystem, func(ctx context.Context) error {
					return createFile(ctx, filesystem, input.Path)
				}))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_mkdir", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err == nil {
					err = awaitChange(ctx, filesystem, func(ctx context.Context) error {
						return fslocal.EnsureRemoteDir(ctx, filesystem, input.Path)
					})
				}
				return nil, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_mkdir_private", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				connected, err := sessions.SessionFor(productionSessionRequestContext(ctx), input.SessionID)
				if err != nil {
					return nil, fsIPCError("", err)
				}
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return nil, fsIPCError(kind, err)
				}
				options := connected.Asset().Options
				if assetOptions != nil {
					if current, ok := assetOptions(ctx, connected.Asset().ID); ok {
						options = current
					}
				}
				return nil, privateDirIPCError(kind, awaitChange(ctx, filesystem, func(ctx context.Context) error {
					return mkdirPrivate(ctx, filesystem, input.Path, privateDirParentForPath(options, input.Path))
				}))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_rename", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err == nil {
					err = awaitChange(ctx, filesystem, func(ctx context.Context) error {
						return filesystem.Rename(ctx, input.From, input.To)
					})
				}
				return nil, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_delete", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				switch {
				case err != nil:
				case input.IsDir:
					// Deleting a tree can rightly take minutes.
					err = filesystem.Delete(ctx, input.Path, true)
				default:
					err = awaitChange(ctx, filesystem, func(ctx context.Context) error {
						return filesystem.Delete(ctx, input.Path, false)
					})
				}
				return nil, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_chmod", func(ctx context.Context, _ *ipc.Call, input fsRequest) (any, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err == nil {
					err = awaitChange(ctx, filesystem, func(ctx context.Context) error {
						return filesystem.Chmod(ctx, input.Path, fs.FileMode(input.Mode))
					})
				}
				return nil, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_checksum", func(ctx context.Context, _ *ipc.Call, input fsRequest) (string, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return "", fsIPCError(kind, err)
				}
				value, err := filesystem.Checksum(ctx, input.Path, input.Algo)
				return value, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_cancel", func(ctx context.Context, _ *ipc.Call, input fsCancelRequest) (bool, error) {
				return transfers.cancel(ctx, input.TaskID, input.AttemptID)
			})
		},
		func() error {
			// The user cleared a failed or cancelled transfer: what it left for a resume goes.
			return ipc.Register(dispatcher, "fs_transfer_discard", func(ctx context.Context, _ *ipc.Call, input fsTransferDiscardRequest) (any, error) {
				if input.TaskID == "" {
					return nil, ipc.BadParam(msg.New("taskId cannot be empty"))
				}
				partials.discard(ipc.OwnerID(ctx), input.TaskID)
				return nil, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_upload", func(ctx context.Context, call *ipc.Call, input fsRequest) (int64, error) {
				transferCtx, taskID, finish, err := transfers.begin(ctx, input.TaskID, input.AttemptID)
				if err != nil {
					return 0, fsIPCError("", err)
				}
				defer finish()
				localPath, err := resolveStagedLocalPath(transferCtx, staged, input.LocalPath)
				if err != nil {
					return 0, err
				}
				filesystem, kind, err := filesystem(transferCtx, input.SessionID)
				if err != nil {
					return 0, fsIPCError(kind, err)
				}
				options := productionTransferOptions(transferCtx, call, taskID, input.Resume, func() {
					transfers.touch(transferCtx, taskID, transferAttemptID(taskID, input.AttemptID))
				})
				owner := ipc.OwnerID(ctx)
				spec := fsPartialSpec{upload: true, sessionID: input.SessionID, localPath: localPath, remotePath: input.RemotePath}
				options.Partial = partials.take(owner, taskID, spec, false)
				value, err := fslocal.Upload(transferCtx, localPath, filesystem, input.RemotePath, options)
				if options.Partial.Path() != "" {
					uploads.recordStagingTarget(context.WithoutCancel(ctx), fsChunkUploadKey{owner: owner, sessionID: input.SessionID}, &fsChunkUploadEntry{remotePath: input.RemotePath})
					partials.keep(owner, taskID, spec, options.Partial)
				}
				return value, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_download", func(ctx context.Context, call *ipc.Call, input fsRequest) (int64, error) {
				transferCtx, taskID, finish, err := transfers.begin(ctx, input.TaskID, input.AttemptID)
				if err != nil {
					return 0, fsIPCError("", err)
				}
				defer finish()
				localPath, err := resolveStagedLocalPath(transferCtx, staged, input.LocalPath)
				if err != nil {
					return 0, err
				}
				filesystem, kind, err := filesystem(transferCtx, input.SessionID)
				if err != nil {
					return 0, fsIPCError(kind, err)
				}
				options := productionTransferOptions(transferCtx, call, taskID, input.Resume, func() {
					transfers.touch(transferCtx, taskID, transferAttemptID(taskID, input.AttemptID))
				})
				if staged != nil {
					// Without its size every download would hold the whole quota, and only one could run.
					size, err := filesystem.Size(transferCtx, input.RemotePath)
					if err != nil {
						return 0, fsIPCError(kind, err)
					}
					// A file such as a log may grow until it is opened, and an empty one still names a size.
					maxBytes, release, err := reserveStagedWrite(transferCtx, staged, localPath, size+max(size/8, 1<<20))
					if err != nil {
						return 0, err
					}
					defer release()
					options.MaxBytes = maxBytes
				}
				owner := ipc.OwnerID(ctx)
				spec := fsPartialSpec{sessionID: input.SessionID, localPath: localPath, remotePath: input.RemotePath}
				tracked, ended := beginMobileSave(staged, localPath)
				// Nobody looks at a staged file of browser mode before the download ends, and the ledger has to find
				// a tracked one under its own name.
				options.Partial = partials.take(owner, taskID, spec, staged != nil || tracked)
				stagingFiles := []string{options.Partial.Path()}
				options.Staging = func(path string) {
					stagingFiles = append(stagingFiles, path)
					partials.staging.add(path)
				}
				value, err := fslocal.Download(transferCtx, filesystem, input.RemotePath, localPath, options)
				partials.keep(owner, taskID, spec, options.Partial)
				partials.staging.forgetDeleted(stagingFiles...)
				ended(err == nil)
				return value, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_pack_download", func(ctx context.Context, call *ipc.Call, input fsRequest) (int64, error) {
				transferCtx, taskID, finish, err := transfers.begin(ctx, input.TaskID, input.AttemptID)
				if err != nil {
					return 0, fsIPCError("", err)
				}
				defer finish()
				localPath, maxBytes, release, err := resolveStagedWriteTarget(transferCtx, staged, input.LocalPath)
				if err != nil {
					return 0, err
				}
				defer release()
				filesystem, kind, err := filesystem(transferCtx, input.SessionID)
				if err != nil {
					return 0, fsIPCError(kind, err)
				}
				provider, ok := filesystem.(sshPackDownloader)
				if !ok {
					return 0, terminalIPCError(base.ErrUnsupported)
				}
				var last sshfs.Progress
				tracked, ended := beginMobileSave(staged, localPath)
				var value int64
				pack := func(path string) (err error) {
					value, err = provider.PackDownload(transferCtx, input.RemotePath, path, sshfs.TransferOptions{MaxBytes: maxBytes, Progress: func(progress sshfs.Progress) {
						last = progress
						_ = ipc.Emit(transferCtx, call.Events, ipc.TopicFSProgress, fslocal.Progress{TaskID: taskID, Transferred: progress.Transferred, Total: progress.Total, Done: progress.Done})
					}})
					return err
				}
				if staged != nil || tracked {
					err = pack(localPath)
				} else {
					var stagingFile string
					err = fslocal.ReplaceFile(localPath, func(path string) {
						stagingFile = path
						partials.staging.add(path)
					}, pack)
					partials.staging.forgetDeleted(stagingFile)
				}
				ended(err == nil)
				if err != nil && transferCtx.Err() == nil {
					_ = ipc.Emit(transferCtx, call.Events, ipc.TopicFSProgress, fslocal.Progress{TaskID: taskID, Transferred: last.Transferred, Total: last.Total, Done: true, Error: err.Error()})
				}
				return value, fsIPCError(kind, err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fs_extract", func(ctx context.Context, _ *ipc.Call, input fsRequest) (string, error) {
				filesystem, kind, err := filesystem(ctx, input.SessionID)
				if err != nil {
					return "", fsIPCError(kind, err)
				}
				provider, ok := filesystem.(sshExtractor)
				if !ok {
					return "", terminalIPCError(base.ErrUnsupported)
				}
				value, err := provider.Extract(ctx, input.Path)
				return value, fsIPCError(kind, err)
			})
		},
		func() error {
			return registerFSChunkedCommands(dispatcher, filesystem, transfers, uploads)
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

// How long a listing or a single change waits for the file service. SFTP and WinRM report no progress while a large
// directory arrives, so their limit only catches a host that stopped answering.
var (
	fsAnswerTimeout     = 45 * time.Second
	fsSlowAnswerTimeout = 3 * time.Minute
)

// awaitHost runs one short file request and gives up with a *base.NoAnswerError when the host does not answer, or with
// ctx's error as soon as the caller gives up, even where the request itself cannot be interrupted.
func awaitHost[T any](ctx context.Context, filesystem base.FileSystem, change bool, request func(context.Context) (T, error)) (T, error) {
	limit := fsAnswerTimeout
	channel := base.FileChannelLocal
	if reporter, ok := filesystem.(base.FileChannelReporter); ok {
		channel = reporter.FileChannel()
	}
	remoteService := channel == base.FileChannelDevice || channel == base.FileChannelHelper
	if remoteService && !change {
		// These lookups give up by themselves once nothing arrives; a long listing may take longer than any fixed limit.
		return request(ctx)
	}
	// A local listing also gives up by itself, so for it the long limit is only a last resort.
	if !change || !remoteService && channel != base.FileChannelLocal {
		limit = fsSlowAnswerTimeout
	}
	return base.AwaitAnswer(ctx, limit, change, func(ctx context.Context, _ func()) (T, error) { return request(ctx) })
}

func awaitChange(ctx context.Context, filesystem base.FileSystem, request func(context.Context) error) error {
	_, err := awaitHost(ctx, filesystem, true, func(ctx context.Context) (struct{}, error) { return struct{}{}, request(ctx) })
	return err
}

// createFile creates an empty file only through a backend that can refuse an existing path atomically; a plain write
// would truncate whatever is already there.
func createFile(ctx context.Context, filesystem base.FileSystem, path string) error {
	creator, ok := filesystem.(base.FileCreator)
	if !ok {
		return msg.Errorf("%w: this file service cannot create a file without risking overwriting one with the same name", base.ErrUnsupported)
	}
	return creator.CreateFile(ctx, path)
}

func createFileIPCError(kind string, err error) error {
	if errors.Is(err, fs.ErrExist) {
		return ipc.WrapError(ipc.Code("conflict"), msg.Sprintf("A file or directory with that name already exists; nothing was created or changed: %s", err.Error()), err).WithDetail(map[string]any{
			"resource": "path", "reason": "exists",
		})
	}
	return fsIPCError(kind, err)
}

func fsIPCError(transportKind string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return ipc.WrapError(ipc.Code("cancelled"), msg.T("The file transfer was canceled"), err)
	}
	var noAnswer *base.NoAnswerError
	if errors.As(err, &noAnswer) {
		text := msg.T("The host did not answer in time. Refresh to try again. On a Mac, a permission prompt may be waiting on its screen, or NexTerm may need Full Disk Access there; a network drive that is not reachable can also cause this")
		if noAnswer.Change {
			text = msg.T("The host did not answer in time. The change may still take effect there; refresh to check before you try again")
		}
		return ipc.WrapError(ipc.CodeTimeout, text, err).WithDetail(map[string]any{"resource": "path", "reason": "no_answer"})
	}
	if errors.Is(err, base.ErrTransferTooLarge) {
		return ipc.WrapError(ipc.CodeIO, base.ErrTransferTooLarge.Error(), err).WithDetail(map[string]any{
			"resource": "local_staging", "reason": "too_large",
		})
	}
	if errors.Is(err, base.ErrNoMedia) {
		return ipc.WrapError(ipc.CodeIO, err.Error(), err).WithDetail(map[string]any{"resource": "path", "reason": "no_media"})
	}
	if errors.Is(err, conditional.ErrVersionMismatch) {
		return ipc.WrapError(ipc.Code("conflict"), msg.T("The file was changed after it was opened"), err).WithDetail(map[string]any{
			"resource": "path", "reason": "changed",
		})
	}
	if errors.Is(err, fs.ErrNotExist) {
		return ipc.WrapError(ipc.CodeNotFound, err.Error(), err).WithDetail(map[string]any{"resource": "path"})
	}
	if errors.Is(err, fs.ErrPermission) {
		return ipc.WrapError(ipc.CodeForbidden, err.Error(), err).WithDetail(map[string]any{"resource": "path", "reason": "permission_denied"})
	}
	if detail, ok := unsupportedDetail(err); ok {
		// The generic session wording would hide what is missing and what to upgrade.
		return ipc.WrapError(ipc.CodeUnsupported, detail, err)
	}
	classified := terminalIPCError(err)
	if errors.Is(err, session.ErrSessionNotFound) || errors.Is(err, session.ErrSessionClosed) || errors.Is(err, session.ErrDisconnected) || errors.Is(err, base.ErrDisconnected) {
		var appErr *ipc.Error
		if errors.As(classified, &appErr) {
			return appErr.WithDetail(map[string]any{"resource": "session"})
		}
	}
	var appErr *ipc.Error
	if !errors.As(classified, &appErr) || appErr.Code != ipc.CodeInternal {
		return classified
	}
	switch transportKind {
	case "ssh":
		return ipc.WrapError(ipc.CodeSFTP, err.Error(), err)
	case "winrm":
		return ipc.WrapError(ipc.CodeWinRM, err.Error(), err)
	case "device":
		return ipc.WrapError(ipc.CodeIO, err.Error(), err)
	}
	return classified
}

func transferAttemptID(taskID, attemptID string) string {
	if attemptID == "" {
		return taskID
	}
	return attemptID
}

func productionTransferOptions(ctx context.Context, call *ipc.Call, taskID string, resume bool, touch ...func()) fslocal.TransferOptions {
	if taskID == "" {
		taskID = ids.New()
	}
	return fslocal.TransferOptions{Resume: resume, TaskID: taskID, Progress: func(progress fslocal.Progress) {
		if len(touch) > 0 && touch[0] != nil {
			touch[0]()
		}
		_ = ipc.Emit(ctx, call.Events, ipc.TopicFSProgress, progress)
	}}
}

// productionFSCapabilities reports what the backend declared. A backend that declared nothing, or whose target
// environment is unknown, offers no optional operations: an implemented interface does not mean the target can
// run it (a Windows SFTP target without PowerShell has no tar or POSIX modes).
func productionFSCapabilities(declared base.FileCapabilities) *fsCapabilitiesDTO {
	if declared.Chmod == "" {
		declared = base.FileCapabilities{Chmod: base.ChmodNone}
	}
	return &fsCapabilitiesDTO{
		Chmod: string(declared.Chmod), Pack: declared.Pack, Extract: declared.Extract, CaseInsensitive: declared.CaseInsensitive,
	}
}

func productionFSEntry(entry base.FileEntry) fsEntryDTO {
	return fsEntryDTO{
		Name: entry.Name, Path: entry.Path, Kind: string(entry.Kind), Size: entry.Size, Mode: entry.Mode.String(),
		Owner: nullableProductionString(entry.Owner), Group: nullableProductionString(entry.Group), Mtime: entry.ModTime.UnixMilli(),
		SymlinkTarget: nullableProductionString(entry.SymlinkTarget), TargetKind: string(entry.TargetKind), Hidden: entry.Hidden,
	}
}

// exportLogMaxBytes clamps a log export to the staging write budget; requested <= 0 asks for the whole buffer
// and limit == 0 means unlimited.
func exportLogMaxBytes(requested int, limit int64) int {
	if limit <= 0 || limit > int64(math.MaxInt) {
		return requested
	}
	if requested <= 0 || int64(requested) > limit {
		return int(limit)
	}
	return requested
}

// unsupportedDetail returns the explanation a filesystem attached to
// base.ErrUnsupported, such as which component to upgrade.
func unsupportedDetail(err error) (string, bool) {
	var appErr *ipc.Error
	if errors.As(err, &appErr) || !errors.Is(err, base.ErrUnsupported) {
		return "", false
	}
	detail, ok := strings.CutPrefix(err.Error(), base.ErrUnsupported.Error()+": ")
	if !ok || strings.TrimSpace(detail) == "" {
		return "", false
	}
	return detail, true
}
