package production

import (
	"context"
	"log/slog"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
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

type pinnedRouteKey struct{}

// pinRoute reads the jump hosts of a connection once, refuses them when they are not the ones the connection was made
// for, and hands the same rows to the dial.
func (c *productionConnector) pinRoute(ctx context.Context, asset session.Asset, jumpAssetID string) (context.Context, error) {
	if asset.RouteFingerprint == "" {
		return ctx, nil
	}
	route, hops, err := c.database.ConnectionRoute(ctx, asset.ID, jumpAssetID)
	if err != nil {
		return nil, err
	}
	if route != asset.RouteFingerprint {
		return nil, ipc.BadParam(msg.Errorf("The settings of a jump host of \"%s\" have changed since this connection was made; reconnect by hand to use the new settings", asset.Name))
	}
	return context.WithValue(ctx, pinnedRouteKey{}, hops), nil
}

func (c *productionConnector) jumpAsset(ctx context.Context, id string) (store.ResolvedAsset, error) {
	if hops, ok := ctx.Value(pinnedRouteKey{}).(map[string]store.ResolvedAsset); ok {
		if row, found := hops[id]; found {
			return row, nil
		}
	}
	return c.database.AssetGetResolved(ctx, id)
}
