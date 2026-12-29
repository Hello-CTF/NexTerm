package session

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// watchRemoteMetadata follows canonical title metadata pushes of the durable
// attachment behind the tab's output pump, which starts with ctx.
func (m *Manager) watchRemoteMetadata(ctx context.Context, tab *Tab, generation uint64) {
	tab.mu.Lock()
	reporter, _ := tab.durable.(base.DurableMetadataReporter)
	current := !tab.closed && tab.generation == generation
	tab.mu.Unlock()
	if !current || reporter == nil {
		return
	}
	updates := reporter.DurableMetadataUpdates()
	m.startGoroutine(func() {
		for {
			select {
			case <-updates:
				if update, ok := reporter.DurablePushedMetadata(); ok {
					m.applyRemoteMetadata(tab, generation, update)
				}
			case <-ctx.Done():
				return
			}
		}
	})
}

func (m *Manager) applyRemoteMetadata(tab *Tab, generation uint64, update base.DurableMetadataUpdate) {
	tab.mu.Lock()
	if tab.closed || tab.destroying || tab.generation != generation || update.MetadataRevision <= tab.metadataRevision {
		tab.mu.Unlock()
		return
	}
	tab.metadataRevision = update.MetadataRevision
	tab.adoptHelperTitleLocked(update.Title, update.TitleChangedAt)
	if !tab.titleCustom {
		tab.title = tab.dynamicTitle()
	}
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.emit(context.Background(), TopicTerminalControl, event)
}
