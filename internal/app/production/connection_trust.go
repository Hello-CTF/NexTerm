package production

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// connectReason says who wants a connection. The zero value is the strict one, so a caller that does not say it is
// treated as unattended.
type connectReason int

const (
	// connectUnattended is work that runs with nobody present: it reaches only targets a person connected to here
	// while they had their present settings.
	connectUnattended connectReason = iota
	// connectByHand is a connection to a host a person chose now; its success is recorded.
	connectByHand
)

// requestedConnectReason is the reason of a connect command: the interface marks the ones nobody asked for.
func requestedConnectReason(automatic bool) connectReason {
	if automatic {
		return connectUnattended
	}
	return connectByHand
}

// aiConnectReason tells a tool call of a conversation or a broadcast somebody runs now from one of a scheduled or
// event-triggered run.
func aiConnectReason(ctx context.Context) connectReason {
	if guard.UnattendedFrom(ctx) {
		return connectUnattended
	}
	return connectByHand
}

// connectableSessionAsset converts a stored asset for a connection. The fingerprint and the connection use the same
// row, and the connector holds the jump hosts to the ones read here.
func connectableSessionAsset(ctx context.Context, database *store.Store, row store.ResolvedAsset, acceptHostKey bool, reason connectReason, trustedOwner string) (session.Asset, error) {
	asset, err := productionSessionAsset(row, acceptHostKey, trustedOwner)
	if err != nil {
		return session.Asset{}, err
	}
	target, err := database.ConnectionTargetOf(ctx, row)
	if err != nil {
		return session.Asset{}, err
	}
	if reason != connectByHand {
		if err := database.ConnectionRequireTrust(ctx, row, target); err != nil {
			return session.Asset{}, err
		}
	}
	asset.TargetFingerprint, asset.RouteFingerprint, asset.ByHand = target.Fingerprint, target.Route, reason == connectByHand
	return asset, nil
}

// confirmConnectedAsset records a connection a person asked for once it stands, with the settings it really used.
func confirmConnectedAsset(ctx context.Context, database *store.Store, asset session.Asset, logger *slog.Logger) {
	if !asset.ByHand || !asset.StoreBacked {
		return
	}
	if err := database.ConnectionConfirm(context.WithoutCancel(ctx), asset.ID, asset.TargetFingerprint); err != nil {
		logger.Warn("record the confirmed connection failed; unattended work will not use the host", "asset", asset.ID, "error", err)
	}
}

// takeOverConnectionTrust never stops the start: without the records, unattended work waits for a person, and the next
// start tries again.
func takeOverConnectionTrust(ctx context.Context, database *store.Store, logger *slog.Logger) {
	if err := database.ConnectionTrustTakeOver(ctx, store.ConnectionTrustAsset, database.ConnectionTrustAssets); err != nil {
		logger.Error("the hosts in use were not taken over; unattended work leaves them out until a person connects or the next start succeeds", "error", err)
	}
	if err := profiles.TakeOverTrust(ctx, database); err != nil {
		logger.Error("the AI model profiles in use were not taken over; scheduled runs wait until a person uses them or the next start succeeds", "error", err)
	}
}

// assetConnectionKnownDTO tells a link to an asset whether to ask first, and what the question has to say.
type assetConnectionKnownDTO struct {
	Known bool `json:"known"`
	// ViaJump and RunsCommand are read for an unknown asset only. They cover the whole way, with what the asset takes
	// from its group.
	ViaJump     bool `json:"viaJump"`
	RunsCommand bool `json:"runsCommand"`
}

func assetConnectionKnown(ctx context.Context, database *store.Store, assetID string) (assetConnectionKnownDTO, error) {
	err := database.ConnectionRequireTrustByID(ctx, assetID)
	if _, unconfirmed := store.ConnectionUnconfirmedOf(err); !unconfirmed {
		return assetConnectionKnownDTO{Known: err == nil}, err
	}
	row, err := database.AssetGetLiveResolved(ctx, assetID)
	if err != nil {
		return assetConnectionKnownDTO{}, err
	}
	target, err := database.ConnectionTargetOf(ctx, row)
	if err != nil {
		return assetConnectionKnownDTO{}, err
	}
	result := assetConnectionKnownDTO{ViaJump: target.Route != "", RunsCommand: assetRunsCommand(row)}
	for _, hop := range target.Hops {
		result.RunsCommand = result.RunsCommand || assetRunsCommand(hop)
	}
	return result, nil
}

func assetRunsCommand(row store.ResolvedAsset) bool {
	if row.Kind != session.KindSSH && row.Kind != session.KindDocker {
		return false
	}
	options, err := productionAssetOptionsFromRow(row)
	return err == nil && strings.TrimSpace(options.ProxyCommand) != ""
}

type pinnedRouteKey struct{}

func routeChanged(name string) error {
	return ipc.BadParam(msg.Errorf("The settings of a jump host of \"%s\" have changed since this connection was made; reconnect by hand to use the new settings", name))
}

// pinRoute reads the jump hosts of a connection once, refuses them when they are not the ones the connection was made
// for, and hands the same rows to the dial.
func (c *productionConnector) pinRoute(ctx context.Context, asset session.Asset, jumpAssetID string) (context.Context, error) {
	if asset.RouteFingerprint == "" && jumpAssetID == "" {
		return ctx, nil
	}
	if asset.RouteFingerprint == "" || jumpAssetID == "" {
		return nil, routeChanged(asset.Name)
	}
	route, hops, err := c.database.ConnectionRoute(ctx, asset.ID, jumpAssetID)
	if err != nil {
		return nil, err
	}
	if route != asset.RouteFingerprint {
		return nil, routeChanged(asset.Name)
	}
	return context.WithValue(ctx, pinnedRouteKey{}, hops), nil
}

func (c *productionConnector) jumpAsset(ctx context.Context, id string) (store.ResolvedAsset, error) {
	if hops, ok := ctx.Value(pinnedRouteKey{}).(map[string]store.ResolvedAsset); ok {
		if row, found := hops[id]; found {
			return row, nil
		}
		// It could not be used when the route was read. Reading it again gives the reason, not another way in.
		row, err := c.database.AssetGetResolved(ctx, id)
		if err == nil && row.DeletedAt == nil {
			return store.ResolvedAsset{}, routeChanged(row.Name)
		}
		return row, err
	}
	return c.database.AssetGetResolved(ctx, id)
}
