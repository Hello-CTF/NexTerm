package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/forward"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/kube"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/shellenv"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

const kubeProductionConfirmationKind = "kube_production_confirmation"

// kubeLocalKubeconfig reports whether this process may run the programs a kubeconfig names: only the desktop app on a
// computer, where they belong to the signed-in user. A phone uses the other kubeconfigs, see kubeMobileApprovals.
func kubeLocalKubeconfig(desktop bool, goos string) bool {
	return desktop && !mobileGOOS(goos)
}

// kubeMobileApprovals refuses every exec plugin with the reason, so a phone never offers to allow a program it cannot
// start. It keeps the approvals of other machines out of the question: none are stored here.
type kubeMobileApprovals struct{}

func (kubeMobileApprovals) ExecPluginsUnavailable() string {
	return msg.T("This kubeconfig signs in by running a program, which phones and tablets cannot do. Use a kubeconfig with a token or a client certificate, or connect from a computer")
}

func (a kubeMobileApprovals) ExecPluginApproved(context.Context, string) (bool, error) {
	return false, ipc.NewError(ipc.CodeUnsupported, a.ExecPluginsUnavailable())
}

func (a kubeMobileApprovals) ApproveExecPlugin(context.Context, string) error {
	return ipc.NewError(ipc.CodeUnsupported, a.ExecPluginsUnavailable())
}

func kubePolicyForGOOS(policy kube.Policy, desktop bool, goos string) kube.Policy {
	if desktop && mobileGOOS(goos) {
		policy.LocalKubeconfig = true
		policy.Approvals = kubeMobileApprovals{}
	}
	return policy
}

// kubeExecApprovalsSettingKey holds the hashes of the kubeconfig exec plugins allowed on this machine. It lives in
// the local Setting table, which only syncs named preference keys, so an approval never leaves the machine.
const kubeExecApprovalsSettingKey = "kube.exec-plugin-approvals"

type kubeExecApprovals struct {
	database *store.Store
	mu       sync.Mutex
}

func (a *kubeExecApprovals) load(ctx context.Context) ([]string, error) {
	raw, found, err := a.database.SettingGet(ctx, kubeExecApprovalsSettingKey)
	if err != nil || !found {
		return nil, err
	}
	var hashes []string
	if err := json.Unmarshal([]byte(raw), &hashes); err != nil {
		return nil, nil
	}
	return hashes, nil
}

func (a *kubeExecApprovals) ExecPluginApproved(ctx context.Context, hash string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	hashes, err := a.load(ctx)
	return slices.Contains(hashes, hash), err
}

func (a *kubeExecApprovals) ApproveExecPlugin(ctx context.Context, hash string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	hashes, err := a.load(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(hashes, hash) {
		return nil
	}
	data, _ := json.Marshal(append(hashes, hash))
	return a.database.SettingSet(ctx, kubeExecApprovalsSettingKey, string(data))
}

// kubeExecPathWait bounds how long the first exec plugin waits for the login-shell environment.
const kubeExecPathWait = 3 * time.Second

func kubePolicy(database *store.Store, desktop bool, events ipc.Emitter) kube.Policy {
	policy := kube.Policy{LocalKubeconfig: kubeLocalKubeconfig(desktop, runtime.GOOS), Approvals: &kubeExecApprovals{database: database}}
	if policy.LocalKubeconfig {
		// A desktop app opened from Finder or the Dock has launchd's minimal PATH; exec plugins live in the
		// user's shell PATH (Homebrew, the gcloud SDK, krew), like local terminals. On Windows the PATH is the
		// current system and user PATH from the registry. The desktop app starts resolving at launch, so the first
		// connection rarely waits for the login shell.
		policy.ExecPath = func() string { return shellenv.Default().PATH(kubeExecPathWait) }
		// The rest of the login-shell environment selects profiles, proxies and certificates (AWS_PROFILE,
		// HTTPS_PROXY, SSL_CERT_FILE). On Windows it is the process environment.
		policy.ExecEnv = func() []string { return shellenv.Default().Env(kubeExecPathWait) }
		policy.SignIn = func(event ipc.KubeSignInEvent) {
			_ = ipc.Emit(context.Background(), events, ipc.TopicKubeSignIn, event)
		}
	}
	return kubePolicyForGOOS(policy, desktop, runtime.GOOS)
}

func newProductionKubeService(database *store.Store, decryptor db.CredentialDecryptor, sessions dbTunnelSessionManager, desktop bool, egress *netguard.Egress, events ipc.Emitter) *kube.Service {
	jump := newSessionAssetDialer(database, sessions, false)
	return kube.NewService(
		kube.NewStoreResolver(database, decryptor),
		kube.WithPolicy(kubePolicy(database, desktop, events)),
		kube.WithDialerFactory(func(ctx context.Context, viaAssetID string) (kube.DialContextFunc, error) {
			dial, err := jump(ctx, viaAssetID)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, network, address string) (net.Conn, error) {
				return dial(ctx, network, address)
			}, nil
		}),
		kube.WithGuard(newKubeProductionGuard(database)),
		kube.WithAuditor(database),
		kube.WithEgress(egress),
	)
}

type kubeConfirmationRequiredError struct {
	detail dockerConfirmationRequiredDetail
}

func (e *kubeConfirmationRequiredError) Error() string {
	return "kubernetes production confirmation required"
}

// newKubeProductionGuard asks for the typed environment name before a mutating action on a cluster whose asset
// is tagged as a production environment, like the Docker guard, and records the confirmation.
func newKubeProductionGuard(database *store.Store) kube.MutationGuard {
	return func(ctx context.Context, asset kube.Asset, operation kube.Operation, raw json.RawMessage) error {
		environment := store.AssetEnvironment(store.AssetRow{Tags: asset.Tags})
		production := false
		if environment != "" {
			var err error
			if database == nil {
				production = guard.IsBuiltInProductionEnvironment(environment)
			} else if production, err = guard.IsProductionEnvironment(ctx, database, environment); err != nil {
				return err
			}
		}
		var confirmation *dockerProductionConfirmation
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &confirmation); err != nil {
				return ipc.BadParam(msg.Errorf("The production confirmation is invalid: %w", err))
			}
		}
		if !production {
			return nil
		}
		target := dockerConfirmationTarget{SessionID: asset.ID, SessionName: asset.Name, AssetID: asset.ID, Hostname: asset.Host, Environment: environment}
		targetJSON, _ := json.Marshal(target)
		operationJSON, _ := json.Marshal(operation)
		targetHash := dockerConfirmationDigest("kube-target-v1", targetJSON)
		commandHash := dockerConfirmationDigest("kube-operation-v1", operationJSON)
		required := productionEnvironmentNames([]string{environment})
		if confirmation == nil || !confirmation.Confirmed || confirmation.TargetSetHash != targetHash || confirmation.CommandHash != commandHash ||
			!environmentNamesMatch(confirmation.EnvironmentNames, required) {
			challenge := &kubeConfirmationRequiredError{detail: dockerConfirmationRequiredDetail{
				Kind: kubeProductionConfirmationKind, TargetSetHash: targetHash, CommandHash: commandHash,
				RequiredEnvironmentNames: required, ProductionTargets: []dockerConfirmationTarget{target},
			}}
			return ipc.WrapError(ipc.CodeNeedsConfirm, msg.T("Kubernetes changes in a production environment require typing the actual environment name to confirm"), challenge).WithDetail(challenge.detail)
		}
		if database == nil {
			return errors.New("record kubernetes production confirmation: audit unavailable")
		}
		auditCtx, cancel := context.WithTimeout(ipc.WithUserID(context.WithoutCancel(ctx), ipc.OwnerID(ctx)), 5*time.Second)
		defer cancel()
		assetID := asset.ID
		if err := database.AuditInsert(auditCtx, store.AuditInput{
			AssetID: &assetID, Source: "user", Kind: kubeProductionConfirmationKind,
			Payload: map[string]any{
				"ownerId": ipc.OwnerID(ctx), "targetSetHash": targetHash, "commandHash": commandHash,
				"environmentNames": required, "operation": operation, "confirmedAt": time.Now().UnixMilli(),
				"productionTargets": []dockerConfirmationTarget{target},
			},
		}); err != nil {
			return fmt.Errorf("record kubernetes production confirmation: %w", err)
		}
		return nil
	}
}

// kubePortForwarder lets the forward service open Kubernetes port forwards through the cluster service, so they
// share the cluster's credentials, jump host and owner checks.
type kubePortForwarder struct {
	service *kube.Service
}

func kubeTarget(target forward.KubeTarget) kube.PortForwardTarget {
	return kube.PortForwardTarget{Namespace: target.Namespace, Kind: target.Kind, Name: target.Name, Port: target.Port}
}

func (k kubePortForwarder) GuardKubeForward(ctx context.Context, target forward.KubeTarget, confirmation json.RawMessage) error {
	return k.service.GuardPortForward(ctx, target.AssetID, kubeTarget(target), confirmation)
}

func (k kubePortForwarder) ResolveKubeForward(ctx context.Context, target forward.KubeTarget) (forward.KubeEndpoint, error) {
	endpoint, err := k.service.ResolvePortForward(ctx, target.AssetID, kubeTarget(target))
	return forward.KubeEndpoint{Pod: endpoint.Pod, Port: endpoint.Port}, err
}

func (k kubePortForwarder) DialKubeForward(ctx context.Context, target forward.KubeTarget, endpoint forward.KubeEndpoint) (net.Conn, error) {
	return k.service.DialPortForward(ctx, target.AssetID, target.Namespace, kube.PortForwardEndpoint{Pod: endpoint.Pod, Port: endpoint.Port})
}

func (k kubePortForwarder) AuditKubeForward(ctx context.Context, target forward.KubeTarget, endpoint forward.KubeEndpoint, listen string) {
	k.service.AuditPortForward(ctx, target.AssetID, kubeTarget(target), kube.PortForwardEndpoint{Pod: endpoint.Pod, Port: endpoint.Port}, listen)
}
