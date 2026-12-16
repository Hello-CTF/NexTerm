package production

import (
	"context"
	"net"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/wol"
)

// newProductionWakeService wires Wake-on-LAN to the stored assets, the audit log and the connected device sessions.
func newProductionWakeService(database *store.Store, sessions dbTunnelSessionManager, egress *netguard.Egress) *wol.Service {
	device := newSessionAssetDialer(database, sessions, true)
	return wol.NewService(
		wakeStoreResolver{store: database},
		wol.WithAuditor(wakeStoreAuditor{store: database}),
		wol.WithEgress(egress),
		wol.WithDeviceDialer(func(ctx context.Context, viaAssetID string) (wol.DialFunc, error) {
			dial, err := device(ctx, viaAssetID)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, network, address string) (net.Conn, error) {
				return dial(ctx, network, address)
			}, nil
		}),
	)
}

type wakeStoreResolver struct{ store *store.Store }

func (r wakeStoreResolver) ResolveAsset(ctx context.Context, id string) (wol.Asset, error) {
	stored, err := r.store.AssetGet(ctx, id)
	if err != nil {
		return wol.Asset{}, err
	}
	if stored.DeletedAt != nil {
		return wol.Asset{}, ipc.NewError(ipc.CodeNotFound, msg.T("The asset has been deleted"))
	}
	// A remote desktop asset's inherited jump is the route its wake packet takes too.
	row, err := r.store.ResolveAsset(ctx, stored)
	if err != nil {
		return wol.Asset{}, err
	}
	return wol.Asset{ID: row.ID, OwnerID: row.OwnerID, Kind: row.Kind, Name: row.Name, OptionsJSON: row.OptionsJSON}, nil
}

type wakeStoreAuditor struct{ store *store.Store }

func (a wakeStoreAuditor) Audit(ctx context.Context, event wol.AuditEvent) error {
	input := store.AuditInput{Source: "wol", Kind: event.Kind, Payload: event.Payload}
	if event.AssetID != "" {
		id := event.AssetID
		input.AssetID = &id
	}
	return a.store.AuditInsert(ctx, input)
}
