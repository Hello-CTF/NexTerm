//go:build unix

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// maintainEndpoint keeps every endpoint's socket, lock and directory fresh,
// so an age-based temp cleaner does not take them, and listens again on a
// path whose socket was deleted anyway. It reports whether it restored one.
func (s *Server) maintainEndpoint() (bool, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false, nil
	}
	latest := make(map[int]*endpointBinding)
	for _, binding := range s.bindings {
		latest[binding.slot] = binding
	}
	s.mu.Unlock()
	restored := false
	var errs []error
	for slot := range s.paths {
		binding, ok := latest[slot]
		if !ok {
			continue
		}
		again, err := s.maintainBinding(binding)
		restored = restored || again
		if err != nil {
			errs = append(errs, err)
		}
	}
	return restored, errors.Join(errs...)
}

func (s *Server) maintainBinding(binding *endpointBinding) (bool, error) {
	s.mu.Lock()
	current := binding.identity
	s.mu.Unlock()
	path, lockPath := current.path, current.path+".lock"
	lockKept := false
	if info, err := os.Stat(lockPath); err == nil && current.lock != nil && os.SameFile(current.lock, info) {
		lockKept = true
	}
	if info, err := os.Lstat(path); err == nil && os.SameFile(current.file, info) {
		if !lockKept {
			// The lock file went away under a live socket: hold a new one,
			// so no other server takes the path.
			unlock, err := lockSocket(path)
			if err != nil {
				return false, fmt.Errorf("lock supervisor socket %s again: %w", path, err)
			}
			lock, _ := os.Stat(lockPath)
			s.mu.Lock()
			binding.unlocks = append(binding.unlocks, unlock)
			binding.identity.lock = lock
			s.mu.Unlock()
		}
		now := time.Now()
		for _, touched := range []string{path, lockPath, filepath.Dir(path)} {
			_ = os.Chtimes(touched, now, now)
		}
		return false, nil
	}
	var next *endpointBinding
	if lockKept {
		// Only the socket was deleted: the lock this server holds still
		// guards the path. Taking it again would fail, as flock belongs to
		// the open file and this server's open file holds it.
		if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
			return false, fmt.Errorf("supervisor socket directory: %w", err)
		}
		listener, err := listenSocket(path)
		if err != nil {
			return false, err
		}
		file, err := os.Lstat(path)
		if err != nil {
			_ = listener.Close()
			return false, fmt.Errorf("inspect supervisor socket: %w", err)
		}
		next = &endpointBinding{slot: binding.slot, listener: listener, identity: endpointIdentity{path: path, file: file, lock: current.lock}}
	} else {
		listener, identity, unlock, err := prepareEndpoint(path)
		if err != nil {
			return false, err
		}
		next = &endpointBinding{slot: binding.slot, listener: listener, identity: identity, unlocks: []func(){unlock}}
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = next.listener.Close()
		_ = next.identity.Cleanup()
		next.release()
		return false, nil
	}
	s.bindings = append(s.bindings, next)
	s.wg.Add(1)
	s.mu.Unlock()
	go s.acceptLoop(next.listener)
	return true, nil
}
