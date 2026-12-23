package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

const (
	// stopGrace is how long the requests of a stopped account may still finish on their own.
	stopGrace = time.Second
	// defaultStopWait bounds each wait for them after they were cancelled.
	defaultStopWait = 5 * time.Second
)

// StopAccount ends everything this server is doing for one account: its requests and WebSockets, the viewers of its
// share links, the terminals held for them, MCP calls, long polls and all background work. It returns what it could
// not stop, nil when nothing is left. The request ctx belongs to goes on. It deletes and revokes nothing and may be called again.
//
// The caller makes the account encrypted first and holds no database transaction or RevocationMu: from then on the
// route gate and the owner gate of the background work refuse whatever would start again. Managed devices keep
// their agent connection, and native apps may open their devices again.
func (s *Server) StopAccount(ctx context.Context, ownerID string) error {
	if s == nil || ownerID == "" {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	self, _ := ctx.Value(ownerCallKey{}).(*ownerCall)
	s.ownerCalls.markStopped(ownerID, self)
	syncservice.EndHeadWaits(ownerID)
	closeAll := func() {
		if s.mcp != nil {
			s.mcp.CloseOwner(ownerID)
		}
		s.sockets.closeViewers(ownerID)
		s.closeUserConnections(ownerID, "")
		for tabID, hold := range s.deviceHolds.ofOwner(ownerID) {
			s.dropDeviceHold(tabID, hold)
		}
	}
	closeAll()
	if s.ownerCalls.drain(ctx, ownerID, stopGrace) > 0 {
		s.ownerCalls.cancelOwner(ownerID)
		s.ownerCalls.drain(ctx, ownerID, s.stopWait)
	}
	var errs []error
	if s.accountStop != nil {
		errs = append(errs, s.accountStop(ctx, ownerID))
	}
	// A request that ended only now may have opened something after the first pass.
	closeAll()
	if left := s.ownerCalls.drain(ctx, ownerID, s.stopWait); left > 0 {
		errs = append(errs, fmt.Errorf("%d requests are still running", left))
	}
	deadline := time.Now().Add(s.stopWait)
	for s.sockets.countOwned(ownerID) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if left := s.sockets.countOwned(ownerID); left > 0 {
		errs = append(errs, fmt.Errorf("%d connections are still open", left))
	}
	return errors.Join(errs...)
}
