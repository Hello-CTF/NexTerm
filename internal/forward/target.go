package forward

import (
	"context"
	"errors"
	"net"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
)

// A remote forward dials its target from the NexTerm process. On the multi-user server that process sits on the
// server's network, so the target is checked by netguard before the forward starts and again on every connection,
// and the connection goes to the exact address that passed.

// checkRemoteTarget returns nil when host may be dialed from the server, and otherwise the error for the account.
func (s *Service) checkRemoteTarget(ctx context.Context, host string) error {
	if _, err := s.guard.Check(ctx, host); err != nil {
		return s.targetError(err)
	}
	return nil
}

// targetError turns a netguard result into the account's error. A name gets one message for every reason, so the
// refusals do not map the server's internal names; the detail goes to the server log. An IP literal names its reason.
func (s *Service) targetError(err error) error {
	var guardErr *netguard.Error
	if !errors.As(err, &guardErr) {
		return err
	}
	if !guardErr.Literal || !guardErr.Refused() {
		s.report(err)
		return ipc.NewError(ipc.CodeForbidden, msg.T("The forward target is not allowed on this server"))
	}
	host, addr := guardErr.Host, guardErr.Addr.String()
	var text string
	switch guardErr.Reason {
	case netguard.ReasonServer:
		text = msg.Sprintf("The remote forward target %s is refused: %s is an address of the NexTerm server", host, addr)
	case netguard.ReasonDenied:
		text = msg.Sprintf("The remote forward target %s is refused: %s is on the administrator's list of refused addresses", host, addr)
	case netguard.ReasonLoopback:
		text = msg.Sprintf("The remote forward target %s is refused: %s is a loopback or unspecified address of the NexTerm server", host, addr)
	case netguard.ReasonLinkLocal:
		text = msg.Sprintf("The remote forward target %s is refused: %s is a link-local or cloud metadata address", host, addr)
	case netguard.ReasonPrivate:
		text = msg.Sprintf("The remote forward target %s is refused: %s is a private network address. An administrator can allow private network targets in the server settings.", host, addr)
	default:
		text = msg.Sprintf("The remote forward target %s is refused: %s is a reserved or special-purpose address", host, addr)
	}
	return ipc.NewError(ipc.CodeForbidden, text)
}

// dialCheckedTarget dials a remote forward target on the server through the guard, which checks it again for this
// connection and dials only the addresses that passed.
func (f *forwarder) dialCheckedTarget() (net.Conn, error) {
	conn, err := f.service.guard.DialContext(f.ctx, "tcp", f.target)
	if err == nil {
		return conn, nil
	}
	var guardErr *netguard.Error
	if errors.As(err, &guardErr) {
		userErr := f.service.targetError(err)
		f.service.setError(f, userErr.Error())
		return nil, userErr
	}
	return nil, msg.Errorf("Failed to connect to local target %s: %w", f.target, err)
}

// RecheckRemoteTargets applies a change of the administrator's target settings to running remote forwards: the
// connections of a forward whose target is now refused are closed, and the forward shows why. New connections are
// checked anyway. A target that cannot be checked right now keeps its connections.
func (s *Service) RecheckRemoteTargets(ctx context.Context) {
	if s.desktop || s.guard == nil {
		return
	}
	s.guard.InvalidateSettings()
	s.mu.Lock()
	forwards := make([]*forwarder, 0)
	for _, f := range s.forwards {
		if f.kind == KindRemote {
			forwards = append(forwards, f)
		}
	}
	s.mu.Unlock()
	for _, f := range forwards {
		host, _, err := net.SplitHostPort(f.target)
		if err != nil {
			continue
		}
		_, err = s.guard.Check(ctx, host)
		var guardErr *netguard.Error
		if !errors.As(err, &guardErr) || !guardErr.Refused() {
			continue
		}
		s.setError(f, s.targetError(err).Error())
		f.closeConnections()
	}
}

func (f *forwarder) closeConnections() {
	f.mu.Lock()
	connections := make([]net.Conn, 0, len(f.conns))
	for conn := range f.conns {
		connections = append(connections, conn)
	}
	f.mu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
}
