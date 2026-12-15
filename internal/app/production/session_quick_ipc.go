package production

import (
	"context"
	"fmt"
	"os/user"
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
}

func (s *terminalCommandService) connectQuick(ctx context.Context, input sessionQuickConnectRequest) (sessionInfoDTO, error) {
	asset, err := quickConnectSessionAsset(input)
	if err != nil {
		return sessionInfoDTO{}, err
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
	default:
		return session.Asset{}, ipc.BadParam(msg.Errorf("Quick connect supports only password or SSH agent authentication"))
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
