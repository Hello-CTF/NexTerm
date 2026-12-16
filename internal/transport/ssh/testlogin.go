package ssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	gossh "golang.org/x/crypto/ssh"
)

// LoginFailureClass is the coarse failure class of a test login, grouped for
// result presentation: network, host key, authentication, vault, or config.
type LoginFailureClass string

const (
	LoginFailureNetwork LoginFailureClass = "network"
	LoginFailureHostKey LoginFailureClass = "host_key"
	LoginFailureAuth    LoginFailureClass = "auth"
	LoginFailureVault   LoginFailureClass = "vault"
	LoginFailureConfig  LoginFailureClass = "config"
)

// VaultError marks an SSH credential failure that happened before the
// handshake, while materializing the credential from the vault. TestLogin
// never returns it; callers wrap vault resolution failures so
// ClassifyLoginFailure reports them as LoginFailureVault.
type VaultError struct{ Err error }

func (e *VaultError) Error() string { return "SSH credential vault: " + e.Err.Error() }
func (e *VaultError) Unwrap() error { return e.Err }

// ClassifyLoginFailure maps a test-login error to its coarse failure class.
// It returns an empty class when err is nil.
func ClassifyLoginFailure(err error) LoginFailureClass {
	if err == nil {
		return ""
	}
	var vaultErr *VaultError
	if errors.As(err, &vaultErr) {
		return LoginFailureVault
	}
	var keyErr *HostKeyError
	if errors.As(err, &keyErr) {
		return LoginFailureHostKey
	}
	var connectErr *ConnectError
	if errors.As(err, &connectErr) {
		switch connectErr.Kind {
		case ErrorKindConfig:
			return LoginFailureConfig
		case ErrorKindHostKeyPending, ErrorKindHostKeyChanged:
			return LoginFailureHostKey
		case ErrorKindAuth:
			return LoginFailureAuth
		}
	}
	return LoginFailureNetwork
}

// TestLogin runs a real SSH handshake with the configured host key and
// credential checks, then closes the connection. It never registers a managed
// session, never opens channels, and never persists host keys: the host key
// check is strictly read-only against recorded and approved keys, so unknown
// keys are never accepted regardless of Config.AutoAcceptUnknown and
// Config.HostKeyApproval. Config.ConnectTimeout bounds the entire jump chain,
// including hops that rely on the default per-hop timeout.
func TestLogin(ctx context.Context, cfg Config) error {
	validated, err := cfg.validate()
	if err != nil {
		host, port := configErrorEndpoint(cfg, err)
		return newConnectError(ErrorKindConfig, "configuration", host, port, "", err)
	}
	client, err := testLoginHandshake(ctx, validated, 0, countJumps(validated), validated.Progress)
	if err != nil {
		return err
	}
	client.Close()
	return nil
}

// loginConn is the established test-login connection: a raw SSH client,
// possibly chained over a jump hop that closes together with it.
type loginConn interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
	Close() error
}

func testLoginHandshake(ctx context.Context, cfg Config, depth, hops int, progress func(ConnectProgress)) (loginConn, error) {
	if depth > maxJumpDepth {
		return nil, newConnectError(ErrorKindConfig, "configuration", cfg.Host, cfg.Port, "", fmt.Errorf("SSH jump chain exceeds %d hops", maxJumpDepth))
	}
	connectCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout)
	defer cancel()

	report := func(stage ConnectStage) {
		if progress == nil {
			return
		}
		hop := 0
		if depth > 0 {
			hop = hops - depth + 1
		}
		progress(ConnectProgress{Stage: stage, Hop: hop, Hops: hops, Host: cfg.Host, Port: cfg.Port})
	}
	report(ConnectStageAuth)
	auth, closers, err := authentication(connectCtx, cfg.Auth)
	if err != nil {
		return nil, newConnectError(ErrorKindAuth, "authentication setup", cfg.Host, cfg.Port, "", err)
	}
	defer func() {
		for _, closer := range closers {
			closer.Close()
		}
	}()

	sshConfig := &gossh.ClientConfig{
		User:          cfg.User,
		Auth:          []gossh.AuthMethod{auth},
		ClientVersion: cfg.ClientVersion,
		Timeout:       cfg.ConnectTimeout,
		HostKeyCallback: func(_ string, _ net.Addr, key gossh.PublicKey) error {
			return checkLoginHostKey(connectCtx, cfg.HostKeys, cfg.Host, cfg.Port, key)
		},
	}

	target := endpointString(cfg.Host, cfg.Port)
	var netConn net.Conn
	var jumpClient loginConn
	if cfg.Jump != nil {
		jumpClient, err = testLoginHandshake(connectCtx, *cfg.Jump, depth+1, hops, progress)
		if err != nil {
			return nil, err
		}
		report(ConnectStageChannel)
		netConn, err = jumpClient.DialContext(connectCtx, "tcp", target)
		if err != nil {
			jumpClient.Close()
			return nil, classifyJumpDialError(cfg.Host, cfg.Port, endpointString(cfg.Jump.Host, cfg.Jump.Port), err)
		}
	} else {
		report(ConnectStageDial)
		netConn, err = dialSSH(connectCtx, cfg, cfg.Host, cfg.Port)
		if err != nil {
			if refused := dialRefusal(err); refused != nil {
				return nil, refused
			}
			return nil, classifyDialError(cfg.Host, cfg.Port, err)
		}
	}
	stop := context.AfterFunc(connectCtx, func() { netConn.Close() })
	report(ConnectStageHandshake)
	conn, channels, requests, err := gossh.NewClientConn(netConn, target, sshConfig)
	stopped := stop()
	if err == nil && !stopped && connectCtx.Err() != nil {
		conn.Close()
		err = connectCtx.Err()
	}
	if err != nil {
		netConn.Close()
		if jumpClient != nil {
			jumpClient.Close()
		}
		proxy, jump := dialHopLabels(cfg, jumpClient != nil)
		if connectCtx.Err() != nil {
			return nil, newConnectError(contextErrorKind(connectCtx.Err()), "handshake", cfg.Host, cfg.Port, proxy, connectCtx.Err()).withJump(jump)
		}
		return nil, classifyHandshakeError(cfg.Host, cfg.Port, proxy, jump, err)
	}
	client := gossh.NewClient(conn, channels, requests)
	if jumpClient != nil {
		return &loginJumpClient{Client: client, jump: jumpClient}, nil
	}
	return client, nil
}

// loginJumpClient closes the jump hop together with the target connection.
type loginJumpClient struct {
	*gossh.Client
	jump loginConn
}

func (c *loginJumpClient) Close() error {
	err := c.Client.Close()
	c.jump.Close()
	return err
}

// checkLoginHostKey verifies the presented host key against recorded and
// approved keys without persisting anything. Unknown keys are never accepted.
// A presented key that contradicts a recorded or approved key of the same
// type is reported as changed; the approved ledger counts as recorded trust
// because this read-only check never persists approved keys itself.
func checkLoginHostKey(ctx context.Context, store HostKeyStore, host string, port int, presented gossh.PublicKey) error {
	key := newHostKey(host, port, presented)
	known, err := store.HostKeys(ctx, host, port)
	if err != nil {
		return fmt.Errorf("load SSH host keys: %w", err)
	}
	var knownSameType []HostKey
	recorded := make(map[string]struct{})
	for _, candidate := range known {
		if candidate.KeyType != key.KeyType {
			continue
		}
		knownSameType = append(knownSameType, candidate)
		recorded[candidate.Fingerprint] = struct{}{}
		if candidate.Key == key.Key {
			return nil
		}
	}
	approved, err := loadApprovedHostKeys(ctx, store, host, port)
	if err != nil {
		return fmt.Errorf("load approved SSH host keys: %w", err)
	}
	for _, candidate := range approved {
		if candidate.KeyType != key.KeyType {
			continue
		}
		if candidate.Fingerprint == key.Fingerprint {
			return nil
		}
		if _, exists := recorded[candidate.Fingerprint]; !exists {
			knownSameType = append(knownSameType, candidate)
			recorded[candidate.Fingerprint] = struct{}{}
		}
	}
	if len(knownSameType) == 0 {
		return &HostKeyError{Pending: true, Presented: key}
	}
	return &HostKeyError{Presented: key, Known: knownSameType}
}

// DescribeLoginFailure turns a test-login or reachability error into a stable
// result kind plus a plain-language message that names the next step. It never
// echoes the underlying error text, so credential material and file contents
// cannot reach the UI. portOnly selects wording for TCP-only probes, where no
// SSH protocol is involved. Kinds are the ConnectError kinds, plus
// "credential" for local credential problems (unreadable private key, wrong
// passphrase, missing agent) and "internal" for unclassified errors.
func DescribeLoginFailure(err error, portOnly bool) (kind, message string) {
	if err == nil {
		return "", ""
	}
	var connectErr *ConnectError
	if !errors.As(err, &connectErr) {
		return "internal", msg.T("The test did not finish. Try again; if the problem persists, check the application logs.")
	}
	target := connectErr.target()
	if connectErr.Jump != "" {
		target = msg.Sprintf("%s (via jump host %s)", target, connectErr.Jump)
	}
	var keyErr *HostKeyError
	errors.As(connectErr, &keyErr)
	switch connectErr.Kind {
	case ErrorKindAuth:
		if connectErr.Op == "authentication setup" {
			return "credential", msg.Sprintf("The login credential for %s is unavailable: %s", target, credentialProblem(connectErr.Err))
		}
		return "auth", msg.Sprintf("Reached %s, but the account or credential was rejected. Check that the username, password or private key is correct and that the account is allowed to log in", target)
	case ErrorKindHostKeyPending:
		if keyErr != nil {
			return string(connectErr.Kind), msg.Sprintf("The host fingerprint of %s (%s) is not trusted yet. The connection test does not trust fingerprints automatically; open this host's terminal to check and confirm it first, then test again", target, keyErr.Presented.Fingerprint)
		}
		return string(connectErr.Kind), msg.Sprintf("The host fingerprint of %s is not trusted yet. The connection test does not trust fingerprints automatically; open this host's terminal to check and confirm it first, then test again", target)
	case ErrorKindHostKeyChanged:
		if keyErr != nil {
			return string(connectErr.Kind), msg.Sprintf("The host fingerprint of %s (now %s) does not match the one recorded previously. The server may have been reinstalled or may be impersonated; check with the administrator first, and choose to replace it in the terminal once confirmed", target, keyErr.Presented.Fingerprint)
		}
		return string(connectErr.Kind), msg.Sprintf("The host fingerprint of %s does not match the one recorded previously. The server may have been reinstalled or may be impersonated; check with the administrator first, and choose to replace it in the terminal once confirmed", target)
	case ErrorKindCanceled:
		return string(connectErr.Kind), msg.T("Canceled")
	}
	if portOnly {
		switch connectErr.Kind {
		case ErrorKindConfig:
			return string(connectErr.Kind), msg.T("The configuration is invalid. Check the host address and port.")
		case ErrorKindDNS:
			return string(connectErr.Kind), msg.Sprintf("Unable to resolve the host name of %s; check that the address is spelled correctly", target)
		case ErrorKindRefused:
			return string(connectErr.Kind), msg.Sprintf("The connection to %s was refused; make sure the service is running and the port is correct", target)
		case ErrorKindTimeout:
			return string(connectErr.Kind), msg.Sprintf("The connection to %s timed out; check the network and firewall", target)
		case ErrorKindProxy:
			return string(connectErr.Kind), msg.Sprintf("Connecting to %s through the proxy failed; check the proxy settings", target)
		}
		return string(connectErr.Kind), msg.Sprintf("Unable to connect to %s. Check the network and firewall", target)
	}
	return string(connectErr.Kind), connectErr.UserMessage()
}

func credentialProblem(err error) string {
	text := ""
	if err != nil {
		text = err.Error()
	}
	switch {
	case strings.Contains(text, "read SSH private key"):
		return msg.T("Unable to read the private key file. Check the path and file permissions.")
	case strings.Contains(text, "parse encrypted SSH private key"):
		return msg.T("The private key passphrase is incorrect, or the private key format is not supported")
	case strings.Contains(text, "parse SSH private key"):
		return msg.T("Unable to recognize the private key. If the private key has a passphrase, add the passphrase to the credential.")
	case strings.Contains(text, "agent"):
		return msg.T("The SSH agent is unavailable; make sure it is running and has keys loaded")
	}
	return msg.T("Check the authentication settings of the asset")
}
