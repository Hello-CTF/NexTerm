package forward

import (
	"context"
	"net"
	"net/netip"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// A remote forward dials its target from the NexTerm process. On the multi-user server that process sits on the
// server's network, so a target is checked before the forward starts and again on every connection, and the
// connection goes to the exact address that passed the check: a name that later resolves elsewhere cannot get through.

type targetResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type targetClass int

const (
	targetPublic targetClass = iota
	targetPrivate
	targetLoopback
	targetLinkLocal
	targetServer
)

var (
	thisNetworkPrefix = netip.MustParsePrefix("0.0.0.0/8")
	cgnatPrefix       = netip.MustParsePrefix("100.64.0.0/10")
	nat64Prefix       = netip.MustParsePrefix("64:ff9b::/96")
	// Cloud metadata services outside the link-local ranges: AWS over IPv6 and Alibaba Cloud.
	metadataAddrs = []netip.Addr{netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("100.100.100.200")}
)

// classifyTarget expects an address without a zone: netip's range checks are false for zoned addresses.
func classifyTarget(addr netip.Addr, own map[netip.Addr]struct{}) targetClass {
	if addr.Is6() && nat64Prefix.Contains(addr) {
		raw := addr.As16()
		addr = netip.AddrFrom4([4]byte(raw[12:16]))
	}
	if _, ok := own[addr]; ok {
		return targetServer
	}
	switch {
	case addr.IsLoopback() || addr.IsUnspecified() || (addr.Is4() && thisNetworkPrefix.Contains(addr)):
		return targetLoopback
	case addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast():
		return targetLinkLocal
	}
	for _, metadata := range metadataAddrs {
		if addr == metadata {
			return targetLinkLocal
		}
	}
	if addr.IsPrivate() || cgnatPrefix.Contains(addr) {
		return targetPrivate
	}
	return targetPublic
}

func (s *Service) privateTargetsAllowed(ctx context.Context) bool {
	if s.allowPrivateTargets == nil {
		return false
	}
	allowed, err := s.allowPrivateTargets(ctx)
	if err != nil {
		s.report(msg.Errorf("Failed to read whether private network targets are allowed: %w", err))
		return false
	}
	return allowed
}

func (s *Service) ownAddresses() (map[netip.Addr]struct{}, error) {
	addrs, err := s.interfaceAddrs()
	if err != nil {
		return nil, err
	}
	own := make(map[netip.Addr]struct{}, len(addrs))
	for _, entry := range addrs {
		var ip net.IP
		switch value := entry.(type) {
		case *net.IPNet:
			ip = value.IP
		case *net.IPAddr:
			ip = value.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			own[addr.Unmap()] = struct{}{}
		}
	}
	return own, nil
}

// checkRemoteTarget resolves a remote forward target on the server and returns its addresses when every one of them
// may be dialed from the NexTerm process.
func (s *Service) checkRemoteTarget(ctx context.Context, host string) ([]netip.Addr, error) {
	var addrs []netip.Addr
	if addr, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{addr}
	} else {
		lookupCtx, cancel := context.WithTimeout(ctx, s.dialTimeout)
		addrs, err = s.resolver.LookupNetIP(lookupCtx, "ip", host)
		cancel()
		if err != nil {
			return nil, ipc.WrapError(ipc.CodeBadParam, msg.Sprintf("The remote forward target %s cannot be resolved on the NexTerm server: %s", host, err.Error()), err)
		}
		if len(addrs) == 0 {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The remote forward target %s did not resolve to any address on the NexTerm server", host))
		}
	}
	own, err := s.ownAddresses()
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeInternal, msg.Sprintf("The NexTerm server cannot list its own addresses to check the remote forward target: %s", err.Error()), err)
	}
	allowPrivate := false
	for index, addr := range addrs {
		// The zone is dropped before the check, and the address dialed is the one checked.
		addr = addr.WithZone("").Unmap()
		addrs[index] = addr
		class := classifyTarget(addr, own)
		if class == targetPrivate && !allowPrivate {
			allowPrivate = s.privateTargetsAllowed(ctx)
		}
		if err := targetRefusal(host, addr, class, allowPrivate); err != nil {
			return nil, err
		}
	}
	return addrs, nil
}

func targetRefusal(host string, addr netip.Addr, class targetClass, allowPrivate bool) error {
	var text string
	switch class {
	case targetServer:
		text = msg.Sprintf("The remote forward target %s is refused: %s is an address of the NexTerm server", host, addr.String())
	case targetLoopback:
		text = msg.Sprintf("The remote forward target %s is refused: %s is a loopback or unspecified address of the NexTerm server", host, addr.String())
	case targetLinkLocal:
		text = msg.Sprintf("The remote forward target %s is refused: %s is a link-local or cloud metadata address", host, addr.String())
	case targetPrivate:
		if allowPrivate {
			return nil
		}
		text = msg.Sprintf("The remote forward target %s is refused: %s is a private network address. An administrator can allow private network targets in the server settings.", host, addr.String())
	default:
		return nil
	}
	return ipc.NewError(ipc.CodeForbidden, text)
}

// dialCheckedTarget dials a remote forward target on the server: the name is resolved and checked again for this
// connection, and only the addresses that passed are dialed.
func (f *forwarder) dialCheckedTarget() (net.Conn, error) {
	host, port, err := net.SplitHostPort(f.target)
	if err != nil {
		return nil, err
	}
	addrs, err := f.service.checkRemoteTarget(f.ctx, host)
	if err != nil {
		f.service.setError(f, err.Error())
		return nil, err
	}
	var lastErr error
	for _, addr := range addrs {
		conn, err := f.service.dial(f.ctx, "tcp", net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if f.ctx.Err() != nil {
			break
		}
	}
	return nil, msg.Errorf("Failed to connect to local target %s: %w", f.target, lastErr)
}
