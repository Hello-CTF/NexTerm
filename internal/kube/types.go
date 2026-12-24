// Package kube manages Kubernetes cluster assets with client-go's REST transport only: no typed clientset,
// discovery client, REST mapper or API scheme is linked. Discovery, server-side Table lists, watches, logs,
// object reads and the few mutations the interface offers are plain REST calls over the transport client-go
// builds from the asset's credentials, so the binary carries none of the k8s.io/api groups.
package kube

import (
	"context"
	"net"
)

// AssetKind is the asset kind of a Kubernetes cluster. The older "kubernetes" kind is an inventory record
// (contexts and pods found by kubectl) and is never connectable.
const AssetKind = "k8s"

// Authentication modes, stored in the asset's authKind. The credential holds the secret of the mode.
const (
	// AuthToken is a bearer token.
	AuthToken = "token"
	// AuthCert is a client certificate: the certificate PEM followed by its private key PEM.
	AuthCert = "cert"
	// AuthKubeconfig is a kubeconfig document with a chosen context. It may run exec credential plugins or
	// name local files, so only the desktop app on a computer uses it.
	AuthKubeconfig = "kubeconfig"
)

// Options are the non-secret settings stored in the asset's options.
type Options struct {
	ViaAssetID         string `json:"viaAssetId,omitempty"`
	Namespace          string `json:"namespace,omitempty"`
	APIPath            string `json:"apiPath,omitempty"`
	CAData             string `json:"caData,omitempty"`
	TLSServerName      string `json:"tlsServerName,omitempty"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify,omitempty"`
	Context            string `json:"context,omitempty"`
	// AIRead lets the AI assistant (and MCP clients) read the cluster with the kube_* tools; off by default.
	AIRead bool `json:"aiRead,omitempty"`
}

// Asset is a resolved cluster asset with its decrypted secret.
type Asset struct {
	ID       string
	Name     string
	Kind     string
	Host     string
	Port     int
	AuthKind string
	Options  Options
	Secret   string
	// Tags carry the asset's environment (production guard).
	Tags string
	// Version changes whenever the asset or its credential changes; cached clients are rebuilt then.
	Version string
	// OwnerID and Target identify the cluster for the connection records; Target is its fingerprint.
	OwnerID string
	Target  string
}

// ConnectionGate decides whether a cluster may be reached; see store.ConnectionGate.
type ConnectionGate interface {
	Choose(ownerID, assetID, fingerprint string)
	Require(ctx context.Context, ownerID, assetID, name, fingerprint string) error
	Confirm(ctx context.Context, ownerID, assetID, fingerprint string)
}

// GatedResolver is a resolver whose clusters need a person to connect once before anything is sent to them.
type GatedResolver interface {
	ConnectionGate() ConnectionGate
}

// AssetResolver reads a cluster asset for the requesting owner.
type AssetResolver interface {
	ResolveKubeAsset(context.Context, string) (Asset, error)
}

type DialContextFunc func(context.Context, string, string) (net.Conn, error)

// DialerFactory returns a dialer through the jump asset. The dialer resolves the jump session on every dial.
type DialerFactory func(context.Context, string) (DialContextFunc, error)

// KubeResource is one listable resource the cluster serves.
type KubeResource struct {
	Group      string   `json:"group"`
	Version    string   `json:"version"`
	Resource   string   `json:"resource"`
	Kind       string   `json:"kind"`
	Namespaced bool     `json:"namespaced"`
	Verbs      []string `json:"verbs"`
	ShortNames []string `json:"shortNames,omitempty"`
}

// KubeResourceRef names a resource kind by group, version and plural resource name.
type KubeResourceRef struct {
	Group    string `json:"group"`
	Version  string `json:"version"`
	Resource string `json:"resource"`
}

type KubeColumn struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Format      string `json:"format,omitempty"`
	Description string `json:"description,omitempty"`
	Priority    int32  `json:"priority"`
}

type KubeRow struct {
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Cells     []any  `json:"cells"`
}

type KubeTable struct {
	Columns         []KubeColumn `json:"columns"`
	Rows            []KubeRow    `json:"rows"`
	ResourceVersion string       `json:"resourceVersion"`
	Truncated       bool         `json:"truncated"`
}

// KubeWatchEvent is one change of the watched list. Type is ADDED, MODIFIED, DELETED or RESYNC; RESYNC asks the
// viewer to list again (the watch expired, ended or failed) and carries no rows.
type KubeWatchEvent struct {
	Type    string    `json:"type"`
	Rows    []KubeRow `json:"rows,omitempty"`
	Message string    `json:"message,omitempty"`
}

type KubeEvent struct {
	Type    string `json:"type"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Count   int64  `json:"count"`
	Source  string `json:"source,omitempty"`
	Last    string `json:"last,omitempty"`
}

// Access reports what the current credentials may do with a resource kind in a namespace.
type KubeAccess struct {
	Delete bool `json:"delete"`
	Patch  bool `json:"patch"`
	Scale  bool `json:"scale"`
	Exec   bool `json:"exec"`
	Logs   bool `json:"logs"`
	// PortForward is checked for pods and services: a service forwards to one of its pods.
	PortForward bool `json:"portForward"`
	Checked     bool `json:"checked"`
}

// KubeClusterInfo is what the tab shows when it opens.
type KubeClusterInfo struct {
	Server           string         `json:"server"`
	Version          string         `json:"version,omitempty"`
	DefaultNamespace string         `json:"defaultNamespace"`
	Resources        []KubeResource `json:"resources"`
	// PartialErrors names API groups whose discovery failed; their kinds are missing.
	PartialErrors []string `json:"partialErrors,omitempty"`
}

// KubePodContainers lists the containers of a pod for logs and exec.
type KubePodContainers struct {
	Containers     []string `json:"containers"`
	InitContainers []string `json:"initContainers,omitempty"`
}
