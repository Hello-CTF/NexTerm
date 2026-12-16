package supervisor

import (
	"context"
	"net"
	"time"
)

// endpointBinding is one listening endpoint of a server with its locks.
// slot is the index of its path in Server.paths.
type endpointBinding struct {
	slot     int
	listener net.Listener
	identity endpointIdentity
	unlocks  []func()
}

func (b *endpointBinding) release() {
	for _, unlock := range b.unlocks {
		unlock()
	}
}

// endpointMaintainInterval is how often a running helper checks its endpoint.
// Temp cleaners (macOS dirhelper, systemd-tmpfiles) delete entries that have
// not changed for days, and a helper that lost its endpoint keeps running
// terminals nobody can reach.
var endpointMaintainInterval = time.Minute

// maintainEndpointLoop keeps the endpoint of a helper reachable until ctx ends.
func (s *Server) maintainEndpointLoop(ctx context.Context, log *helperLog) {
	ticker := time.NewTicker(endpointMaintainInterval)
	defer ticker.Stop()
	failed := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		restored, err := s.maintainEndpoint()
		switch {
		case err != nil:
			// Logged once per distinct failure: the check repeats every interval.
			if err.Error() != failed {
				failed = err.Error()
				log.event("endpoint_restore_failed", "error", failed)
			}
		case restored:
			failed = ""
			log.event("endpoint_restored", "endpoints", s.paths)
		}
	}
}
