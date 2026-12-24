package production

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// ownerGate refuses background work for an end-to-end encrypted account: it returns account.ErrE2EEServerClosed for
// one, and an error when the mode cannot be read. Requests are refused earlier, by the server; this covers what runs
// without one: jobs, AI runs, reconnects and what a restart brings back. It reads the database itself instead of
// using the server's account service because runs are recovered before that service exists. A nil gate, on the
// desktop and on a server without accounts, lets everything through.
type ownerGate func(ctx context.Context, ownerID string) error

func newOwnerGate(database *store.Store) ownerGate {
	db := database.GORM()
	q := query.Use(db)
	return func(ctx context.Context, ownerID string) error {
		// A caller that is just being cancelled still needs the answer, or a shutdown would look like a closed account.
		ctx = context.WithoutCancel(ctx)
		mode, err := account.ReadE2EEMode(ctx, q, db, db, ownerID)
		if err != nil {
			return err
		}
		if mode.Encrypted() {
			return account.ErrE2EEServerClosed
		}
		return nil
	}
}

func (g ownerGate) refuse(ctx context.Context, ownerID string) error {
	if g == nil || ownerID == "" {
		return nil
	}
	return g(ctx, ownerID)
}

func (g ownerGate) closed(ctx context.Context, ownerID string) bool {
	return g.refuse(ctx, ownerID) != nil
}

// gatedConnector refuses every connection of an encrypted account, reconnects included. It asks again after the
// dial, so a connection that was being made while the account was stopped does not outlive the stop.
type gatedConnector struct {
	session.Connector
	gate ownerGate
}

func (c gatedConnector) Connect(ctx context.Context, asset session.Asset, generation uint64) (base.Transport, error) {
	owner := ipc.OwnerID(ctx)
	if options, ok := asset.Options.(map[string]any); ok && owner == "" {
		// A context that lost its user still carries the owner the asset was converted for.
		owner, _ = options["userId"].(string)
	}
	if err := c.gate.refuse(ctx, owner); err != nil {
		return nil, err
	}
	transport, err := c.Connector.Connect(ctx, asset, generation)
	if err != nil || transport == nil {
		return transport, err
	}
	if err := c.gate.refuse(ctx, owner); err != nil {
		return nil, errors.Join(err, transport.Close())
	}
	return transport, nil
}
