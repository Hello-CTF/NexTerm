package voice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

const (
	// MaxAppendBytes bounds one append (two seconds of audio).
	MaxAppendBytes = 2 * SampleRate * 2
	// idleTimeout ends a session whose client stopped sending, such as a closed tab.
	idleTimeout  = 30 * time.Second
	reapInterval = 5 * time.Second
	maxPerOwner  = 2
	// stopWaitTimeout covers a one-shot upload's every attempt (MaxRetryAttempts of openAIAttemptTimeout), the
	// backoff between them, and the single attempt that repeats an upload whose answer echoed the hotwords.
	stopWaitTimeout = (MaxRetryAttempts+1)*openAIAttemptTimeout + time.Minute
)

// Opener starts a provider stream for a session; ctx lives as long as the session.
type Opener func(ctx context.Context) (Stream, error)

// SessionConfig is what a session is allowed.
type SessionConfig struct {
	// Limit is the longest recording; zero uses the limit of a one-shot upload.
	Limit time.Duration
	// Upload marks a one-shot upload, whose audio also stays under the upload size limit.
	Upload bool
	// Finalize rewrites the final transcript, such as applying the user's corrections; nil keeps it.
	Finalize func(string) string
}

// Service keeps the recognition sessions in progress. Each belongs to one owner (the account in browser mode, the
// shared owner on the desktop), and only that owner can feed, stop or cancel it.
type Service struct {
	mu       sync.Mutex
	sessions map[string]*session
	now      func() time.Time
	done     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

type session struct {
	id       string
	owner    string
	cancel   context.CancelFunc
	started  time.Time
	limit    time.Duration
	maxBytes int
	finalize func(string) string

	// op serialises the operations on one session: a stream is not safe for concurrent writes.
	op       sync.Mutex
	stream   Stream
	nextSeq  int64
	bytes    int
	lastSeen time.Time
	ended    bool
}

// NewService starts the service and its idle reaper.
func NewService() *Service {
	return newService(time.Now, reapInterval)
}

func newService(now func() time.Time, interval time.Duration) *Service {
	s := &Service{sessions: map[string]*session{}, now: now, done: make(chan struct{})}
	s.wg.Add(1)
	go s.reap(interval)
	return s
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Start opens a session for owner.
func (s *Service) Start(ctx context.Context, owner string, config SessionConfig, open Opener) (string, error) {
	if config.Limit <= 0 {
		config.Limit = uploadLimit
	}
	s.mu.Lock()
	count := 0
	for _, existing := range s.sessions {
		if existing.owner == owner {
			count++
		}
	}
	if count >= maxPerOwner {
		s.mu.Unlock()
		return "", ErrTooManySessions
	}
	select {
	case <-s.done:
		s.mu.Unlock()
		return "", ErrSessionNotFound
	default:
	}
	now := s.now()
	sessionCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	entry := &session{
		id: newSessionID(), owner: owner, cancel: cancel, started: now, lastSeen: now,
		limit: config.Limit, maxBytes: limitBytes(config.Limit, config.Upload), finalize: config.Finalize,
	}
	// The session is listed before the provider is dialled, so the owner's limit counts a slow connect too.
	entry.op.Lock()
	s.sessions[entry.id] = entry
	s.mu.Unlock()

	stream, err := open(sessionCtx)
	if err != nil {
		entry.ended = true
		entry.op.Unlock()
		s.remove(entry)
		cancel()
		return "", err
	}
	entry.stream = stream
	entry.lastSeen = s.now()
	entry.op.Unlock()
	return entry.id, nil
}

func (s *Service) lookup(owner, id string) (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[id]
	if !ok || entry.owner != owner {
		return nil, ErrSessionNotFound
	}
	return entry, nil
}

func (s *Service) remove(entry *session) {
	s.mu.Lock()
	if s.sessions[entry.id] == entry {
		delete(s.sessions, entry.id)
	}
	s.mu.Unlock()
}

// endLocked closes the stream; the caller holds entry.op.
func (s *Service) endLocked(entry *session) {
	if entry.ended {
		return
	}
	entry.ended = true
	if entry.stream != nil {
		_ = entry.stream.Close()
	}
	entry.cancel()
	s.remove(entry)
}

// Append feeds audio to a session and returns the transcript so far. seq starts at zero and increases by one per
// append, so a lost or reordered request fails instead of garbling the audio.
func (s *Service) Append(ctx context.Context, owner, id string, seq int64, pcm []byte) (string, error) {
	if len(pcm)%2 != 0 || len(pcm) > MaxAppendBytes {
		return "", ErrBadAudio
	}
	entry, err := s.lookup(owner, id)
	if err != nil {
		return "", err
	}
	entry.op.Lock()
	defer entry.op.Unlock()
	if entry.ended {
		return "", ErrSessionNotFound
	}
	if seq != entry.nextSeq {
		s.endLocked(entry)
		return "", ErrSequence
	}
	entry.nextSeq++
	entry.lastSeen = s.now()
	if entry.bytes+len(pcm) > entry.maxBytes {
		return entry.stream.Partial(), ErrTooLong
	}
	if err := entry.stream.Err(); err != nil {
		s.endLocked(entry)
		return "", err
	}
	if len(pcm) > 0 {
		entry.bytes += len(pcm)
		if err := entry.stream.Write(ctx, pcm); err != nil {
			s.endLocked(entry)
			return "", err
		}
	}
	return entry.stream.Partial(), nil
}

// Stop ends the audio and waits for the final transcript.
func (s *Service) Stop(ctx context.Context, owner, id string) (string, error) {
	entry, err := s.lookup(owner, id)
	if err != nil {
		return "", err
	}
	entry.op.Lock()
	defer entry.op.Unlock()
	if entry.ended {
		return "", ErrSessionNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, stopWaitTimeout)
	defer cancel()
	text, err := entry.stream.Finish(ctx)
	s.endLocked(entry)
	if err != nil {
		return "", err
	}
	text = CleanTranscript(text, true)
	if entry.finalize != nil {
		text = CleanTranscript(entry.finalize(text), true)
	}
	return text, nil
}

// Cancel drops a session without a result. Cancelling a session that already ended is not an error.
func (s *Service) Cancel(owner, id string) error {
	entry, err := s.lookup(owner, id)
	if errors.Is(err, ErrSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// Cancelling the session context first interrupts a provider dial or a Finish still waiting for the server.
	entry.cancel()
	entry.op.Lock()
	defer entry.op.Unlock()
	s.endLocked(entry)
	return nil
}

// CancelOwner discards every session of owner.
func (s *Service) CancelOwner(owner string) {
	s.mu.Lock()
	var ids []string
	for id, entry := range s.sessions {
		if entry.owner == owner {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		_ = s.Cancel(owner, id)
	}
}

// Active reports how many sessions are open, for tests and diagnostics.
func (s *Service) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *Service) reap(interval time.Duration) {
	defer s.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			s.reapOnce()
		}
	}
}

func (s *Service) reapOnce() {
	now := s.now()
	s.mu.Lock()
	var stale []*session
	for _, entry := range s.sessions {
		stale = append(stale, entry)
	}
	s.mu.Unlock()
	for _, entry := range stale {
		if !entry.op.TryLock() {
			// Busy with an append or a stop; it will be checked again on the next tick.
			continue
		}
		if !entry.ended && (now.Sub(entry.lastSeen) > idleTimeout || now.Sub(entry.started) > entry.limit+idleTimeout) {
			s.endLocked(entry)
		}
		entry.op.Unlock()
	}
}

// Shutdown closes every session and stops the reaper.
func (s *Service) Shutdown(context.Context) error {
	s.stopOnce.Do(func() { close(s.done) })
	s.wg.Wait()
	s.mu.Lock()
	all := make([]*session, 0, len(s.sessions))
	for _, entry := range s.sessions {
		all = append(all, entry)
	}
	s.mu.Unlock()
	for _, entry := range all {
		entry.cancel()
		entry.op.Lock()
		s.endLocked(entry)
		entry.op.Unlock()
	}
	return nil
}
