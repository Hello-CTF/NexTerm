//go:build unix

package supervisor

import (
	"os"
	"path/filepath"
	"time"
)

// maintainEndpoint keeps the socket, its lock and its directory fresh, so an
// age-based temp cleaner does not take them, and listens on the path again
// when they were deleted anyway. It reports whether it restored the endpoint.
func (s *Server) maintainEndpoint() (bool, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false, nil
	}
	current := s.endpoint
	if count := len(s.restored); count > 0 {
		current = s.restored[count-1].identity
	}
	s.mu.Unlock()
	if info, err := os.Lstat(current.path); err == nil && os.SameFile(current.file, info) {
		now := time.Now()
		for _, path := range []string{current.path, current.path + ".lock", filepath.Dir(current.path)} {
			_ = os.Chtimes(path, now, now)
		}
		return false, nil
	}
	listener, identity, unlock, err := prepareEndpoint(current.path)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = listener.Close()
		_ = identity.Cleanup()
		unlock()
		return false, nil
	}
	s.restored = append(s.restored, endpointBinding{listener: listener, identity: identity, unlock: unlock})
	s.wg.Add(1)
	s.mu.Unlock()
	go s.acceptLoop(listener)
	return true, nil
}
