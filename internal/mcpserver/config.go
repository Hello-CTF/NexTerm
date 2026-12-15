package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// ConfigSettingKey is the local-only Setting row holding the server configuration; it is never synced.
const ConfigSettingKey = "mcp.server"

const (
	AddressLoopback = "127.0.0.1"
	AddressAll      = "0.0.0.0"
	DefaultPort     = 47821
	// Path is where the Streamable HTTP endpoint is served.
	Path = "/mcp"
)

// ServerConfig is this machine's MCP server setting. The server is off until the user turns it on.
type ServerConfig struct {
	Enabled bool   `json:"enabled"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

func DefaultConfig() ServerConfig {
	return ServerConfig{Address: AddressLoopback, Port: DefaultPort}
}

// Normalize checks a configuration and fills its defaults.
func (c ServerConfig) Normalize() (ServerConfig, error) {
	c.Address = strings.TrimSpace(c.Address)
	if c.Address == "" {
		c.Address = AddressLoopback
	}
	if c.Address != AddressLoopback && c.Address != AddressAll {
		return ServerConfig{}, msg.New("The MCP server address must be 127.0.0.1 or 0.0.0.0")
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	if c.Port < 1024 || c.Port > 65535 {
		return ServerConfig{}, msg.New("The MCP server port must be between 1024 and 65535")
	}
	return c, nil
}

// LoadConfig reads the stored configuration; a missing or damaged row is the default, which is off.
func LoadConfig(ctx context.Context, settings SettingStore) ServerConfig {
	raw, found, err := settings.SettingGet(ctx, ConfigSettingKey)
	if err != nil || !found {
		return DefaultConfig()
	}
	var config ServerConfig
	if json.Unmarshal([]byte(raw), &config) != nil {
		return DefaultConfig()
	}
	normalized, err := config.Normalize()
	if err != nil {
		return DefaultConfig()
	}
	return normalized
}

func SaveConfig(ctx context.Context, settings SettingStore, config ServerConfig) (ServerConfig, error) {
	normalized, err := config.Normalize()
	if err != nil {
		return ServerConfig{}, err
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return ServerConfig{}, err
	}
	return normalized, settings.SettingSet(ctx, ConfigSettingKey, string(encoded))
}
