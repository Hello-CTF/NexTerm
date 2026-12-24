package production

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/execbatch"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
	gossh "golang.org/x/crypto/ssh"
)

const (
	publicKeyDeployAddedMarker   = "NEXTERM_PUBLIC_KEY_ADDED"
	publicKeyDeployPresentMarker = "NEXTERM_PUBLIC_KEY_ALREADY_PRESENT"
	publicKeyDeployBackupMarker  = "NEXTERM_PUBLIC_KEY_BACKUP"
	maxPublicKeyBytes            = 16 << 10
)

type AssetBulkEditIPCRequest struct {
	Targets      []store.AssetBulkEditTarget `json:"targets"`
	GroupID      *string                     `json:"groupId,omitempty"`
	Tags         *string                     `json:"tags,omitempty"`
	JumpAssetID  *string                     `json:"jumpAssetId,omitempty"`
	CredentialID *string                     `json:"credentialId,omitempty"`
	Port         *int32                      `json:"port,omitempty"`
}

type AssetBulkEditIPCResult struct {
	AssetID   string `json:"assetId"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
	Conflict  bool   `json:"conflict,omitempty"`
	Error     string `json:"error,omitempty"`
}

type AssetBulkEditIPCResponse struct {
	Results []AssetBulkEditIPCResult `json:"results"`
}

type DeployPublicKeyRequest struct {
	BatchID                string                            `json:"batchId"`
	SessionIDs             []string                          `json:"sessionIds"`
	PublicKey              string                            `json:"publicKey"`
	Path                   string                            `json:"path,omitempty"`
	TimeoutMS              int64                             `json:"timeoutMs,omitempty"`
	MaxConcurrent          int                               `json:"maxConcurrent,omitempty"`
	ProductionConfirmation *execbatch.ProductionConfirmation `json:"productionConfirmation,omitempty"`
}

func registerAssetMaintenanceCommands(dispatcher *ipc.Dispatcher, database *store.Store, batches *execbatch.Service, terminal *terminalCommandService) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "exec_batch_asset_edit", func(ctx context.Context, _ *ipc.Call, input AssetBulkEditIPCRequest) (AssetBulkEditIPCResponse, error) {
				if database == nil {
					return AssetBulkEditIPCResponse{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Bulk asset editing is unavailable"))
				}
				changed := make([]string, len(input.Targets))
				for index, target := range input.Targets {
					changed[index] = target.AssetID
				}
				var results []store.AssetBulkEditResult
				err := database.SavedByPerson(ctx, changed, nil, func(tx *store.Store) (err error) {
					results, err = tx.AssetBulkEdit(ctx, input.Targets, assetBulkEditStorePatch(input))
					return err
				})
				if err != nil {
					return AssetBulkEditIPCResponse{}, err
				}
				response := AssetBulkEditIPCResponse{Results: make([]AssetBulkEditIPCResult, len(results))}
				for index, result := range results {
					response.Results[index] = AssetBulkEditIPCResult{
						AssetID: result.AssetID, Conflict: result.Conflict, Error: assetBulkEditResultError(result.Err),
					}
					if result.Asset != nil {
						response.Results[index].UpdatedAt = result.Asset.UpdatedAt
					}
				}
				return response, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "exec_batch_deploy_public_key", func(ctx context.Context, _ *ipc.Call, input DeployPublicKeyRequest) (execbatch.Batch, error) {
				if batches == nil {
					return execbatch.Batch{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Bulk public key deployment is unavailable"))
				}
				command, err := buildPublicKeyDeployCommand(input.PublicKey, input.Path)
				if err != nil {
					return execbatch.Batch{}, err
				}
				ctx = productionSessionRequestContext(ctx)
				batch, err := batches.Execute(ctx, ipc.OwnerID(ctx), execbatch.Request{
					BatchID: input.BatchID, SessionIDs: input.SessionIDs, Command: command, TimeoutMS: input.TimeoutMS,
					MaxConcurrent: input.MaxConcurrent, ProductionConfirmation: input.ProductionConfirmation,
				})
				if err != nil {
					return execbatch.Batch{}, execBatchIPCError(err)
				}
				return batch, nil
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "exec_batch_test_login", func(ctx context.Context, _ *ipc.Call, input assetProbeBatchRequest) (assetProbeBatchDTO, error) {
				if terminal == nil {
					return assetProbeBatchDTO{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Batch connection testing is unavailable"))
				}
				return terminal.testLoginAssetBatch(ctx, input)
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func assetBulkEditStorePatch(input AssetBulkEditIPCRequest) store.AssetBulkEditPatch {
	patch := store.AssetBulkEditPatch{Tags: input.Tags}
	if input.GroupID != nil {
		patch.GroupID = assetBulkEditIDValue(*input.GroupID)
	}
	if input.JumpAssetID != nil {
		patch.JumpAssetID = assetBulkEditIDValue(*input.JumpAssetID)
	}
	if input.CredentialID != nil {
		patch.CredentialID = assetBulkEditIDValue(*input.CredentialID)
	}
	if input.Port != nil {
		patch.Port = store.Value(*input.Port)
	}
	return patch
}

func assetBulkEditIDValue(value string) store.Optional[string] {
	value = strings.TrimSpace(value)
	if value == "" {
		return store.Null[string]()
	}
	return store.Value(value)
}

func assetBulkEditResultError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, store.ErrWriteConflict) {
		return msg.T("The asset was updated by another change. Refresh and try again.")
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return appErr.Message
	}
	return err.Error()
}

func buildPublicKeyDeployCommand(publicKey, path string) (string, error) {
	publicKey = strings.TrimSpace(publicKey)
	if publicKey == "" || len(publicKey) > maxPublicKeyBytes || strings.ContainsAny(publicKey, "\r\n\x00") {
		return "", ipc.BadParam(msg.Errorf("The public key must be a single line of at most 16 KiB"))
	}
	_, _, _, rest, err := gossh.ParseAuthorizedKey([]byte(publicKey))
	if err != nil || len(bytes.TrimSpace(rest)) != 0 {
		return "", ipc.BadParam(msg.Errorf("The public key is not a valid OpenSSH authorized_keys entry"))
	}
	pathExpression, err := authorizedKeysPathExpression(path)
	if err != nil {
		return "", err
	}
	quotedKey := shellSingleQuote(publicKey)
	command := "set -e; umask 077; nx_path=" + pathExpression + "; nx_key=" + quotedKey + "; " +
		"nx_dir=${nx_path%/*}; if [ -z \"$nx_dir\" ]; then nx_dir=/; fi; mkdir -p \"$nx_dir\"; " +
		"if [ -f \"$nx_path\" ]; then " +
		"if grep -Fqx -e \"$nx_key\" \"$nx_path\"; then printf '%s\\n' '" + publicKeyDeployPresentMarker + "'; exit 0; " +
		"else nx_grep_status=$?; if [ \"$nx_grep_status\" -ne 1 ]; then exit \"$nx_grep_status\"; fi; fi; " +
		"nx_backup=\"$nx_path.nexterm-backup-$(date +%Y%m%d%H%M%S)-$$\"; cp -p \"$nx_path\" \"$nx_backup\"; chmod a-w \"$nx_backup\"; " +
		"printf '%s %s\\n' '" + publicKeyDeployBackupMarker + "' \"$nx_backup\"; " +
		"if [ -s \"$nx_path\" ] && [ \"$(tail -c 1 \"$nx_path\" | wc -l)\" -eq 0 ]; then printf '\\n' >> \"$nx_path\"; fi; fi; " +
		"printf '%s\\n' \"$nx_key\" >> \"$nx_path\"; printf '%s\\n' '" + publicKeyDeployAddedMarker + "'"
	return command, nil
}

func authorizedKeysPathExpression(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "~/.ssh/authorized_keys"
	}
	if len(path) > 4096 || strings.ContainsAny(path, "\r\n\x00") {
		return "", ipc.BadParam(msg.Errorf("The authorized_keys path is invalid"))
	}
	if strings.HasPrefix(path, "/") {
		return shellSingleQuote(path), nil
	}
	if strings.HasPrefix(path, "~/") && len(path) > 2 {
		return "\"$HOME\"/" + shellSingleQuote(strings.TrimPrefix(path, "~/")), nil
	}
	return "", ipc.BadParam(msg.Errorf("The authorized_keys path must be absolute or start with ~/"))
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (s *terminalCommandService) testLoginAssetBatch(ctx context.Context, input assetProbeBatchRequest) (assetProbeBatchDTO, error) {
	if len(input.AssetIDs) == 0 {
		return assetProbeBatchDTO{}, ipc.BadParam(msg.Errorf("Select at least one asset for the connection test"))
	}
	if len(input.AssetIDs) > maxAssetProbeBatch {
		return assetProbeBatchDTO{}, ipc.BadParam(msg.Errorf("A connection test can include at most %d assets at a time", maxAssetProbeBatch))
	}
	timeout := clampProbeTimeout(input.TimeoutMS, 5*time.Second)
	limit := input.MaxConcurrent
	if limit <= 0 {
		limit = defaultAssetProbeLimit
	}
	if limit > maxAssetProbeLimit {
		limit = maxAssetProbeLimit
	}

	assetIDs := dedupeAssetIDs(input.AssetIDs)
	targets := make([]assetProbeTarget, len(assetIDs))
	for index, assetID := range assetIDs {
		targets[index] = s.resolveAssetProbeTarget(ctx, assetID)
	}
	if limit > len(targets) {
		limit = len(targets)
	}

	results := make([]assetProbeResultDTO, len(targets))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range limit {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				results[index] = s.testLoginAssetTarget(ctx, targets[index], timeout)
			}
		}()
	}
	for index := range targets {
		if ctx.Err() != nil {
			results[index] = canceledLoginResult(targets[index].assetID)
			continue
		}
		jobs <- index
	}
	close(jobs)
	workers.Wait()
	return assetProbeBatchDTO{Results: results}, nil
}

func (s *terminalCommandService) testLoginAssetTarget(ctx context.Context, target assetProbeTarget, timeout time.Duration) (result assetProbeResultDTO) {
	result.AssetID = target.assetID
	if target.failure != nil {
		return localizedProbeFailure(*target.failure)
	}
	started := time.Now()
	defer func() { result.DurationMS = time.Since(started).Milliseconds() }()
	if target.kind == session.KindLocal {
		result.Reachable = true
		return result
	}
	if target.options.Host == "" {
		result.Kind = "config"
		result.Error = msg.T("The asset has no host address. Fill it in before testing.")
		return result
	}
	var err error
	portOnly := false
	switch target.kind {
	case session.KindSSH, session.KindDocker:
		err = s.testLoginSSHAsset(ctx, target, timeout)
	case "mysql", "postgres", "redis":
		if s.databases != nil {
			err = s.databases.TestAsset(ctx, target.assetID, timeout)
			if err != nil && ctx.Err() == nil {
				result.Kind, result.Error = db.DescribeTestFailure(err, target.kind, databaseEndpoint(target))
				slog.Warn("asset test login failed", "asset", target.assetID, "kind", result.Kind, "error", errorWithoutDetail(err))
				return result
			}
			break
		}
		portOnly = true
		err = s.probeSSHReachability(ctx, target, timeout)
	case session.KindWinRM, session.KindTelnet:
		// Telnet has no login protocol to test; only the port is checked.
		portOnly = true
		err = s.probeSSHReachability(ctx, target, timeout)
	case session.KindRDP, session.KindVNC:
		portOnly = true
		err = s.probeReachability(ctx, target, timeout)
	default:
		result.Kind = "unsupported"
		result.Error = msg.T("Connection tests are not supported for this type of asset yet")
		return result
	}
	if err == nil {
		result.Reachable = true
		if portOnly {
			// Reachable without a login check; the UI must not present this as authenticated.
			result.Kind = loginKindPortOnly
			result.Error = msg.T("Only confirms that the port is reachable; the username and password were not verified")
		}
		return result
	}
	if ctx.Err() != nil {
		return canceledLoginResult(target.assetID)
	}
	var connectErr *ssh.ConnectError
	if errors.As(err, &connectErr) {
		result.Kind, result.Error = ssh.DescribeLoginFailure(connectErr, portOnly)
		slog.Warn("asset test login failed", "asset", target.assetID, "kind", result.Kind, "error", connectErr)
		return result
	}
	result.Kind, result.Error = describeNonConnectLoginFailure(err)
	slog.Warn("asset test login failed", "asset", target.assetID, "kind", result.Kind, "error", err)
	return result
}

// databaseEndpoint labels a database asset for user-facing messages.
func databaseEndpoint(target assetProbeTarget) string {
	if target.options.Port > 0 {
		return net.JoinHostPort(target.options.Host, strconv.Itoa(int(target.options.Port)))
	}
	return target.options.Host
}

// errorWithoutDetail keeps driver errors out of logs: they can embed server banners
// or account names, so only the error type and ipc code are recorded.
func errorWithoutDetail(err error) string {
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return fmt.Sprintf("%T code=%s", err, appErr.Code)
	}
	return fmt.Sprintf("%T", err)
}

// loginKindPortOnly marks a reachable result that did not verify credentials.
const loginKindPortOnly = "port_only"

// describeNonConnectLoginFailure maps failures that happen before any network
// work (credential lookup, asset configuration) to fixed user-facing text.
// The underlying error is logged by the caller, never returned.
func describeNonConnectLoginFailure(err error) (kind, message string) {
	switch probeFailureKind(err) {
	case "vault":
		return "vault", msg.T("The credential vault is not unlocked, or the credential bound to the asset cannot be read. Unlock the credential vault first, then check the credential bound to the asset")
	case "config":
		// An inherited default names its group so the user can find and fix it; the text carries no secret.
		var appErr *ipc.Error
		if errors.As(err, &appErr) && strings.Contains(appErr.Message, "inherited from group") {
			return "config", appErr.Message
		}
		if errors.As(err, &appErr) && strings.Contains(appErr.Message, "of group \"") {
			return "config", appErr.Message
		}
		return "config", msg.T("The asset configuration is incomplete or invalid. Check the host, port, username, and authentication method.")
	case "unsupported":
		return "unsupported", msg.T("The current environment does not support connection tests")
	case "not_found":
		return "not_found", msg.T("The asset does not exist and may have been deleted. Refresh and try again.")
	}
	return "internal", msg.T("The test did not finish. Try again; if it keeps happening, check the application logs.")
}

// localizedProbeFailure rewrites pre-resolved failures from the shared probe
// resolver with the same wording the test-login results use.
func localizedProbeFailure(failure assetProbeResultDTO) assetProbeResultDTO {
	switch failure.Kind {
	case "not_found":
		failure.Error = msg.T("The asset does not exist and may have been deleted. Refresh and try again.")
	case "config":
		if !strings.Contains(failure.Error, "group \"") {
			failure.Error = msg.T("The asset configuration is incomplete or invalid. Check the host, port, username, and authentication method.")
		}
	}
	return failure
}

// testLoginSSHAsset runs a real host-key and credential handshake without
// registering a managed session. Generation 0 keeps AutoAcceptUnknownHost
// disabled so unknown host keys are never accepted, and the read-only
// ssh.TestLogin check never persists trust.
func (s *terminalCommandService) testLoginSSHAsset(ctx context.Context, target assetProbeTarget, timeout time.Duration) error {
	if s.sshConnector == nil {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("SSH connection testing is unavailable"))
	}
	config, err := s.sshConnector.sshConfig(ctx, target.options, 0, []string{target.assetID})
	if err != nil {
		return err
	}
	stripProbeAgentForwarding(&config)
	config.ConnectTimeout = timeout
	return ssh.TestLogin(ctx, config)
}

func canceledLoginResult(assetID string) assetProbeResultDTO {
	return assetProbeResultDTO{AssetID: assetID, Kind: "canceled", Error: msg.T("Canceled; no test was run")}
}
