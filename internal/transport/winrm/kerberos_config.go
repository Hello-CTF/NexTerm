package winrm

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const defaultKDCPort = "88"

// KerberosConfig holds the optional Kerberos settings. Every field may stay empty: the realm then comes from
// user@REALM, DOMAIN\user or Config.Domain, the KDCs from the realm's DNS SRV records and the SPN from the host.
type KerberosConfig struct {
	Realm string
	KDCs  []string
	SPN   string
	// ResolveKDCs, when set, returns the KDCs to use for each ticket as IP literals with their ports, checked when it
	// is called; KDCs is then not used. The multi-user server sets it, so the Kerberos client never resolves a name
	// and every ticket exchange is checked against the outbound connection policy in force at that time.
	ResolveKDCs func(ctx context.Context) ([]string, error)

	// username is the client principal name without its realm, filled in by normalization.
	username string
}

func (c Config) normalizedKerberos() (KerberosConfig, error) {
	k := c.Kerberos
	username, realm := splitKerberosUser(c.User)
	if username == "" {
		return KerberosConfig{}, msg.New("Kerberos user name is empty")
	}
	if realm == "" {
		realm = c.Domain
	}
	if explicit := strings.TrimSpace(k.Realm); explicit != "" {
		realm = explicit
	}
	realm = strings.ToUpper(strings.TrimSpace(realm))
	if realm == "" {
		return KerberosConfig{}, msg.New("Kerberos needs a realm: enter the user name as user@domain, or enter the realm in the Kerberos settings")
	}
	if strings.ContainsAny(realm, " \t/@\\") {
		return KerberosConfig{}, msg.Errorf("Invalid Kerberos realm %q: expected the domain's DNS name, such as CORP.EXAMPLE.COM", realm)
	}
	spn, err := kerberosSPN(c.Host, k.SPN)
	if err != nil {
		return KerberosConfig{}, err
	}
	kdcs := make([]string, 0, len(k.KDCs))
	for _, raw := range k.KDCs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		kdc, err := normalizeKDCAddress(raw)
		if err != nil {
			return KerberosConfig{}, err
		}
		kdcs = append(kdcs, kdc)
	}
	if c.Password == "" {
		return KerberosConfig{}, msg.New("Kerberos authentication needs a password credential: select or enter a password for the asset")
	}
	return KerberosConfig{Realm: realm, KDCs: kdcs, SPN: spn, ResolveKDCs: k.ResolveKDCs, username: username}, nil
}

// splitKerberosUser separates user@REALM and DOMAIN\user into the user name and the realm candidate.
func splitKerberosUser(user string) (username, realm string) {
	user = strings.TrimSpace(user)
	if domain, name, ok := strings.Cut(user, `\`); ok {
		return strings.TrimSpace(name), strings.TrimSpace(domain)
	}
	if at := strings.LastIndex(user, "@"); at >= 0 {
		return strings.TrimSpace(user[:at]), strings.TrimSpace(user[at+1:])
	}
	return user, ""
}

// kerberosSPN returns the service principal WinRM registers by default (HTTP/<host>) unless an override is given.
// An IP address has no default SPN, so it needs the override.
func kerberosSPN(host, override string) (string, error) {
	override = strings.TrimSpace(override)
	if override != "" {
		service, instance, ok := strings.Cut(override, "/")
		if !ok || service == "" || instance == "" || strings.ContainsAny(override, " \t@") {
			return "", msg.Errorf("Invalid Kerberos SPN %q: expected the form service/host, such as HTTP/server.corp.example.com, without @realm", override)
		}
		return override, nil
	}
	host = strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), ".")
	if _, err := netip.ParseAddr(host); err == nil {
		return "", msg.New("Kerberos needs a host name: an IP address has no default SPN; use the host's fully qualified domain name instead, or specify the SPN in the Kerberos settings")
	}
	if host == "" {
		return "", msg.New("Kerberos needs a host name")
	}
	return "HTTP/" + strings.ToLower(host), nil
}

func normalizeKDCAddress(raw string) (string, error) {
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		// No port, or a bare IPv6 literal.
		host, port = strings.Trim(raw, "[]"), defaultKDCPort
	}
	if host == "" || strings.ContainsAny(host, " \t/@") {
		return "", msg.Errorf("Invalid KDC address %q: expected host or host:port", raw)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", msg.Errorf("Invalid port in KDC address %q", raw)
	}
	return net.JoinHostPort(host, port), nil
}
