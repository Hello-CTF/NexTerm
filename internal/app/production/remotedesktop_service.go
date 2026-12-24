package production

import (
	"context"
	"net"

	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// gatedCertificates trusts nothing new for an encrypted account: a remote desktop that was being opened while the account
// was encrypted must not bring back what is deleted there.
type gatedCertificates struct {
	*remotedesktop.StoreCertificates
	gate ownerGate
}

func (c gatedCertificates) Accept(ctx context.Context, host string, port int, keyType, fingerprint string) error {
	if err := c.gate.refuse(ctx, ipc.OwnerID(ctx)); err != nil {
		return err
	}
	return c.StoreCertificates.Accept(ctx, host, port, keyType, fingerprint)
}

// newProductionRemoteDesktopService wires RDP/VNC relaying to the store, the vault and the live sessions that serve as
// SSH or fleet-device jump hosts.
func newProductionRemoteDesktopService(database *store.Store, decryptor db.CredentialDecryptor, sessions dbTunnelSessionManager, egress *netguard.Egress, gate ownerGate) *remotedesktop.Service {
	jump := newSessionAssetDialer(database, sessions, true)
	return remotedesktop.NewService(
		remotedesktop.NewStoreResolver(database, decryptor),
		remotedesktop.WithConnectionGate(store.NewConnectionGate(database)),
		remotedesktop.WithCertificateStore(gatedCertificates{remotedesktop.NewStoreCertificates(database), gate}),
		remotedesktop.WithAuditor(remotedesktop.NewStoreAuditor(database)),
		remotedesktop.WithEgress(egress),
		remotedesktop.WithDialerFactory(func(ctx context.Context, viaAssetID string) (remotedesktop.DialContextFunc, error) {
			dial, err := jump(ctx, viaAssetID)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, network, address string) (net.Conn, error) {
				return dial(ctx, network, address)
			}, nil
		}),
	)
}
