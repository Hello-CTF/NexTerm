package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/terminal"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
	"github.com/Hello-CTF/NexTerm/internal/transport/telnet"
	"github.com/Hello-CTF/NexTerm/internal/transport/winrm"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

type productionConnector struct {
	database *store.Store
	vault    *vault.Vault
	hostKeys *productionHostKeyStore
	events   ipc.Emitter
	device   atomic.Pointer[DeviceConnectorConfig]
	// files serves SSH host files through the helper file channel.
	files *productionFileChannels
	// multiUser is set for account-based servers. Background reconnects can lose the owner in ctx, so the
	// restriction on server-side commands and files must not depend on it alone.
	multiUser bool
	// egress is the multi-user server's outbound connection policy for the hosts this connector dials itself; nil on
	// the desktop, mobile and a server without accounts.
	egress *netguard.Egress
	// goos is the platform the app runs on; empty means this build's. Tests set it.
	goos string
}

// restricted reports whether SSH options that run commands or read files on this machine are refused.
func (c *productionConnector) restricted(ctx context.Context) bool {
	return c.multiUser || ipc.OwnerID(ctx) != ""
}

func (o productionAssetOptions) serverSSHFields() store.ServerSSHFields {
	return store.ServerSSHFields{
		ProxyCommand: o.ProxyCommand, AgentSocket: o.AgentSocket, ForwardAgent: o.ForwardAgent,
		AuthKind: o.AuthKind, KeyPath: strings.TrimSpace(o.KeyPath), CertPath: strings.TrimSpace(o.CertPath),
	}
}

// rejectServerSSHOptions refuses restricted SSH settings and names the group when the offending
// authentication setting (authKind agent, keyPath) was inherited from a group default.
func rejectServerSSHOptions(options productionAssetOptions) error {
	fields := options.serverSSHFields()
	err := store.RejectServerSSHFields(fields)
	if err == nil || options.InheritedFrom[store.InheritAuth] == "" {
		return err
	}
	fields.AuthKind, fields.KeyPath = "", ""
	if store.RejectServerSSHFields(fields) != nil {
		return err
	}
	return inheritedError(options, store.InheritAuth, msg.T("Authentication method"), err)
}

type productionAssetOptions struct {
	Host                  string            `json:"host"`
	Port                  int               `json:"port"`
	Username              string            `json:"username"`
	AuthKind              string            `json:"authKind"`
	KeyPath               string            `json:"keyPath"`
	CredID                string            `json:"credId"`
	Password              string            `json:"password"`
	Shell                 string            `json:"shell"`
	ShellArgs             []string          `json:"shellArgs"`
	CWD                   string            `json:"cwd"`
	Env                   map[string]string `json:"env"`
	Proxy                 string            `json:"proxy"`
	ProxyCommand          string            `json:"proxyCommand"`
	JumpAssetID           string            `json:"jumpAssetId"`
	ForwardAgent          bool              `json:"forwardAgent"`
	CertPath              string            `json:"certPath"`
	ConnectTimeout        int64             `json:"connectTimeout"`
	AutoAcceptUnknownHost bool              `json:"autoAcceptUnknownHost"`
	// StrictHostKey disables auto-accepting unknown host keys on this hop and
	// every jump hop below it, regardless of stored auto-accept options. It is
	// set server-side for unattended cron connects, never relaxed by options.
	StrictHostKey      bool   `json:"strictHostKey"`
	AgentSocket        string `json:"agentSocket"`
	Auth               string `json:"auth"`
	Domain             string `json:"domain"`
	TLS                bool   `json:"tls"`
	AcceptInvalidCerts bool   `json:"acceptInvalidCerts"`
	TLSServerName      string `json:"tlsServerName"`
	CACert             string `json:"caCert"`
	RequestTimeoutMS   int64  `json:"requestTimeoutMs"`
	KerberosRealm      string `json:"kerberosRealm"`
	KerberosKDC        string `json:"kerberosKdc"`
	KerberosSPN        string `json:"kerberosSpn"`
	InitialCommand     string `json:"initialCommand"`
	StartupCommand     string `json:"startupCommand"`
	Encoding           string `json:"encoding"`
	// LocalEcho (auto, on, off) and SendCRLF are Telnet terminal options.
	LocalEcho string `json:"localEcho"`
	SendCRLF  bool   `json:"sendCrlf"`
	DeviceID  string `json:"deviceId"`
	UserID    string `json:"userId"`
	// InheritedFrom maps an inherited field (store.InheritUsername, InheritAuth, InheritJump) to the name of the
	// group that supplied it. It is set only by productionResolvedOptionMap, never read from stored options, so
	// connection errors can name the group that owns the value.
	InheritedFrom map[string]string `json:"inheritedFrom,omitempty"`
}

// annotateInheritedConnectError tells the user which groups supplied the connection settings of a failed SSH
// connect, so a wrong inherited username, credential or jump host can be found. The structured error is kept.
func annotateInheritedConnectError(options productionAssetOptions, err error) error {
	var connectErr *ssh.ConnectError
	if err == nil || len(options.InheritedFrom) == 0 || !errors.As(err, &connectErr) {
		return err
	}
	var parts []string
	for _, field := range []struct{ key, label string }{
		{store.InheritUsername, msg.T("Username")}, {store.InheritAuth, msg.T("Authentication method")}, {store.InheritJump, msg.T("Jump host")},
	} {
		if group := options.InheritedFrom[field.key]; group != "" {
			parts = append(parts, msg.Sprintf("%s inherited from group \"%s\"", field.label, group))
		}
	}
	note := msg.Sprintf("This asset's %s. Check the connection defaults of the group", strings.Join(parts, ", "))
	if connectErr.Hint != "" {
		connectErr.Hint += ". " + note
	} else {
		connectErr.Hint = note
	}
	return err
}

// inheritedError names the group an inherited value came from, keeping the error code of the cause.
func inheritedError(options productionAssetOptions, field, what string, err error) error {
	group := options.InheritedFrom[field]
	if err == nil || group == "" {
		return err
	}
	message := msg.Sprintf("%s inherited from group \"%s\"; check the group's connection defaults: %s", what, group, err.Error())
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return ipc.WrapError(appErr.Code, message, err)
	}
	return ipc.WrapError(ipc.CodeBadParam, message, err)
}

func newProductionConnector(ctx context.Context, database *store.Store, credentialVault *vault.Vault, dataDir string, events ipc.Emitter, shared bool) (*productionConnector, error) {
	hostKeys, err := newProductionHostKeyStore(ctx, filepath.Join(dataDir, "known_hosts.json"), database, shared)
	if err != nil {
		return nil, err
	}
	return &productionConnector{database: database, vault: credentialVault, hostKeys: hostKeys, events: events, multiUser: !shared}, nil
}

func (c *productionConnector) Connect(ctx context.Context, asset session.Asset, generation uint64) (base.Transport, error) {
	var options productionAssetOptions
	if asset.Options != nil {
		raw, err := json.Marshal(asset.Options)
		if err != nil {
			return nil, ipc.BadParam(err)
		}
		if err := json.Unmarshal(raw, &options); err != nil {
			return nil, ipc.BadParam(msg.Errorf("The session asset options are invalid: %w", err))
		}
	}
	if ipc.OwnerID(ctx) == "" && options.UserID != "" && asset.StoreBacked && (asset.Kind == session.KindSSH || asset.Kind == session.KindDocker) {
		// Session connectors can lose request values; only an owner bound by the authorized asset conversion may be restored.
		ownerID, err := c.database.AssetOwnerID(ctx, asset.ID)
		if err != nil {
			return nil, err
		}
		if ownerID != options.UserID {
			return nil, ipc.NewError(ipc.CodeForbidden, msg.T("The session asset owner is invalid"))
		}
		ctx = ipc.WithUserID(ctx, ownerID)
	}
	var transport base.Transport
	var err error
	if asset.StoreBacked && generation > 1 {
		// A session goes on with its own settings after a drop, but not to a host that was deleted or changed hands.
		if _, err := c.database.AssetGetLive(ctx, asset.ID); err != nil {
			var appErr *ipc.Error
			if errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound {
				// This code ends the retry loop: waiting does not bring the asset back.
				err = ipc.WrapError(ipc.CodeBadParam, appErr.Message, err)
			}
			return nil, err
		}
	}
	if options.Encoding != "" {
		if _, err := terminal.ParseEncoding(options.Encoding); err != nil {
			return nil, ipc.BadParam(msg.Errorf("The asset terminal encoding is invalid: %w", err))
		}
	}
	if strings.TrimSpace(options.StartupCommand) != "" && asset.Kind != session.KindSSH && asset.Kind != session.KindDocker {
		return nil, ipc.BadParam(msg.Errorf("Only SSH assets support startup commands; this asset type is %s", asset.Kind))
	}
	switch asset.Kind {
	case session.KindLocal:
		if !localTerminalSupported(c.hostGOOS()) {
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Phones and tablets cannot open local terminals. Connect to a remote host instead"))
		}
		if c.restricted(ctx) {
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The multi-user server does not support local terminal assets (they would start a shell on the server); use an SSH asset or a device instead"))
		}
		if err := store.ValidateShellArgs(options.ShellArgs); err != nil {
			return nil, ipc.BadParam(err)
		}
		transport = local.NewWithConfig(local.Config{Shell: options.Shell, ShellArgs: options.ShellArgs, CWD: options.CWD, Env: options.Env})
	case session.KindSSH, session.KindDocker:
		if ctx, err = c.pinRoute(ctx, asset, options.JumpAssetID); err != nil {
			return nil, err
		}
		transport, err = c.connectSSH(ctx, asset.ID, options, generation)
		err = annotateInheritedConnectError(options, err)
	case session.KindWinRM:
		transport, err = c.connectWinRM(ctx, options)
	case session.KindDevice:
		transport, err = c.connectDevice(ctx, options, generation)
	case session.KindTelnet:
		transport, err = connectTelnet(ctx, options, c.egress)
	case session.KindRDP, session.KindVNC:
		err = ipc.NewError(ipc.CodeUnsupported, msg.T("RDP/VNC assets do not support terminal connections; open them with remote desktop"))
	default:
		err = fmt.Errorf("%w: %s transport", session.ErrUnsupported, asset.Kind)
	}
	if err != nil {
		return nil, err
	}
	if client, ok := transport.(*ssh.Client); ok && asset.Kind == session.KindSSH {
		c.files.attach(ctx, asset.ID, client)
	}
	if options.InitialCommand != "" {
		execCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		result, execErr := transport.Exec(execCtx, options.InitialCommand, base.ExecOptions{})
		cancel()
		if generation == 1 {
			c.reportInitialCommandFailure(ctx, options.InitialCommand, result, execErr)
		}
		if err := ctx.Err(); err != nil {
			_ = transport.Close()
			return nil, err
		}
	}
	return transport, nil
}

func (c *productionConnector) reportInitialCommandFailure(ctx context.Context, command string, result base.ExecResult, execErr error) {
	if execErr == nil && (result.ExitCode == nil || *result.ExitCode == 0) {
		return
	}
	cause := execErr
	if cause == nil {
		cause = fmt.Errorf("exit code %d: %s", *result.ExitCode, truncatedInitialCommandStderr(result.Stderr))
	}
	reportAppError(ctx, c.events, "session", msg.T("The startup command failed and did not run in the session; check the asset's startup command configuration"), fmt.Errorf("command %q: %w", command, cause))
}

func truncatedInitialCommandStderr(stderr string) string {
	trimmed := []rune(strings.TrimSpace(stderr))
	if len(trimmed) > 200 {
		return string(trimmed[:200]) + "..."
	}
	return string(trimmed)
}

const maxJumpAssetHops = 8

func (c *productionConnector) connectSSH(ctx context.Context, assetID string, options productionAssetOptions, generation uint64) (base.Transport, error) {
	chain := []string{}
	if assetID != "" {
		chain = append(chain, assetID)
	}
	config, err := c.sshConfig(ctx, options, generation, chain)
	if err != nil {
		return nil, err
	}
	if assetID != "" {
		config.Progress = func(progress ssh.ConnectProgress) {
			_ = ipc.Emit(ctx, c.events, ipc.TopicConnectProgress, ipc.ConnectProgressEvent{
				AssetID: assetID,
				Stage:   string(progress.Stage),
				Hop:     progress.Hop,
				Hops:    progress.Hops,
				Host:    progress.Host,
				Port:    progress.Port,
			})
		}
	}
	return ssh.Connect(ctx, config)
}

func (c *productionConnector) sshConfig(ctx context.Context, options productionAssetOptions, generation uint64, chain []string) (ssh.Config, error) {
	return c.sshConfigHop(ctx, options, generation, chain, false)
}

// sshConfigHop builds the SSH config for one hop; strict disables
// auto-accepting unknown host keys on this hop and every jump hop below it.
func (c *productionConnector) sshConfigHop(ctx context.Context, options productionAssetOptions, generation uint64, chain []string, strict bool) (ssh.Config, error) {
	if c.restricted(ctx) {
		if err := rejectServerSSHOptions(options); err != nil {
			return ssh.Config{}, err
		}
	}
	if err := applyMobileSSHLimits(&options, c.hostGOOS()); err != nil {
		return ssh.Config{}, err
	}
	if options.Host == "" {
		return ssh.Config{}, ipc.BadParam(msg.New("The SSH asset has no host address"))
	}
	if options.Port == 0 {
		options.Port = 22
	}
	if options.Username == "" {
		options.Username = "root"
	}
	// Paths are read on this machine: a leading "~" (typed in the editor or pasted from an ssh command) is this
	// user's home, which also keeps a synced asset's key path usable on each of the user's machines.
	options.KeyPath = expandHomePath(options.KeyPath)
	options.CertPath = expandHomePath(options.CertPath)
	options.AgentSocket = expandHomePath(options.AgentSocket)
	if (options.ForwardAgent || options.AuthKind == "agent") && options.AgentSocket == "" && os.Getenv("SSH_AUTH_SOCK") == "" {
		return ssh.Config{}, ipc.NewError(ipc.CodeBadParam, msg.T("The SSH agent is enabled but its socket is not configured, and the SSH_AUTH_SOCK environment variable is empty"))
	}
	strict = strict || options.StrictHostKey
	config := ssh.Config{
		Host: options.Host, Port: options.Port, User: options.Username, HostKeys: c.hostKeys,
		ProxyURL: options.Proxy, ProxyCommand: options.ProxyCommand, ForwardAgent: options.ForwardAgent,
		AutoAcceptUnknown: generation == 1 && options.AutoAcceptUnknownHost && !strict,
		ConnectTimeout:    time.Duration(options.ConnectTimeout) * time.Second,
		Env:               options.Env,
		// Every hop gets it; only the first one in the chain is dialed from this process.
		Dial: c.egress.Dialer(ctx, nil),
	}
	switch options.AuthKind {
	case "password":
		secret, err := c.passwordSecret(ctx, options)
		if err != nil {
			return ssh.Config{}, inheritedError(options, store.InheritAuth, msg.T("Authentication method"), err)
		}
		config.Auth = ssh.AuthConfig{Method: ssh.AuthPassword, Password: secret}
	case "keyboard-interactive":
		secret, _, err := c.secret(ctx, options.CredID)
		if err != nil {
			return ssh.Config{}, inheritedError(options, store.InheritAuth, msg.T("Authentication method"), err)
		}
		config.Auth = ssh.AuthConfig{Method: ssh.AuthKeyboardInteractive, Password: secret}
	case "key":
		auth, err := c.keyAuth(ctx, options)
		if err != nil {
			return ssh.Config{}, inheritedError(options, store.InheritAuth, msg.T("Authentication method"), err)
		}
		config.Auth = auth
	case "agent":
		config.Auth = ssh.AuthConfig{Method: ssh.AuthAgent, AgentSocket: options.AgentSocket}
	default:
		return ssh.Config{}, ipc.BadParam(msg.New("The SSH asset has no authentication method"))
	}
	config.Auth.AgentSocket = options.AgentSocket
	if options.JumpAssetID != "" {
		jump, err := c.jumpConfigHop(ctx, options.JumpAssetID, generation, chain, strict)
		if err != nil {
			return ssh.Config{}, inheritedError(options, store.InheritJump, msg.T("Jump host"), err)
		}
		config.Jump = &jump
	}
	return config, nil
}

func (c *productionConnector) jumpConfig(ctx context.Context, jumpAssetID string, generation uint64, chain []string) (ssh.Config, error) {
	return c.jumpConfigHop(ctx, jumpAssetID, generation, chain, false)
}

func (c *productionConnector) jumpConfigHop(ctx context.Context, jumpAssetID string, generation uint64, chain []string, strict bool) (ssh.Config, error) {
	for _, visited := range chain {
		if visited == jumpAssetID {
			return ssh.Config{}, ipc.BadParam(msg.Errorf("SSH jump assets form a cycle: %s", strings.Join(append(chain, jumpAssetID), " -> ")))
		}
	}
	if len(chain) >= maxJumpAssetHops {
		return ssh.Config{}, ipc.BadParam(msg.Errorf("The SSH jump chain exceeds %d assets", maxJumpAssetHops))
	}
	row, err := c.jumpAsset(ctx, jumpAssetID)
	if err != nil {
		var appErr *ipc.Error
		if errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound {
			return ssh.Config{}, ipc.BadParam(msg.Errorf("SSH jump asset %s does not exist", jumpAssetID))
		}
		return ssh.Config{}, fmt.Errorf("load SSH jump asset: %w", err)
	}
	if row.DeletedAt != nil {
		return ssh.Config{}, ipc.BadParam(msg.Errorf("SSH jump asset \"%s\" has been deleted", row.Name))
	}
	if row.Kind != session.KindSSH && row.Kind != session.KindDocker {
		return ssh.Config{}, ipc.BadParam(msg.Errorf("SSH jump asset \"%s\" must be an SSH asset", row.Name))
	}
	options, err := productionAssetOptionsFromRow(row)
	if err != nil {
		return ssh.Config{}, err
	}
	return c.sshConfigHop(ctx, options, generation, append(chain, row.ID), strict)
}

// productionResolvedOptionMap is productionAssetOptionMap for a row with group defaults applied. It records which
// group supplied each inherited field; a stored "inheritedFrom" option can never impersonate that.
func productionResolvedOptionMap(resolved store.ResolvedAsset) (map[string]any, error) {
	options, err := productionAssetOptionMap(resolved.AssetRow)
	if err != nil {
		return nil, err
	}
	delete(options, "inheritedFrom")
	inherited := map[string]any{}
	for _, item := range resolved.Inherited {
		if item.Applied {
			inherited[item.Field] = item.GroupName
		}
	}
	if len(inherited) > 0 {
		options["inheritedFrom"] = inherited
	}
	return options, nil
}

func productionAssetOptionMap(row store.AssetRow) (map[string]any, error) {
	options := make(map[string]any)
	if err := json.Unmarshal(store.ParseJSONOr(row.OptionsJSON), &options); err != nil {
		return nil, err
	}
	if row.Host != nil {
		options["host"] = *row.Host
	}
	if row.Port != nil {
		options["port"] = *row.Port
	}
	if row.Username != nil {
		options["username"] = *row.Username
	}
	if row.AuthKind != nil {
		options["authKind"] = *row.AuthKind
	}
	if row.KeyPath != nil {
		options["keyPath"] = *row.KeyPath
	}
	if row.CredID != nil {
		options["credId"] = *row.CredID
	}
	return options, nil
}

func productionAssetOptionsFromRow(row store.ResolvedAsset) (productionAssetOptions, error) {
	var options productionAssetOptions
	merged, err := productionResolvedOptionMap(row)
	if err != nil {
		return options, ipc.BadParam(err)
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return options, ipc.BadParam(err)
	}
	if err := json.Unmarshal(raw, &options); err != nil {
		return options, ipc.BadParam(msg.Errorf("Invalid SSH asset connection options: %w", err))
	}
	return options, nil
}

func (c *productionConnector) keyAuth(ctx context.Context, options productionAssetOptions) (ssh.AuthConfig, error) {
	auth := ssh.AuthConfig{Method: ssh.AuthKey, KeyPath: options.KeyPath, CertPath: options.CertPath}
	if err := requireLocalKeyFiles(auth); err != nil {
		return auth, err
	}
	if options.CredID == "" {
		if auth.KeyPath == "" {
			return auth, ipc.BadParam(msg.New("SSH key authentication needs a private key path or a private-key credential"))
		}
		return auth, nil
	}
	secret, row, err := c.secret(ctx, options.CredID)
	if err != nil {
		return auth, err
	}
	if auth.KeyPath != "" {
		if row.Kind != vault.KindPrivateKey {
			auth.Passphrase = secret
		}
		return auth, nil
	}
	if row.Kind != vault.KindPrivateKey {
		return auth, ipc.BadParam(msg.Errorf("Credential \"%s\" is not a private key", row.Name))
	}
	payload := vault.ParsePrivateKeyPayload(secret)
	auth.Passphrase = stringValue(payload.Passphrase)
	if payload.File != nil {
		if c.restricted(ctx) {
			return auth, store.RejectServerSSHFile()
		}
		auth.KeyPath = expandHomePath(strings.TrimSpace(*payload.File))
		return auth, requireLocalKeyFiles(auth)
	}
	if payload.Key == nil || strings.TrimSpace(*payload.Key) == "" {
		return auth, ipc.BadParam(msg.Errorf("Private-key credential \"%s\" has no key content or path", row.Name))
	}
	auth.KeyPEM = []byte(*payload.Key)
	return auth, nil
}

// requireLocalKeyFiles names a key or certificate file that is missing here: a path belongs to the machine that saved
// it, so after a sync it may not exist on this one.
func requireLocalKeyFiles(auth ssh.AuthConfig) error {
	missing := func(path string) bool {
		if path == "" {
			return false
		}
		_, err := os.Stat(path)
		return errors.Is(err, fs.ErrNotExist)
	}
	if missing(auth.KeyPath) {
		return ipc.BadParam(msg.Errorf("The private key file %s does not exist on this machine. Choose a key file on this machine, or keep the key in the credential vault so it syncs", auth.KeyPath))
	}
	if missing(auth.CertPath) {
		return ipc.BadParam(msg.Errorf("The certificate file %s does not exist on this machine. Copy it here, or change the certificate path of this host", auth.CertPath))
	}
	return nil
}

func (c *productionConnector) connectWinRM(ctx context.Context, options productionAssetOptions) (base.Transport, error) {
	if options.Host == "" {
		return nil, ipc.BadParam(msg.Errorf("The WinRM asset has no host address"))
	}
	if options.Port == 0 {
		options.Port = 5985
	}
	if options.Username == "" {
		options.Username = "Administrator"
	}
	secret, _, err := c.secret(ctx, options.CredID)
	if err != nil {
		return nil, inheritedError(options, store.InheritAuth, msg.T("Authentication method"), err)
	}
	// Every check below compares the method as the transport reads it, so "Kerberos" is Kerberos too.
	options.Auth = string(winrm.NormalizeAuth(options.Auth))
	kdcs, err := c.checkWinRMTargets(ctx, options)
	if err != nil {
		return nil, err
	}
	transport, err := winrm.New(winrm.Config{
		Dial: c.egress.Dialer(ctx, nil), PinnedKDCs: c.egress != nil,
		Host: options.Host, Port: options.Port, User: options.Username, Password: secret,
		Domain: options.Domain, Auth: winrm.AuthMethod(options.Auth), UseTLS: options.TLS,
		AcceptInvalidCerts: options.AcceptInvalidCerts, TLSServerName: options.TLSServerName,
		CACert: []byte(options.CACert), ProxyURL: options.Proxy,
		RequestTimeout: time.Duration(options.RequestTimeoutMS) * time.Millisecond,
		Kerberos: winrm.KerberosConfig{
			Realm: options.KerberosRealm, KDCs: kdcs, SPN: options.KerberosSPN,
			ResolveKDCs: c.winRMKDCResolver(ctx, options),
		},
	})
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeWinRM, err.Error(), err)
	}
	return transport, nil
}

// checkWinRMTargets refuses a WinRM host, proxy or Kerberos KDC the server may not reach before anything is sent, and
// returns the KDCs to give the Kerberos client. The host and proxy connections are checked again when they are dialed.
// The Kerberos client dials on its own, so on a server it gets the KDCs as the IP addresses that passed, never a name
// it would resolve again, and it may not find KDCs through the realm's DNS records, which an account controls. The
// KDCs are checked again for every ticket (see winRMKDCResolver).
func (c *productionConnector) checkWinRMTargets(ctx context.Context, options productionAssetOptions) ([]string, error) {
	kdcs := winRMKerberosKDCs(options.KerberosKDC)
	if c.egress == nil {
		return kdcs, nil
	}
	options.Auth = string(winrm.NormalizeAuth(options.Auth))
	hosts := []string{options.Host}
	if proxyURL, err := url.Parse(strings.TrimSpace(options.Proxy)); err == nil && proxyURL.Hostname() != "" {
		hosts = append(hosts, proxyURL.Hostname())
	}
	for _, host := range hosts {
		if err := c.egress.Check(ctx, host); err != nil {
			return nil, err
		}
	}
	if winrm.NormalizeAuth(options.Auth) != winrm.AuthKerberos {
		return kdcs, nil
	}
	if len(kdcs) == 0 {
		return nil, ipc.BadParam(msg.New("On this server, a WinRM asset that uses Kerberos must list its KDCs: they are not looked up in DNS"))
	}
	return resolveWinRMKDCs(ctx, c.egress, kdcs)
}

// winRMKDCResolver returns the Kerberos client's KDC source on a server: before every ticket it resolves and checks
// the asset's KDCs again for the account that connected, under the settings in force then, and hands over only the
// addresses that passed, with their ports. Nil on the desktop or without Kerberos.
func (c *productionConnector) winRMKDCResolver(ctx context.Context, options productionAssetOptions) func(context.Context) ([]string, error) {
	if c.egress == nil || winrm.NormalizeAuth(options.Auth) != winrm.AuthKerberos {
		return nil
	}
	egress := c.egress.For(ctx)
	kdcs := winRMKerberosKDCs(options.KerberosKDC)
	return func(ctx context.Context) ([]string, error) {
		return resolveWinRMKDCs(ctx, egress, kdcs)
	}
}

// resolveWinRMKDCs checks every KDC and returns each address that passed as an IP literal with the KDC's port, 88
// when it names none.
func resolveWinRMKDCs(ctx context.Context, egress *netguard.Egress, kdcs []string) ([]string, error) {
	checked := make([]string, 0, len(kdcs))
	for _, kdc := range kdcs {
		host, port, err := net.SplitHostPort(kdc)
		if err != nil {
			host, port = strings.Trim(kdc, "[]"), ""
		}
		if port == "" {
			port = "88"
		}
		addrs, err := egress.Resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, addr := range addrs {
			checked = append(checked, net.JoinHostPort(addr.String(), port))
		}
	}
	return checked, nil
}

// winRMKerberosKDCs splits the asset's KDC field, which lists addresses separated by commas or whitespace.
func winRMKerberosKDCs(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) })
}

func connectTelnet(ctx context.Context, options productionAssetOptions, egress *netguard.Egress) (base.Transport, error) {
	if strings.TrimSpace(options.Host) == "" {
		return nil, ipc.BadParam(msg.Errorf("The Telnet asset has no host address"))
	}
	echo, err := telnet.ParseEchoMode(options.LocalEcho)
	if err != nil {
		return nil, ipc.BadParam(msg.Errorf("Invalid Telnet local echo setting; use auto, on or off"))
	}
	config := telnet.Config{Host: options.Host, Port: options.Port, LocalEcho: echo, SendCRLF: options.SendCRLF}
	if dial := egress.Dialer(ctx, nil); dial != nil {
		config.Dialer = dial
	}
	if options.ConnectTimeout > 0 {
		config.DialTimeout = time.Duration(options.ConnectTimeout) * time.Second
	}
	transport, err := telnet.Connect(ctx, config)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if refused := netguard.Refusal(err); refused != nil {
			return nil, refused
		}
		code := ipc.CodeInternal
		if errors.Is(err, context.DeadlineExceeded) {
			code = ipc.CodeTimeout
		}
		return nil, ipc.WrapError(code, msg.Sprintf("Cannot connect to the Telnet server; check the address, port and network: %v", err), err)
	}
	return transport, nil
}

func (c *productionConnector) secret(ctx context.Context, id string) (string, store.CredentialRow, error) {
	if id == "" {
		return "", store.CredentialRow{}, nil
	}
	row, err := c.database.CredentialGetRow(ctx, id)
	if err != nil {
		return "", store.CredentialRow{}, err
	}
	secret, err := c.vault.DecryptCredentialString(ctx, row)
	return secret, row, err
}

func (c *productionConnector) passwordSecret(ctx context.Context, options productionAssetOptions) (string, error) {
	if options.CredID == "" {
		return options.Password, nil
	}
	secret, _, err := c.secret(ctx, options.CredID)
	return secret, err
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
