package sync

import (
	"context"
	stdsync "sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// localChangeDelay gathers a burst of writes, such as an import, into one round.
const localChangeDelay = 2 * time.Second

// changeSource is one place a kind keeps its local copy: a table, limited to writes naming one of columns when it has
// any, or the setting rows whose key starts with setting.
type changeSource struct {
	table   string
	columns []string
	setting string
}

func (c changeSource) matches(write store.Write) bool {
	if c.setting != "" {
		return write.Table == "setting" && write.HasPrefix(c.setting)
	}
	if write.Table != c.table {
		return false
	}
	for _, column := range c.columns {
		if write.Names(column) {
			return true
		}
	}
	return len(c.columns) == 0
}

func syncedWrite(write store.Write) bool {
	for index := range syncKinds {
		for _, source := range syncKinds[index].sources {
			if source.matches(write) {
				return true
			}
		}
	}
	return changeSource{setting: "sync.optin."}.matches(write)
}

type applyingRemoteKey struct{}

// applyingRemote marks writes that land remote data here: they are no local change and wake nothing.
func applyingRemote(ctx context.Context) context.Context {
	return context.WithValue(ctx, applyingRemoteKey{}, true)
}

type receivesEncryptedKey struct{}

// receivesEncrypted reports whether the round is one of an encrypted account. The server may have planted a profile there
// before the user copied its data, so no profile that arrives is used before somebody chooses it.
func receivesEncrypted(ctx context.Context) bool {
	received, _ := ctx.Value(receivesEncryptedKey{}).(bool)
	return received
}

// localChanges holds the pending notice of each owner whose synced data was written; a desktop has one owner, "".
type localChanges struct {
	mu      stdsync.Mutex
	delay   time.Duration
	pending map[string]*time.Timer
	closed  bool
}

// watchLocalChanges starts a round on the desktop, and tells the owner's browsers on a server, whenever synced data is
// written, whichever command, AI tool or background task wrote it.
func (s *Service) watchLocalChanges() {
	s.stopWatching = s.store.WatchWrites(func(write store.Write) {
		if write.Bookkeeping() || write.Context.Value(applyingRemoteKey{}) != nil || !syncedWrite(write) {
			return
		}
		s.noteLocalChange(ipc.OwnerID(write.Context))
	})
}

func (s *Service) noteLocalChange(owner string) {
	c := &s.changes
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.pending[owner] != nil {
		return
	}
	if c.pending == nil {
		c.pending = map[string]*time.Timer{}
	}
	c.pending[owner] = time.AfterFunc(c.delay, func() { s.sendLocalChange(owner) })
}

func (s *Service) sendLocalChange(owner string) {
	c := &s.changes
	c.mu.Lock()
	timer := c.pending[owner]
	delete(c.pending, owner)
	closed := c.closed
	c.mu.Unlock()
	if timer == nil || closed {
		return
	}
	timer.Stop()
	if s.desktop {
		s.wake()
	}
	_ = ipc.Emit(context.Background(), s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: owner})
}

// flushLocalChanges sends every pending notice now.
func (s *Service) flushLocalChanges() {
	s.changes.mu.Lock()
	owners := make([]string, 0, len(s.changes.pending))
	for owner := range s.changes.pending {
		owners = append(owners, owner)
	}
	s.changes.mu.Unlock()
	for _, owner := range owners {
		s.sendLocalChange(owner)
	}
}

func (s *Service) stopLocalChanges() {
	if s.stopWatching != nil {
		s.stopWatching()
	}
	s.changes.mu.Lock()
	defer s.changes.mu.Unlock()
	s.changes.closed = true
	for owner, timer := range s.changes.pending {
		timer.Stop()
		delete(s.changes.pending, owner)
	}
}
