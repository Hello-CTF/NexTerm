package db

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// Failure kinds reported by DescribeTestFailure.
const (
	TestKindAuth        = "auth"
	TestKindDatabase    = "database"
	TestKindTLS         = "tls"
	TestKindTimeout     = "timeout"
	TestKindRefused     = "refused"
	TestKindDNS         = "dns"
	TestKindUnreachable = "unreachable"
	TestKindNetwork     = "network"
	TestKindTunnel      = "tunnel"
	TestKindVault       = "vault"
	TestKindConfig      = "config"
	TestKindNotFound    = "not_found"
	TestKindCanceled    = "canceled"
	TestKindInternal    = "internal"
)

// TestAsset opens and immediately closes a connection for a stored database
// asset, using the same credential, TLS and tunnel resolution as Connect. The
// handle is never registered, no SQL is run beyond the driver's own ping, and
// TLS verification settings are honoured exactly as configured.
func (s *Service) TestAsset(ctx context.Context, assetID string, timeout time.Duration) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	connection, _, err := s.open(ctx, ConnectArgs{AssetID: assetID})
	if err != nil {
		return err
	}
	// The login already succeeded; a failing close must not turn it into a failed test.
	_ = connection.Close()
	return nil
}

// DescribeTestFailure maps a TestAsset error to a stable kind and a plain
// message that names the next step. It never echoes the underlying error text,
// which may contain host details or credential material. service is the asset
// kind (mysql, postgres, redis) and endpoint is a host:port label.
func DescribeTestFailure(err error, service, endpoint string) (kind, message string) {
	if err == nil {
		return "", ""
	}
	name := serviceLabel(service)
	target := name
	if endpoint != "" {
		target = name + " " + endpoint
	}
	if errors.Is(err, context.Canceled) {
		return TestKindCanceled, msg.T("Canceled")
	}
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		switch ipcErr.Code {
		case ipc.CodeVaultLocked, ipc.CodeVaultNotInit, ipc.CodeBadMasterPass, ipc.CodeDecrypt:
			return TestKindVault, msg.T("The credential vault is not unlocked, or the credential bound to the asset cannot be read. Unlock the credential vault first, then check the credential bound to the asset")
		case ipc.CodeNotFound:
			return TestKindNotFound, msg.T("The asset does not exist and may have been deleted. Refresh and try again.")
		case ipc.CodeBadParam:
			return TestKindConfig, msg.T("The asset configuration is incomplete or invalid. Check the host, port, username, database name, and TLS settings.")
		case ipc.CodeUnsupported, ipc.CodeDisconnected, ipc.CodeForbidden:
			return TestKindTunnel, msg.Sprintf("%s must be reached through an SSH jump host, but the jump host is unavailable. Connect the SSH asset used as the jump host first, then test again", target)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return TestKindTimeout, msg.Sprintf("The connection to %s timed out; check the network, firewall and whether the service is running", target)
	}
	var mysqlErr *mysqlDriver.MySQLError
	if errors.As(err, &mysqlErr) {
		switch mysqlErr.Number {
		case 1044, 1045, 1698, 1130:
			return TestKindAuth, msg.Sprintf("Reached %s, but the account or password was rejected. Check the username and password, and whether this account is allowed to log in from this machine", target)
		case 1049:
			return TestKindDatabase, msg.Sprintf("Reached %s, but the specified database does not exist; check the database name in the asset", target)
		}
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "28"):
			return TestKindAuth, msg.Sprintf("Reached %s, but the account or password was rejected. Check the username and password, and whether pg_hba allows this account to log in", target)
		case pgErr.Code == "3D000":
			return TestKindDatabase, msg.Sprintf("Reached %s, but the specified database does not exist; check the database name in the asset", target)
		}
	}
	if isTLSFailure(err) {
		return TestKindTLS, msg.Sprintf("The TLS check of %s failed (the certificate is untrusted, the host name does not match, or the server does not support TLS). The connection test does not trust certificates automatically; provide a CA certificate in the asset's TLS settings, check the server name, or confirm that TLS is enabled on the server", target)
	}
	if service == "redis" && isRedisAuthFailure(err) {
		return TestKindAuth, msg.Sprintf("Reached %s, but a password is required or the account or password was rejected. Check the credential bound to the asset and the username", target)
	}
	var netErr net.Error
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr):
		return TestKindDNS, msg.Sprintf("Unable to resolve the host name of %s; check that the address is spelled correctly", target)
	case isConnRefused(err):
		return TestKindRefused, msg.Sprintf("The connection to %s was refused; make sure the service is running and the port is correct", target)
	case isUnreachable(err):
		return TestKindUnreachable, msg.Sprintf("Unable to connect to %s. Check the network, VPN, and firewall", target)
	case errors.As(err, &netErr) && netErr.Timeout():
		return TestKindTimeout, msg.Sprintf("The connection to %s timed out; check the network, firewall and whether the service is running", target)
	case errors.As(err, &netErr), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed),
		errors.Is(err, driver.ErrBadConn), errors.Is(err, mysqlDriver.ErrInvalidConn):
		return TestKindNetwork, msg.Sprintf("Unable to connect to %s, or the connection was interrupted midway. Check the network and firewall.", target)
	}
	return TestKindInternal, msg.T("The test did not finish. Try again; if it keeps happening, check the application logs.")
}

func serviceLabel(service string) string {
	switch strings.ToLower(service) {
	case "mysql":
		return "MySQL"
	case "postgres":
		return "PostgreSQL"
	case "redis":
		return "Redis"
	}
	return msg.T("Database")
}

func isTLSFailure(err error) bool {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.As(err, &verification) || errors.As(err, &record) || errors.As(err, &alert) ||
		errors.Is(err, mysqlDriver.ErrNoTLS) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "x509:") || strings.Contains(text, "tls:") || strings.Contains(text, "server refused tls") ||
		strings.Contains(text, "ssl is not enabled")
}

func isRedisAuthFailure(err error) bool {
	text := strings.ToUpper(err.Error())
	for _, marker := range []string{"WRONGPASS", "NOAUTH", "INVALID PASSWORD", "INVALID USERNAME-PASSWORD", "AUTHENTICATION REQUIRED", "NOPERM"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}
