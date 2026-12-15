package guard

import (
	"context"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// HostKeyState is the known-host verdict for a connect target.
type HostKeyState string

const (
	HostKeyKnown   HostKeyState = "known"
	HostKeyUnknown HostKeyState = "unknown"
	HostKeyChanged HostKeyState = "changed"
)

var (
	// ErrConnectOptInRequired rejects connects of disconnected assets without an explicit opt-in.
	ErrConnectOptInRequired = msg.New("Auto-connecting to this host is not allowed in \"Production safety > Auto connect\"")
	// ErrConnectOwnerMismatch rejects connects to assets owned by another identity.
	ErrConnectOwnerMismatch = msg.New("The asset does not belong to the current identity")
	// ErrConnectHostKeyUnknown rejects targets whose host key is not in the known-host database;
	// unknown host keys are never auto-accepted, not even with an explicit opt-in.
	ErrConnectHostKeyUnknown = msg.New("Unknown host key will not be accepted automatically")
	// ErrConnectHostKeyChanged rejects targets whose host key changed; the interactive
	// host-key confirmation flow must resolve the conflict first.
	ErrConnectHostKeyChanged = msg.New("The host key has changed; manual confirmation is required")
	// ErrConnectVaultUnavailable rejects targets whose credential is unavailable.
	ErrConnectVaultUnavailable = msg.New("The credentials of the target asset are unavailable")
	// ErrConnectProductionConfirmationRequired rejects connects to production assets without
	// the explicit production confirmation evidence.
	ErrConnectProductionConfirmationRequired = msg.New("Auto-connecting to production hosts is not allowed in \"Production safety > Auto connect\"")
)

// ConnectAuthorization carries the evidence evaluated before an opt-in connect of a
// disconnected asset for cron jobs, broadcasts, or target sets. The zero value denies.
type ConnectAuthorization struct {
	// OptIn is the explicit user opt-in for connecting disconnected assets.
	OptIn bool
	// OwnerMatch reports whether the resolved asset owner matches the requesting identity.
	OwnerMatch bool
	// HostKey is the known-host verdict for the target.
	HostKey HostKeyState
	// VaultReady reports whether the target's credential is available.
	VaultReady bool
	// Environment is the resolved environment name of the target asset.
	Environment string
	// ProductionConfirmed is the explicit production confirmation evidence presented
	// for production-classified targets.
	ProductionConfirmed bool
}

// AuthorizeConnect decides whether an opt-in connect of a disconnected asset is
// allowed: every gate must pass, and unknown or changed host keys are never
// auto-accepted. Production classification honors the owner's configured list.
func AuthorizeConnect(ctx context.Context, settings Settings, auth ConnectAuthorization) error {
	if !auth.OptIn {
		return ErrConnectOptInRequired
	}
	if !auth.OwnerMatch {
		return ErrConnectOwnerMismatch
	}
	switch auth.HostKey {
	case HostKeyKnown:
	case HostKeyChanged:
		return ErrConnectHostKeyChanged
	default:
		return ErrConnectHostKeyUnknown
	}
	if !auth.VaultReady {
		return ErrConnectVaultUnavailable
	}
	production, err := IsProductionEnvironment(ctx, settings, auth.Environment)
	if err != nil {
		return err
	}
	if production && !auth.ProductionConfirmed {
		return ErrConnectProductionConfirmationRequired
	}
	return nil
}
