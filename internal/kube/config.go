package kube

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netproxy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// DefaultPort is the API server port of a cluster asset without one.
const DefaultPort = 6443

// Policy says which credentials this process may use.
type Policy struct {
	// LocalKubeconfig allows kubeconfig credentials, which may run exec plugins and read local files. Only the
	// desktop app on a computer sets it; the multi-user server and mobile apps use tokens and certificates.
	LocalKubeconfig bool
	// Approvals holds the exec plugins the user allowed on this machine; without it every plugin is refused.
	Approvals ExecApprovals
	// ExecPath returns the user's PATH that approved exec plugins are looked up in and run with: the login-shell
	// PATH on macOS and Linux, the current system and user PATH on Windows. An empty result falls back to the
	// process PATH. Nil leaves plugins to a lookup in the process PATH when they run.
	ExecPath func() string
	// ExecEnv returns the environment exec plugins start from, the login shell's on macOS and Linux; the
	// kubeconfig's variables and ExecPath win over it. Nil is the process environment.
	ExecEnv func() []string
	// SignIn receives what a plugin that is still running prints, such as a device code. Nil drops it.
	SignIn func(ipc.KubeSignInEvent)
}

func (p Policy) allowsKubeconfig(ctx context.Context) bool {
	return p.LocalKubeconfig && ipc.OwnerID(ctx) == ""
}

func errKubeconfigNotAllowed() *ipc.Error {
	return ipc.NewError(ipc.CodeUnsupported, msg.T("Kubeconfig credentials (exec plugins and local files) can only be used by the desktop app on a computer; import the context as a token or client certificate instead"))
}

// ServerURL is the API server address of an asset: always https, host and port from the asset, and an optional
// path prefix for API servers behind a proxy path.
func ServerURL(asset Asset) (string, error) {
	host := strings.TrimSpace(asset.Host)
	if host == "" {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The Kubernetes cluster has no API server address"))
	}
	if strings.Contains(host, "/") {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The API server address must be a host name or IP address without a scheme or path"))
	}
	port := asset.Port
	if port == 0 {
		port = DefaultPort
	}
	if port < 0 || port > 65535 {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The API server port is out of range"))
	}
	path := strings.TrimRight(strings.TrimSpace(asset.Options.APIPath), "/")
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "https", Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: path}).String(), nil
}

// restConfig builds the client configuration of an asset. dial is nil for a direct connection. execUnresolved
// reports an exec plugin named by a bare command that was not found in the user's PATH, so the client is built
// again on the next connection instead of being kept with a command that cannot start.
func restConfig(ctx context.Context, asset Asset, policy Policy, dial DialContextFunc) (config *rest.Config, execUnresolved bool, err error) {
	if asset.Kind != AssetKind {
		return nil, false, ipc.NewError(ipc.CodeBadParam, msg.T("The asset is not a Kubernetes cluster"))
	}
	if strings.TrimSpace(asset.Secret) == "" {
		return nil, false, ipc.NewError(ipc.CodeBadParam, msg.T("The Kubernetes cluster has no credential; edit the asset and add a token, client certificate or kubeconfig"))
	}
	switch asset.AuthKind {
	case AuthToken, AuthCert:
		server, err := ServerURL(asset)
		if err != nil {
			return nil, false, err
		}
		config = &rest.Config{Host: server}
		config.TLSClientConfig = rest.TLSClientConfig{
			CAData:     []byte(strings.TrimSpace(asset.Options.CAData)),
			ServerName: strings.TrimSpace(asset.Options.TLSServerName),
			Insecure:   asset.Options.InsecureSkipVerify,
		}
		if len(config.CAData) == 0 {
			config.CAData = nil
		}
		if asset.AuthKind == AuthToken {
			config.BearerToken = strings.TrimSpace(asset.Secret)
		} else {
			certPEM, keyPEM, err := SplitCertificateBundle(asset.Secret)
			if err != nil {
				return nil, false, err
			}
			config.CertData, config.KeyData = certPEM, keyPEM
		}
	case AuthKubeconfig:
		if !policy.allowsKubeconfig(ctx) {
			return nil, false, errKubeconfigNotAllowed()
		}
		var document *clientcmdapi.Config
		document, err = clientcmd.Load([]byte(asset.Secret))
		if err != nil {
			return nil, false, ipc.BadParam(msg.Errorf("The stored kubeconfig cannot be read: %w", err))
		}
		nonInteractive(document)
		config, err = clientcmd.NewNonInteractiveClientConfig(*document, asset.Options.Context, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
		if err != nil {
			return nil, false, ipc.BadParam(msg.Errorf("The kubeconfig context cannot be used: %w", err))
		}
		if config.ExecProvider != nil {
			// The approval covers the command, arguments and environment as the kubeconfig writes them, so resolving
			// the command and adding the user's PATH afterwards keeps the hash.
			plugin := NewExecPlugin(config.ExecProvider.Command, config.ExecProvider.Args, execEnvPairs(config.ExecProvider.Env))
			if err := policy.checkExecPlugin(ctx, plugin); err != nil {
				return nil, false, err
			}
			own := config.ExecProvider.Env
			if policy.ExecPath != nil {
				execUnresolved = resolveExecProvider(config.ExecProvider, policy.execPath())
			}
			// The PATH added above is the user's own; only what the kubeconfig sets is checked.
			if err := checkBatchPlugin(config.ExecProvider.Command, config.ExecProvider.Args, own); err != nil {
				return nil, false, err
			}
		}
	default:
		return nil, false, ipc.NewError(ipc.CodeBadParam, msg.T("Choose how the Kubernetes cluster authenticates: token, client certificate or kubeconfig"))
	}
	config.UserAgent = "NexTerm"
	config.QPS, config.Burst = 50, 100
	if dial != nil {
		config.Dial = dial
		// The jump host reaches the API server itself; a local proxy would be wrong here.
		config.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	} else {
		config.Proxy = netproxy.Proxy
	}
	return config, execUnresolved, nil
}

// SplitCertificateBundle separates the certificate blocks and the private key of a client certificate bundle.
func SplitCertificateBundle(bundle string) (certPEM, keyPEM []byte, err error) {
	rest := []byte(bundle)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch {
		case block.Type == "CERTIFICATE":
			certPEM = append(certPEM, pem.EncodeToMemory(block)...)
		case strings.HasSuffix(block.Type, "PRIVATE KEY"):
			if keyPEM != nil {
				return nil, nil, ipc.NewError(ipc.CodeBadParam, msg.T("The client certificate bundle holds more than one private key"))
			}
			keyPEM = pem.EncodeToMemory(block)
		}
	}
	if certPEM == nil || keyPEM == nil {
		return nil, nil, ipc.NewError(ipc.CodeBadParam, msg.T("The client certificate needs both the certificate PEM and its private key PEM"))
	}
	return certPEM, keyPEM, nil
}

// nonInteractive makes exec plugins run without a terminal: the app has none to offer them.
func nonInteractive(document *clientcmdapi.Config) {
	for _, user := range document.AuthInfos {
		if user != nil && user.Exec != nil && user.Exec.InteractiveMode == "" {
			user.Exec.InteractiveMode = clientcmdapi.NeverExecInteractiveMode
		}
	}
}
