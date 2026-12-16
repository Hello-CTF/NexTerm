package netguard

import (
	"net/netip"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := map[string]Reason{
		// Global unicast.
		"8.8.8.8":              ReasonNone,
		"1.1.1.1":              ReasonNone,
		"2606:4700:4700::1111": ReasonNone,
		"2001:4860:4860::8888": ReasonNone,
		// Loopback, unspecified, this network.
		"127.0.0.1":        ReasonLoopback,
		"127.255.0.9":      ReasonLoopback,
		"0.0.0.0":          ReasonLoopback,
		"0.1.2.3":          ReasonLoopback,
		"::1":              ReasonLoopback,
		"::":               ReasonLoopback,
		"::%1":             ReasonLoopback,
		"::1%lo":           ReasonLoopback,
		"::ffff:127.0.0.1": ReasonLoopback,
		// Link-local and cloud metadata.
		"169.254.169.254": ReasonLinkLocal,
		"169.254.0.23":    ReasonLinkLocal,
		"fe80::1":         ReasonLinkLocal,
		"fe80::1%eth0":    ReasonLinkLocal,
		"febf::1":         ReasonLinkLocal,
		"100.100.100.200": ReasonLinkLocal,
		"168.63.129.16":   ReasonLinkLocal,
		"fd00:ec2::254":   ReasonLinkLocal,
		// Private networks.
		"10.1.2.3":      ReasonPrivate,
		"172.16.0.1":    ReasonPrivate,
		"172.31.255.1":  ReasonPrivate,
		"192.168.0.1":   ReasonPrivate,
		"100.64.0.1":    ReasonPrivate,
		"100.127.255.1": ReasonPrivate,
		"fc00::1":       ReasonPrivate,
		"fd12:3456::1":  ReasonPrivate,
		// IPv4 special-purpose, documentation, multicast, class E and broadcast.
		"192.0.0.1":       ReasonReserved,
		"192.0.0.192":     ReasonReserved,
		"192.0.2.1":       ReasonReserved,
		"198.51.100.7":    ReasonReserved,
		"203.0.113.9":     ReasonReserved,
		"198.18.0.1":      ReasonReserved,
		"198.19.255.255":  ReasonReserved,
		"192.31.196.1":    ReasonReserved,
		"192.52.193.1":    ReasonReserved,
		"192.88.99.1":     ReasonReserved,
		"192.175.48.1":    ReasonReserved,
		"224.0.0.1":       ReasonReserved,
		"239.255.255.250": ReasonReserved,
		"240.0.0.1":       ReasonReserved,
		"255.255.255.255": ReasonReserved,
		// IPv6 special-purpose, documentation, site-local, multicast and space outside 2000::/3.
		"100::1":          ReasonReserved,
		"100:0:0:1::1":    ReasonReserved,
		"2001:2::1":       ReasonReserved,
		"2001:10::1":      ReasonReserved,
		"2001:db8::1":     ReasonReserved,
		"3fff::1":         ReasonReserved,
		"2620:4f:8000::1": ReasonReserved,
		"5f00::1":         ReasonReserved,
		"fec0::1":         ReasonReserved,
		"ff02::1":         ReasonReserved,
		"ff05::1:3":       ReasonReserved,
		"4000::1":         ReasonReserved,
		"1000::1":         ReasonReserved,
		// Embedded IPv4: mapped, compatible, 6to4, Teredo (server and inverted client), NAT64 /96 and local-use /48.
		"::ffff:10.0.0.1":           ReasonPrivate,
		"::ffff:8.8.8.8":            ReasonNone,
		"::10.0.0.1":                ReasonPrivate,
		"::127.0.0.2":               ReasonLoopback,
		"::169.254.169.254":         ReasonLinkLocal,
		"::8.8.8.8":                 ReasonNone,
		"2002:7f00:1::1":            ReasonLoopback,
		"2002:a9fe:a9fe::1":         ReasonLinkLocal,
		"2002:c0a8:101::1":          ReasonPrivate,
		"2002:808:808::1":           ReasonNone,
		"2001:0:7f00:1::1":          ReasonLoopback,
		"2001:0:808:808::f7f7:f7f7": ReasonNone,
		"2001:0:808:808::80ff:fefe": ReasonLoopback,
		"2001:0:808:808::f5ff:fffe": ReasonPrivate,
		"64:ff9b::7f00:1":           ReasonLoopback,
		"64:ff9b::a9fe:a9fe":        ReasonLinkLocal,
		"64:ff9b::a00:1":            ReasonPrivate,
		"64:ff9b::808:808":          ReasonNone,
		"64:ff9b::c000:201":         ReasonReserved,
		"64:ff9b:1:7f00:0:100::":    ReasonLoopback,
		"64:ff9b:1::7f00:1":         ReasonLoopback,
		"64:ff9b:1:808:8:800::":     ReasonPrivate,
		"64:ff9b:1::a00:1%3":        ReasonPrivate,
	}
	for text, want := range cases {
		if got := Classify(netip.MustParseAddr(text)); got != want {
			t.Errorf("Classify(%s) = %v, want %v", text, got, want)
		}
	}
}

func TestParsePrefixList(t *testing.T) {
	got, bad, err := ParsePrefixList(" 52.1.2.3, 34.9.9.0/24\n2600:1f18::/32;::ffff:52.1.2.4 ::ffff:34.0.0.0/104\n")
	if err != nil {
		t.Fatalf("parse: %v (%q)", err, bad)
	}
	want := []string{"52.1.2.3/32", "34.9.9.0/24", "2600:1f18::/32", "52.1.2.4/32", "34.0.0.0/8"}
	if len(got) != len(want) {
		t.Fatalf("parsed = %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("parsed[%d] = %s, want %s", i, got[i], want[i])
		}
	}
	if _, bad, err := ParsePrefixList("52.1.2.3, example.com"); err == nil || bad != "example.com" {
		t.Fatalf("invalid entry = %q, %v", bad, err)
	}
	if empty, _, err := ParsePrefixList("  \n "); err != nil || len(empty) != 0 {
		t.Fatalf("empty list = %v, %v", empty, err)
	}
}
