package session

// ChannelTab returns the tab a channel is attached to, or "".
func (m *Manager) ChannelTab(channelID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.channelTabs[channelID]
}

// ResumeAbandonedChannel lifts the pause and the retention floor of a channel whose client is gone, so a program does
// not stall on a view that can never resume it.
func (m *Manager) ResumeAbandonedChannel(channelID string) {
	m.mu.Lock()
	tab := m.tabs[m.channelTabs[channelID]]
	m.mu.Unlock()
	if tab == nil {
		return
	}
	tab.mu.Lock()
	subscriber, ok := tab.subscribers[channelID]
	if ok {
		subscriber.paused = false
		tab.subscribers[channelID] = subscriber
		tab.setEpisodeFloorLocked(channelID, -1)
		tab.signalOutputWakeLocked()
	}
	tab.mu.Unlock()
	if ok {
		m.flushSubscriberOutput(tab.ID, channelID)
	}
}

// DetachAbandonedChannel detaches a channel whose client is gone, unless that would end the terminal: an ephemeral
// tab closes with its last subscriber, so there the channel stays and the result is false.
func (m *Manager) DetachAbandonedChannel(channelID string) bool {
	incarnation, closeChannel := m.captureChannelCloser(channelID)
	m.mu.Lock()
	if tab := m.tabs[m.channelTabs[channelID]]; tab != nil {
		tab.mu.Lock()
		_, attached := tab.subscribers[channelID]
		last := attached && tab.ephemeral && !tab.retained && len(tab.subscribers) == 1
		tab.mu.Unlock()
		if last {
			m.mu.Unlock()
			return false
		}
	}
	_, cleanup := m.detachChannelLocked(channelID, incarnation, closeChannel)
	m.mu.Unlock()
	cleanup()
	return true
}
