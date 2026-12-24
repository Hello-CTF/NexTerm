package production

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/kube"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
	"github.com/Hello-CTF/NexTerm/internal/transport/telnet"
)

const (
	maxAssetProbeBatch     = 256
	defaultAssetProbeLimit = 8
	maxAssetProbeLimit     = 16

	// assetProbeNotChecked marks a host that only a connection the user starts can reach.
	assetProbeNotChecked = "not_checked"
)

type hostKeyProbeRequest struct {
	AssetID   string `json:"assetId"`
	TimeoutMS int64  `json:"timeoutMs"`
}

type hostKeyProbeKnownDTO struct {
	KeyType     string `json:"keyType"`
	Fingerprint string `json:"fingerprint"`
}

type hostKeyProbeDTO struct {
	Host        string                 `json:"host"`
	Port        int                    `json:"port"`
	KeyType     string                 `json:"keyType"`
	Fingerprint string                 `json:"fingerprint"`
	Key         string                 `json:"key,omitempty"`
	State       string                 `json:"state"`
	Known       []hostKeyProbeKnownDTO `json:"known,omitempty"`
}

type assetProbeBatchRequest struct {
	AssetIDs      []string `json:"assetIds"`
	TimeoutMS     int64    `json:"timeoutMs"`
	MaxConcurrent int      `json:"maxConcurrent"`
	// UserStarted says that the user asked to check exactly these hosts. Only then may the check run the ProxyCommand
	// of a host or sign in to its jump host.
	UserStarted bool `json:"userStarted,omitempty"`
}

type assetProbeResultDTO struct {
	AssetID    string `json:"assetId"`
	Reachable  bool   `json:"reachable"`
	Kind       string `json:"kind,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"durationMs"`
}

type assetProbeBatchDTO struct {
	Results []assetProbeResultDTO `json:"results"`
}

type sshConnectErrorDetail struct {
	Kind  string `json:"kind"`
	Hint  string `json:"hint"`
	Op    string `json:"op,omitempty"`
	Host  string `json:"host,omitempty"`
	Port  int    `json:"port,omitempty"`
	Proxy string `json:"proxy,omitempty"`
	Jump  string `json:"jump,omitempty"`
}

type sshHostKeyErrorDetail struct {
	Host        string                 `json:"host"`
	Port        int                    `json:"port"`
	KeyType     string                 `json:"keyType"`
	Fingerprint string                 `json:"fingerprint"`
	Key         string                 `json:"key,omitempty"`
	Changed     bool                   `json:"changed"`
	Known       []hostKeyProbeKnownDTO `json:"known,omitempty"`
	Kind        string                 `json:"kind"`
	Hint        string                 `json:"hint"`
}

func (s *terminalCommandService) registerSSHDiagnostics(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.RegisterNested(dispatcher, "session_probe_host_key", func(ctx context.Context, _ *ipc.Call, input hostKeyProbeRequest) (hostKeyProbeDTO, error) {
				row, kind, err := s.sshProbeAsset(ctx, input.AssetID)
				if err != nil {
					return hostKeyProbeDTO{}, err
				}
				if kind != session.KindSSH && kind != session.KindDocker {
					return hostKeyProbeDTO{}, ipc.BadParam(msg.Errorf("Assets of type %s do not use SSH host keys", kind))
				}
				if s.hostKeys == nil || s.sshConnector == nil {
					return hostKeyProbeDTO{}, ipc.NewError(ipc.CodeUnsupported, msg.T("SSH host key diagnostics are unavailable"))
				}
				options, err := productionAssetOptionsFromRow(row)
				if err != nil {
					return hostKeyProbeDTO{}, err
				}
				config, err := s.sshConnector.sshConfig(ctx, options, 0, []string{row.ID})
				if err != nil {
					return hostKeyProbeDTO{}, err
				}
				stripProbeAgentForwarding(&config)
				config.ConnectTimeout = probeTimeout(input.TimeoutMS, options.ConnectTimeout, 10*time.Second)
				result, err := ssh.ProbeHostKey(ctx, config)
				if err != nil {
					return hostKeyProbeDTO{}, sshDiagnosticsIPCError(err)
				}
				dto := hostKeyProbeDTO{
					Host: result.Host, Port: result.Port, KeyType: result.KeyType,
					Fingerprint: result.Fingerprint, Key: result.Key, State: string(result.State),
				}
				for _, known := range result.Known {
					dto.Known = append(dto.Known, hostKeyProbeKnownDTO{KeyType: known.KeyType, Fingerprint: known.Fingerprint})
				}
				return dto, nil
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "asset_probe_batch", func(ctx context.Context, _ *ipc.Call, input assetProbeBatchRequest) (assetProbeBatchDTO, error) {
				return s.probeAssetBatch(ctx, input)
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

func (s *terminalCommandService) sshProbeAsset(ctx context.Context, assetID string) (store.ResolvedAsset, string, error) {
	if assetID == "" {
		return store.ResolvedAsset{}, "", ipc.BadParam(msg.New("The asset ID cannot be empty"))
	}
	row, err := s.database.AssetGetLiveResolved(ctx, assetID)
	if err != nil {
		return store.ResolvedAsset{}, "", err
	}
	return row, row.Kind, nil
}

func stripProbeAgentForwarding(config *ssh.Config) {
	config.ForwardAgent = false
	if config.Jump != nil {
		stripProbeAgentForwarding(config.Jump)
	}
}

func probeTimeout(timeoutMS, assetTimeoutSeconds int64, fallback time.Duration) time.Duration {
	if timeoutMS > 0 {
		return clampProbeTimeout(timeoutMS, fallback)
	}
	if assetTimeoutSeconds > 0 {
		return clampProbeTimeout(assetTimeoutSeconds*1000, fallback)
	}
	return fallback
}

func (s *terminalCommandService) probeAssetBatch(ctx context.Context, input assetProbeBatchRequest) (assetProbeBatchDTO, error) {
	if len(input.AssetIDs) == 0 {
		return assetProbeBatchDTO{}, ipc.BadParam(msg.New("Asset probe needs at least one asset ID"))
	}
	if len(input.AssetIDs) > maxAssetProbeBatch {
		return assetProbeBatchDTO{}, ipc.BadParam(msg.Errorf("A single asset probe covers at most %d assets", maxAssetProbeBatch))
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
		targets[index].userStarted = input.UserStarted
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
				results[index] = s.probeAssetTarget(ctx, targets[index], timeout)
			}
		}()
	}
	for index := range targets {
		if ctx.Err() != nil {
			results[index] = canceledAssetProbeResult(targets[index].assetID)
			continue
		}
		jobs <- index
	}
	close(jobs)
	workers.Wait()
	return assetProbeBatchDTO{Results: results}, nil
}

type assetProbeTarget struct {
	assetID string
	kind    string
	options productionAssetOptions
	// viaAssetID routes rdp and vnc probes through a live jump session, as a real connection would.
	viaAssetID  string
	userStarted bool
	failure     *assetProbeResultDTO
}

func (s *terminalCommandService) resolveAssetProbeTarget(ctx context.Context, assetID string) assetProbeTarget {
	target := assetProbeTarget{assetID: assetID}
	live, err := s.database.AssetGetLive(ctx, assetID)
	if err != nil {
		target.failure = &assetProbeResultDTO{AssetID: assetID, Kind: "not_found", Error: msg.T("The asset does not exist or has been deleted")}
		return target
	}
	row, err := s.database.ResolveAsset(ctx, live)
	if err != nil {
		// The message names the group whose default is unusable.
		target.failure = &assetProbeResultDTO{AssetID: assetID, Kind: "config", Error: err.Error()}
		return target
	}
	target.kind = row.Kind
	options, err := productionAssetOptionsFromRow(row)
	if err != nil {
		target.failure = &assetProbeResultDTO{AssetID: assetID, Kind: "config", Error: msg.T("Invalid asset connection options")}
		return target
	}
	target.options = options
	if row.Kind == session.KindRDP || row.Kind == session.KindVNC {
		if parsed, err := remotedesktop.ParseOptions(row.OptionsJSON); err == nil {
			target.viaAssetID = parsed.ViaAssetID
		}
	}
	if row.Kind == kube.AssetKind {
		var parsed kube.Options
		if json.Unmarshal([]byte(row.OptionsJSON), &parsed) == nil {
			target.viaAssetID = strings.TrimSpace(parsed.ViaAssetID)
		}
	}
	return target
}

// probeViaJump checks that the target port accepts a TCP connection through the jump session.
func (s *terminalCommandService) probeViaJump(ctx context.Context, target assetProbeTarget, timeout time.Duration) error {
	if s.sessions == nil {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The jump session is not configured"))
	}
	dial, err := newSessionAssetDialer(s.database, s.sessions, true)(ctx, target.viaAssetID)
	if err != nil {
		return err
	}
	port := target.options.Port
	if port == 0 {
		switch target.kind {
		case kube.AssetKind:
			port = kube.DefaultPort
		case session.KindVNC:
			port = remotedesktop.DefaultVNCPort
		default:
			port = remotedesktop.DefaultRDPPort
		}
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := dial(dialCtx, "tcp", net.JoinHostPort(target.options.Host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return conn.Close()
}

// probeReachability dials directly, or through the jump session when the asset names one.
func (s *terminalCommandService) probeReachability(ctx context.Context, target assetProbeTarget, timeout time.Duration) error {
	if target.viaAssetID != "" {
		return s.probeViaJump(ctx, target, timeout)
	}
	return s.probeSSHReachability(ctx, target, timeout)
}

func (s *terminalCommandService) probeAssetTarget(ctx context.Context, target assetProbeTarget, timeout time.Duration) (result assetProbeResultDTO) {
	result.AssetID = target.assetID
	if target.failure != nil {
		return *target.failure
	}
	started := time.Now()
	defer func() { result.DurationMS = time.Since(started).Milliseconds() }()
	if target.kind == session.KindLocal {
		result.Reachable = true
		return result
	}
	switch target.kind {
	case session.KindSSH, session.KindDocker, session.KindWinRM, session.KindTelnet, session.KindRDP, session.KindVNC, "mysql", "postgres", "redis", kube.AssetKind:
	default:
		result.Kind = "unsupported"
		result.Error = msg.Sprintf("Assets of type %s cannot be probed for reachability", target.kind)
		return result
	}
	if target.options.Host == "" {
		result.Kind = "config"
		result.Error = msg.T("The asset has no host address")
		return result
	}
	// The command palette and the host overview check every host they list. Without a choice of the user that must not
	// run a command on this computer or send a credential to a jump host: hosts also come from sync and imports.
	if !target.userStarted && (target.options.JumpAssetID != "" || strings.TrimSpace(target.options.ProxyCommand) != "") {
		result.Kind = assetProbeNotChecked
		return result
	}
	err := s.probeReachability(ctx, target, timeout)
	if err == nil {
		result.Reachable = true
		return result
	}
	if ctx.Err() != nil {
		return canceledAssetProbeResult(target.assetID)
	}
	var connectErr *ssh.ConnectError
	if errors.As(err, &connectErr) {
		result.Kind = string(connectErr.Kind)
		result.Error = connectErr.UserMessage()
		slog.Warn("asset probe failed", "asset", target.assetID, "kind", result.Kind, "error", connectErr)
		return result
	}
	result.Kind = probeFailureKind(err)
	result.Error = err.Error()
	return result
}

func probeFailureKind(err error) string {
	var appErr *ipc.Error
	if !errors.As(err, &appErr) {
		return "internal"
	}
	switch appErr.Code {
	case ipc.CodeBadParam:
		return "config"
	case ipc.CodeUnsupported:
		return "unsupported"
	case ipc.CodeNotFound:
		return "not_found"
	case ipc.CodeVaultLocked, ipc.CodeVaultNotInit, ipc.CodeBadMasterPass, ipc.CodeDecrypt:
		return "vault"
	}
	return "internal"
}

func (s *terminalCommandService) probeSSHReachability(ctx context.Context, target assetProbeTarget, timeout time.Duration) error {
	if target.options.JumpAssetID != "" {
		if s.sshConnector == nil {
			return ipc.NewError(ipc.CodeUnsupported, msg.T("SSH jump chain diagnostics are unavailable"))
		}
		config, err := s.sshConnector.sshConfig(ctx, target.options, 0, []string{target.assetID})
		if err != nil {
			return err
		}
		stripProbeAgentForwarding(&config)
		return ssh.ProbeReachability(ctx, config, timeout)
	}
	if (s.sshConnector != nil && s.sshConnector.restricted(ctx)) || ipc.OwnerID(ctx) != "" {
		if err := store.RejectServerSSHFields(store.ServerSSHFields{ProxyCommand: target.options.ProxyCommand}); err != nil {
			return err
		}
	}
	if err := mobileProxyCommandError(target.options.ProxyCommand, runtime.GOOS); err != nil {
		return err
	}
	port := target.options.Port
	if target.kind != session.KindSSH && target.kind != session.KindDocker && port == 0 {
		switch target.kind {
		case session.KindWinRM:
			port = 5985
		case session.KindTelnet:
			port = telnet.DefaultPort
		case session.KindRDP:
			port = 3389
		case session.KindVNC:
			port = 5900
		case "mysql":
			port = 3306
		case "postgres":
			port = 5432
		case "redis":
			port = 6379
		case kube.AssetKind:
			port = kube.DefaultPort
		}
	}
	return ssh.ProbeReachability(ctx, ssh.Config{
		Host: target.options.Host, Port: port,
		ProxyURL: target.options.Proxy, ProxyCommand: target.options.ProxyCommand,
		Dial: s.egress.Dialer(ctx, nil),
	}, timeout)
}

func canceledAssetProbeResult(assetID string) assetProbeResultDTO {
	return assetProbeResultDTO{AssetID: assetID, Kind: "canceled", Error: msg.T("Asset probe canceled")}
}

func dedupeAssetIDs(assetIDs []string) []string {
	seen := make(map[string]struct{}, len(assetIDs))
	deduped := make([]string, 0, len(assetIDs))
	for _, assetID := range assetIDs {
		if _, ok := seen[assetID]; ok {
			continue
		}
		seen[assetID] = struct{}{}
		deduped = append(deduped, assetID)
	}
	return deduped
}

func clampProbeTimeout(timeoutMS int64, fallback time.Duration) time.Duration {
	if timeoutMS <= 0 {
		return fallback
	}
	if timeoutMS >= 30000 {
		return 30 * time.Second
	}
	return time.Duration(timeoutMS) * time.Millisecond
}

func sshDiagnosticsIPCError(err error) *ipc.Error {
	var connectErr *ssh.ConnectError
	if errors.As(err, &connectErr) {
		return sshConnectIPCError(connectErr)
	}
	return ipc.NormalizeError(err)
}

func sshConnectIPCError(connectErr *ssh.ConnectError) *ipc.Error {
	var keyErr *ssh.HostKeyError
	if errors.As(connectErr, &keyErr) {
		detail := sshHostKeyErrorDetail{
			Host: keyErr.Presented.Host, Port: keyErr.Presented.Port,
			KeyType: keyErr.Presented.KeyType, Fingerprint: keyErr.Presented.Fingerprint,
			Key:     keyErr.Presented.Key,
			Changed: !keyErr.Pending, Kind: string(connectErr.Kind), Hint: connectErr.Hint,
		}
		for _, known := range keyErr.Known {
			detail.Known = append(detail.Known, hostKeyProbeKnownDTO{KeyType: known.KeyType, Fingerprint: known.Fingerprint})
		}
		return ipc.WrapError(ipc.CodeHostKeyPending, keyErr.UserMessage(), connectErr).WithDetail(detail)
	}
	code := ipc.CodeSSH
	switch connectErr.Kind {
	case ssh.ErrorKindConfig:
		code = ipc.CodeBadParam
	case ssh.ErrorKindTimeout:
		code = ipc.CodeTimeout
	case ssh.ErrorKindAuth:
		code = ipc.Code(connectErr.Kind)
	}
	detail := sshConnectErrorDetail{
		Kind: string(connectErr.Kind), Hint: connectErr.Hint, Op: connectErr.Op,
		Host: connectErr.Host, Port: connectErr.Port, Proxy: connectErr.Proxy, Jump: connectErr.Jump,
	}
	return ipc.WrapError(code, connectErr.UserMessage(), connectErr).WithDetail(detail)
}
