package kube

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

const sampleKubeconfig = `apiVersion: v1
kind: Config
current-context: token-ctx
clusters:
- name: prod
  cluster:
    server: https://10.0.0.5:6443/k8s/clusters/c-1
    certificate-authority-data: Q0EtUEVN
- name: files
  cluster:
    server: https://files.example:443
    certificate-authority: CA_PATH
contexts:
- name: token-ctx
  context: {cluster: prod, user: token-user, namespace: apps}
- name: cert-ctx
  context: {cluster: prod, user: cert-user}
- name: exec-ctx
  context: {cluster: prod, user: exec-user}
- name: file-ctx
  context: {cluster: files, user: token-user}
- name: basic-ctx
  context: {cluster: prod, user: basic-user}
users:
- name: token-user
  user: {token: abc}
- name: cert-user
  user: {client-certificate-data: Q0VSVA==, client-key-data: S0VZ}
- name: exec-user
  user:
    exec: {apiVersion: client.authentication.k8s.io/v1, command: aws, args: [eks, get-token]}
- name: basic-user
  user: {username: admin, password: secret}
`

func contextsByName(items []KubeconfigContext) map[string]KubeconfigContext {
	result := map[string]KubeconfigContext{}
	for _, item := range items {
		result[item.Name] = item
	}
	return result
}

func writeCA(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, []byte("FILE-CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseKubeconfigOnServerKeepsInlineCredentialsOnly(t *testing.T) {
	text := strings.Replace(sampleKubeconfig, "CA_PATH", writeCA(t), 1)
	ctx := ipc.WithUserID(context.Background(), "alice")
	items, err := ParseKubeconfig(ctx, text, Policy{LocalKubeconfig: true})
	if err != nil {
		t.Fatal(err)
	}
	byName := contextsByName(items)
	token := byName["token-ctx"]
	if !token.Current || token.AuthKind != AuthToken || token.Secret != "abc" || token.Host != "10.0.0.5" || token.Port != 6443 ||
		token.APIPath != "/k8s/clusters/c-1" || token.CAData != "CA-PEM" || token.Namespace != "apps" || token.Error != "" {
		t.Fatalf("token context = %+v", token)
	}
	cert := byName["cert-ctx"]
	if cert.AuthKind != AuthCert || cert.Secret != "CERT\nKEY\n" {
		t.Fatalf("cert context = %+v", cert)
	}
	for _, name := range []string{"exec-ctx", "file-ctx"} {
		if item := byName[name]; item.Error == "" || item.Secret != "" || item.AuthKind != "" {
			t.Fatalf("%s must not be importable on the server: %+v", name, item)
		}
	}
	if basic := byName["basic-ctx"]; !strings.Contains(basic.Error, "Basic authentication") {
		t.Fatalf("basic context = %+v", basic)
	}
}

func TestParseKubeconfigOnDesktopInlinesFilesAndKeepsExecContexts(t *testing.T) {
	text := strings.Replace(sampleKubeconfig, "CA_PATH", writeCA(t), 1)
	items, err := ParseKubeconfig(context.Background(), text, Policy{LocalKubeconfig: true})
	if err != nil {
		t.Fatal(err)
	}
	byName := contextsByName(items)
	if file := byName["file-ctx"]; file.Error != "" || file.CAData != "FILE-CA" || file.Port != 443 {
		t.Fatalf("file context = %+v", file)
	}
	exec := byName["exec-ctx"]
	if exec.AuthKind != AuthKubeconfig || exec.Error != "" || !strings.Contains(exec.Secret, "command: aws") || strings.Contains(exec.Secret, "token-user") {
		t.Fatalf("exec context = %+v", exec)
	}
	if exec.ExecPlugin == nil || exec.ExecPlugin.Command != "aws" || strings.Join(exec.ExecPlugin.Args, " ") != "eks get-token" || exec.ExecPlugin.Hash == "" {
		t.Fatalf("exec plugin = %+v", exec.ExecPlugin)
	}
}

type memoryApprovals struct{ hashes []string }

func (m *memoryApprovals) ExecPluginApproved(_ context.Context, hash string) (bool, error) {
	return slices.Contains(m.hashes, hash), nil
}

func (m *memoryApprovals) ApproveExecPlugin(_ context.Context, hash string) error {
	m.hashes = append(m.hashes, hash)
	return nil
}

func TestExecPluginNeedsApprovalOnThisMachine(t *testing.T) {
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: sampleKubeconfig, Options: Options{Context: "exec-ctx"}}
	approvals := &memoryApprovals{}
	policy := Policy{LocalKubeconfig: true, Approvals: approvals}
	_, _, err := restConfig(context.Background(), asset, policy, nil)
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("unapproved err = %v", err)
	}
	detail, ok := ipcErr.Detail.(execPluginApprovalDetail)
	if !ok || detail.Kind != ExecPluginApprovalKind || detail.Plugin.Command != "aws" || strings.Join(detail.Plugin.Args, " ") != "eks get-token" {
		t.Fatalf("detail = %#v", ipcErr.Detail)
	}
	// Approving another command line does not approve this one.
	_ = approvals.ApproveExecPlugin(context.Background(), NewExecPlugin("aws", []string{"eks", "get-token", "--role", "x"}, nil).Hash)
	if _, _, err := restConfig(context.Background(), asset, policy, nil); ipcCode(err) != ipc.CodeNeedsConfirm {
		t.Fatalf("other plugin approved this one: %v", err)
	}
	service := NewService(newResolver(asset), WithPolicy(policy))
	if _, err := service.ApproveExecPlugin(ipc.WithUserID(context.Background(), "alice"), "aws", []string{"eks", "get-token"}, nil); ipcCode(err) != ipc.CodeUnsupported {
		t.Fatalf("server account approval err = %v", err)
	}
	if _, err := service.ApproveExecPlugin(context.Background(), "aws", []string{"eks", "get-token"}, nil); err != nil {
		t.Fatal(err)
	}
	config, _, err := restConfig(context.Background(), asset, policy, nil)
	if err != nil || config.ExecProvider == nil {
		t.Fatalf("approved config = %+v, %v", config, err)
	}
}

func TestKubeconfigAssetsAreRefusedOutsideTheDesktop(t *testing.T) {
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: sampleKubeconfig, Options: Options{Context: "exec-ctx"}}
	for name, testCase := range map[string]struct {
		ctx    context.Context
		policy Policy
	}{
		"server account": {ipc.WithUserID(context.Background(), "alice"), Policy{LocalKubeconfig: true}},
		"mobile":         {context.Background(), Policy{}},
	} {
		if _, _, err := restConfig(testCase.ctx, asset, testCase.policy, nil); ipcCode(err) != ipc.CodeUnsupported {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	approved := &memoryApprovals{hashes: []string{NewExecPlugin("aws", []string{"eks", "get-token"}, nil).Hash}}
	config, _, err := restConfig(context.Background(), asset, Policy{LocalKubeconfig: true, Approvals: approved}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.ExecProvider == nil || config.ExecProvider.Command != "aws" || config.Host != "https://10.0.0.5:6443/k8s/clusters/c-1" {
		t.Fatalf("config = %+v", config)
	}
}

func TestCertificateBundleNeedsCertificateAndKey(t *testing.T) {
	bundle := "-----BEGIN CERTIFICATE-----\nQ0VSVA==\n-----END CERTIFICATE-----\n-----BEGIN EC PRIVATE KEY-----\nS0VZ\n-----END EC PRIVATE KEY-----\n"
	certPEM, keyPEM, err := SplitCertificateBundle(bundle)
	if err != nil || !strings.Contains(string(certPEM), "CERTIFICATE") || !strings.Contains(string(keyPEM), "EC PRIVATE KEY") {
		t.Fatalf("split = %q %q %v", certPEM, keyPEM, err)
	}
	if _, _, err := SplitCertificateBundle("-----BEGIN CERTIFICATE-----\nQ0VSVA==\n-----END CERTIFICATE-----\n"); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("missing key err = %v", err)
	}
}

func TestServerURL(t *testing.T) {
	for _, testCase := range []struct {
		asset Asset
		want  string
		fails bool
	}{
		{Asset{Host: "10.0.0.1"}, "https://10.0.0.1:6443", false},
		{Asset{Host: "::1", Port: 443, Options: Options{APIPath: "k8s/c-1/"}}, "https://[::1]:443/k8s/c-1", false},
		{Asset{Host: "https://x"}, "", true},
		{Asset{}, "", true},
	} {
		got, err := ServerURL(testCase.asset)
		if (err != nil) != testCase.fails || got != testCase.want {
			t.Fatalf("ServerURL(%+v) = %q, %v", testCase.asset, got, err)
		}
	}
}
