package production

import (
	"context"
	"sync"
	"time"

	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const (
	// fsPartialRetention matches the reaper, which removes an abandoned staged upload from the host after a day.
	fsPartialRetention = 24 * time.Hour
	fsPartialLimit     = 1024
)

// fsPartialSpec is what two attempts of a task must have in common to share a partial file.
type fsPartialSpec struct {
	upload     bool
	sessionID  string
	localPath  string
	remotePath string
}

type fsPartialKey struct {
	owner  string
	taskID string
}

type fsPartialEntry struct {
	spec    fsPartialSpec
	partial *fslocal.Partial
	keptAt  time.Time
}

// fsPartialRegistry keeps the partial files of interrupted transfers between the attempts of a task, until the task
// completes, is discarded, or this process ends.
type fsPartialRegistry struct {
	mu      sync.Mutex
	entries map[fsPartialKey]fsPartialEntry
	// filesystem reaches the host that holds the partial file of an upload.
	filesystem fsFilesystemResolver
	// staging records the partial files of downloads for the next start; nil records nothing.
	staging *downloadStagingRecord
	closed  bool
}

func newFSPartialRegistry(filesystem fsFilesystemResolver) *fsPartialRegistry {
	return &fsPartialRegistry{entries: map[fsPartialKey]fsPartialEntry{}, filesystem: filesystem}
}

// take hands out the partial file of a task, or an empty one. The registry forgets it until keep, so a second attempt
// running at the same time cannot write to the same file.
func (r *fsPartialRegistry) take(owner, taskID string, spec fsPartialSpec, inPlace bool) *fslocal.Partial {
	key := fsPartialKey{owner: owner, taskID: taskID}
	r.mu.Lock()
	entry, ok := r.entries[key]
	delete(r.entries, key)
	stale := r.staleLocked()
	r.mu.Unlock()
	if ok && entry.spec != spec {
		stale, ok = append(stale, fsStalePartial{owner: owner, entry: entry}), false
	}
	r.removeAll(stale)
	if ok {
		return entry.partial
	}
	return &fslocal.Partial{InPlace: inPlace}
}

// keep stores what a failed attempt left behind.
func (r *fsPartialRegistry) keep(owner, taskID string, spec fsPartialSpec, partial *fslocal.Partial) {
	if partial.Path() == "" {
		return
	}
	entry := fsPartialEntry{spec: spec, partial: partial, keptAt: time.Now()}
	key := fsPartialKey{owner: owner, taskID: taskID}
	r.mu.Lock()
	previous, replaced := r.entries[key]
	closed := r.closed
	if !closed {
		r.entries[key] = entry
	}
	r.mu.Unlock()
	if closed {
		r.remove(owner, entry)
	} else if replaced {
		r.remove(owner, previous)
	}
}

// discard deletes the partial file of a task the user gave up.
func (r *fsPartialRegistry) discard(owner, taskID string) {
	key := fsPartialKey{owner: owner, taskID: taskID}
	r.mu.Lock()
	entry, ok := r.entries[key]
	delete(r.entries, key)
	r.mu.Unlock()
	if ok {
		r.remove(owner, entry)
	}
}

// close deletes the partial downloads. Uploads need a connection, which is ending too: the staging reaper finds them.
func (r *fsPartialRegistry) close() {
	r.mu.Lock()
	entries := r.entries
	r.entries = map[fsPartialKey]fsPartialEntry{}
	r.closed = true
	r.mu.Unlock()
	for key, entry := range entries {
		if !entry.spec.upload {
			r.remove(key.owner, entry)
		}
	}
}

type fsStalePartial struct {
	owner string
	entry fsPartialEntry
}

// staleLocked removes and returns the entries that are too old, and the oldest beyond the limit.
func (r *fsPartialRegistry) staleLocked() []fsStalePartial {
	var stale []fsStalePartial
	drop := func(key fsPartialKey) {
		stale = append(stale, fsStalePartial{owner: key.owner, entry: r.entries[key]})
		delete(r.entries, key)
	}
	for key, entry := range r.entries {
		if time.Since(entry.keptAt) >= fsPartialRetention {
			drop(key)
		}
	}
	for len(r.entries) >= fsPartialLimit {
		var oldest fsPartialKey
		var oldestAt time.Time
		for key, entry := range r.entries {
			if oldestAt.IsZero() || entry.keptAt.Before(oldestAt) {
				oldest, oldestAt = key, entry.keptAt
			}
		}
		drop(oldest)
	}
	return stale
}

func (r *fsPartialRegistry) removeAll(stale []fsStalePartial) {
	for _, item := range stale {
		r.remove(item.owner, item.entry)
	}
}

func (r *fsPartialRegistry) remove(owner string, entry fsPartialEntry) {
	path := entry.partial.Path()
	if !entry.spec.upload {
		entry.partial.DiscardDownload()
		r.staging.forgetDeleted(path)
		return
	}
	// The host may be slow or gone; nobody waits for this, and the reaper is the fallback.
	go func() {
		ctx, cancel := context.WithTimeout(ownerContext(context.Background(), owner), 10*time.Second)
		defer cancel()
		var filesystem base.FileSystem
		filesystem, _, err := r.filesystem(ctx, entry.spec.sessionID)
		if err == nil && filesystem != nil {
			_ = filesystem.Delete(ctx, path, false)
		}
	}()
}
