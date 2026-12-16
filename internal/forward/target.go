package forward

import (
	"context"
	"errors"
	"net"
	"net/netip"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
)

// A remote forward dials its target from the NexTerm process. On the multi-user server that process sits on the
// server's network, so the target is checked by netguard before the forward starts and again on every connection,
// and the connection goes to the exact address that passed.

// checkRemoteTarget returns nil when host may be dialed from the server, and otherwise the error for the account.
func (s *Service) checkRemoteTarget(ctx context.Context, owner, host string) error {
	if _, err := s.guard.Check(netguard.WithOwner(ctx, owner), host); err != nil {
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

// relayCheckedTarget dials a remote forward target on the server through the guard, which checks it again for this
// connection and dials only an address that passed, and relays to it. The address is recorded so a change of the
// administrator's settings judges the open connection by what it is connected to, not by what the name resolves to now.
func (f *forwarder) relayCheckedTarget(client net.Conn) error {
	// A recheck that starts while this connection is dialed may take its snapshot before the connection is recorded;
	// the generation tells, and the connection then judges itself under the new settings.
	generation := f.service.recheckGeneration.Load()
	upstream, addr, err := f.service.guard.DialChecked(netguard.WithOwner(f.ctx, f.owner), "tcp", f.target)
	if err != nil {
		var guardErr *netguard.Error
		if errors.As(err, &guardErr) {
			userErr := f.service.targetError(err)
			f.service.setError(f, userErr.Error())
			return userErr
		}
		return msg.Errorf("Failed to connect to local target %s: %w", f.target, err)
	}
	if !f.track(upstream) {
		_ = upstream.Close()
		return f.ctx.Err()
	}
	f.mu.Lock()
	if f.targets == nil {
		f.targets = make(map[net.Conn]netip.Addr)
	}
	f.targets[upstream] = addr
	f.mu.Unlock()
	defer func() {
		f.untrack(upstream)
		_ = upstream.Close()
	}()
	if f.service.recheckGeneration.Load() != generation && f.service.closeIfRefused(f.ctx, f, upstream, addr, nil) {
		return nil
	}
	relay(client, upstream)
	return nil
}

// RecheckRemoteTargets applies a change of the administrator's target settings to running remote forwards: each open
// connection is judged by the address it is connected to, and one that is now refused is closed, with the forward
// showing why. New connections are checked anyway. A connection that cannot be judged right now stays open.
func (s *Service) RecheckRemoteTargets(ctx context.Context) {
	if s.desktop || s.guard == nil {
		return
	}
	s.guard.InvalidateSettings()
	s.recheckGeneration.Add(1)
	s.mu.Lock()
	forwards := make([]*forwarder, 0)
	for _, f := range s.forwards {
		if f.kind == KindRemote {
			forwards = append(forwards, f)
		}
	}
	s.mu.Unlock()
	for _, f := range forwards {
		f.mu.Lock()
		open := make(map[net.Conn]netip.Addr, len(f.targets))
		for conn, addr := range f.targets {
			open[conn] = addr
		}
		f.mu.Unlock()
		verdicts := map[netip.Addr]error{}
		for conn, addr := range open {
			s.closeIfRefused(ctx, f, conn, addr, verdicts)
		}
	}
}

// closeIfRefused judges an open connection by the address it is connected to and closes it when that address is now
// refused, showing why on the forward. verdicts, when given, shares the judgement between connections to one address.
func (s *Service) closeIfRefused(ctx context.Context, f *forwarder, conn net.Conn, addr netip.Addr, verdicts map[netip.Addr]error) bool {
	err, judged := verdicts[addr]
	if !judged {
		err = s.guard.CheckAddr(ctx, addr)
		if verdicts != nil {
			verdicts[addr] = err
		}
	}
	var guardErr *netguard.Error
	if !errors.As(err, &guardErr) || !guardErr.Refused() {
		return false
	}
	// A name target keeps the generic message: the account never learns what the name resolved to.
	host, _, _ := net.SplitHostPort(f.target)
	_, literal := netip.ParseAddr(host)
	named := *guardErr
	named.Host, named.Literal = host, literal == nil
	s.setError(f, s.targetError(&named).Error())
	_ = conn.Close()
	return true
}
