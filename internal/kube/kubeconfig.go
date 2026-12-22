package kube

import (
	"context"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// maxKubeconfigBytes bounds an imported kubeconfig document.
const maxKubeconfigBytes = 1 << 20

// KubeconfigContext is one context of an imported kubeconfig, normalized to the fields of a cluster asset.
// Secret is the credential to store for AuthKind; Error explains why the context cannot be imported here.
type KubeconfigContext struct {
	Name               string `json:"name"`
	Current            bool   `json:"current"`
	Cluster            string `json:"cluster"`
	User               string `json:"user"`
	Namespace          string `json:"namespace,omitempty"`
	Host               string `json:"host"`
	Port               int    `json:"port"`
	APIPath            string `json:"apiPath,omitempty"`
	CAData             string `json:"caData,omitempty"`
	TLSServerName      string `json:"tlsServerName,omitempty"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify,omitempty"`
	AuthKind           string `json:"authKind,omitempty"`
	Secret             string `json:"secret,omitempty"`
	// ExecPlugin is the program the context runs to sign in, shown before the context is imported.
	ExecPlugin *KubeExecPlugin `json:"execPlugin,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// execUnavailable is implemented by approvals of a platform that cannot start programs; it returns the reason to show.
type execUnavailable interface {
	ExecPluginsUnavailable() string
}

func (p Policy) execUnavailableReason() string {
	if approvals, ok := p.Approvals.(execUnavailable); ok {
		return approvals.ExecPluginsUnavailable()
	}
	return ""
}

// ParseKubeconfig lists the contexts of a kubeconfig document. Token and client-certificate users become
// token or cert credentials, which every platform can use. Exec plugins, auth providers and file references
// need the local machine: on the desktop app the context is kept as a minimal kubeconfig with files inlined,
// elsewhere the context is reported as not importable and no file is read.
func ParseKubeconfig(ctx context.Context, text string, policy Policy) ([]KubeconfigContext, error) {
	if len(text) > maxKubeconfigBytes {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The kubeconfig is too large"))
	}
	document, err := clientcmd.Load([]byte(text))
	if err != nil {
		return nil, ipc.BadParam(msg.Errorf("The kubeconfig cannot be read: %w", err))
	}
	if len(document.Contexts) == 0 {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The kubeconfig has no contexts"))
	}
	local := policy.allowsKubeconfig(ctx)
	names := make([]string, 0, len(document.Contexts))
	for name := range document.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]KubeconfigContext, 0, len(names))
	for _, name := range names {
		result = append(result, parseContext(document, name, local, policy.execUnavailableReason()))
	}
	return result, nil
}

func parseContext(document *clientcmdapi.Config, name string, local bool, execUnavailable string) KubeconfigContext {
	context := document.Contexts[name]
	item := KubeconfigContext{Name: name, Current: name == document.CurrentContext, Cluster: context.Cluster, User: context.AuthInfo, Namespace: context.Namespace}
	cluster := document.Clusters[context.Cluster]
	if cluster == nil {
		item.Error = msg.Sprintf("The context names cluster %q, which the kubeconfig does not define", context.Cluster)
		return item
	}
	server, err := url.Parse(strings.TrimSpace(cluster.Server))
	if err != nil || server.Host == "" {
		item.Error = msg.T("The cluster has no valid server address")
		return item
	}
	if server.Scheme != "https" {
		item.Error = msg.T("Only https API servers are supported")
		return item
	}
	item.Host = server.Hostname()
	if port := server.Port(); port != "" {
		item.Port, _ = strconv.Atoi(port)
	} else {
		item.Port = 443
	}
	item.APIPath = strings.TrimRight(server.Path, "/")
	item.TLSServerName = cluster.TLSServerName
	item.InsecureSkipVerify = cluster.InsecureSkipTLSVerify
	item.CAData = string(cluster.CertificateAuthorityData)
	user := document.AuthInfos[context.AuthInfo]
	if user == nil {
		user = &clientcmdapi.AuthInfo{}
	}
	usesFiles := cluster.CertificateAuthority != "" || user.ClientCertificate != "" || user.ClientKey != "" || user.TokenFile != ""
	needsLocal := user.Exec != nil || user.AuthProvider != nil || usesFiles
	switch {
	case needsLocal && !local:
		item.Error = msg.T("This context uses an exec plugin, an auth provider or local files, which only the desktop app on a computer can use")
	case user.Exec != nil || user.AuthProvider != nil:
		if user.Exec != nil {
			if execUnavailable != "" {
				item.Error = execUnavailable
				return item
			}
			if relativeCommandPath(user.Exec.Command) {
				item.Error = msg.Sprintf("The exec plugin command %q is a relative path, which cannot be found after import; use an absolute path or a command name on your PATH", user.Exec.Command)
				return item
			}
			plugin := NewExecPlugin(user.Exec.Command, user.Exec.Args, execEnvPairs(user.Exec.Env))
			item.ExecPlugin = &plugin
		}
		item.AuthKind = AuthKubeconfig
		item.Secret, item.Error = minimalKubeconfig(document, name)
	case user.Token != "" || user.TokenFile != "":
		token := user.Token
		if token == "" {
			data, err := os.ReadFile(user.TokenFile)
			if err != nil {
				item.Error = msg.Sprintf("The token file cannot be read: %v", err)
				return item
			}
			token = strings.TrimSpace(string(data))
		}
		item.AuthKind, item.Secret = AuthToken, token
	case len(user.ClientCertificateData) > 0 || user.ClientCertificate != "":
		certPEM, err := fileOrData(user.ClientCertificate, user.ClientCertificateData)
		if err != nil {
			item.Error = msg.Sprintf("The client certificate cannot be read: %v", err)
			return item
		}
		keyPEM, err := fileOrData(user.ClientKey, user.ClientKeyData)
		if err != nil || len(keyPEM) == 0 {
			item.Error = msg.T("The client certificate has no private key")
			return item
		}
		item.AuthKind, item.Secret = AuthCert, strings.TrimSpace(string(certPEM))+"\n"+strings.TrimSpace(string(keyPEM))+"\n"
	case user.Username != "":
		item.Error = msg.T("Basic authentication with a user name and password is not supported")
		return item
	default:
		item.Error = msg.T("The context has no credentials")
		return item
	}
	if item.Error == "" && cluster.CertificateAuthority != "" {
		data, err := os.ReadFile(cluster.CertificateAuthority)
		if err != nil {
			item.Error = msg.Sprintf("The certificate authority file cannot be read: %v", err)
			return item
		}
		item.CAData = string(data)
	}
	if item.Error != "" {
		item.AuthKind, item.Secret = "", ""
	}
	return item
}

func fileOrData(path string, data []byte) ([]byte, error) {
	if len(data) > 0 || path == "" {
		return data, nil
	}
	return os.ReadFile(path)
}

// minimalKubeconfig keeps only the named context, with its referenced files inlined.
func minimalKubeconfig(document *clientcmdapi.Config, name string) (string, string) {
	copied := document.DeepCopy()
	copied.CurrentContext = name
	nonInteractive(copied)
	if err := clientcmdapi.MinifyConfig(copied); err != nil {
		return "", err.Error()
	}
	if err := clientcmdapi.FlattenConfig(copied); err != nil {
		return "", msg.Sprintf("The files the context references cannot be read: %v", err)
	}
	data, err := clientcmd.Write(*copied)
	if err != nil {
		return "", err.Error()
	}
	return string(data), ""
}
