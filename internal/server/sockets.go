package server

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/coder/websocket"
)

var errServerClosed = errors.New("server is closed")

// shutdownCloseReason accompanies the 1001 going-away close frame sent on shutdown.
const shutdownCloseReason = "server shutting down"

const viewerCloseWait = time.Second

// socketEntry is one tracked connection. The account fields stay empty for
// open-access and gateway connections, which never close per user or session.
type socketEntry struct {
	kind     string
	cancel   context.CancelFunc
	conn     *websocket.Conn
	userID   string
	session  string
	deviceID string
	// ownerID is the account whose content an anonymous viewer watches through a share link.
	ownerID string
	revoked chan struct{}
	revoke  sync.Once
}

func (e *socketEntry) signalRevoked() { e.revoke.Do(func() { close(e.revoked) }) }

type socketTracker struct {
	mu      sync.Mutex
	nextID  uint64
	entries map[uint64]*socketEntry
	closed  bool
	wg      sync.WaitGroup
}

// Socket kinds label the live connection gauge; the set is closed.
const (
	socketKindEvents        = "events"
	socketKindChannel       = "channel"
	socketKindRemoteDesktop = "remote_desktop"
	socketKindPreview       = "preview"
	socketKindRemoteSession = "remote_session"
)

var socketKinds = []string{socketKindEvents, socketKindChannel, socketKindRemoteDesktop, socketKindPreview, socketKindRemoteSession}

func (t *socketTracker) track(parent context.Context, kind string, conn *websocket.Conn) (context.Context, func(), error) {
	ctx, _, release, err := t.trackAccount(parent, kind, conn, nil)
	return ctx, release, err
}

// trackViewer registers the connection of a share link viewer under the account that shared the link.
func (t *socketTracker) trackViewer(parent context.Context, conn *websocket.Conn, ownerID string) (context.Context, func(), error) {
	ctx, _, release, err := t.trackEntry(parent, &socketEntry{kind: socketKindPreview, conn: conn, ownerID: ownerID})
	return ctx, release, err
}

// closeViewers ends the connections of the viewers of the account's share links. A viewer that does not answer the
// close frame is cut off after viewerCloseWait.
func (t *socketTracker) closeViewers(ownerID string) {
	t.mu.Lock()
	var viewers []*socketEntry
	for _, entry := range t.entries {
		if entry.ownerID != "" && entry.ownerID == ownerID {
			viewers = append(viewers, entry)
		}
	}
	t.mu.Unlock()
	for _, entry := range viewers {
		go func() {
			// Ending the handler's context drops the connection; CloseNow would only wait for the running Close.
			cut := time.AfterFunc(viewerCloseWait, entry.cancel)
			defer cut.Stop()
			_ = entry.conn.Close(websocket.StatusPolicyViolation, "sharing ended")
			entry.cancel()
		}()
	}
}

// countOwned returns the account's open connections, those of its share link viewers included.
func (t *socketTracker) countOwned(ownerID string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := 0
	for _, entry := range t.entries {
		if ownerID != "" && (entry.userID == ownerID || entry.ownerID == ownerID) {
			count++
		}
	}
	return count
}

// trackAccount registers a connection. The returned channel closes when the
// connection's login session or device is revoked; the owner is expected to
// close the socket with a close code instead of just dropping it, so the
// context is deliberately not cancelled by a revocation. A non-nil conn
// receives a going-away close frame when the tracker shuts down.
func (t *socketTracker) trackAccount(parent context.Context, kind string, conn *websocket.Conn, identity *account.Identity) (context.Context, <-chan struct{}, func(), error) {
	entry := &socketEntry{kind: kind, conn: conn}
	if identity != nil {
		entry.userID, entry.session, entry.deviceID = identity.UserID, identity.SessionID, identity.DeviceID
	}
	return t.trackEntry(parent, entry)
}

func (t *socketTracker) trackEntry(parent context.Context, entry *socketEntry) (context.Context, <-chan struct{}, func(), error) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, nil, nil, errServerClosed
	}
	t.nextID++
	id := t.nextID
	ctx, cancel := context.WithCancel(parent)
	entry.cancel, entry.revoked = cancel, make(chan struct{})
	if t.entries == nil {
		t.entries = make(map[uint64]*socketEntry)
	}
	t.entries[id] = entry
	t.wg.Add(1)
	t.mu.Unlock()

	var once sync.Once
	return ctx, entry.revoked, func() {
		once.Do(func() {
			cancel()
			t.mu.Lock()
			delete(t.entries, id)
			t.mu.Unlock()
			t.wg.Done()
		})
	}, nil
}

// countByKind returns the live connections per kind, with every known kind present.
func (t *socketTracker) countByKind() map[string]int {
	counts := make(map[string]int, len(socketKinds))
	for _, kind := range socketKinds {
		counts[kind] = 0
	}
	t.mu.Lock()
	for _, entry := range t.entries {
		counts[entry.kind]++
	}
	t.mu.Unlock()
	return counts
}

func (t *socketTracker) revokeMatching(match func(*socketEntry) bool) {
	t.mu.Lock()
	var hit []*socketEntry
	for _, entry := range t.entries {
		if entry.userID != "" && match(entry) {
			hit = append(hit, entry)
		}
	}
	t.mu.Unlock()
	for _, entry := range hit {
		entry.signalRevoked()
	}
}

// hasUser reports whether the user has a connection of the kind open.
func (t *socketTracker) hasUser(kind, userID string) bool {
	if userID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, entry := range t.entries {
		if entry.kind == kind && entry.userID == userID {
			return true
		}
	}
	return false
}

// closeSession signals every connection opened under the login session.
func (t *socketTracker) closeSession(sessionID string) {
	if sessionID == "" {
		return
	}
	t.revokeMatching(func(e *socketEntry) bool { return e.session == sessionID })
}

// closeUser signals every connection of the user except those of exceptSession.
func (t *socketTracker) closeUser(userID, exceptSession string) {
	if userID == "" {
		return
	}
	t.revokeMatching(func(e *socketEntry) bool {
		return e.userID == userID && (exceptSession == "" || e.session != exceptSession)
	})
}

// closeDevice signals every connection of the user's sessions bound to the device.
func (t *socketTracker) closeDevice(userID, deviceID string) {
	if userID == "" || deviceID == "" {
		return
	}
	t.revokeMatching(func(e *socketEntry) bool { return e.userID == userID && e.deviceID == deviceID })
}

// goingAwayGrace is how long closeAndWait lets connections finish the close
// handshake after their going-away frame before it cancels them.
var goingAwayGrace = time.Second

// closeAndWait stops accepting connections, sends every tracked WebSocket a
// 1001 going-away close frame instead of dropping the connection, and waits until
// all connections are released or ctx ends. Contexts are cancelled only after
// the close handshake or goingAwayGrace, because a cancelled read drops the
// TCP connection and could cut the frame off.
func (t *socketTracker) closeAndWait(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	entries := make([]*socketEntry, 0, len(t.entries))
	for _, entry := range t.entries {
		entries = append(entries, entry)
	}
	t.mu.Unlock()
	for _, entry := range entries {
		if entry.conn == nil {
			entry.cancel()
			continue
		}
		go func(entry *socketEntry) {
			_ = entry.conn.Close(websocket.StatusGoingAway, shutdownCloseReason)
			entry.cancel()
		}(entry)
	}
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	grace := time.NewTimer(goingAwayGrace)
	defer grace.Stop()
	cancelAll := func() {
		for _, entry := range entries {
			entry.cancel()
		}
	}
	select {
	case <-done:
		return nil
	case <-grace.C:
		cancelAll()
	case <-ctx.Done():
		cancelAll()
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
