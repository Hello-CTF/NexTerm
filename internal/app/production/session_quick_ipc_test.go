package production

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	gossh "golang.org/x/crypto/ssh"
)

func TestProductionSessionConnectQuickHostKeyFlow(t *testing.T) {
	server := newHostKeyTestServer(t)
	production := newHostKeyTestProduction(t)
	port := server.port()

	response := dispatchHostKeyTest(t, production, "session_connect_quick", `{"args":{"host":"127.0.0.1","port":`+strconv.Itoa(port)+`,"username":"test","authKind":"password","password":"secret"}}`)
	detail := requireHostKeyPending(t, response, false)
	if detail.Host != "127.0.0.1" || detail.Port != port {
		t.Fatalf("pending detail endpoint = %+v", detail)
	}
	acceptHostKeyTest(t, production, detail)

	connectedResponse := dispatchHostKeyTest(t, production, "session_connect_quick", `{"args":{"host":"127.0.0.1","port":`+strconv.Itoa(port)+`,"username":"test","authKind":"password","password":"secret"}}`)
	var connected sessionInfoDTO
	requireStoreTestResponse(t, connectedResponse, &connected)
	if connected.ID == "" {
		t.Fatal("quick connect returned an empty session")
	}
	if connected.AssetID == nil || *connected.AssetID == "" {
		t.Fatalf("quick connect session assetId = %+v, want synthetic id", connected.AssetID)
	}
	if connected.Name != "test@127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("quick connect session name = %q", connected.Name)
	}
	if connected.Kind != session.KindSSH {
		t.Fatalf("quick connect session kind = %q", connected.Kind)
	}
	assetResponse := dispatchHostKeyTest(t, production, "asset_get", `{"id":"`+*connected.AssetID+`"}`)
	if assetResponse.OK || assetResponse.Error == nil || assetResponse.Error.Code != ipc.CodeNotFound {
		t.Fatalf("quick connect must not persist an asset, asset_get = %+v", assetResponse)
	}
	requireProductionNullHostKey(t, dispatchHostKeyTest(t, production, "session_disconnect", `{"sessionId":"`+connected.ID+`"}`))
}

func TestProductionSessionConnectQuickAuthFailureSurfacesSSHCode(t *testing.T) {
	server := newHostKeyTestServer(t)
	production := newHostKeyTestProduction(t)

	response := dispatchHostKeyTest(t, production, "session_connect_quick", `{"args":{"host":"127.0.0.1","port":`+strconv.Itoa(server.port())+`,"username":"not-test","authKind":"password","password":"secret","acceptHostKey":true}}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.Code("auth") {
		t.Fatalf("quick connect auth failure = %+v, want auth code", response)
	}
	if !strings.Contains(response.Error.Message, "Authentication failed") {
		t.Fatalf("quick connect auth failure message = %q, want user guidance", response.Error.Message)
	}
}

func TestProductionSessionConnectQuickValidation(t *testing.T) {
	production := newHostKeyTestProduction(t)

	cases := []struct {
		name string
		args string
	}{
		{"missing host", `{"args":{"authKind":"agent"}}`},
		{"port out of range", `{"args":{"host":"127.0.0.1","port":70000,"authKind":"agent"}}`},
		{"password auth without password", `{"args":{"host":"127.0.0.1","authKind":"password"}}`},
		{"key auth without key path", `{"args":{"host":"127.0.0.1","authKind":"key","keyPath":"  "}}`},
		{"unsupported auth kind", `{"args":{"host":"127.0.0.1","authKind":"keyboard-interactive"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := dispatchHostKeyTest(t, production, "session_connect_quick", tc.args)
			if response.OK || response.Error == nil || response.Error.Code != ipc.CodeBadParam {
				t.Fatalf("quick connect %s = %+v, want bad_param", tc.name, response)
			}
		})
	}
}

func TestQuickConnectSessionAssetDefaults(t *testing.T) {
	asset, err := quickConnectSessionAsset(sessionQuickConnectRequest{Host: "example.com", AuthKind: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if asset.Kind != session.KindSSH {
		t.Fatalf("asset kind = %q", asset.Kind)
	}
	if asset.ID == "" {
		t.Fatal("synthetic asset id is empty")
	}
	options, ok := asset.Options.(map[string]any)
	if !ok {
		t.Fatalf("asset options = %T", asset.Options)
	}
	if options["port"] != 22 {
		t.Fatalf("default port = %+v, want 22", options["port"])
	}
	username, _ := options["username"].(string)
	if username == "" {
		t.Fatal("default username is empty, want current OS user")
	}
	if !strings.Contains(asset.Name, "@example.com") {
		t.Fatalf("asset name = %q", asset.Name)
	}

	named, err := quickConnectSessionAsset(sessionQuickConnectRequest{Host: "example.com", Port: 2222, Username: "deploy", AuthKind: "password", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if named.Name != "deploy@example.com:2222" {
		t.Fatalf("asset name = %q", named.Name)
	}
	namedOptions := named.Options.(map[string]any)
	if namedOptions["authKind"] != "password" || namedOptions["password"] != "secret" {
		t.Fatalf("password options = %+v", namedOptions)
	}
	if _, leaked := namedOptions["autoAcceptUnknownHost"]; leaked {
		t.Fatal("acceptHostKey=false must not set autoAcceptUnknownHost")
	}
}

// Quick connect is always refused in the server-side assembly (Desktop=false): no logged-in user can pivot the server
// to arbitrary host:ports; desktop single-user mode is unaffected (see the connection flow tests above).
func TestProductionSessionConnectQuickDisabledOnServerAssembly(t *testing.T) {
	production, err := NewProduction(t.Context(), ProductionConfig{
		Config: Config{
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Streams: ipc.StreamFactoryFuncs{},
		},
		DataDir: t.TempDir(), Desktop: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })

	response := dispatchHostKeyTest(t, production, "session_connect_quick", `{"args":{"host":"127.0.0.1","authKind":"agent"}}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("server assembly quick connect = %+v, want unsupported", response)
	}
	response = dispatchHostKeyTest(t, production, "session_quick_connect_user", `{}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("server assembly quick connect user = %+v, want unsupported", response)
	}
}

func TestQuickConnectSessionAssetKeyAuth(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	asset, err := quickConnectSessionAsset(sessionQuickConnectRequest{
		Host: "10.0.0.5", Port: 2222, Username: "deploy", AuthKind: "key", KeyPath: " ~/.ssh/id_ed25519 ",
		CertPath: "~/.ssh/id_ed25519-cert.pub", AgentSocket: "/run/agent.sock", ForwardAgent: true,
		ProxyCommand: "nc %h %p", JumpAssetID: "jump-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	options := asset.Options.(map[string]any)
	want := map[string]any{
		"authKind":     "key",
		"keyPath":      filepath.Join(home, ".ssh", "id_ed25519"),
		"certPath":     filepath.Join(home, ".ssh", "id_ed25519-cert.pub"),
		"agentSocket":  "/run/agent.sock",
		"forwardAgent": true,
		"proxyCommand": "nc %h %p",
		"jumpAssetId":  "jump-1",
	}
	for key, value := range want {
		if options[key] != value {
			t.Fatalf("option %s = %#v, want %#v", key, options[key], value)
		}
	}
	if _, leaked := options["password"]; leaked {
		t.Fatal("key authentication must not carry a password")
	}

	plain, err := quickConnectSessionAsset(sessionQuickConnectRequest{Host: "h", AuthKind: "key", KeyPath: "/keys/id"})
	if err != nil {
		t.Fatal(err)
	}
	plainOptions := plain.Options.(map[string]any)
	if plainOptions["keyPath"] != "/keys/id" {
		t.Fatalf("absolute key path = %#v, want it unchanged", plainOptions["keyPath"])
	}
	for _, key := range []string{"certPath", "agentSocket", "forwardAgent", "proxyCommand", "jumpAssetId"} {
		if _, set := plainOptions[key]; set {
			t.Fatalf("option %s set without input", key)
		}
	}
}

// A key path names a file on this machine; quick connect stays refused on the server assembly whatever the auth kind.
func TestProductionSessionConnectQuickKeyDisabledOnServerAssembly(t *testing.T) {
	production, err := NewProduction(t.Context(), ProductionConfig{
		Config:  Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Streams: ipc.StreamFactoryFuncs{}},
		DataDir: t.TempDir(), Desktop: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })
	response := dispatchHostKeyTest(t, production, "session_connect_quick", `{"args":{"host":"127.0.0.1","authKind":"key","keyPath":"/etc/ssh/ssh_host_ed25519_key"}}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("server assembly key quick connect = %+v, want unsupported", response)
	}
}

func TestProductionSessionConnectQuickKeyAuth(t *testing.T) {
	_, clientPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := gossh.NewSignerFromKey(clientPrivate)
	if err != nil {
		t.Fatal(err)
	}
	authorized := clientSigner.PublicKey().Marshal()
	server := newSSHConnectorServer(t, func(config *gossh.ServerConfig) {
		config.PublicKeyCallback = func(metadata gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			if metadata.User() == "test" && bytes.Equal(key.Marshal(), authorized) {
				return nil, nil
			}
			return nil, fmt.Errorf("unknown key")
		}
	})
	keyBlock, err := gossh.MarshalPrivateKey(clientPrivate, "test")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(keyBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	production := newHostKeyTestProduction(t)
	response := dispatchHostKeyTest(t, production, "session_connect_quick", `{"args":{"host":"127.0.0.1","port":`+strconv.Itoa(server.port())+
		`,"username":"test","authKind":"key","keyPath":`+strconv.Quote(keyPath)+`,"acceptHostKey":true}}`)
	var connected sessionInfoDTO
	requireStoreTestResponse(t, response, &connected)
	if connected.ID == "" {
		t.Fatal("key quick connect returned an empty session")
	}
	requireProductionNullHostKey(t, dispatchHostKeyTest(t, production, "session_disconnect", `{"sessionId":"`+connected.ID+`"}`))
}
