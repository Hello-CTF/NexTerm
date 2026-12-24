package store

import (
	"context"
	"log/slog"
	"sync"
)

// ConnectionGate checks targets against the records for a service that opens connections of its own. What a person
// chose since the start counts too, so a retry or a follow-up call works before the first success is on record.
type ConnectionGate struct {
	store  *Store
	mu     sync.Mutex
	chosen map[string]string
}

func NewConnectionGate(store *Store) *ConnectionGate {
	return &ConnectionGate{store: store, chosen: map[string]string{}}
}

// Choose notes that a person asked for this target now.
func (g *ConnectionGate) Choose(ownerID, assetID, fingerprint string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.chosen[ownerID+"\x00"+assetID] = fingerprint
}

// Require refuses a target nobody chose here with these settings.
func (g *ConnectionGate) Require(ctx context.Context, ownerID, assetID, name, fingerprint string) error {
	g.mu.Lock()
	chosen := fingerprint != "" && g.chosen[ownerID+"\x00"+assetID] == fingerprint
	g.mu.Unlock()
	if chosen {
		return nil
	}
	known, err := g.store.ConnectionTrusted(ctx, ownerID, ConnectionTrustAsset, assetID, fingerprint)
	if err != nil {
		return err
	}
	if !known {
		return ConnectionUnconfirmed(assetID, name)
	}
	return nil
}

// Confirm records a connection a person asked for that worked. A failure only means one more connect by hand later.
func (g *ConnectionGate) Confirm(ctx context.Context, ownerID, assetID, fingerprint string) {
	if err := g.store.ConnectionTrustRecord(context.WithoutCancel(ctx), ownerID, ConnectionTrustAsset, assetID, fingerprint); err != nil {
		slog.Warn("record the confirmed connection failed; unattended work will not use the target", "asset", assetID, "error", err)
	}
}
