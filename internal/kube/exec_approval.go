package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// ExecPluginApprovalKind marks the confirmation a kubeconfig exec plugin needs before it first runs on a machine.
const ExecPluginApprovalKind = "kube_exec_plugin_approval"

// ExecApprovals remembers which exec plugins the user allowed on this machine. The record is local: an imported or
// synced kubeconfig must never start a program the user of this computer has not seen.
type ExecApprovals interface {
	ExecPluginApproved(ctx context.Context, hash string) (bool, error)
	ApproveExecPlugin(ctx context.Context, hash string) error
}

// KubeExecPlugin is the program a kubeconfig context runs to get its credential.
type KubeExecPlugin struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Hash    string   `json:"hash"`
}

// execPluginApprovalDetail is the detail of the needs_confirm error of an exec plugin that is not approved yet.
type execPluginApprovalDetail struct {
	Kind   string         `json:"kind"`
	Plugin KubeExecPlugin `json:"plugin"`
}

// NewExecPlugin describes a plugin with the hash its approval is stored under.
func NewExecPlugin(command string, args []string) KubeExecPlugin {
	if args == nil {
		args = []string{}
	}
	data, _ := json.Marshal(struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}{command, args})
	sum := sha256.Sum256(data)
	return KubeExecPlugin{Command: command, Args: slices.Clone(args), Hash: hex.EncodeToString(sum[:])}
}

// checkExecPlugin refuses a plugin that this machine has not approved.
func (p Policy) checkExecPlugin(ctx context.Context, plugin KubeExecPlugin) error {
	if p.Approvals != nil {
		approved, err := p.Approvals.ExecPluginApproved(ctx, plugin.Hash)
		if err != nil {
			return err
		}
		if approved {
			return nil
		}
	}
	return ipc.NewError(ipc.CodeNeedsConfirm, msg.T("This cluster's kubeconfig runs a program on this computer to sign in; allow it once to continue")).
		WithDetail(execPluginApprovalDetail{Kind: ExecPluginApprovalKind, Plugin: plugin})
}

// ApproveExecPlugin records that the user allowed a plugin to run on this machine.
func (s *Service) ApproveExecPlugin(ctx context.Context, command string, args []string) (KubeExecPlugin, error) {
	if !s.policy.allowsKubeconfig(ctx) {
		return KubeExecPlugin{}, errKubeconfigNotAllowed()
	}
	if s.policy.Approvals == nil {
		return KubeExecPlugin{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubeconfig exec plugins cannot be approved here"))
	}
	plugin := NewExecPlugin(command, args)
	return plugin, s.policy.Approvals.ApproveExecPlugin(ctx, plugin.Hash)
}
