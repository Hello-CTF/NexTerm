package session

import (
	"context"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type metadataPushingProvider struct {
	*fakeDurableProvider
	mu       sync.Mutex
	attached []*metadataPushingAttachment
}

type metadataPushingAttachment struct {
	*fakeDurableAttachment
	mu     sync.Mutex
	update base.DurableMetadataUpdate
	wake   chan struct{}
}

func (p *metadataPushingProvider) Create(ctx context.Context, options base.DurableCreateOptions) (base.DurableAttachment, error) {
	attachment, err := p.fakeDurableProvider.Create(ctx, options)
	if err != nil {
		return nil, err
	}
	pushing := &metadataPushingAttachment{
		fakeDurableAttachment: attachment.(*fakeDurableAttachment),
		wake:                  make(chan struct{}, 1),
	}
	p.mu.Lock()
	p.attached = append(p.attached, pushing)
	p.mu.Unlock()
	return pushing, nil
}

func (p *metadataPushingProvider) push(update base.DurableMetadataUpdate) {
	p.mu.Lock()
	attachment := p.attached[len(p.attached)-1]
	p.mu.Unlock()
	attachment.mu.Lock()
	attachment.update = update
	attachment.mu.Unlock()
	select {
	case attachment.wake <- struct{}{}:
	default:
	}
}

func (a *metadataPushingAttachment) DurableMetadataUpdates() <-chan struct{} { return a.wake }

func (a *metadataPushingAttachment) DurablePushedMetadata() (base.DurableMetadataUpdate, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.update, a.update.MetadataRevision > 0
}

func TestRemoteMetadataUpdatesTitleAndClearsToDynamic(t *testing.T) {
	events := make(chan ControlEvent, 256)
	terminals := newFakeTerminalFactory()
	provider := &metadataPushingProvider{fakeDurableProvider: newFakeDurableProvider()}
	manager := NewManager(Config{
		Connector:       newFakeConnector(),
		Terminals:       terminals,
		DurableResolver: &countingResolver{provider: provider},
		Emitter: EmitterFunc(func(_ context.Context, event Event) error {
			if event.Topic == TopicTerminalControl {
				events <- event.Payload.(ControlEvent)
			}
			return nil
		}),
	})
	t.Cleanup(func() { _ = manager.Close() })
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "shared-meta", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := manager.OpenTab(ctx, OpenTabOptions{
		SessionID: connected.ID, ClientID: "client-a", ChannelID: "meta-1", Cols: 80, Rows: 24,
		Durable: &DurableTabOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	tab, err := manager.Tab(opened.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Set a dynamic OSC title on the terminal so clearing can restore it.
	provider.mu.Lock()
	att := provider.attached[len(provider.attached)-1]
	provider.mu.Unlock()
	terminals.terminal(tab.ID).setTitle("vim-session")
	if err := att.emit([]byte("x")); err != nil {
		t.Fatal(err)
	}
	waitControlEvent(t, events, func(event ControlEvent) bool {
		return event.TabID == tab.ID && event.Title == "vim-session" && !event.TitleCustom
	})

	// Push a remote custom rename.
	provider.push(base.DurableMetadataUpdate{
		Title:            "ops-prod",
		MetadataRevision: 1,
		TitleChangedAt:   10_000,
	})
	renamed := waitControlEvent(t, events, func(event ControlEvent) bool {
		return event.TabID == tab.ID && event.Title == "ops-prod" && event.TitleCustom
	})
	if renamed.TitleChangedAt != 10_000 {
		t.Fatalf("renamed event = %+v, want TitleChangedAt 10000", renamed)
	}

	// Stale revision must be ignored.
	provider.push(base.DurableMetadataUpdate{
		Title:            "stale-title",
		MetadataRevision: 1,
		TitleChangedAt:   11_000,
	})

	// Clearing the custom title restores the dynamic title.
	provider.push(base.DurableMetadataUpdate{
		Title:            "",
		MetadataRevision: 2,
		TitleChangedAt:   12_000,
	})
	cleared := waitControlEvent(t, events, func(event ControlEvent) bool {
		return event.TabID == tab.ID && !event.TitleCustom && event.TitleChangedAt == 12_000
	})
	if cleared.Title != "vim-session" {
		t.Fatalf("cleared title = %q, want dynamic title vim-session", cleared.Title)
	}
	if info := tab.Info(); info.Title != "vim-session" || info.TitleCustom {
		t.Fatalf("tab info after clear = %+v", info)
	}
}
