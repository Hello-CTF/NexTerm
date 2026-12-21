package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// ExecPluginApprovalKind marks the confirmation a kubeconfig exec plugin needs before it first runs on a machine.
const ExecPluginApprovalKind = "kube_exec_plugin_approval"

// ExecApprovals remembers which exec plugins the user allowed on this machine. The record is local: an imported or
// synced kubeconfig must never start a program the user of this computer has not seen.
type ExecApprovals interface {
	ExecPluginApproved(ctx context.Context, hash string) (bool, error)
	ApproveExecPlugin(ctx context.Context, hash string) error
}

// KubeExecPlugin is the program a kubeconfig context runs to get its credential. Env holds the variables the
// kubeconfig sets for it as NAME=value, ordered by name.
type KubeExecPlugin struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Env     []string `json:"env"`
	Hash    string   `json:"hash"`
}

// execPluginApprovalDetail is the detail of the needs_confirm error of an exec plugin that is not approved yet.
type execPluginApprovalDetail struct {
	Kind   string         `json:"kind"`
	Plugin KubeExecPlugin `json:"plugin"`
}

// NewExecPlugin describes a plugin with the hash its approval is stored under. env is NAME=value pairs; the
// kubeconfig's environment is part of the approval because it can change what the program does (a PATH, a
// profile, a config file). A plugin without env hashes as it did before env was covered, so those approvals stay.
func NewExecPlugin(command string, args, env []string) KubeExecPlugin {
	if args == nil {
		args = []string{}
	}
	env = sortedEnv(env)
	var data []byte
	if len(env) == 0 {
		data, _ = json.Marshal(struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		}{command, args})
	} else {
		data, _ = json.Marshal(struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Env     []string `json:"env"`
		}{command, args, env})
	}
	sum := sha256.Sum256(data)
	return KubeExecPlugin{Command: command, Args: slices.Clone(args), Env: env, Hash: hex.EncodeToString(sum[:])}
}

// execEnvPairs lists a kubeconfig exec environment as NAME=value pairs.
func execEnvPairs(env []clientcmdapi.ExecEnvVar) []string {
	pairs := make([]string, 0, len(env))
	for _, item := range env {
		pairs = append(pairs, item.Name+"="+item.Value)
	}
	return pairs
}

// sortedEnv orders pairs by name. The sort is stable, so repeated names keep the order that decides which one wins.
func sortedEnv(env []string) []string {
	sorted := make([]string, len(env))
	copy(sorted, env)
	slices.SortStableFunc(sorted, func(a, b string) int {
		nameA, _, _ := strings.Cut(a, "=")
		nameB, _, _ := strings.Cut(b, "=")
		return strings.Compare(nameA, nameB)
	})
	return sorted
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
func (s *Service) ApproveExecPlugin(ctx context.Context, command string, args, env []string) (KubeExecPlugin, error) {
	if !s.policy.allowsKubeconfig(ctx) {
		return KubeExecPlugin{}, errKubeconfigNotAllowed()
	}
	if s.policy.Approvals == nil {
		return KubeExecPlugin{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Kubeconfig exec plugins cannot be approved here"))
	}
	plugin := NewExecPlugin(command, args, env)
	return plugin, s.policy.Approvals.ApproveExecPlugin(ctx, plugin.Hash)
}
