// Package netguard decides whether the NexTerm process may open a connection to an address an account chose, and
// dials only addresses that passed. On the multi-user server the process sits on the server's network, so only
// global unicast addresses are reachable by default: loopback, link-local, cloud metadata, special-purpose and the
// server's own addresses are always refused, and private networks only when the administrator allows them.
package netguard

import (
	"net/netip"
	"strings"
)

// Reason says why an address is refused; ReasonNone is a global unicast address.
type Reason int

const (
	ReasonNone Reason = iota
	// ReasonPrivate is RFC 1918, CGNAT or ULA space, allowed only by the administrator's switch.
	ReasonPrivate
	// ReasonReserved is an IANA special-purpose, documentation, multicast or otherwise non-global address.
	ReasonReserved
	// ReasonLinkLocal is a link-local address or a cloud metadata / wireserver endpoint.
	ReasonLinkLocal
	// ReasonLoopback is a loopback, unspecified or "this network" address.
	ReasonLoopback
	// ReasonServer is an address of the server's own interfaces.
	ReasonServer
	// ReasonDenied is on the administrator's list of refused addresses.
	ReasonDenied
	// ReasonUnresolved means the name did not resolve to any address.
	ReasonUnresolved
	// ReasonCheckFailed means the check itself could not run (settings or interface list unavailable).
	ReasonCheckFailed
)

func (r Reason) String() string {
	switch r {
	case ReasonNone:
		return "public"
	case ReasonPrivate:
		return "private network address"
	case ReasonReserved:
		return "reserved or special-purpose address"
	case ReasonLinkLocal:
		return "link-local or cloud metadata address"
	case ReasonLoopback:
		return "loopback or unspecified address"
	case ReasonServer:
		return "address of the server"
	case ReasonDenied:
		return "address refused by the administrator"
	case ReasonUnresolved:
		return "name did not resolve"
	default:
		return "check failed"
	}
}

// severity orders the address reasons so the strictest one of several candidates wins.
func (r Reason) severity() int {
	switch r {
	case ReasonPrivate:
		return 1
	case ReasonReserved:
		return 2
	case ReasonLinkLocal:
		return 3
	case ReasonLoopback:
		return 4
	case ReasonServer, ReasonDenied:
		return 5
	default:
		return 0
	}
}

func stricter(a, b Reason) Reason {
	if b.severity() > a.severity() {
		return b
	}
	return a
}

func prefixes(texts ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(texts))
	for _, text := range texts {
		out = append(out, netip.MustParsePrefix(text))
	}
	return out
}

func addrs(texts ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(texts))
	for _, text := range texts {
		out = append(out, netip.MustParseAddr(text))
	}
	return out
}

var (
	limitedBroadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})
	v4Loopback       = prefixes("0.0.0.0/8", "127.0.0.0/8")
	v4LinkLocal      = prefixes("169.254.0.0/16")
	v4Private        = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10")
	// IANA IPv4 special-purpose registry entries that are not private or link-local, plus multicast and class E.
	v4Reserved = prefixes(
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"198.18.0.0/15",   // benchmarking
		"192.31.196.0/24", // AS112-v4
		"192.52.193.0/24", // AMT
		"192.88.99.0/24",  // deprecated 6to4 relay anycast
		"192.175.48.0/24", // direct delegation AS112
		"224.0.0.0/4",     // multicast
		"240.0.0.0/4",     // reserved, including 255.255.255.255
	)
	// Cloud metadata and wireserver endpoints outside the link-local ranges: Alibaba Cloud, Azure, AWS over IPv6.
	metadataAddrs = addrs("100.100.100.200", "168.63.129.16", "fd00:ec2::254")

	v6GlobalUnicast = netip.MustParsePrefix("2000::/3")
	v6LinkLocal     = netip.MustParsePrefix("fe80::/10")
	v6Private       = netip.MustParsePrefix("fc00::/7")
	v6Compatible    = netip.MustParsePrefix("::/96")
	v6SixToFour     = netip.MustParsePrefix("2002::/16")
	v6Teredo        = netip.MustParsePrefix("2001::/32")
	v6NAT64         = netip.MustParsePrefix("64:ff9b::/96")
	v6NAT64Local    = netip.MustParsePrefix("64:ff9b:1::/48")
	// IANA IPv6 special-purpose registry entries inside 2000::/3 and other non-global space, plus site-local and
	// multicast. Teredo is decoded before this list is consulted.
	v6Reserved = prefixes(
		"100::/64",          // discard-only
		"100:0:0:1::/64",    // dummy prefix
		"2001::/23",         // IETF protocol assignments
		"2001:db8::/32",     // documentation
		"3fff::/20",         // documentation
		"2620:4f:8000::/48", // direct delegation AS112
		"5f00::/16",         // SRv6 SIDs
		"fec0::/10",         // deprecated site-local
		"ff00::/8",          // multicast
	)
)

func inAny(addr netip.Addr, list []netip.Prefix) bool {
	for _, prefix := range list {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Normalize drops the zone and unmaps IPv4-mapped IPv6: netip's range checks are false for zoned addresses.
func Normalize(addr netip.Addr) netip.Addr {
	return addr.WithZone("").Unmap()
}

// embeddedIPv4 returns the IPv4 addresses an IPv6 transition address carries: IPv4-compatible, 6to4, Teredo (server
// and client) and NAT64 (well-known and local-use, in the /96 and /48 layouts of RFC 6052).
func embeddedIPv4(addr netip.Addr) []netip.Addr {
	if !addr.Is6() {
		return nil
	}
	raw := addr.As16()
	v4 := func(a, b, c, d byte) netip.Addr { return netip.AddrFrom4([4]byte{a, b, c, d}) }
	last := v4(raw[12], raw[13], raw[14], raw[15])
	switch {
	case v6Compatible.Contains(addr):
		return []netip.Addr{last}
	case v6NAT64.Contains(addr):
		return []netip.Addr{last}
	case v6NAT64Local.Contains(addr):
		return []netip.Addr{v4(raw[6], raw[7], raw[9], raw[10]), last}
	case v6SixToFour.Contains(addr):
		return []netip.Addr{v4(raw[2], raw[3], raw[4], raw[5])}
	case v6Teredo.Contains(addr):
		return []netip.Addr{v4(raw[4], raw[5], raw[6], raw[7]), v4(^raw[12], ^raw[13], ^raw[14], ^raw[15])}
	}
	return nil
}

// Classify returns why an address may not be dialed from the server, without the server's own and denied addresses.
func Classify(addr netip.Addr) Reason {
	addr = Normalize(addr)
	if !addr.IsValid() {
		return ReasonReserved
	}
	if embedded := embeddedIPv4(addr); embedded != nil {
		if addr.IsUnspecified() || addr.IsLoopback() {
			return ReasonLoopback
		}
		reason := ReasonNone
		local := v6NAT64Local.Contains(addr)
		if local {
			// Local-use NAT64 is the site's own translator, and its layout is site-defined: it counts as a private
			// network, and an embedded address in either layout can only make it stricter.
			reason = ReasonPrivate
		}
		for _, inner := range embedded {
			if local && inner.IsUnspecified() {
				continue
			}
			reason = stricter(reason, classifyPlain(inner))
		}
		return reason
	}
	return classifyPlain(addr)
}

func classifyPlain(addr netip.Addr) Reason {
	for _, metadata := range metadataAddrs {
		if addr == metadata {
			return ReasonLinkLocal
		}
	}
	if addr.Is4() {
		switch {
		case inAny(addr, v4Loopback):
			return ReasonLoopback
		case inAny(addr, v4LinkLocal):
			return ReasonLinkLocal
		case inAny(addr, v4Reserved):
			return ReasonReserved
		case inAny(addr, v4Private):
			return ReasonPrivate
		}
		return ReasonNone
	}
	switch {
	case addr.IsLoopback() || addr.IsUnspecified():
		return ReasonLoopback
	case v6LinkLocal.Contains(addr):
		return ReasonLinkLocal
	case inAny(addr, v6Reserved):
		return ReasonReserved
	case v6Private.Contains(addr):
		return ReasonPrivate
	case !v6GlobalUnicast.Contains(addr):
		return ReasonReserved
	}
	return ReasonNone
}

// candidates is the address itself and the IPv4 addresses it embeds, for matching against address lists.
func candidates(addr netip.Addr) []netip.Addr {
	return append([]netip.Addr{addr}, embeddedIPv4(addr)...)
}

// ParsePrefixList parses addresses and CIDRs separated by commas, spaces or new lines; a bare address is a single-host
// prefix. It returns the entry that failed to parse.
func ParsePrefixList(text string) ([]netip.Prefix, string, error) {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]netip.Prefix, 0, len(fields))
	for _, field := range fields {
		var prefix netip.Prefix
		if strings.Contains(field, "/") {
			parsed, err := netip.ParsePrefix(field)
			if err != nil {
				return nil, field, err
			}
			prefix = parsed.Masked()
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96).Masked()
			}
		} else {
			addr, err := netip.ParseAddr(field)
			if err != nil {
				return nil, field, err
			}
			addr = Normalize(addr)
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		out = append(out, prefix)
	}
	return out, "", nil
}
