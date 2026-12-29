package production

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// Variables so tests can stand in for a mobile host; Android saves/picked files return nil everywhere else.
var (
	mobileSaves         = platform.AndroidSaves
	pickedFiles         = platform.AndroidPickedFiles
	validateMobileShare = platform.ValidateMobileDownloadFile
	shareMobileFile     = platform.ShareFile
)

type localFileWritePartRequest struct {
	Path string `json:"path"`
	// Part names this write; every part of one file carries the same one.
	Part          string `json:"part"`
	Offset        int64  `json:"offset"`
	ContentBase64 string `json:"contentBase64"`
	// Last completes the file.
	Last bool `json:"last"`
	// Abort drops what was written so far instead of writing.
	Abort bool `json:"abort,omitempty"`
}

type localFileSaveReadyRequest struct {
	// Path is a mobile save target or a file below the app download directory.
	Path string `json:"path"`
	Name string `json:"name"`
}

type localFileSaveReadyDTO struct {
	Path string `json:"path"`
}

type localFileSavePendingDTO struct {
	Saves []platform.MobileSave `json:"saves"`
}

type localFileSaveSettleRequest struct {
	Path   string `json:"path"`
	Remove bool   `json:"remove"`
}

type localFileSaveReleaseRequest struct {
	Path string `json:"path"`
}

type localFileDiscardPickedRequest struct {
	Path string `json:"path"`
}

type localFileShareRequest struct {
	Path string `json:"path"`
}

// registerMobileSaveCommands serves the save and pick flows of the mobile shells. Writing in parts is for every
// desktop build: a large file must not cross the bridge as one string.
func registerMobileSaveCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "local_file_write_part", func(_ context.Context, _ *ipc.Call, input localFileWritePartRequest) (localFileWriteDTO, error) {
				return writeLocalFilePart(input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_file_save_ready", func(_ context.Context, _ *ipc.Call, input localFileSaveReadyRequest) (localFileSaveReadyDTO, error) {
				path := input.Path
				if resolved, ok, err := mobileDownloadPath(path); err != nil {
					return localFileSaveReadyDTO{}, localFolderError(err)
				} else if ok {
					path = resolved
				}
				if err := mobileSaves().Ready(path, input.Name); err != nil {
					return localFileSaveReadyDTO{}, mobileSaveError(err)
				}
				return localFileSaveReadyDTO{Path: path}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_file_save_pending", func(_ context.Context, _ *ipc.Call, _ struct{}) (localFileSavePendingDTO, error) {
				saves, err := mobileSaves().Pending()
				if err != nil {
					return localFileSavePendingDTO{}, localFolderError(err)
				}
				return localFileSavePendingDTO{Saves: saves}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_file_save_settle", func(_ context.Context, _ *ipc.Call, input localFileSaveSettleRequest) (any, error) {
				return nil, mobileSaveError(mobileSaves().Settle(input.Path, input.Remove))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_file_save_release", func(_ context.Context, _ *ipc.Call, input localFileSaveReleaseRequest) (localFileSaveReadyDTO, error) {
				path, err := mobileSaves().Release(input.Path)
				if err != nil {
					return localFileSaveReadyDTO{}, mobileSaveError(err)
				}
				return localFileSaveReadyDTO{Path: path}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_file_discard_picked", func(_ context.Context, _ *ipc.Call, input localFileDiscardPickedRequest) (any, error) {
				if err := pickedFiles().Discard(input.Path); err != nil {
					return nil, localFolderError(err)
				}
				return nil, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "local_file_share", func(_ context.Context, _ *ipc.Call, input localFileShareRequest) (bool, error) {
				path := input.Path
				if resolved, ok, err := mobileDownloadPath(path); err != nil {
					return false, localFolderError(err)
				} else if ok {
					path = resolved
				}
				resolved, err := validateMobileShare(path)
				if err != nil {
					return false, mobileSaveError(err)
				}
				return shareMobileFile(resolved), nil
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

// beginMobileSave tracks a download into the app download directory, so that it is published even when the page that
// asked for it is gone by the time it completes. tracked is false for every other target.
func beginMobileSave(staged StagedBlobResolver, path string) (tracked bool, ended func(complete bool)) {
	if staged != nil || !mobileSaves().Tracks(path) {
		return false, func(bool) {}
	}
	return true, mobileSaves().Begin(path)
}

func mobileSaveError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, platform.ErrOutsideMobileDownloads):
		return ipc.BadParam(err)
	default:
		return localFolderError(err)
	}
}

var localFilePartName = regexp.MustCompile(`^[0-9a-z]{8,40}$`)

// writeLocalFilePart is saveLocalFile for a file sent in parts. The parts collect in a hidden file next to the
// target, which appears complete or not at all; an existing entry is never replaced.
func writeLocalFilePart(input localFileWritePartRequest) (localFileWriteDTO, error) {
	path := input.Path
	if path == "" || !filepath.IsAbs(path) {
		return localFileWriteDTO{}, ipc.BadParam(msg.Errorf("The save path must be absolute"))
	}
	if !localFilePartName.MatchString(input.Part) || input.Offset < 0 {
		return localFileWriteDTO{}, ipc.BadParam(msg.Errorf("The part of the file is not valid"))
	}
	temporary := filepath.Join(filepath.Dir(path), "."+input.Part+platform.MobilePartSuffix)
	if input.Abort {
		if err := os.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return localFileWriteDTO{}, localFolderError(err)
		}
		return localFileWriteDTO{Path: path}, nil
	}
	data, err := base64.StdEncoding.DecodeString(input.ContentBase64)
	if err != nil {
		return localFileWriteDTO{}, ipc.BadParam(msg.Errorf("The file content is not valid Base64: %w", err))
	}
	size := input.Offset + int64(len(data))
	if size > localFileReadDefaultMaxBytes {
		return localFileWriteDTO{}, ipc.BadParam(msg.Errorf("The file is %d bytes, over the write limit of %d bytes", size, localFileReadDefaultMaxBytes))
	}
	exists := func() (bool, error) {
		_, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	flags := os.O_WRONLY
	if input.Offset == 0 {
		if taken, err := exists(); err != nil {
			return localFileWriteDTO{}, localFolderError(err)
		} else if taken {
			return localFileWriteDTO{Path: path, Exists: true}, nil
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return localFileWriteDTO{}, localFolderError(err)
		}
		flags |= os.O_CREATE | os.O_EXCL
	}
	if err := appendLocalFilePart(temporary, flags, input.Offset, data, input.Last); err != nil {
		_ = os.Remove(temporary)
		return localFileWriteDTO{}, err
	}
	if !input.Last {
		return localFileWriteDTO{Path: path, Bytes: int(size)}, nil
	}
	taken, err := exists()
	if err == nil && !taken {
		err = os.Rename(temporary, path)
	}
	if err != nil || taken {
		_ = os.Remove(temporary)
	}
	if err != nil {
		return localFileWriteDTO{}, localFolderError(err)
	}
	if taken {
		return localFileWriteDTO{Path: path, Exists: true}, nil
	}
	return localFileWriteDTO{Path: path, Bytes: int(size)}, nil
}

func appendLocalFilePart(temporary string, flags int, offset int64, data []byte, last bool) error {
	file, err := os.OpenFile(temporary, flags, 0o600)
	if err != nil {
		return localFolderError(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return localFolderError(err)
	}
	if info.Size() != offset {
		return ipc.BadParam(msg.Errorf("The part starts at byte %d, but %d bytes were received", offset, info.Size()))
	}
	if _, err := file.WriteAt(data, offset); err != nil {
		return localFolderError(err)
	}
	if last {
		if err := file.Sync(); err != nil {
			return localFolderError(err)
		}
	}
	if err := file.Close(); err != nil {
		return localFolderError(err)
	}
	return nil
}

// keepPickedKey moves a picked key file that is saved by its path out of the picker cache, which is cleared.
func keepPickedKey(path *string) error {
	if path == nil {
		return nil
	}
	kept, err := pickedFiles().Keep(*path)
	if err != nil {
		return localFolderError(err)
	}
	*path = kept
	return nil
}

// sweepMobileLeftovers deletes what an earlier process left behind: picked copies and incomplete parts.
func sweepMobileLeftovers(ctx context.Context, saves *platform.MobileSaves, picked *platform.PickedFiles, database *store.Store, started time.Time) {
	saves.SweepParts(started)
	if err := picked.Sweep(started, func(folder string) bool {
		return pickedKeyReferenced(ctx, database, folder)
	}); err != nil {
		slog.Warn("picked files of an earlier run were not deleted", "error", err)
	}
}

// pickedKeyReferenced reports whether a copy made by an old version may still be the key file of a host. A stored
// credential hides its path until the vault is unlocked, so any private key credential counts as a reference.
func pickedKeyReferenced(ctx context.Context, database *store.Store, folder string) bool {
	if database == nil {
		return true
	}
	q := query.Use(database.GORM())
	pattern := "%/wails-picker/" + strings.NewReplacer("%", "", "_", "").Replace(filepath.Base(folder)) + "/%"
	assets, err := q.AssetRow.WithContext(ctx).Where(q.AssetRow.KeyPath.Like(pattern), q.AssetRow.DeletedAt.IsNull()).Count()
	if err != nil || assets > 0 {
		return true
	}
	groups, err := q.AssetGroupRow.WithContext(ctx).Where(q.AssetGroupRow.DefaultKeyPath.Like(pattern)).Count()
	if err != nil || groups > 0 {
		return true
	}
	keys, err := q.CredentialRow.WithContext(ctx).Where(q.CredentialRow.Kind.Eq("private_key")).Count()
	return err != nil || keys > 0
}

// sweepKeptKeysOnUnlock deletes the kept key copies of deleted hosts and credentials. A credential hides its path, so
// this waits until the vault is open.
func sweepKeptKeysOnUnlock(credentialVault *vault.Vault, database *store.Store) {
	picked := pickedFiles()
	if picked == nil {
		return
	}
	started := time.Now().Add(-time.Second)
	sweep := func() { sweepKeptKeys(context.Background(), picked, credentialVault, database, started) }
	credentialVault.AddUnlockListener(func() { go sweep() })
	if credentialVault.Status().Unlocked {
		go sweep()
	}
}

func sweepKeptKeys(ctx context.Context, picked *platform.PickedFiles, credentialVault *vault.Vault, database *store.Store, started time.Time) {
	paths, err := savedKeyPaths(ctx, credentialVault, database)
	if err == nil {
		err = picked.SweepKept(started, paths)
	}
	if err != nil {
		slog.Warn("unused key copies were not deleted", "error", err)
	}
}

// savedKeyPaths returns every saved text that can hold the path of a key file. It fails when one cannot be read, so
// that a key still in use is never taken for an unused one.
func savedKeyPaths(ctx context.Context, credentialVault *vault.Vault, database *store.Store) ([]string, error) {
	q := query.Use(database.GORM())
	var paths []string
	assets, err := q.AssetRow.WithContext(ctx).Where(q.AssetRow.DeletedAt.IsNull()).Find()
	if err != nil {
		return nil, err
	}
	for _, row := range assets {
		paths = append(paths, row.OptionsJSON)
		if row.KeyPath != nil {
			paths = append(paths, *row.KeyPath)
		}
	}
	groups, err := q.AssetGroupRow.WithContext(ctx).Where(q.AssetGroupRow.DefaultKeyPath.IsNotNull()).Find()
	if err != nil {
		return nil, err
	}
	for _, row := range groups {
		paths = append(paths, *row.DefaultKeyPath)
	}
	credentials, err := q.CredentialRow.WithContext(ctx).Where(q.CredentialRow.Kind.Eq(vault.KindPrivateKey)).Find()
	if err != nil {
		return nil, err
	}
	for _, row := range credentials {
		plaintext, err := credentialVault.DecryptCredentialString(ctx, *row)
		if err != nil {
			return nil, err
		}
		if payload := vault.ParsePrivateKeyPayload(plaintext); payload.File != nil {
			paths = append(paths, *payload.File)
		}
	}
	return paths, nil
}
