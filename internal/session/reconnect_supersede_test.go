package session

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// A person who asks for a reconnect during an automatic one gets a dial with the settings of now; the automatic attempt
// ends and publishes nothing.
func TestReconnectByHandReplacesAnAutomaticOne(t *testing.T) {
	type dial struct {
		asset   Asset
		aborted <-chan struct{}
	}
	dials := make(chan dial, 8)
	connector := newFakeConnector()
	connector.connect = func(ctx context.Context, asset Asset, _ uint64, call int) (base.Transport, error) {
		if call == 1 {
			return newFakeTransport(asset.Kind, 1001), nil
		}
		dials <- dial{asset, ctx.Done()}
		if asset.TargetFingerprint == "old" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return newFakeTransport(asset.Kind, uint64(call)+1000), nil
	}
	statuses := make(chan StatusEvent, 16)
	manager := NewManager(Config{
		Connector: connector, Terminals: newFakeTerminalFactory(), ReconnectMax: 10, ReconnectBackoff: []time.Duration{0}, OpenAccess: true,
		Emitter: EmitterFunc(func(_ context.Context, event Event) error {
			if status, ok := event.Payload.(StatusEvent); ok {
				statuses <- status
			}
			return nil
		}),
	})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(context.Background(), Asset{ID: "asset", Kind: KindSSH, TargetFingerprint: "old", ByHand: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartReconnectFor(context.Background(), connected.ID); err != nil {
		t.Fatal(err)
	}
	automatic := receive(t, dials)
	if automatic.asset.ByHand {
		t.Error("an automatic reconnect claims to be asked for by a person")
	}
	present := Asset{ID: "asset", Kind: KindSSH, TargetFingerprint: "new", ByHand: true}
	if err := manager.StartReconnectWithAssetFor(context.Background(), connected.ID, present); err != nil {
		t.Fatal(err)
	}
	if byHand := receive(t, dials); byHand.asset.TargetFingerprint != "new" || !byHand.asset.ByHand {
		t.Errorf("the reconnect by hand dialed %+v", byHand.asset)
	}
	receive(t, automatic.aborted)
	for {
		status := receive(t, statuses)
		if status.Status == StatusFailed || status.Status == StatusDisconnected {
			t.Fatalf("the replaced attempt published %+v", status)
		}
		if status.Status == StatusConnected && status.SessionID == connected.ID && connected.Asset().TargetFingerprint == "new" {
			break
		}
	}
}

func receive[T any](t *testing.T, from <-chan T) T {
	t.Helper()
	select {
	case value := <-from:
		return value
	case <-time.After(10 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}
