package production

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
	fleetinventory "github.com/Hello-CTF/NexTerm/internal/fleet/inventory"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// WorkspaceShared returns the files of the data directory that this program writes for all accounts together. Their
// methods run inside a database transaction, so they take only the locks that are never held across a database call.
func (p *Production) WorkspaceShared() map[string]syncservice.E2EEWorkspaceShared {
	shared := map[string]syncservice.E2EEWorkspaceShared{}
	if service := p.Services.inventory; service != nil && service.watchFile != nil && service.watchManager != nil {
		shared[inventoryWatchStoreFileName] = sharedWatches{service}
	}
	if uploads := p.Services.fsUploads; uploads != nil && uploads.targetsPath != "" {
		shared[fsStagingTargetsFileName] = sharedStagingTargets{uploads}
	}
	return shared
}

type sharedWatches struct{ service *inventoryService }

func (s sharedWatches) Owned(userID string) ([]byte, int64, error) {
	watch, err := s.service.watchFile.Owned(userID)
	if err != nil || watch == nil {
		return nil, 0, err
	}
	content, err := json.Marshal(watch)
	return content, 1, err
}

func (s sharedWatches) Remove(userID string, content []byte) error {
	var watch fleetinventory.SSHWatch
	if err := json.Unmarshal(content, &watch); err != nil || watch.OwnerID != userID {
		return syncservice.ErrE2EEWorkspaceFileChanged
	}
	if _, active := s.service.watchManager.Status(userID); active { // it would write its record again
		return syncservice.ErrE2EEWorkspaceFileChanged
	}
	err := s.service.watchFile.RemoveOwned(watch)
	if errors.Is(err, fleetinventory.ErrSSHWatchChanged) {
		return syncservice.ErrE2EEWorkspaceFileChanged
	}
	if err == nil {
		s.service.mu.Lock()
		delete(s.service.watchResults, userID)
		s.service.mu.Unlock()
	}
	return err
}

type sharedStagingTargets struct{ uploads *fsChunkUploadRegistry }

// read returns the records of the file, and those of the account in the file or in memory. The lock is held.
func (s sharedStagingTargets) read(userID string) (file, owned []fsStagingTargetRecord, err error) {
	if _, err := atomicfile.ReadJSON(s.uploads.targetsPath, &file); err != nil {
		return nil, nil, err
	}
	for _, record := range slices.Concat(file, s.uploads.targets) {
		if record.Owner == userID && !slices.Contains(owned, record) {
			owned = append(owned, record)
		}
	}
	slices.SortFunc(owned, func(a, b fsStagingTargetRecord) int {
		return cmp.Or(strings.Compare(a.AssetID, b.AssetID), strings.Compare(a.Dir, b.Dir))
	})
	return file, owned, nil
}

func (s sharedStagingTargets) Owned(userID string) ([]byte, int64, error) {
	s.uploads.mu.Lock()
	defer s.uploads.mu.Unlock()
	_, owned, err := s.read(userID)
	if err != nil || len(owned) == 0 {
		return nil, 0, err
	}
	content, err := json.Marshal(owned)
	return content, int64(len(owned)), err
}

func (s sharedStagingTargets) Remove(userID string, content []byte) error {
	s.uploads.mu.Lock()
	defer s.uploads.mu.Unlock()
	for key := range s.uploads.entries {
		if key.owner == userID { // an upload is running
			return syncservice.ErrE2EEWorkspaceFileChanged
		}
	}
	file, owned, err := s.read(userID)
	if err != nil {
		return err
	}
	current, err := json.Marshal(owned)
	if err != nil {
		return err
	}
	if len(owned) == 0 || !bytes.Equal(current, content) {
		return syncservice.ErrE2EEWorkspaceFileChanged
	}
	theirs := func(record fsStagingTargetRecord) bool { return record.Owner == userID }
	if slices.ContainsFunc(file, theirs) {
		left := slices.DeleteFunc(file, theirs)
		if err := atomicfile.Write(s.uploads.targetsPath, 0o600, func(writer io.Writer) error { return json.NewEncoder(writer).Encode(left) }); err != nil {
			return err
		}
	}
	// A new slice: a sweep can still read the old one.
	s.uploads.targets = slices.DeleteFunc(slices.Clone(s.uploads.targets), theirs)
	return nil
}
