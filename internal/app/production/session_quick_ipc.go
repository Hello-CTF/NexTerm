package production

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

type sessionQuickConnectRequest struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Username      string `json:"username"`
	AuthKind      string `json:"authKind"`
	Password      string `json:"password"`
	AcceptHostKey bool   `json:"acceptHostKey"`
	// KeyPath is the private key file of authKind "key", as a pasted ssh -i names it; "~" is the user's home.
	KeyPath string `json:"keyPath"`
	// The options below come from a pasted ssh command. JumpAssetID names a saved SSH asset to dial through.
	CertPath     string `json:"certPath"`
	AgentSocket  string `json:"agentSocket"`
	ForwardAgent bool   `json:"forwardAgent"`
	ProxyCommand string `json:"proxyCommand"`
	JumpAssetID  string `json:"jumpAssetId"`
}

func (s *terminalCommandService) connectQuick(ctx context.Context, input sessionQuickConnectRequest) (sessionInfoDTO, error) {
	asset, err := quickConnectSessionAsset(input)
	if err != nil {
		return sessionInfoDTO{}, err
	}
	if jumpAssetID := strings.TrimSpace(input.JumpAssetID); jumpAssetID != "" && s.database != nil {
		if asset.RouteFingerprint, _, err = s.database.ConnectionRoute(ctx, asset.ID, jumpAssetID); err != nil {
			return sessionInfoDTO{}, err
		}
	}
	connected, err := s.sessions.Connect(ctx, asset)
	if err != nil {
		return sessionInfoDTO{}, terminalIPCError(err)
	}
	return productionSessionInfo(connected.Info()), nil
}

func quickConnectSessionAsset(input sessionQuickConnectRequest) (session.Asset, error) {
	host := strings.TrimSpace(input.Host)
	if host == "" {
		return session.Asset{}, ipc.BadParam(msg.Errorf("Quick connect is missing a host address"))
	}
	port := input.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return session.Asset{}, ipc.BadParam(msg.Errorf("Quick connect port %d is invalid; it must be between 1 and 65535", port))
	}
	username := strings.TrimSpace(input.Username)
	if username == "" {
		username = quickConnectDefaultUsername()
	}
	options := map[string]any{
		"host":     host,
		"port":     port,
		"username": username,
	}
	switch input.AuthKind {
	case "agent":
		options["authKind"] = "agent"
	case "password":
		if input.Password == "" {
			return session.Asset{}, ipc.BadParam(msg.Errorf("Password authentication requires a password"))
		}
		options["authKind"] = "password"
		options["password"] = input.Password
	case "key":
		keyPath := strings.TrimSpace(input.KeyPath)
		if keyPath == "" {
			return session.Asset{}, ipc.BadParam(msg.Errorf("Private key authentication requires a private key path"))
		}
		options["authKind"] = "key"
		options["keyPath"] = expandHomePath(keyPath)
	default:
		return session.Asset{}, ipc.BadParam(msg.Errorf("Quick connect supports only password, private key or SSH agent authentication"))
	}
	if certPath := strings.TrimSpace(input.CertPath); certPath != "" {
		options["certPath"] = expandHomePath(certPath)
	}
	if agentSocket := strings.TrimSpace(input.AgentSocket); agentSocket != "" {
		options["agentSocket"] = expandHomePath(agentSocket)
	}
	if input.ForwardAgent {
		options["forwardAgent"] = true
	}
	if proxyCommand := strings.TrimSpace(input.ProxyCommand); proxyCommand != "" {
		options["proxyCommand"] = proxyCommand
	}
	if jumpAssetID := strings.TrimSpace(input.JumpAssetID); jumpAssetID != "" {
		options["jumpAssetId"] = jumpAssetID
	}
	if input.AcceptHostKey {
		options["autoAcceptUnknownHost"] = true
	}
	return session.Asset{
		ID: ids.New(), Name: quickConnectDisplayName(username, host, port), Kind: session.KindSSH, Options: options,
	}, nil
}

func quickConnectDisplayName(username, host string, port int) string {
	if port == 22 {
		return fmt.Sprintf("%s@%s", username, host)
	}
	return fmt.Sprintf("%s@%s:%d", username, host, port)
}

func quickConnectDefaultUsername() string {
	current, err := user.Current()
	if err != nil || current.Username == "" {
		return "root"
	}
	if index := strings.LastIndex(current.Username, `\`); index >= 0 {
		return current.Username[index+1:]
	}
	return current.Username
}

// expandHomePath resolves a leading "~" to this user's home the way a shell would have, since the
// SSH transport opens key, certificate and agent paths as given.
func expandHomePath(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") && (filepath.Separator != '\\' || !strings.HasPrefix(path, `~\`)) {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}
