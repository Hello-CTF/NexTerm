package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/localhelper"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// slowLocalSource is a local helper that needs startup to become ready, or, with failure set, to fail.
type slowLocalSource struct {
	startup  time.Duration
	failure  string
	provider base.DurableProvider
}

func (s slowLocalSource) WaitReady(ctx context.Context, limit time.Duration) (base.DurableProvider, error) {
	select {
	case <-time.After(s.startup):
		if s.failure != "" {
			return nil, &localhelper.UnavailableError{Status: localhelper.Status{State: localhelper.StateFailed, Reason: s.failure}}
		}
		return s.provider, nil
	case <-time.After(limit):
		return nil, &localhelper.UnavailableError{Status: localhelper.Status{State: localhelper.StateStarting, Reason: "still starting"}}
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (s slowLocalSource) WaitExisting(ctx context.Context, limit time.Duration) (base.DurableProvider, error) {
	return s.WaitReady(ctx, limit)
}

// restartingLocalSource is ready when asked, but its helper is starting again when the terminal opens.
type restartingLocalSource struct {
	slowLocalSource
	asked *int
}

func (s restartingLocalSource) WaitReady(ctx context.Context, limit time.Duration) (base.DurableProvider, error) {
	*s.asked++
	if *s.asked == 1 {
		return s.provider, nil
	}
	return s.slowLocalSource.WaitReady(ctx, limit)
}

func TestRequiredLocalTerminalDoesNotWaitForTheHelper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := restartingLocalSource{slowLocalSource{startup: time.Hour, provider: newFakeDurableProvider()}, new(int)}
		manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), LocalDurable: source, OpenAccess: true})
		defer func() { _ = manager.Close() }()
		connected, err := manager.Connect(t.Context(), Asset{ID: "required-local", Kind: KindLocal})
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if _, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: connected.ID, RequireDurable: true}); !errors.Is(err, ErrDurableUnavailable) {
			t.Fatalf("err = %v, want ErrDurableUnavailable", err)
		}
		if waited := time.Since(started); waited != 0 {
			t.Fatalf("waited %v; the caller has already waited", waited)
		}
	})
}

func TestLocalTerminalWaitsForASlowHelper(t *testing.T) {
	for _, test := range []struct {
		name    string
		source  slowLocalSource
		durable bool
		notice  string
		waited  time.Duration
	}{
		{name: "slow start", source: slowLocalSource{startup: 10 * time.Second}, durable: true, waited: 10 * time.Second},
		{name: "failed start", source: slowLocalSource{startup: 2 * time.Second, failure: "helper is broken"}, notice: "helper is broken", waited: 2 * time.Second},
		{name: "hanging start", source: slowLocalSource{startup: time.Hour}, notice: "still starting", waited: localOpenWait},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				test.source.provider = newFakeDurableProvider()
				manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), LocalDurable: test.source, OpenAccess: true})
				defer func() { _ = manager.Close() }()
				connected, err := manager.Connect(t.Context(), Asset{ID: "slow-local", Kind: KindLocal})
				if err != nil {
					t.Fatal(err)
				}
				opened := time.Now()
				info, err := manager.OpenTab(t.Context(), OpenTabOptions{
					SessionID: connected.ID, ClientID: "client-a", ChannelID: "a-1", Cols: 80, Rows: 24,
					Durable: &DurableTabOptions{}, DurableFallback: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				if info.Durable != test.durable || info.Ephemeral == test.durable {
					t.Fatalf("tab = %+v (notice %q), want durable %v", info, info.FallbackNotice, test.durable)
				}
				if (info.FallbackNotice != "") != (test.notice != "") || !strings.Contains(info.FallbackNotice, test.notice) {
					t.Fatalf("notice = %q, want the reason %q", info.FallbackNotice, test.notice)
				}
				if waited := time.Since(opened); waited != test.waited {
					t.Fatalf("waited %v, want %v", waited, test.waited)
				}
			})
		})
	}
}
