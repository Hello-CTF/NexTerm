package kube

import (
	"maps"
	"slices"
	"strings"

	"k8s.io/client-go/tools/clientcmd"
)

// KubeconfigTarget is a value of a kubeconfig that decides where its credentials go, or what runs for them.
type KubeconfigTarget struct {
	// Name is type, address, proxy, tls or a name of the kubeconfig format.
	Name, Text string
	// Acts marks what runs a program, reads a file or lowers a check.
	Acts bool
}

// KubeconfigTargets lists these values of a credential. The address that a connection uses is the one in here and not the
// one of the host. It returns nothing for any other credential.
func KubeconfigTargets(secret string) (targets []KubeconfigTarget) {
	document, err := clientcmd.Load([]byte(secret))
	if err != nil {
		return nil
	}
	add := func(name, text string, acts bool) {
		if text != "" {
			targets = append(targets, KubeconfigTarget{name, text, acts})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(document.Clusters)) {
		cluster := document.Clusters[name]
		add("address", cluster.Server, false)
		add("proxy", cluster.ProxyURL, false)
		add("tls-server-name", cluster.TLSServerName, false)
		add("certificate-authority", cluster.CertificateAuthority, true)
		if cluster.InsecureSkipTLSVerify {
			add("insecure-skip-tls-verify", "true", true)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(document.AuthInfos)) {
		user := document.AuthInfos[name]
		if user.Exec != nil {
			add("exec", strings.Join(append([]string{user.Exec.Command}, user.Exec.Args...), " "), true)
			for _, entry := range user.Exec.Env {
				add("exec.env", entry.Name+"="+entry.Value, true)
			}
		}
		if user.AuthProvider != nil {
			add("auth-provider", user.AuthProvider.Name, true)
		}
		add("tokenFile", user.TokenFile, true)
		add("client-certificate", user.ClientCertificate, true)
		add("client-key", user.ClientKey, true)
		add("as", user.Impersonate, true)
	}
	return targets
}
