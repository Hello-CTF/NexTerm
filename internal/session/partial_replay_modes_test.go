package session

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/terminal"
)

func TestPlanAttachReplayPrependsModePreludeOnPartialDump(t *testing.T) {
	term := terminal.NewTab("tab-1", "session-1", 80, 24, terminal.UTF8)
	// Enable alt screen, application cursor keys, bracketed paste, and hide cursor.
	term.Feed([]byte("\x1b[?1049h\x1b[?1h\x1b[?2004h\x1b[?25l"))
	// Feed enough subsequent output so a small ReplayBytes window starts past byte 0.
	term.Feed([]byte(strings.Repeat("frame-line\r\n", 40)))

	m := &Manager{}
	tab := &Tab{
		terminal:    term,
		streamEpoch: "epoch-1",
	}

	// Full dump (StreamSeq == 0) keeps control == replayClear byte-for-byte.
	fullAnchor, fullControl, fullReplay := m.planAttachReplay(tab, AttachOptions{ReplayBytes: 64 << 10}, true)
	if fullAnchor.StreamSeq != 0 {
		t.Fatalf("full dump StreamSeq = %d, want 0", fullAnchor.StreamSeq)
	}
	if !bytes.Equal(fullControl, replayClear) || fullAnchor.ControlBytes != len(replayClear) {
		t.Fatalf("full dump control = %q (%d), want replayClear", fullControl, fullAnchor.ControlBytes)
	}
	if len(fullReplay) == 0 {
		t.Fatal("full dump replay was empty")
	}

	// Partial mid-stream dump (StreamSeq > 0) prepends DEC mode prelude after replayClear.
	partialAnchor, partialControl, partialReplay := m.planAttachReplay(tab, AttachOptions{ReplayBytes: 64}, true)
	if partialAnchor.StreamSeq == 0 {
		t.Fatalf("expected partial dump StreamSeq > 0, got 0 (replay len=%d)", len(partialReplay))
	}
	if !bytes.HasPrefix(partialControl, replayClear) {
		t.Fatalf("partial control = %q, missing replayClear prefix", partialControl)
	}
	if partialAnchor.ControlBytes != len(partialControl) {
		t.Fatalf("ControlBytes = %d, want len(control) = %d", partialAnchor.ControlBytes, len(partialControl))
	}
	suffix := string(partialControl[len(replayClear):])
	for _, want := range []string{"\x1b[?1049h", "\x1b[?1h", "\x1b[?2004h", "\x1b[?25l"} {
		if !strings.Contains(suffix, want) {
			t.Fatalf("partial control suffix = %q, missing %q", suffix, want)
		}
	}

	// Default modes on a partial dump emit no extra prelude beyond replayClear.
	plainTerm := terminal.NewTab("tab-2", "session-1", 80, 24, terminal.UTF8)
	plainTerm.Feed([]byte(strings.Repeat("plain-line\r\n", 40)))
	plainTab := &Tab{terminal: plainTerm, streamEpoch: "epoch-2"}
	plainAnchor, plainControl, _ := m.planAttachReplay(plainTab, AttachOptions{ReplayBytes: 64}, true)
	if plainAnchor.StreamSeq == 0 {
		t.Fatal("expected plain partial dump StreamSeq > 0")
	}
	if !bytes.Equal(plainControl, replayClear) {
		t.Fatalf("plain partial control = %q, want replayClear only", plainControl)
	}
}
